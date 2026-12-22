package analyzer_test

import (
	"strings"
	"testing"

	"github.com/hoophq/hoop/sidecar/analyzer"
	"github.com/hoophq/hoop/sidecar/inspect"
	"github.com/hoophq/hoop/sidecar/policy"
)

func TestAClickHouseCheckAsksForFactsOnly(t *testing.T) {
	p := &stubProvider{level: analyzer.RiskLow}
	ev := checkEvaluator(t, p, nil)
	chk := &fakeChecker{
		ready: true,
		tables: map[string]inspect.TableFacts{"shop.orders": {
			Name: "shop.orders", Found: true, Resolved: true, Kind: "partitioned table", Rows: 200_000, Bytes: 4 << 20,
			Indexes: []inspect.IndexFacts{{Name: "primary key", Definition: "sparse (customer, id)"}, {Name: "partition key", Definition: "toYYYYMM(day)"}},
		}},
	}
	for _, text := range []string{
		"SELECT * FROM shop.orders WHERE customer = 5",
		"SELECT * FROM shop.orders WHERE customer = 6",
	} {
		stmt := sqlStmt(text, inspect.OpSelect, "shop.orders")
		stmt.Protocol = inspect.ClickHouse
		ev.EvaluateWith(stmt, &policy.EvalContext{ResourceCheck: chk})
		got := lastContent(p)
		if !strings.Contains(got, "Partitioned table shop.orders: about 200K rows, 4 MB, indexes: primary key (sparse (customer, id)), partition key (toYYYYMM(day))") ||
			strings.Contains(got, "Plan:") {
			t.Fatalf("%s: model input:\n%s", text, got)
		}
	}
	if w := chk.checks(); len(w) != 1 || w[0].Plan || len(w[0].Tables) != 1 {
		t.Fatalf("checks %+v, want one for the facts and no plan", w)
	}
}

func TestAClickHouseCheckKeepsAQuotedNamesCase(t *testing.T) {
	p := &stubProvider{level: analyzer.RiskLow}
	ev := checkEvaluator(t, p, nil)
	chk := &fakeChecker{ready: true}
	for _, in := range [][2]string{
		{`SELECT * FROM "Shop"."Orders"`, "shop.orders"},
		{"SELECT * FROM `Items`", "items"},
		{`SELECT * FROM "Shop".Lines`, "shop.lines"},
		{"SELECT * FROM shop.`Users`", "shop.users"},
	} {
		stmt := sqlStmt(in[0], inspect.OpSelect, in[1])
		stmt.Protocol = inspect.ClickHouse
		ev.EvaluateWith(stmt, &policy.EvalContext{ResourceCheck: chk})
	}
	w := chk.checks()
	var got []string
	for _, c := range w {
		got = append(got, c.Tables...)
	}
	if want := []string{"Shop.Orders", "Items", "shop.lines", "shop.users"}; strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("checked tables %q, want %q", got, want)
	}
}
