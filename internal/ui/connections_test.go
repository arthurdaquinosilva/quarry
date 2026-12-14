package ui

import (
	"context"
	"database/sql/driver"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/arthurdaquinosilva/quarry/internal/connect"
	"github.com/arthurdaquinosilva/quarry/internal/db"
	"github.com/arthurdaquinosilva/quarry/internal/profile"
	"github.com/arthurdaquinosilva/quarry/internal/secret"
)

// guarded opens the demo database only with the password want, refusing
// others as PostgreSQL does, and records what it was given.
func guarded(t *testing.T, want string, got *[]string) func(context.Context, profile.Profile, string) (*connect.Conn, error) {
	// Made now, not under the connection's deadline: building the demo
	// database takes longer than that under the race detector.
	target := *demoTarget(t)
	return func(ctx context.Context, p profile.Profile, pw string) (*connect.Conn, error) {
		*got = append(*got, pw)
		if pw != want {
			return nil, &pgconn.PgError{Severity: "FATAL", Code: "28P01", Message: `password authentication failed for user "app"`}
		}
		d, err := db.Open(ctx, target, db.Options{})
		if err != nil {
			return nil, err
		}
		return &connect.Conn{DB: d}, nil
	}
}

func TestPasswordFromPromptToKeychain(t *testing.T) {
	const pw = "s3cret-hunter2"
	keys := &secret.Memory{}
	var tried []string
	p := profile.Defaults(profile.Profile{Name: "shop", URL: "postgres://app@db/shop"})
	if p.Password != profile.Keychain {
		t.Fatalf("a saved connection with a user keeps its password in %s", p.Password)
	}
	var m tea.Model = New(Options{Start: &p, Tick: -1, Keychain: keys, Open: guarded(t, pw, &tried)})
	m, _ = m.Update(tea.WindowSizeMsg{Width: 120, Height: 30})
	m = drive(m, m.Init())
	if m.(Model).prompt == nil || !strings.Contains(frame(m), "password") {
		t.Fatalf("no password asked for:\n%s", frame(m))
	}
	m = press(m, "type:wrong", "enter")
	if !strings.Contains(frame(m), "wrong password") {
		t.Fatalf("a refused password is not said:\n%s", frame(m))
	}
	m = press(m, "type:"+pw)
	if strings.Contains(frame(m), pw) || !strings.Contains(frame(m), "•••") {
		t.Fatalf("the password shows while typed:\n%s", frame(m))
	}
	m = press(m, "enter")
	defer m.(Model).Close()
	if m.(Model).state != connected {
		t.Fatalf("not connected: %v\n%s", m.(Model).connErr, frame(m))
	}
	if got, _ := keys.Get("shop"); got != pw {
		t.Errorf("the keychain holds %q", got)
	}
	if !strings.Contains(frame(m), "keychain") {
		t.Errorf("saving it is not said:\n%s", frame(m))
	}

	// Next time, the keychain's password is used without asking.
	tried = nil
	var again tea.Model = New(Options{Start: &p, Tick: -1, Keychain: keys, Open: guarded(t, pw, &tried)})
	again = drive(again, again.Init())
	defer again.(Model).Close()
	if again.(Model).state != connected || again.(Model).prompt != nil || len(tried) != 1 {
		t.Errorf("the saved password was not used: tried %d, state %v", len(tried), again.(Model).state)
	}
}

func TestNoKeychainStillAsks(t *testing.T) {
	keys := &secret.Memory{Err: secretErr("no Secret Service to keep passwords in")}
	var tried []string
	p := profile.Defaults(profile.Profile{Name: "shop", URL: "postgres://app@db/shop"})
	var m tea.Model = New(Options{Start: &p, Tick: -1, Keychain: keys, Open: guarded(t, "pw", &tried)})
	m, _ = m.Update(tea.WindowSizeMsg{Width: 140, Height: 30})
	m = drive(m, m.Init())
	if !strings.Contains(frame(m), "no Secret Service") || m.(Model).prompt == nil {
		t.Fatalf("a missing keychain is silent:\n%s", frame(m))
	}
	m = press(m, "type:pw", "enter")
	defer m.(Model).Close()
	if m.(Model).state != connected {
		t.Fatal("not connected")
	}
}

type secretErr string

func (e secretErr) Error() string { return string(e) }

func TestPickerConnects(t *testing.T) {
	lite := profile.Defaults(profile.Profile{Name: "lite", URL: demoTarget(t).URL(), Env: profile.Local})
	prod := profile.Defaults(profile.Profile{Name: "big", URL: "postgres://app@db.invalid/shop", Env: profile.Production})
	var m tea.Model = New(Options{Tick: -1, Profiles: []profile.Profile{lite, prod}, Keychain: &secret.Memory{}})
	m, _ = m.Update(tea.WindowSizeMsg{Width: 120, Height: 30})
	f := frame(m)
	if strings.Index(f, "big") > strings.Index(f, "lite") || !strings.Contains(f, "production") {
		t.Fatalf("production is not listed first:\n%s", f)
	}
	m = press(m, "down", "enter")
	defer m.(Model).Close()
	if m.(Model).state != connected || m.(Model).prof.Name != "lite" {
		t.Fatalf("not connected to lite: %v", m.(Model).connErr)
	}
	if !strings.Contains(frame(m), "Query 1") {
		t.Errorf("the query view does not follow:\n%s", frame(m))
	}
	m = press(m, "ctrl+o")
	if !strings.Contains(frame(m), "Connections") || !strings.Contains(frame(m), "● connected") {
		t.Errorf("ctrl+o does not show the connections:\n%s", frame(m))
	}
	m = press(m, "esc")
	if m.(Model).picking {
		t.Error("esc does not go back")
	}
}

func TestProductionAsksBeforeWrites(t *testing.T) {
	p := demoProfile(t)
	p.Name, p.Env = "shop-prod", profile.Production
	m := demoModelAs(t, 140, 30, p)
	if !strings.Contains(strings.Split(frame(m), "\n")[1], "▲ production") {
		t.Errorf("the header does not say production:\n%s", frame(m))
	}
	// Query tabs are shared by pointer between copies of a model: each
	// case starts from its own.
	fresh := func() tea.Model { return demoModelAs(t, 140, 30, p) }
	read := press(fresh(), "type:select 1;", "ctrl+r")
	if read.(Model).question != nil {
		t.Error("a read asked")
	}
	w := press(fresh(), "type:update products set stock = stock where id = 1;", "ctrl+r")
	if q := w.(Model).question; q == nil || !strings.Contains(q.msg, "PRODUCTION (shop-prod): UPDATE writes") {
		t.Fatalf("a write to production did not ask: %+v", q)
	}
	if no := press(w, "n"); no.(Model).q().res != nil || no.(Model).q().running {
		t.Error("n ran it anyway")
	}
	yes := press(w, "y")
	if yes.(Model).q().res == nil {
		t.Fatalf("y did not run it: %v", yes.(Model).q().err)
	}
	if n, _ := yes.(Model).q().res.Affected(); n != 1 {
		t.Errorf("y did not run it: %v", yes.(Model).q().err)
	}
	// Dangerous and production: one question says both.
	d := press(fresh(), "type:delete from reviews;", "ctrl+r")
	if q := d.(Model).question; q == nil || !strings.Contains(q.msg, "PRODUCTION") || !strings.Contains(q.msg, "PRODUCTION (shop-prod): DELETE has no WHERE") {
		t.Errorf("question %+v", q)
	}
}

func TestLostConnectionReopens(t *testing.T) {
	m := demoModel(t, 120, 30).(Model)
	q := m.q()
	old := q.sess
	got, cmd := m.Update(runMsg{id: q.id, err: driver.ErrBadConn})
	got = drive(got, cmd)
	g := got.(Model)
	if !strings.Contains(g.note, "connection was lost") {
		t.Errorf("note %q", g.note)
	}
	if g.q().sess == nil || g.q().sess == old {
		t.Error("no new session")
	}
	r := press(got, "type:select 1;", "ctrl+r")
	if r.(Model).q().err != nil {
		t.Errorf("the new session does not run: %v", r.(Model).q().err)
	}
}

func TestAddConnection(t *testing.T) {
	path := filepath.Join(t.TempDir(), "quarry", "connections.toml")
	var m tea.Model = New(Options{Tick: -1, ProfilesPath: path})
	m, _ = m.Update(tea.WindowSizeMsg{Width: 120, Height: 30})
	m = press(m, "a", "type:my shop", "enter", "type:postgres://app:hunter2@db/shop", "enter")
	if !strings.Contains(m.(Model).note, "leave the password out") {
		t.Fatalf("a password in the url was taken: %q", m.(Model).note)
	}
	m = press(m, "a", "type:my shop", "enter", "type:postgres://app@db/shop", "enter", "ctrl+u", "type:staging", "enter")
	data, _ := os.ReadFile(path)
	if !strings.Contains(string(data), "[\"my shop\"]\nurl = \"postgres://app@db/shop\"\nenv = \"staging\"\n") {
		t.Fatalf("file:\n%s", data)
	}
	if ps := m.(Model).profiles; len(ps) != 1 || ps[0].Name != "my shop" {
		t.Errorf("profiles %+v", ps)
	}
	if !strings.Contains(frame(m), "my shop") {
		t.Errorf("not listed:\n%s", frame(m))
	}
}
