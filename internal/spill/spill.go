// Package spill keeps the rows of a query result without keeping them all
// in memory. Rows arrive in blocks; the first blocks stay in memory up to a
// budget, and the rest go to a temporary file, unlinked as soon as it is
// made so nothing is left behind, from which blocks are read back on
// demand into a small cache. Scrolling a result of millions of rows then
// costs a few megabytes, whatever its size.
package spill

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
)

// Cell is one value: its text as drawn, or NULL.
type Cell struct {
	Text string
	Null bool
}

// BlockRows is how many rows a block holds.
const BlockRows = 256

// Store holds rows in order. It is safe for one writer and many readers.
type Store struct {
	mu      sync.Mutex
	budget  int // bytes of finished blocks kept in memory before spilling
	inMem   int
	n       int      // rows stored
	tail    [][]Cell // the block being filled
	mem     [][]byte // finished blocks kept in memory, encoded
	file    *os.File // spilled blocks, after the in-memory ones
	offs    []int64  // offset of each spilled block in file; one more for its end
	cache   map[int][][]Cell
	order   []int // cache keys, least recently used first
	maxKeep int   // blocks kept decoded in the cache
	dir     string
	err     error
	bytes   int64 // the encoded size of every row so far
	closed  bool
}

// New returns an empty store that keeps memBudget bytes of rows in memory
// and spills the rest to a file in dir ("" for the system's temp folder).
func New(memBudget int, dir string) *Store {
	return &Store{budget: memBudget, dir: dir, cache: map[int][][]Cell{}, maxKeep: 32, offs: []int64{0}}
}

// Append adds a row. The store keeps row; the caller must not change it.
func (s *Store) Append(row []Cell) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil || s.closed {
		return s.err
	}
	s.tail = append(s.tail, row)
	s.n++
	if len(s.tail) == BlockRows {
		s.err = s.flush()
	}
	return s.err
}

// flush encodes the tail block and keeps it in memory or in the file.
func (s *Store) flush() error {
	enc := encode(s.tail)
	s.bytes += int64(len(enc))
	b := len(s.mem) + len(s.offs) - 1 // the block's index
	if s.file == nil && s.inMem+len(enc) <= s.budget {
		s.mem = append(s.mem, enc)
		s.inMem += len(enc)
	} else {
		if s.file == nil {
			f, err := os.CreateTemp(s.dir, "quarry-result-*")
			if err != nil {
				return fmt.Errorf("result too big for memory, and no temporary file: %w", err)
			}
			_ = os.Remove(f.Name()) // gone from the folder; the open file lives on
			s.file = f
		}
		off := s.offs[len(s.offs)-1]
		if _, err := s.file.WriteAt(enc, off); err != nil {
			return fmt.Errorf("writing result to a temporary file: %w", err)
		}
		s.offs = append(s.offs, off+int64(len(enc)))
	}
	s.keep(b, s.tail)
	s.tail = nil
	return nil
}

// Len is the number of rows stored.
func (s *Store) Len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.n
}

// Spilled reports how many bytes of rows went to the temporary file.
func (s *Store) Spilled() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.offs[len(s.offs)-1]
}

// Row returns row i, counted from 0.
func (s *Store) Row(i int) ([]Cell, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, errors.New("result closed")
	}
	if i < 0 || i >= s.n {
		return nil, fmt.Errorf("row %d of %d", i, s.n)
	}
	b, r := i/BlockRows, i%BlockRows
	if full := s.n / BlockRows * BlockRows; i >= full {
		return s.tail[i-full], nil
	}
	if rows, ok := s.cache[b]; ok {
		s.touch(b)
		return rows[r], nil
	}
	var enc []byte
	if b < len(s.mem) {
		enc = s.mem[b]
	} else {
		k := b - len(s.mem)
		enc = make([]byte, s.offs[k+1]-s.offs[k])
		if _, err := s.file.ReadAt(enc, s.offs[k]); err != nil && !errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("reading result back: %w", err)
		}
	}
	rows, err := decode(enc)
	if err != nil {
		return nil, err
	}
	s.keep(b, rows)
	return rows[r], nil
}

func (s *Store) keep(b int, rows [][]Cell) {
	if _, ok := s.cache[b]; !ok && len(s.order) >= s.maxKeep {
		delete(s.cache, s.order[0])
		s.order = s.order[1:]
	}
	s.cache[b] = rows
	s.touch(b)
}

func (s *Store) touch(b int) {
	for i, k := range s.order {
		if k == b {
			s.order = append(s.order[:i], s.order[i+1:]...)
			break
		}
	}
	s.order = append(s.order, b)
}

// Close frees the store and its file.
func (s *Store) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.file != nil {
		s.file.Close()
		s.file = nil
	}
	s.mem, s.tail, s.cache, s.order = nil, nil, map[int][][]Cell{}, nil
	s.closed = true
}

// encode writes rows as: per row the cell count, then per cell its length
// plus one, 0 for NULL, then its bytes; all lengths as uvarints.
func encode(rows [][]Cell) []byte {
	var out []byte
	for _, row := range rows {
		out = binary.AppendUvarint(out, uint64(len(row)))
		for _, c := range row {
			if c.Null {
				out = binary.AppendUvarint(out, 0)
				continue
			}
			out = binary.AppendUvarint(out, uint64(len(c.Text))+1)
			out = append(out, c.Text...)
		}
	}
	return out
}

func decode(b []byte) ([][]Cell, error) {
	bad := errors.New("result file damaged")
	var rows [][]Cell
	for len(b) > 0 {
		n, k := binary.Uvarint(b)
		if k <= 0 || n > uint64(len(b)) {
			return nil, bad
		}
		b = b[k:]
		row := make([]Cell, n)
		for i := range row {
			l, k := binary.Uvarint(b)
			if k <= 0 || l > uint64(len(b)-k)+1 {
				return nil, bad
			}
			b = b[k:]
			if l == 0 {
				row[i].Null = true
				continue
			}
			row[i].Text = string(b[:l-1])
			b = b[l-1:]
		}
		rows = append(rows, row)
	}
	return rows, nil
}
