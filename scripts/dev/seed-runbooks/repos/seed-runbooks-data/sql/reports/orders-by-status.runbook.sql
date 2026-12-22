-- No inputs. Order count and total per status.
SELECT status, count(*) AS orders, sum(total_cents) / 100.0 AS total
FROM orders
GROUP BY status
ORDER BY status;
