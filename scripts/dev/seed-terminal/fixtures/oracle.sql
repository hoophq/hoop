-- Schema SEED in FREEPDB1, run as seed with sqlplus. Rerun-safe.
WHENEVER SQLERROR EXIT FAILURE
SET FEEDBACK OFF
BEGIN
  FOR t IN (SELECT table_name FROM user_tables WHERE table_name IN ('ORDERS', 'CUSTOMERS')) LOOP
    EXECUTE IMMEDIATE 'DROP TABLE ' || t.table_name || ' CASCADE CONSTRAINTS PURGE';
  END LOOP;
END;
/

CREATE TABLE customers (
  id NUMBER(10) PRIMARY KEY,
  name VARCHAR2(80) NOT NULL,
  email VARCHAR2(120) NOT NULL,
  country CHAR(2) NOT NULL,
  active NUMBER(1) DEFAULT 1 NOT NULL,
  balance NUMBER(10, 2) DEFAULT 0 NOT NULL,
  created_at TIMESTAMP NOT NULL
);

CREATE TABLE orders (
  id NUMBER(19) PRIMARY KEY,
  customer_id NUMBER(10) NOT NULL REFERENCES customers (id),
  status VARCHAR2(20) NOT NULL,
  total_cents NUMBER(10) NOT NULL,
  notes CLOB,
  placed_on DATE NOT NULL
);

INSERT INTO customers VALUES (1, 'Ana Silva', 'ana@example.com', 'BR', 1, 120.50, TIMESTAMP '2026-01-02 10:00:00');
INSERT INTO customers VALUES (2, 'Bruno Smith', 'bruno@example.com', 'US', 1, 0, TIMESTAMP '2026-01-03 11:30:00');
INSERT INTO customers VALUES (3, 'Carla Muller', 'carla@example.com', 'DE', 1, 87.25, TIMESTAMP '2026-01-04 09:15:00');
INSERT INTO customers VALUES (4, 'Diego Tanaka', 'diego@example.com', 'JP', 1, 300, TIMESTAMP '2026-01-05 14:45:00');
INSERT INTO customers VALUES (5, 'Elena Costa', 'elena@example.com', 'BR', 0, 12.10, TIMESTAMP '2026-01-06 08:00:00');

INSERT INTO orders VALUES (101, 1, 'paid', 4590, 'two items', DATE '2026-03-01');
INSERT INTO orders VALUES (102, 2, 'pending', 1250, NULL, DATE '2026-03-02');
INSERT INTO orders VALUES (103, 1, 'shipped', 9900, 'gift wrap', DATE '2026-03-03');
INSERT INTO orders VALUES (104, 3, 'refunded', 3000, NULL, DATE '2026-03-04');
COMMIT;
EXIT
