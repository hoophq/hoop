-- Databases shop and analytics, run as root. Rerun-safe.
CREATE DATABASE IF NOT EXISTS shop;
CREATE DATABASE IF NOT EXISTS analytics;
GRANT ALL PRIVILEGES ON shop.* TO 'seed'@'%';
GRANT ALL PRIVILEGES ON analytics.* TO 'seed'@'%';

USE shop;
DROP VIEW IF EXISTS active_customers;
DROP TABLE IF EXISTS orders;
DROP TABLE IF EXISTS customers;

CREATE TABLE customers (
  id INT PRIMARY KEY,
  name VARCHAR(80) NOT NULL,
  email VARCHAR(120) NOT NULL,
  country CHAR(2) NOT NULL,
  active TINYINT(1) NOT NULL DEFAULT 1,
  balance DECIMAL(10, 2) NOT NULL DEFAULT 0,
  created_at DATETIME NOT NULL
);

CREATE TABLE orders (
  id BIGINT PRIMARY KEY,
  customer_id INT NOT NULL,
  status ENUM('paid', 'pending', 'refunded', 'shipped') NOT NULL,
  total_cents INT NOT NULL,
  details JSON,
  placed_on DATE NOT NULL,
  FOREIGN KEY (customer_id) REFERENCES customers (id)
);

CREATE VIEW active_customers AS SELECT id, name, country FROM customers WHERE active = 1;

INSERT INTO customers VALUES
  (1, 'Ana Silva', 'ana@example.com', 'BR', 1, 120.50, '2026-01-02 10:00:00'),
  (2, 'Bruno Smith', 'bruno@example.com', 'US', 1, 0, '2026-01-03 11:30:00'),
  (3, 'Carla Muller', 'carla@example.com', 'DE', 1, 87.25, '2026-01-04 09:15:00'),
  (4, 'Diego Tanaka', 'diego@example.com', 'JP', 1, 300, '2026-01-05 14:45:00'),
  (5, 'Elena Costa', 'elena@example.com', 'BR', 0, 12.10, '2026-01-06 08:00:00');

INSERT INTO orders VALUES
  (101, 1, 'paid', 4590, '{"items": 2, "coupon": null}', '2026-03-01'),
  (102, 2, 'pending', 1250, '{"items": 1}', '2026-03-02'),
  (103, 1, 'shipped', 9900, '{"items": 4, "gift": true}', '2026-03-03'),
  (104, 3, 'refunded', 3000, NULL, '2026-03-04'),
  (105, 4, 'paid', 15000, '{"items": 6}', '2026-03-05'),
  (106, 5, 'pending', 780, '{"items": 1}', '2026-03-06');

USE analytics;
DROP TABLE IF EXISTS events;

CREATE TABLE events (
  id BIGINT PRIMARY KEY,
  name VARCHAR(40) NOT NULL,
  payload JSON NOT NULL,
  happened_at TIMESTAMP NOT NULL
);

INSERT INTO events VALUES
  (1, 'signup', '{"customer_id": 1}', '2026-01-02 10:00:00'),
  (2, 'login', '{"customer_id": 1, "mfa": true}', '2026-01-02 10:05:00'),
  (3, 'checkout', '{"order_id": 101}', '2026-03-01 12:00:00'),
  (4, 'refund', '{"order_id": 104}', '2026-03-10 16:20:00');
