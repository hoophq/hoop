-- Databases shop (schemas public and billing) and analytics. Rerun-safe.
SELECT 'CREATE DATABASE analytics'
WHERE NOT EXISTS (SELECT FROM pg_database WHERE datname = 'analytics') \gexec

\c shop
DROP SCHEMA IF EXISTS billing CASCADE;
DROP VIEW IF EXISTS active_customers;
DROP TABLE IF EXISTS orders;
DROP TABLE IF EXISTS customers;

CREATE TABLE customers (
  id integer PRIMARY KEY,
  name text NOT NULL,
  email varchar(120) NOT NULL,
  country char(2) NOT NULL,
  active boolean NOT NULL DEFAULT true,
  balance numeric(10, 2) NOT NULL DEFAULT 0,
  created_at timestamptz NOT NULL
);

CREATE TABLE orders (
  id bigint PRIMARY KEY,
  customer_id integer NOT NULL REFERENCES customers (id),
  status text NOT NULL,
  total_cents integer NOT NULL,
  details jsonb,
  placed_on date NOT NULL
);

CREATE VIEW active_customers AS SELECT id, name, country FROM customers WHERE active;

INSERT INTO customers VALUES
  (1, 'Ana Silva', 'ana@example.com', 'BR', true, 120.50, '2026-01-02T10:00:00Z'),
  (2, 'Bruno Smith', 'bruno@example.com', 'US', true, 0, '2026-01-03T11:30:00Z'),
  (3, 'Carla Muller', 'carla@example.com', 'DE', true, 87.25, '2026-01-04T09:15:00Z'),
  (4, 'Diego Tanaka', 'diego@example.com', 'JP', true, 300, '2026-01-05T14:45:00Z'),
  (5, 'Elena Costa', 'elena@example.com', 'BR', false, 12.10, '2026-01-06T08:00:00Z');

INSERT INTO orders VALUES
  (101, 1, 'paid', 4590, '{"items": 2, "coupon": null}', '2026-03-01'),
  (102, 2, 'pending', 1250, '{"items": 1}', '2026-03-02'),
  (103, 1, 'shipped', 9900, '{"items": 4, "gift": true}', '2026-03-03'),
  (104, 3, 'refunded', 3000, NULL, '2026-03-04'),
  (105, 4, 'paid', 15000, '{"items": 6}', '2026-03-05'),
  (106, 5, 'pending', 780, '{"items": 1}', '2026-03-06');

CREATE SCHEMA billing;

CREATE TABLE billing.invoices (
  id uuid PRIMARY KEY,
  order_id bigint NOT NULL,
  amount numeric(10, 2) NOT NULL,
  due_on date NOT NULL,
  paid boolean NOT NULL
);

INSERT INTO billing.invoices VALUES
  ('00000000-0000-4000-8000-000000000101', 101, 45.90, '2026-03-31', true),
  ('00000000-0000-4000-8000-000000000103', 103, 99.00, '2026-04-02', false),
  ('00000000-0000-4000-8000-000000000105', 105, 150.00, '2026-04-04', true);

\c analytics
DROP TABLE IF EXISTS events;

CREATE TABLE events (
  id bigint PRIMARY KEY,
  name text NOT NULL,
  payload jsonb NOT NULL,
  happened_at timestamptz NOT NULL
);

INSERT INTO events VALUES
  (1, 'signup', '{"customer_id": 1}', '2026-01-02T10:00:00Z'),
  (2, 'login', '{"customer_id": 1, "mfa": true}', '2026-01-02T10:05:00Z'),
  (3, 'checkout', '{"order_id": 101}', '2026-03-01T12:00:00Z'),
  (4, 'refund', '{"order_id": 104}', '2026-03-10T16:20:00Z');
