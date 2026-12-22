-- Newest customers first.
SELECT id, name, email, country, created_at::date AS since
FROM customers
ORDER BY id DESC
LIMIT {{ .limit | type "number" | default "10" | description "Rows to return" }};
