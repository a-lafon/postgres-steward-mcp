-- A made-up online shop: 100,000 customers and 15,000,000 orders (about 4 GB), all generated.
-- The "My orders" page lists the latest orders of one customer, and shop.orders has no index for it.
SELECT setseed(0.42) \g /dev/null
-- setseed: same rows at every load. Keys are added after the rows, which loads faster.

CREATE EXTENSION hypopg;
CREATE EXTENSION pg_stat_statements;
CREATE SCHEMA shop;

CREATE TABLE shop.customers (
    id    bigint NOT NULL,
    email text NOT NULL
);
INSERT INTO shop.customers SELECT i, 'customer' || i || '@example.com' FROM generate_series(1, 100000) AS i;
ALTER TABLE shop.customers ADD PRIMARY KEY (id), ADD UNIQUE (email);

CREATE TABLE shop.orders (
    id          bigint NOT NULL,
    customer_id bigint NOT NULL,
    status      text NOT NULL,
    total_cents integer NOT NULL,
    items       text NOT NULL,
    created_at  timestamptz NOT NULL
);
INSERT INTO shop.orders
SELECT i, 1 + floor(random() * 100000)::bigint,
       CASE WHEN random() < 0.02 THEN 'pending' ELSE 'shipped' END,
       500 + floor(random() * 50000)::integer,
       (1 + i % 3) || ' x Organic cotton T-shirt (' || (ARRAY['navy', 'white', 'forest green', 'black'])[1 + i % 4] ||
       '), ' || (1 + i % 2) || ' x Stoneware mug (350 ml, dishwasher safe), 1 x ' ||
       (ARRAY['Canvas tote bag (38 x 42 cm)', 'Linen notebook (A5, 160 pages)', 'Soy wax candle (cedar, 40 h)'])[1 + i % 3] ||
       ', 1 x Gift card with a handwritten message, 1 x Recycled cardboard gift box',
       timestamptz '2024-01-01 00:00+00' + random() * interval '700 days'
FROM generate_series(1, 15000000) AS i;
ALTER TABLE shop.orders ADD PRIMARY KEY (id), ADD FOREIGN KEY (customer_id) REFERENCES shop.customers (id);

VACUUM (ANALYZE) shop.customers, shop.orders;

-- pg_stat_statements then holds the workload only, not this load.
SELECT pg_stat_statements_reset() \g /dev/null
