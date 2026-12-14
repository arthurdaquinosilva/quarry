package schemadiff_test

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/arthurdaquinosilva/quarry/internal/conn"
	"github.com/arthurdaquinosilva/quarry/internal/db"
)

func openURL(t *testing.T, url string) *db.DB {
	tg, err := conn.Parse(url)
	if err != nil {
		t.Fatal(err)
	}
	d, err := db.Open(context.Background(), tg, db.Options{Password: conn.Password(url)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	return d
}

func run(t *testing.T, d *db.DB, stmts ...string) {
	for _, s := range stmts {
		if _, err := d.Pool().Exec(s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
}

func TestLivePostgresRoundTrip(t *testing.T) {
	url := os.Getenv("QUARRY_PG")
	if url == "" {
		t.Skip("QUARRY_PG not set")
	}
	d := openURL(t, url)
	run(t, d, `drop schema if exists diff_want cascade`, `drop schema if exists diff_have cascade`,
		`create schema diff_want`, `create schema diff_have`,
		// want
		`create table diff_want.customers (id bigint primary key, name text not null, email text not null,
			tier text default 'basic', score numeric(10,2), constraint customers_email unique (email))`,
		`comment on column diff_want.customers.name is 'as they write it'`,
		`create table diff_want.orders (id bigint primary key, customer_id bigint not null references diff_want.customers(id) on delete cascade,
			total integer constraint orders_total check (total >= 0), status text not null default 'new')`,
		`create index orders_open on diff_want.orders (customer_id) where status <> 'done'`,
		`create table diff_want.notes (id bigint primary key, order_id bigint references diff_want.orders(id), body text)`,
		`create view diff_want.big as select id, total from diff_want.orders where total > 100`,
		// have
		`create table diff_have.customers (id bigint primary key, name text, email text, legacy text, score integer)`,
		`create table diff_have.orders (id bigint primary key, customer_id bigint, total integer, status text)`,
		`create index orders_total on diff_have.orders (total)`,
		`create table diff_have.old_stuff (x int)`,
		`create view diff_have.big as select id, total from diff_have.orders where total > 50`,
		`insert into diff_have.customers values (1, 'Ada', 'ada@example.com', 'x', 7), (2, 'Grace', 'grace@example.com', null, 9)`,
		`insert into diff_have.orders values (10, 1, 500, 'new'), (11, 2, 20, 'done')`)
	defer run(t, d, `drop schema diff_want cascade`, `drop schema diff_have cascade`)
	changes := roundTrip(t, d, d, "diff_want", "diff_have", func(d *db.DB) {
		var score string
		var n int
		d.Pool().QueryRow(`select score::text from diff_have.customers where id = 1`).Scan(&score)
		d.Pool().QueryRow(`select count(*) from diff_have.orders`).Scan(&n)
		if score != "7.00" || n != 2 {
			t.Errorf("data after the migration: score %q, %d orders", score, n)
		}
	})
	got := texts(changes)
	for _, want := range []string{"notes: table added", "old_stuff: table dropped", "customers: column legacy dropped",
		"customers: column tier added", "customers: column score changed: type integer → numeric(10,2)",
		"customers: column name changed: now NOT NULL, comment", "orders: foreign key orders_customer_id_fkey added",
		"orders: index orders_open added", "orders: index orders_total dropped", "big: view changed"} {
		if !strings.Contains(got, want) {
			t.Errorf("lacks %q:\n%s", want, got)
		}
	}
}

func TestLiveMySQLRoundTrip(t *testing.T) {
	url := os.Getenv("QUARRY_MYSQL")
	if url == "" {
		t.Skip("QUARRY_MYSQL not set")
	}
	root := openURL(t, url)
	run(t, root, "drop database if exists diffwant", "drop database if exists diffhave", "create database diffwant", "create database diffhave")
	defer run(t, root, "drop database diffwant", "drop database diffhave")
	at := strings.LastIndex(url, "/")
	want, have := openURL(t, url[:at]+"/diffwant"), openURL(t, url[:at]+"/diffhave")
	run(t, want,
		"create table customers (id bigint primary key, name varchar(80) not null, email varchar(120) not null, tier varchar(10) default 'basic', score decimal(10,2), unique key customers_email (email))",
		"create table orders (id bigint primary key, customer_id bigint not null, total int, status varchar(10) not null default 'new', constraint orders_total check (total >= 0), key orders_status (status, customer_id), constraint orders_customer foreign key (customer_id) references customers (id) on delete cascade)",
		"create table notes (id bigint primary key, order_id bigint, body text, constraint notes_order foreign key (order_id) references orders (id))",
		"create view big as select id, total from orders where total > 100")
	run(t, have,
		"create table customers (id bigint primary key, name varchar(80), email varchar(120), legacy text, score int)",
		"create table orders (id bigint primary key, customer_id bigint, total int, status varchar(10), key orders_total (total))",
		"create table old_stuff (x int)",
		"create view big as select id, total from orders where total > 50",
		"insert into customers values (1, 'Ada', 'ada@example.com', 'x', 7), (2, 'Grace', 'grace@example.com', null, 9)",
		"insert into orders values (10, 1, 500, 'new'), (11, 2, 20, 'done')")
	changes := roundTrip(t, want, have, "diffwant", "diffhave", func(d *db.DB) {
		var score string
		d.Pool().QueryRow(`select cast(score as char) from customers where id = 1`).Scan(&score)
		if score != "7.00" {
			t.Errorf("score after the migration: %q", score)
		}
	})
	got := texts(changes)
	for _, want := range []string{"notes: table added", "old_stuff: table dropped", "customers: column legacy dropped",
		"orders: foreign key orders_customer added", "orders: check orders_total added", "big: view changed"} {
		if !strings.Contains(got, want) {
			t.Errorf("lacks %q:\n%s", want, got)
		}
	}
}

// TestLivePostgresTypesAndRenames covers what a first diff of a real
// schema found wanting: enum types, identity and generated columns, a
// text column that became an enum, and renames.
func TestLivePostgresTypesAndRenames(t *testing.T) {
	url := os.Getenv("QUARRY_PG")
	if url == "" {
		t.Skip("QUARRY_PG not set")
	}
	d := openURL(t, url)
	run(t, d, `drop schema if exists ren_want cascade`, `drop schema if exists ren_have cascade`,
		`create schema ren_want`, `create schema ren_have`,
		// want
		`create type ren_want.mood as enum ('sad', 'ok', 'happy', 'ecstatic')`,
		`create type ren_want.state as enum ('new', 'paid', 'done')`,
		`create type ren_want.priority as enum ('low', 'high')`,
		`create table ren_want.customers (id bigint generated always as identity primary key, email text not null,
			full_name text not null, feeling ren_want.mood, moods ren_want.mood[])`,
		`create table ren_want.orders (id bigint primary key, customer_id bigint references ren_want.customers (id),
			total integer not null, doubled integer generated always as (total * 2) stored,
			state ren_want.state not null default 'new', prio ren_want.priority default 'low', step ren_want.state default 'paid')`,
		`create table ren_want.customer_notes (id bigint primary key, body text)`,
		`create view ren_want.open_orders as select id, state from ren_want.orders where state <> 'done'`,
		// have
		`create type ren_have.mood as enum ('sad', 'happy')`,
		`create type ren_have.state as enum ('done', 'new', 'old')`,
		`create type ren_have.legacy as enum ('x')`,
		`create table ren_have.customers (id bigint primary key, email text not null, name text not null,
			feeling ren_have.mood, moods ren_have.mood[])`,
		`create table ren_have.orders (id bigint primary key, customer_id bigint, total integer not null,
			doubled integer, state text not null default 'new', step ren_have.state default 'new', old ren_have.legacy)`,
		`create table ren_have.client_notes (id bigint primary key, body text)`,
		`create view ren_have.open_orders as select id, state from ren_have.orders where state <> 'done'`,
		`insert into ren_have.customers values (1, 'ada@example.com', 'Ada', 'happy', '{sad,happy}'), (2, 'grace@example.com', 'Grace', null, null)`,
		`insert into ren_have.orders values (10, 1, 500, 0, 'new', 'done', 'x'), (11, 2, 20, 0, 'done', 'new', null)`,
		`insert into ren_have.client_notes values (1, 'call back')`)
	defer run(t, d, `drop schema ren_want cascade`, `drop schema ren_have cascade`)
	changes := roundTripWith(t, d, d, "ren_want", "ren_have", true, func(d *db.DB) {
		var name, note, state, step string
		var doubled, id int
		d.Pool().QueryRow(`select full_name from ren_have.customers where id = 1`).Scan(&name)
		d.Pool().QueryRow(`select body from ren_have.customer_notes where id = 1`).Scan(&note)
		d.Pool().QueryRow(`select state::text, step::text, doubled from ren_have.orders where id = 10`).Scan(&state, &step, &doubled)
		if err := d.Pool().QueryRow(`insert into ren_have.customers (email, full_name) values ('x@example.com', 'X') returning id`).Scan(&id); err != nil {
			t.Errorf("inserting without an id: %v", err)
		}
		if name != "Ada" || note != "call back" || state != "new" || step != "done" || doubled != 1000 || id != 3 {
			t.Errorf("data after the migration: name %q, note %q, state %q, step %q, doubled %d, new id %d", name, note, state, step, doubled, id)
		}
	})
	got := texts(changes)
	for _, want := range []string{"mood: enum type: ok, ecstatic added", "state: enum type: values removed or reordered",
		"priority: enum type added", "legacy: enum type dropped", "customers: column name renamed to full_name",
		"customer_notes: table client_notes renamed to customer_notes", "customers: column id changed: now an identity",
		"orders: column doubled changed: generated", "orders: column state changed: type text → state"} {
		if !strings.Contains(got, want) {
			t.Errorf("lacks %q:\n%s", want, got)
		}
	}
}

func TestLiveMySQLRenames(t *testing.T) {
	url := os.Getenv("QUARRY_MYSQL")
	if url == "" {
		t.Skip("QUARRY_MYSQL not set")
	}
	root := openURL(t, url)
	run(t, root, "drop database if exists renwant", "drop database if exists renhave", "create database renwant", "create database renhave")
	defer run(t, root, "drop database renwant", "drop database renhave")
	at := strings.LastIndex(url, "/")
	want, have := openURL(t, url[:at]+"/renwant"), openURL(t, url[:at]+"/renhave")
	run(t, want,
		"create table customers (id bigint primary key, email varchar(120) not null, full_name varchar(80) not null)",
		"create table customer_notes (id bigint primary key, body text)")
	run(t, have,
		"create table customers (id bigint primary key, email varchar(120) not null, name varchar(80))",
		"create table client_notes (id bigint primary key, body text)",
		"insert into customers values (1, 'ada@example.com', 'Ada')",
		"insert into client_notes values (1, 'call back')")
	changes := roundTripWith(t, want, have, "renwant", "renhave", true, func(d *db.DB) {
		var name, note string
		d.Pool().QueryRow(`select full_name from customers where id = 1`).Scan(&name)
		d.Pool().QueryRow(`select body from customer_notes where id = 1`).Scan(&note)
		if name != "Ada" || note != "call back" {
			t.Errorf("data after the migration: %q, %q", name, note)
		}
	})
	got := texts(changes)
	for _, want := range []string{"customer_notes: table client_notes renamed to customer_notes", "customers: column name renamed to full_name"} {
		if !strings.Contains(got, want) {
			t.Errorf("lacks %q:\n%s", want, got)
		}
	}
}

func TestLivePostgresSequencesRoutinesTriggers(t *testing.T) {
	url := os.Getenv("QUARRY_PG")
	if url == "" {
		t.Skip("QUARRY_PG not set")
	}
	d := openURL(t, url)
	run(t, d, `drop schema if exists rt_want cascade`, `drop schema if exists rt_have cascade`,
		`create schema rt_want`, `create schema rt_have`,
		// want
		`create sequence rt_want.invoice_no increment by 10 start with 1000`,
		`create table rt_want.items (id serial primary key, name text not null, updated timestamptz)`,
		`create table rt_want.audit (id bigint generated always as identity primary key, what text)`,
		`create function rt_want.touch() returns trigger language plpgsql as $$ begin new.updated := now(); return new; end $$`,
		`create function rt_want.log_it() returns trigger language plpgsql as $$ begin insert into audit (what) values (tg_op); return new; end $$`,
		`create function rt_want.price(n integer, rate numeric default 1.2) returns numeric language sql immutable as $$ select n * rate $$`,
		`create procedure rt_want.tidy() language plpgsql as $$ begin delete from audit where what is null; end $$`,
		`create trigger items_touch before update on rt_want.items for each row execute function rt_want.touch()`,
		`create trigger items_log after insert on rt_want.items for each row execute function rt_want.log_it()`,
		// have
		`create sequence rt_have.invoice_no increment by 1 start with 1000`,
		`create sequence rt_have.old_counter`,
		`create table rt_have.audit (id bigint generated always as identity primary key, what text)`,
		`create function rt_have.price(n integer, rate numeric default 1.2) returns numeric language sql immutable as $$ select n * rate * 2 $$`,
		`create function rt_have.gone() returns int language sql as $$ select 1 $$`,
		`insert into rt_have.audit (what) values ('kept')`)
	defer run(t, d, `drop schema rt_want cascade`, `drop schema rt_have cascade`)
	changes := roundTrip(t, d, d, "rt_want", "rt_have", func(d *db.DB) {
		var n int
		d.Pool().QueryRow(`select count(*) from rt_have.audit where what = 'kept'`).Scan(&n)
		if n != 1 {
			t.Errorf("the audit row is gone")
		}
		// The triggers work: an insert logs, an update touches.
		run(t, d, `set search_path = rt_have`, `insert into rt_have.items (name) values ('x')`, `update rt_have.items set name = 'y'`, `reset search_path`)
		d.Pool().QueryRow(`select count(*) from rt_have.audit where what = 'INSERT'`).Scan(&n)
		var touched bool
		d.Pool().QueryRow(`select updated is not null from rt_have.items`).Scan(&touched)
		if n != 1 || !touched {
			t.Errorf("triggers: logged %d, touched %v", n, touched)
		}
		var def string
		d.Pool().QueryRow(`select column_default from information_schema.columns where table_schema = 'rt_have' and table_name = 'items' and column_name = 'id'`).Scan(&def)
		if !strings.Contains(def, "rt_have.items_id_seq") {
			t.Errorf("the serial column draws on another schema's sequence: %s", def)
		}
		var price float64
		d.Pool().QueryRow(`select rt_have.price(10)`).Scan(&price)
		if price != 12 {
			t.Errorf("price(10) = %v", price)
		}
	})
	text := texts(changes)
	for _, want := range []string{"sequence changed", "sequence dropped", "function added", "function changed", "function dropped", "procedure added", "trigger items_touch added"} {
		if !strings.Contains(text, want) {
			t.Errorf("lacks %q in:\n%s", want, text)
		}
	}
	if strings.Contains(text, "audit_id_seq") {
		t.Errorf("an identity column's sequence was listed:\n%s", text)
	}
}

func TestLiveMySQLRoutinesTriggers(t *testing.T) {
	url := os.Getenv("QUARRY_MYSQL")
	if url == "" {
		t.Skip("QUARRY_MYSQL not set")
	}
	root := openURL(t, url)
	run(t, root, "drop database if exists rtwant", "drop database if exists rthave", "create database rtwant", "create database rthave")
	defer run(t, root, "drop database rtwant", "drop database rthave")
	at := strings.LastIndex(url, "/")
	want, have := openURL(t, url[:at]+"/rtwant"), openURL(t, url[:at]+"/rthave")
	run(t, want,
		"create table items (id int primary key, name varchar(20), updated datetime)",
		"create table audit (id int auto_increment primary key, what varchar(20))",
		"create function price(n int) returns decimal(10,2) deterministic return n * 1.2",
		"create procedure tidy() begin delete from audit where what is null; end",
		"create trigger items_touch before update on items for each row begin set new.updated = now(); end",
		"create trigger items_log after insert on items for each row insert into audit (what) values ('insert')")
	run(t, have,
		"create table items (id int primary key, name varchar(20), updated datetime)",
		"create table audit (id int auto_increment primary key, what varchar(20))",
		"create function price(n int) returns decimal(10,2) deterministic return n * 2",
		"create function gone() returns int deterministic return 1",
		"create trigger items_log after insert on items for each row insert into audit (what) values ('old')",
		"insert into items values (1, 'kept', null)")
	changes := roundTrip(t, want, have, "rtwant", "rthave", func(d *db.DB) {
		run(t, d, "insert into items values (2, 'new', null)", "update items set name = 'x' where id = 1")
		var what string
		var touched bool
		var price float64
		d.Pool().QueryRow("select what from audit order by id desc limit 1").Scan(&what)
		d.Pool().QueryRow("select updated is not null from items where id = 1").Scan(&touched)
		d.Pool().QueryRow("select price(10)").Scan(&price)
		if what != "insert" || !touched || price != 12 {
			t.Errorf("after the migration: logged %q, touched %v, price %v", what, touched, price)
		}
	})
	text := texts(changes)
	for _, w := range []string{"function changed", "function dropped", "procedure added", "trigger items_touch added", "trigger items_log changed"} {
		if !strings.Contains(text, w) {
			t.Errorf("lacks %q in:\n%s", w, text)
		}
	}
}
