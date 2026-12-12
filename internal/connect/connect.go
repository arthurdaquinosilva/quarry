// Package connect opens a saved connection: it reads the profile, opens
// the SSH tunnel it asks for, and connects through it.
package connect

import (
	"context"
	"fmt"

	"github.com/arthurdaquinosilva/quarry/internal/db"
	"github.com/arthurdaquinosilva/quarry/internal/profile"
	"github.com/arthurdaquinosilva/quarry/internal/tunnel"
)

// Conn is an open database and the tunnel it goes through, if any.
type Conn struct {
	DB     *db.DB
	Tunnel *tunnel.Tunnel
}

// Close closes the database, then the tunnel.
func (c *Conn) Close() {
	if c.DB != nil {
		c.DB.Close()
	}
	if c.Tunnel != nil {
		c.Tunnel.Close()
	}
}

// Open connects to p with password ("" for none, or the driver's own
// sources: PGPASSWORD, ~/.pgpass, MYSQL_PWD).
func Open(ctx context.Context, p profile.Profile, password string) (*Conn, error) {
	t, err := p.Target()
	if err != nil {
		return nil, err
	}
	o := db.Options{Password: password, ReadOnly: p.ReadOnly}
	c := &Conn{}
	if p.SSH != "" {
		sp, err := tunnel.ParseSpec(p.SSH, "")
		if err != nil {
			return nil, err
		}
		if c.Tunnel, err = tunnel.Open(ctx, sp, tunnel.Options{}); err != nil {
			return nil, err
		}
		o.Dial = c.Tunnel.DialContext
	}
	if c.DB, err = db.Open(ctx, t, o); err != nil {
		c.Close()
		if p.SSH != "" {
			return nil, fmt.Errorf("%w (through ssh %s)", err, p.SSH)
		}
		return nil, err
	}
	return c, nil
}
