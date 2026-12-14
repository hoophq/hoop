package analyzer

import (
	"crypto/sha256"
	"strings"
	"testing"
	"time"

	"github.com/hoophq/hoop/sidecar/inspect"
)

func TestTheCheckCacheEvictsTheOldestPastItsSize(t *testing.T) {
	c := newTTLCache[int](2, time.Minute)
	c.put("a", 1)
	c.put("b", 2)
	c.put("a", 3)
	c.put("c", 4)
	if _, ok := c.get("b"); ok {
		t.Fatal("b outlived the size cap; it was the oldest write")
	}
	if v, ok := c.get("a"); !ok || v != 3 {
		t.Fatalf("a = %d, %v", v, ok)
	}
	if v, ok := c.get("c"); !ok || v != 4 {
		t.Fatalf("c = %d, %v", v, ok)
	}
}

func TestThePlanKeyDoesNotGrowWithTheStatement(t *testing.T) {
	big := "SELECT * FROM t WHERE id IN (" + strings.Repeat("1,", 50_000) + "1)"
	stmt := func(text string) inspect.Statement { return inspect.Statement{Protocol: inspect.MySQL, Text: text} }
	key, _ := planKey("db\x00role", stmt(big), nil, nil)
	if key == "" || len(key) > len("db\x00role")+1+sha256.Size {
		t.Fatalf("key is %d bytes for a %d-byte statement", len(key), len(big))
	}
	if again, _ := planKey("db\x00role", stmt(big), nil, nil); again != key {
		t.Fatal("the same statement got two keys")
	}
	if other, _ := planKey("db\x00role", stmt(big+" "), nil, nil); other == key {
		t.Fatal("two statements got one key")
	}
	if other, _ := planKey("db\x00other", stmt(big), nil, nil); other == key {
		t.Fatal("two scopes got one key")
	}
}

func TestALargeStatementIsKeyedByItsText(t *testing.T) {
	stmt := func(text string) inspect.Statement { return inspect.Statement{Protocol: inspect.Postgres, Text: text} }
	small := "INSERT INTO t VALUES (1)"
	if shape, _ := planShape(stmt(small), nil, nil); shape == small {
		t.Fatal("a small statement was keyed by its text")
	}
	big := small + " -- " + strings.Repeat("x", maxShapeBytes)
	if shape, replaced := planShape(stmt(big), nil, nil); shape != big || replaced {
		t.Fatal("a statement over maxShapeBytes was shaped")
	}
}

func TestTheCheckCacheExpiresAfterItsTTL(t *testing.T) {
	now := time.Unix(0, 0)
	c := newTTLCache[int](10, 30*time.Second)
	c.now = func() time.Time { return now }
	c.put("a", 1)
	now = now.Add(30 * time.Second)
	if _, ok := c.get("a"); !ok {
		t.Fatal("expired at the TTL, not after it")
	}
	now = now.Add(time.Millisecond)
	if _, ok := c.get("a"); ok {
		t.Fatal("served past the TTL")
	}
	if len(c.entries) != 0 || c.order.Len() != 0 {
		t.Fatal("an expired entry stayed in the cache")
	}
}

func TestClickHousePrimaryKeyColumns(t *testing.T) {
	for def, want := range map[string]string{
		"sparse (id)":                    "id",
		"sparse (customer, id)":          "customer|id",
		"sparse (`my col`, Id2)":         "my col|Id2",
		"sparse (toStartOfHour(ts), id)": "",
		"sparse (cityHash64(a, b))":      "",
		"sparse (`a``b`)":                "",
		"sparse (2x)":                    "",
		"toYYYYMM(day)":                  "",
	} {
		f := inspect.TableFacts{Indexes: []inspect.IndexFacts{{Name: "primary key", Definition: def}}}
		if got := strings.Join(clickhousePrimaryKey(f), "|"); got != want {
			t.Errorf("%s: %q, want %q", def, got, want)
		}
	}
}
