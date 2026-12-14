package lexer_test

import (
	"testing"

	"github.com/hoophq/hoop/sidecar/lexer"
)

func TestParameterizePrimaryKey(t *testing.T) {
	key := []string{"customer", "id"}
	for sql, want := range map[string]string{
		"SELECT name FROM orders WHERE customer = 'c' AND id = 5":                                                                 "SELECT name FROM orders WHERE customer = $1 AND id = $2",
		"SELECT * FROM app.orders WHERE customer = 'a' AND id == 7":                                                               "SELECT * FROM app.orders WHERE customer = $1 AND id == $2",
		"SELECT * FROM orders o WHERE o.customer='a'AND `id` = 7 LIMIT 10;":                                                       "SELECT * FROM orders o WHERE o.customer=$1AND `id` = $2 LIMIT 10;",
		"SELECT id, count() FROM orders AS o FINAL WHERE customer = 'a' AND id = 7":                                               "SELECT id, count() FROM orders AS o FINAL WHERE customer = $1 AND id = $2",
		"SELECT * FROM orders PREWHERE v > 1 WHERE (v = 2 OR w) AND customer = 'a' AND id = 1 AND n = 3 SETTINGS max_threads = 1": "SELECT * FROM orders PREWHERE v > 1 WHERE (v = 2 OR w) AND customer = $1 AND id = $2 AND n = 3 SETTINGS max_threads = 1",
		"SELECT * FROM orders WHERE customer = 'a' AND id = 1 AND NOT id = 2":                                                     "SELECT * FROM orders WHERE customer = $1 AND id = $2 AND NOT id = 2",
		"/* x */ SELECT * FROM orders WHERE id = 1 AND customer = 'a' -- AND id = 2":                                              "/* x */ SELECT * FROM orders WHERE id = $1 AND customer = $2 -- AND id = 2",
	} {
		got, n, ok := lexer.ParameterizePrimaryKey(sql, key)
		if !ok || got != want || n != len(placeholder.FindAllString(want, -1)) {
			t.Errorf("ParameterizePrimaryKey(%q) = %q, %d, %v; want %q", sql, got, n, ok, want)
		}
	}
}

func TestParameterizePrimaryKeyRefuses(t *testing.T) {
	key := []string{"customer", "id"}
	for _, sql := range []string{
		"SELECT * FROM orders WHERE id = 5",
		"SELECT * FROM orders WHERE customer = 'a' AND id > 5",
		"SELECT * FROM orders WHERE customer = 'a' OR id = 5",
		"SELECT * FROM orders WHERE customer = 'a' AND id = 5 OR 1",
		"SELECT * FROM orders WHERE customer = 'a' AND id = 5 ? 1 : 1",
		"SELECT * FROM orders WHERE customer = 'a' AND (id = 5)",
		"SELECT * FROM orders WHERE NOT customer = 'a' AND id = 5",
		"SELECT * FROM orders WHERE customer = 'a' AND id = 5 + 1",
		"SELECT * FROM orders WHERE customer = 'a' AND id = -5",
		"SELECT * FROM orders WHERE customer = 'a' AND id = 5.5",
		"SELECT * FROM orders WHERE customer = 'a' AND id = {id:UInt32}",
		"SELECT * FROM orders WHERE customer = 'a' AND Id = 5",
		"SELECT * FROM orders WHERE x BETWEEN 1 AND customer = 'a' AND id = 5",
		"SELECT * FROM orders WHERE CASE WHEN c AND customer = 'a' AND id = 5 THEN 1 ELSE 1 END",
		"SELECT * FROM orders WHERE customer = 'a' AND id = 5 AND x IN other",
		"SELECT * FROM orders WHERE customer = 'a' AND id = (SELECT 5)",
		"SELECT * FROM orders WHERE customer = 'a' AND p.id = 5",
		"SELECT * FROM orders o JOIN p ON 1 WHERE customer = 'a' AND id = 5",
		"SELECT * FROM orders, p WHERE customer = 'a' AND id = 5",
		"SELECT * FROM numbers(10) WHERE customer = 'a' AND id = 5",
		"SELECT * FROM orders WHERE customer = 'a' AND id = 5 UNION ALL SELECT 1",
		"WITH 5 AS id SELECT * FROM orders WHERE customer = 'a' AND id = 5",
		"SELECT x + 1 AS id FROM orders WHERE customer = 'a' AND id = 5",
		"SELECT x id FROM orders WHERE customer = 'a' AND id = 5",
		"SELECT * FROM orders WHERE (x AS id) = 1 AND customer = 'a' AND id = 5",
		"SELECT * FROM orders WHERE arrayExists(x -> 1, a) AND customer = 'a' AND id = 5 AND f -> 1",
		"SELECT * FROM orders WHERE customer = 'a' AND id = 5; SELECT 1",
		"SELECT * FROM orders WHERE customer = 'a' AND id = $1",
		"INSERT INTO orders SELECT * FROM o WHERE customer = 'a' AND id = 5",
		"SELECT * FROM orders WHERE customer = 'a' AND id = 'unterminated",
	} {
		if got, _, ok := lexer.ParameterizePrimaryKey(sql, key); ok {
			t.Errorf("ParameterizePrimaryKey(%q) = %q, want not ok", sql, got)
		}
	}
	if _, _, ok := lexer.ParameterizePrimaryKey("SELECT * FROM t WHERE id = 1", nil); ok {
		t.Error("an empty key pins nothing")
	}
}

func TestParameterizePrimaryKeyOneColumn(t *testing.T) {
	key := []string{"id"}
	got, n, ok := lexer.ParameterizePrimaryKey("SELECT name, email FROM customers WHERE id = 5", key)
	if !ok || n != 1 || got != "SELECT name, email FROM customers WHERE id = $1" {
		t.Errorf("point read: %q, %d, %v", got, n, ok)
	}
	if got, _, ok := lexer.ParameterizePrimaryKey("SELECT id, name FROM customers WHERE id >= 5 ORDER BY id LIMIT 50", key); ok {
		t.Errorf("range read: %q", got)
	}
}
