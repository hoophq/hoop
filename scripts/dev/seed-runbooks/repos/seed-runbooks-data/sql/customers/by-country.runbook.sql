-- Customers of one country.
SELECT id, name, email
FROM customers
WHERE country = '{{ .country | type "select" | options "BR" "US" "DE" "JP" | required "country is required" | description "Country code" }}'
ORDER BY name;
