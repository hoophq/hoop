-- Databases shop (schemas dbo and billing) and analytics, and the login
-- seed, run as sa. Rerun-safe.
IF DB_ID('shop') IS NULL CREATE DATABASE shop;
GO
IF DB_ID('analytics') IS NULL CREATE DATABASE analytics;
GO
IF SUSER_ID('seed') IS NULL CREATE LOGIN seed WITH PASSWORD = 'Seed-Pass-1234', CHECK_POLICY = OFF;
GO

USE shop;
GO
IF USER_ID('seed') IS NULL CREATE USER seed FOR LOGIN seed;
ALTER ROLE db_owner ADD MEMBER seed;
DROP VIEW IF EXISTS dbo.active_customers;
DROP TABLE IF EXISTS billing.invoices;
DROP TABLE IF EXISTS dbo.orders;
DROP TABLE IF EXISTS dbo.customers;
GO
IF SCHEMA_ID('billing') IS NULL EXEC('CREATE SCHEMA billing');
GO

CREATE TABLE dbo.customers (
  id INT PRIMARY KEY,
  name NVARCHAR(80) NOT NULL,
  email VARCHAR(120) NOT NULL,
  country CHAR(2) NOT NULL,
  active BIT NOT NULL DEFAULT 1,
  balance DECIMAL(10, 2) NOT NULL DEFAULT 0,
  created_at DATETIME2 NOT NULL
);

CREATE TABLE dbo.orders (
  id BIGINT PRIMARY KEY,
  customer_id INT NOT NULL REFERENCES dbo.customers (id),
  status VARCHAR(20) NOT NULL,
  total_cents INT NOT NULL,
  details NVARCHAR(MAX),
  placed_on DATE NOT NULL
);

CREATE TABLE billing.invoices (
  id UNIQUEIDENTIFIER PRIMARY KEY,
  order_id BIGINT NOT NULL,
  amount DECIMAL(10, 2) NOT NULL,
  due_on DATE NOT NULL,
  paid BIT NOT NULL
);
GO

CREATE VIEW dbo.active_customers AS SELECT id, name, country FROM dbo.customers WHERE active = 1;
GO

INSERT INTO dbo.customers VALUES
  (1, N'Ana Silva', 'ana@example.com', 'BR', 1, 120.50, '2026-01-02T10:00:00'),
  (2, N'Bruno Smith', 'bruno@example.com', 'US', 1, 0, '2026-01-03T11:30:00'),
  (3, N'Carla Muller', 'carla@example.com', 'DE', 1, 87.25, '2026-01-04T09:15:00'),
  (4, N'Diego Tanaka', 'diego@example.com', 'JP', 1, 300, '2026-01-05T14:45:00'),
  (5, N'Elena Costa', 'elena@example.com', 'BR', 0, 12.10, '2026-01-06T08:00:00');

INSERT INTO dbo.orders VALUES
  (101, 1, 'paid', 4590, N'{"items": 2, "coupon": null}', '2026-03-01'),
  (102, 2, 'pending', 1250, N'{"items": 1}', '2026-03-02'),
  (103, 1, 'shipped', 9900, N'{"items": 4, "gift": true}', '2026-03-03'),
  (104, 3, 'refunded', 3000, NULL, '2026-03-04'),
  (105, 4, 'paid', 15000, N'{"items": 6}', '2026-03-05'),
  (106, 5, 'pending', 780, N'{"items": 1}', '2026-03-06');

INSERT INTO billing.invoices VALUES
  ('00000000-0000-4000-8000-000000000101', 101, 45.90, '2026-03-31', 1),
  ('00000000-0000-4000-8000-000000000103', 103, 99.00, '2026-04-02', 0),
  ('00000000-0000-4000-8000-000000000105', 105, 150.00, '2026-04-04', 1);
GO

USE analytics;
GO
IF USER_ID('seed') IS NULL CREATE USER seed FOR LOGIN seed;
ALTER ROLE db_owner ADD MEMBER seed;
DROP TABLE IF EXISTS dbo.events;
GO

CREATE TABLE dbo.events (
  id BIGINT PRIMARY KEY,
  name VARCHAR(40) NOT NULL,
  payload NVARCHAR(MAX) NOT NULL,
  happened_at DATETIMEOFFSET NOT NULL
);

INSERT INTO dbo.events VALUES
  (1, 'signup', N'{"customer_id": 1}', '2026-01-02T10:00:00+00:00'),
  (2, 'login', N'{"customer_id": 1, "mfa": true}', '2026-01-02T10:05:00+00:00'),
  (3, 'checkout', N'{"order_id": 101}', '2026-03-01T12:00:00+00:00'),
  (4, 'refund', N'{"order_id": 104}', '2026-03-10T16:20:00+00:00');
GO
