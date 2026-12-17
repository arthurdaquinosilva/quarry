package db

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/arthurdaquinosilva/quarry/internal/conn"
)

// TestLiveCatalogWhileDropping reads the catalog while tables come and go.
func TestLiveCatalogWhileDropping(t *testing.T) {
	url := os.Getenv("QUARRY_PG")
	if url == "" {
		t.Skip("QUARRY_PG not set")
	}
	tg, err := conn.Parse(url)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	d, err := Open(ctx, tg, Options{Password: conn.Password(url)})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	done := make(chan struct{})
	go func() {
		defer close(done)
		for ctx.Err() == nil {
			d.Pool().Exec("create table race_t (id int primary key, a text)")
			d.Pool().Exec("drop table race_t")
			time.Sleep(15 * time.Millisecond) // often, but not without a pause
		}
	}()
	for range 60 {
		if _, err := d.Catalog(context.Background()); err != nil {
			t.Error(err)
			break
		}
	}
	cancel()
	<-done
	d.Pool().Exec("drop table if exists race_t")
}
