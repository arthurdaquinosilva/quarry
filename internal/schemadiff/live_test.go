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
