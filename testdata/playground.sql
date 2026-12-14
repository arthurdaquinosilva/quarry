-- A playground for trying quarry on PostgreSQL: make playground.
--
-- shop      the current schema: a small online shop with enough rows for
--           plans to mean something (customers, products in a category
--           tree, orders, order items, payments, reviews), enums, jsonb,
--           arrays, numeric, checks, partial and expression indexes, a
--           view and a materialized view.
-- shop_old  the same shop a few releases ago, with data: compare the two
--           (=) to see the migration from one to the other, including a
--           renamed column, which a diff shows as a drop and an add.
--
-- Everything is made up. Running it again starts over.

drop schema if exists shop cascade;
drop schema if exists shop_old cascade;
create schema shop;
create schema shop_old;

set search_path = shop;
select setseed(0.42) \g /dev/null

-- ── shop ───────────────────────────────────────────────────────────────

create type order_status as enum ('new', 'paid', 'shipped', 'delivered', 'cancelled', 'refunded');

create table customers (
    id          bigint generated always as identity primary key,
    email       text not null,
    full_name   text not null,
    country     char(2) not null,
    tier        text not null default 'basic' check (tier in ('basic', 'plus', 'pro')),
    tags        text[] not null default '{}',
    prefs       jsonb not null default '{}',
    created_at  timestamptz not null default now(),
    constraint customers_email unique (email)
);
comment on table customers is 'People who bought something, or signed up to.';
comment on column customers.tier is 'basic, plus or pro: what they pay for shipping';

create table addresses (
    id           bigint generated always as identity primary key,
    customer_id  bigint not null references customers (id) on delete cascade,
    kind         text not null check (kind in ('billing', 'shipping')),
    line1        text not null,
    city         text not null,
    postcode     text,
    country      char(2) not null
);
create index addresses_customer on addresses (customer_id);

create table categories (
    id         int generated always as identity primary key,
    parent_id  int references categories (id),
    name       text not null,
    slug       text not null unique
);

create table products (
    id           bigint generated always as identity primary key,
    sku          text not null unique,
    name         text not null,
    category_id  int not null references categories (id),
    price        numeric(10, 2) not null check (price >= 0),
    stock        int not null default 0,
    attributes   jsonb not null default '{}',
    active       boolean not null default true
);
create index products_category on products (category_id);
create index products_name_lower on products (lower(name));

create table orders (
    id           bigint generated always as identity primary key,
    customer_id  bigint not null references customers (id),
    status       order_status not null default 'new',
    placed_at    timestamptz not null,
    shipped_at   timestamptz,
    total        numeric(12, 2) not null default 0,
    note         text
);
create index orders_customer on orders (customer_id);
create index orders_placed on orders (placed_at);
-- Only the orders still moving: small, and what the warehouse asks about.
create index orders_open on orders (placed_at) where status in ('new', 'paid');

create table order_items (
    order_id    bigint not null references orders (id) on delete cascade,
    product_id  bigint not null references products (id),
    quantity    int not null check (quantity > 0),
    unit_price  numeric(10, 2) not null,
    primary key (order_id, product_id)
);
create index order_items_product on order_items (product_id);

create table payments (
    id         bigint generated always as identity primary key,
    order_id   bigint not null references orders (id),
    method     text not null,
    amount     numeric(12, 2) not null,
    paid_at    timestamptz not null,
    reference  uuid not null default gen_random_uuid()
);
create index payments_order on payments (order_id);

create table reviews (
    id           bigint generated always as identity primary key,
    product_id   bigint not null references products (id),
    customer_id  bigint not null references customers (id),
    rating       smallint not null check (rating between 1 and 5),
    body         text,
    created_at   timestamptz not null
);
create index reviews_product on reviews (product_id);

-- No primary key: quarry shows its rows but cannot edit them.
create table events (
    at       timestamptz not null,
    kind     text not null,
    payload  jsonb
);

-- ── data ───────────────────────────────────────────────────────────────

insert into customers (email, full_name, country, tier, tags, prefs, created_at)
select 'customer' || i || '@example.com',
       (array['Ada', 'Grace', 'Alan', 'Edsger', 'Barbara', 'Donald', 'Ken', 'Dennis', 'Margaret', 'Linus'])[1 + i % 10]
           || ' ' || (array['Lovelace', 'Hopper', 'Turing', 'Dijkstra', 'Liskov', 'Knuth', 'Thompson', 'Ritchie', 'Hamilton', 'Torvalds'])[1 + (i / 10) % 10],
       (array['BR', 'US', 'DE', 'JP', 'PT', 'FR', 'GB', 'IN'])[1 + i % 8],
       (array['basic', 'basic', 'basic', 'plus', 'pro'])[1 + i % 5],
       case when i % 7 = 0 then array['newsletter'] when i % 11 = 0 then array['vip', 'newsletter'] else '{}' end,
       jsonb_build_object('theme', (array['dark', 'light'])[1 + i % 2], 'emails', i % 3 <> 0),
       now() - (random() * interval '3 years')
from generate_series(1, 20000) i;

-- Hostile text, as data from elsewhere can be: quarry must show the escape
-- sequences, not run them.
insert into customers (email, full_name, country, created_at) values
    ('mallory@example.com', E'Mallory \x1b]0;pwned\x07\x1b[31mRED', 'US', now()),
    ('newline@example.com', E'two\nlines\tand a tab', 'GB', now()),
    ('unicode@example.com', 'Zoë Ñandú 李小龍 👩‍💻', 'PT', now());

insert into addresses (customer_id, kind, line1, city, postcode, country)
select c.id, k, (10 + c.id % 900) || ' Main Street', (array['São Paulo', 'Berlin', 'Tokyo', 'Lisbon', 'Paris'])[1 + c.id % 5],
       case when c.id % 9 = 0 then null else lpad((c.id % 99999)::text, 5, '0') end, c.country
from customers c, unnest(array['billing', 'shipping']) k
where k = 'billing' or c.id % 3 = 0;

insert into categories (parent_id, name, slug) values
    (null, 'Books', 'books'), (null, 'Electronics', 'electronics'), (null, 'Home', 'home');
insert into categories (parent_id, name, slug) values
    (1, 'Databases', 'books-databases'), (1, 'Operating systems', 'books-os'), (1, 'Compilers', 'books-compilers'),
    (2, 'Keyboards', 'keyboards'), (2, 'Monitors', 'monitors'), (2, 'Single-board computers', 'sbc'),
    (3, 'Coffee', 'coffee'), (3, 'Desks', 'desks');

insert into products (sku, name, category_id, price, stock, attributes, active)
select 'SKU-' || lpad(i::text, 5, '0'),
       (array['Practical', 'Pocket', 'Deluxe', 'Classic', 'Advanced'])[1 + i % 5] || ' '
           || (array['B-tree', 'Pager', 'Lexer', 'Scheduler', 'Kettle', 'Switch', 'Panel', 'Board'])[1 + i % 8] || ' ' || i,
       4 + i % 8,
       round((5 + random() * 495)::numeric, 2),
       (random() * 200)::int,
       jsonb_build_object('color', (array['black', 'white', 'grey'])[1 + i % 3], 'weight_g', 100 + i % 2000),
       i % 25 <> 0
from generate_series(1, 2000) i;

insert into orders (customer_id, status, placed_at, note)
select 1 + (random() * 19999)::int,
       (array['delivered', 'delivered', 'delivered', 'shipped', 'paid', 'new', 'cancelled', 'refunded']::order_status[])[1 + (random() * 7)::int],
       now() - (random() * interval '2 years'),
       case when random() < 0.02 then 'leave it at the door' end
from generate_series(1, 200000);
update orders set shipped_at = placed_at + (1 + random() * 5) * interval '1 day' where status in ('shipped', 'delivered');

insert into order_items (order_id, product_id, quantity, unit_price)
select o.id, p.pid, 1 + (random() * 3)::int, 0
from orders o
cross join lateral (
    select distinct 1 + ((o.id * 7919 + g * 104729) % 2000) as pid
    from generate_series(1, 1 + (o.id % 4)::int) g
) p;
update order_items i set unit_price = p.price from products p where p.id = i.product_id;
update orders o set total = s.total
from (select order_id, sum(quantity * unit_price) total from order_items group by order_id) s
where s.order_id = o.id;

insert into payments (order_id, method, amount, paid_at)
select id, (array['card', 'pix', 'paypal', 'transfer'])[1 + id % 4], total, placed_at + interval '5 minutes'
from orders where status not in ('new', 'cancelled');

insert into reviews (product_id, customer_id, rating, body, created_at)
select 1 + (random() * 1999)::int, 1 + (random() * 19999)::int,
       greatest(1, least(5, round(3.8 + random() * 2 - random() * 2)))::smallint,
       (array['Great.', 'Does what it says.', 'Arrived late.', 'Would buy again.', null])[1 + (random() * 4)::int],
       now() - random() * interval '1 year'
from generate_series(1, 30000);

insert into events (at, kind, payload)
select now() - i * interval '1 minute', (array['login', 'search', 'cart', 'checkout'])[1 + i % 4],
       jsonb_build_object('session', md5(i::text))
from generate_series(1, 5000) i;

create view customer_totals as
select c.id, c.full_name, c.country, count(o.id) as orders, coalesce(sum(o.total), 0) as spent
from customers c left join orders o on o.customer_id = c.id and o.status not in ('cancelled', 'refunded')
group by c.id;

create materialized view daily_revenue as
select date_trunc('day', placed_at)::date as day, count(*) as orders, sum(total) as revenue
from orders where status in ('paid', 'shipped', 'delivered')
group by 1;

analyze;

-- Stale statistics on purpose: rows added after ANALYZE, with autovacuum
-- off for the table, so EXPLAIN ANALYZE shows the planner's estimate far
-- from the rows it met.
alter table reviews set (autovacuum_enabled = false);
insert into reviews (product_id, customer_id, rating, body, created_at)
select 7, 1 + (random() * 19999)::int, 5, 'Five stars', now()
from generate_series(1, 20000);

-- ── shop_old: the same shop, a few releases ago ────────────────────────

set search_path = shop_old;

create table customers (
    id          bigint primary key,
    email       text,                     -- not yet NOT NULL, not yet unique
    name        text not null,            -- renamed full_name since
    country     text not null,            -- char(2) since
    tier        text default 'free',      -- the tiers changed
    legacy_ref  text,                     -- dropped since
    created_at  timestamptz not null default now()
);

create table categories (
    id    int primary key,
    name  text not null,
    slug  text not null unique
);

create table products (
    id           bigint primary key,
    sku          text not null unique,
    name         text not null,
    category_id  int references categories (id),
    price        numeric(8, 2) not null,  -- numeric(10, 2) since
    stock        int not null default 0
);
create index products_name on products (name);  -- lower(name) since

create table orders (
    id           bigint primary key,
    customer_id  bigint not null references customers (id),
    status       text not null default 'new',
    placed_at    timestamptz not null,
    total        numeric(12, 2) not null default 0
);
create index orders_customer on orders (customer_id);

create table order_items (
    order_id    bigint not null references orders (id),
    product_id  bigint not null references products (id),
    quantity    int not null,
    unit_price  numeric(10, 2) not null,
    primary key (order_id, product_id)
);

create table coupons (                    -- dropped since
    code     text primary key,
    percent  int not null
);

create view customer_totals as
select c.id, c.name, count(o.id) as orders
from customers c left join orders o on o.customer_id = c.id
group by c.id;

insert into customers (id, email, name, country, tier, legacy_ref, created_at)
select id, email, full_name, country, 'free', 'L-' || id, created_at from shop.customers where id <= 2000;
insert into categories select id, name, slug from shop.categories;
insert into products select id, sku, name, category_id, least(price, 999999.99), stock from shop.products;
insert into orders select id, customer_id, status::text, placed_at, total from shop.orders where customer_id <= 2000;
insert into order_items select i.order_id, i.product_id, i.quantity, i.unit_price
from shop.order_items i join orders o on o.id = i.order_id;
insert into coupons values ('WELCOME10', 10), ('BLACKFRIDAY', 30);

-- Only shop_old: a plain ANALYZE would refresh shop.reviews too.
analyze customers, categories, products, orders, order_items, coupons;
reset search_path;
