-- The tables the SQL runbooks of seed-runbooks-data read. Rerun-safe.
DROP TABLE IF EXISTS orders;
DROP TABLE IF EXISTS customers;

CREATE TABLE customers (
  id integer PRIMARY KEY,
  name text NOT NULL,
  email text NOT NULL,
  country text NOT NULL,
  created_at timestamptz NOT NULL
);

CREATE TABLE orders (
  id integer PRIMARY KEY,
  customer_id integer NOT NULL REFERENCES customers (id),
  status text NOT NULL,
  total_cents integer NOT NULL,
  created_at timestamptz NOT NULL
);

INSERT INTO customers (id, name, email, country, created_at)
SELECT i,
  (ARRAY['Ana', 'Bruno', 'Carla', 'Diego', 'Elena', 'Felix', 'Gabi', 'Hiro', 'Ines', 'Jonas'])[1 + (i - 1) % 10]
    || ' ' || (ARRAY['Silva', 'Smith', 'Muller', 'Tanaka', 'Costa'])[1 + (i - 1) % 5],
  'customer' || i || '@example.com',
  (ARRAY['BR', 'US', 'DE', 'JP'])[1 + (i - 1) % 4],
  '2026-01-01T00:00:00Z'::timestamptz + (i || ' days')::interval
FROM generate_series(1, 25) AS i;

INSERT INTO orders (id, customer_id, status, total_cents, created_at)
SELECT i,
  1 + (i * 7) % 25,
  (ARRAY['paid', 'pending', 'refunded', 'shipped'])[1 + (i - 1) % 4],
  1000 + (i * 1373) % 90000,
  '2026-03-01T00:00:00Z'::timestamptz + (i || ' hours')::interval
FROM generate_series(1, 60) AS i;
