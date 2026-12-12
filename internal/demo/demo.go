// Package demo makes a made-up shop database in SQLite, the same every
// time, for --demo, the screenshots and the tests. Nothing in it is real.
package demo

import (
	"database/sql"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"github.com/arthurdaquinosilva/quarry/internal/sqltext"
)

// Schema is the demo's DDL. Foreign keys are written as table
// constraints, which every dialect honours (MySQL ignores REFERENCES on a
// column).
const Schema = `
create table categories (
    id        integer primary key,
    name      text not null,
    parent_id integer,
    foreign key (parent_id) references categories (id)
);

create table products (
    id          integer primary key,
    sku         text not null unique,
    name        text not null,
    category_id integer not null,
    price_cents integer not null check (price_cents > 0),
    stock       integer not null default 0,
    created_at  text not null,
    foreign key (category_id) references categories (id)
);

create table customers (
    id         integer primary key,
    email      text not null unique,
    name       text not null,
    country    text not null,
    created_at text not null
);

create table orders (
    id          integer primary key,
    customer_id integer not null,
    status      text not null check (status in ('pending', 'paid', 'shipped', 'delivered', 'refunded')),
    placed_at   text not null,
    total_cents integer not null,
    foreign key (customer_id) references customers (id) on delete cascade
);
create index orders_customer on orders (customer_id);
create index orders_status_placed on orders (status, placed_at);

create table order_items (
    order_id         integer not null,
    product_id       integer not null,
    quantity         integer not null check (quantity > 0),
    unit_price_cents integer not null,
    primary key (order_id, product_id),
    foreign key (order_id) references orders (id) on delete cascade,
    foreign key (product_id) references products (id)
);

create table reviews (
    id          integer primary key,
    product_id  integer not null,
    customer_id integer not null,
    rating      integer not null check (rating between 1 and 5),
    body        text,
    created_at  text not null,
    foreign key (product_id) references products (id),
    foreign key (customer_id) references customers (id)
);
create index reviews_product on reviews (product_id);

create view customer_totals as
select c.id, c.name, c.country, count(o.id) as orders, coalesce(sum(o.total_cents), 0) / 100.0 as spent
from customers c left join orders o on o.customer_id = c.id and o.status <> 'refunded'
group by c.id;
`

var (
	first     = strings.Fields("Ada Alan Grace Edsger Barbara Donald Margaret Ken Dennis Frances Radia Linus Guido Bjarne Niklaus John Tony Leslie Shafi Butler Fran Adele Sophie Lynn Hedy Joan Annie Mary Katherine Karen")
	last      = strings.Fields("Lovelace Turing Hopper Dijkstra Liskov Knuth Hamilton Thompson Ritchie Allen Perlman Torvalds Rossum Stroustrup Wirth Backus Hoare Lamport Goldwasser Lampson Bilas Goldberg Wilson Conway Lamarr Clarke Easley Keller Johnson Jones")
	countries = strings.Fields("BR US DE FR JP GB CA IN PT NL SE AU")
	statuses  = []string{"delivered", "delivered", "delivered", "shipped", "paid", "pending", "refunded"}
	cats      = []struct {
		name   string
		parent int
	}{{"Kitchen", 0}, {"Coffee", 1}, {"Tea", 1}, {"Cookware", 1}, {"Office", 0}, {"Paper", 5}, {"Pens", 5},
		{"Desks", 5}, {"Garden", 0}, {"Tools", 9}, {"Seeds", 9}, {"Books", 0}, {"Computing", 12}, {"Mathematics", 12}}
	nouns = map[string][]string{
		"Coffee": {"Espresso beans", "Pour-over kettle", "Burr grinder", "Moka pot", "Cold brew jar"},
		"Tea":    {"Sencha", "Earl Grey", "Cast-iron teapot", "Matcha whisk", "Oolong"}, "Cookware": {"Skillet", "Dutch oven", "Wok", "Saucepan", "Chef's knife"},
		"Paper": {"Dot-grid notebook", "Legal pad", "Index cards", "Sketchbook"}, "Pens": {"Fountain pen", "Gel pen", "Mechanical pencil", "Fineliner"},
		"Desks": {"Standing desk", "Monitor arm", "Desk lamp", "Cable tray"}, "Tools": {"Pruning shears", "Trowel", "Watering can", "Hori-hori"},
		"Seeds": {"Basil seeds", "Tomato seeds", "Sunflower seeds"}, "Computing": {"The Art of Computer Programming", "Computer Organization and Design", "Operating Systems: Three Easy Pieces", "Database Internals"},
		"Mathematics": {"Concrete Mathematics", "Linear Algebra Done Right", "Proofs from THE BOOK"},
	}
	adjectives = strings.Fields("Classic Large Small Deluxe Travel Pro Basic Organic Matte Walnut")
	reviewText = []string{
		"Does what it says.", "Arrived quickly, well packed.", "Better than I expected!", "Fine, but overpriced.",
		"Broke after a month.", "Would buy again.", "My second one: the first is still going.",
		"Great kettle!\nWould buy again.\tFive stars.", // spans lines: quarry draws ↵
	}
)

// Create writes the demo database to path, which must not exist.
func Create(path string) error {
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys(1)&_pragma=journal_mode(wal)")
	if err != nil {
		return err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(Schema); err != nil {
		return fmt.Errorf("demo schema: %w", err)
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	r := rand.New(rand.NewPCG(2026, 12))
	epoch := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	day := func(max int) time.Time {
		return epoch.Add(time.Duration(r.IntN(max*24*3600)) * time.Second)
	}
	ins := func(q string, args ...any) {
		if err == nil {
			_, err = tx.Exec(q, args...)
		}
	}
	for i, c := range cats {
		var parent any
		if c.parent > 0 {
			parent = c.parent
		}
		ins(`insert into categories values (?, ?, ?)`, i+1, c.name, parent)
	}
	type product struct{ id, price int }
	var products []product
	pid := 0
	for ci, c := range cats {
		for _, n := range nouns[c.name] {
			for _, a := range adjectives[:4+r.IntN(5)] {
				pid++
				price := (5+r.IntN(200))*100 - 1
				products = append(products, product{pid, price})
				ins(`insert into products values (?, ?, ?, ?, ?, ?, ?)`, pid, fmt.Sprintf("%s-%04d", strings.ToUpper(c.name[:3]), pid),
					a+" "+strings.ToLower(n[:1])+n[1:], ci+1, price, r.IntN(400), day(300).Format(time.DateTime))
			}
		}
	}
	const nCustomers = 2400
	for i := 1; i <= nCustomers; i++ {
		f, l := first[r.IntN(len(first))], last[r.IntN(len(last))]
		name := f + " " + l
		if i == 1337 {
			// A name with a terminal escape in it, as hostile data looks:
			// quarry must show ␛, never obey it.
			name = "Mallory \x1b]0;pwned\x07"
		}
		ins(`insert into customers values (?, ?, ?, ?, ?)`, i, fmt.Sprintf("%s.%s%d@example.com", strings.ToLower(f), strings.ToLower(l), i),
			name, countries[r.IntN(len(countries))], day(700).Format(time.DateTime))
	}
	const nOrders = 24000
	for o := 1; o <= nOrders && err == nil; o++ {
		n := 1 + r.IntN(5)
		seen := map[int]bool{}
		total := 0
		var items [][4]int
		for k := 0; k < n; k++ {
			p := products[r.IntN(len(products))]
			if seen[p.id] {
				continue
			}
			seen[p.id] = true
			q := 1 + r.IntN(3)
			total += q * p.price
			items = append(items, [4]int{o, p.id, q, p.price})
		}
		ins(`insert into orders values (?, ?, ?, ?, ?)`, o, 1+r.IntN(nCustomers), statuses[r.IntN(len(statuses))], day(700).Format(time.DateTime), total)
		for _, it := range items {
			ins(`insert into order_items values (?, ?, ?, ?)`, it[0], it[1], it[2], it[3])
		}
	}
	for i := 1; i <= 6000; i++ {
		var body any = reviewText[r.IntN(len(reviewText))]
		if r.IntN(5) == 0 {
			body = nil
		}
		ins(`insert into reviews values (?, ?, ?, ?, ?, ?)`, i, products[r.IntN(len(products))].id, 1+r.IntN(nCustomers),
			1+min(4, r.IntN(6)), body, day(700).Format(time.DateTime))
	}
	if err != nil {
		return fmt.Errorf("demo data: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	_, err = db.Exec(`analyze; pragma wal_checkpoint(truncate); pragma journal_mode = delete`)
	return err
}

// Temp creates the demo database in a new temporary folder and returns
// its path and a function that removes it.
func Temp() (string, func(), error) {
	dir, err := os.MkdirTemp("", "quarry-demo-*")
	if err != nil {
		return "", nil, err
	}
	path := filepath.Join(dir, "shop.db")
	if err := Create(path); err != nil {
		os.RemoveAll(dir)
		return "", nil, err
	}
	return path, func() { os.RemoveAll(dir) }, nil
}

// SchemaFor is Schema in another dialect's spelling, for testing the same
// shop against PostgreSQL and MySQL.
func SchemaFor(d sqltext.Dialect) string {
	switch d {
	case sqltext.MySQL:
		// MySQL cannot index a TEXT column without a length.
		return strings.NewReplacer(" text not null", " varchar(200) not null", " text,", " varchar(2000),").Replace(Schema)
	}
	return Schema
}
