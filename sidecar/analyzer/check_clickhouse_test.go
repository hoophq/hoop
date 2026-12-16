package analyzer_test

import (
	"strings"
	"testing"

	"github.com/hoophq/hoop/sidecar/analyzer"
	"github.com/hoophq/hoop/sidecar/inspect"
	"github.com/hoophq/hoop/sidecar/policy"
)

func TestAClickHouseCheckGetsThePlanOnTheNextCheck(t *testing.T) {
	p := &stubProvider{level: analyzer.RiskLow}
	ev := checkEvaluator(t, p, nil)
	chk := &fakeChecker{
		ready: true,
		tables: map[string]inspect.TableFacts{"shop.orders": {
			Name: "shop.orders", Found: true, Resolved: true, Kind: "partitioned table", Rows: 200_000, Bytes: 4 << 20,
			Indexes: []inspect.IndexFacts{{Name: "primary key", Definition: "sparse (customer, id)"}, {Name: "partition key", Definition: "toYYYYMM(day)"}},
		}},
		planErr: "the estimate follows on the next check",
		retry:   true,
	}
	stmt := sqlStmt("SELECT * FROM shop.orders WHERE customer = 5", inspect.OpSelect, "shop.orders")
	stmt.Protocol = inspect.ClickHouse

	ev.EvaluateWith(stmt, &policy.EvalContext{ResourceCheck: chk})
	if got := lastContent(p); !strings.Contains(got, "Partitioned table shop.orders: about 200K rows, 4 MB, indexes: primary key (sparse (customer, id)), partition key (toYYYYMM(day))") {
		t.Fatalf("no facts in the model input:\n%s", got)
	}

	chk.planErr, chk.retry = "", false
	chk.plan = []inspect.PlanNode{{Node: "Read", Relation: "shop.orders", Rows: 8192, Cost: -1}}
	ev.EvaluateWith(stmt, &policy.EvalContext{ResourceCheck: chk})
	if w := chk.checks(); len(w) != 2 || len(w[1].Tables) != 0 || !w[1].Plan {
		t.Fatalf("the next check should ask for the plan alone: %+v", w)
	}
	if got := lastContent(p); !strings.Contains(got, "  Read on shop.orders (rows 8.2K)") {
		t.Fatalf("no plan without a cost in the model input:\n%s", got)
	}
	ev.EvaluateWith(stmt, &policy.EvalContext{ResourceCheck: chk})
	if n := len(chk.checks()); n != 2 {
		t.Fatalf("%d checks, want the plan cached", n)
	}
}

func TestAClickHousePlanIsSharedOnlyWhenTheWholePrimaryKeyIsPinned(t *testing.T) {
	p := &stubProvider{level: analyzer.RiskLow}
	ev := checkEvaluator(t, p, nil)
	chk := &fakeChecker{
		ready: true,
		tables: map[string]inspect.TableFacts{"shop.orders": {
			Name: "shop.orders", Found: true, Resolved: true, Kind: "table", Rows: 200_000, Bytes: 4 << 20,
			Indexes: []inspect.IndexFacts{{Name: "primary key", Definition: "sparse (customer, id)"}},
		}},
		plan: []inspect.PlanNode{{Node: "Read", Relation: "shop.orders", Rows: 8192, Cost: -1}},
	}
	run := func(text string) int {
		stmt := sqlStmt(text, inspect.OpSelect, "shop.orders")
		stmt.Protocol = inspect.ClickHouse
		ev.EvaluateWith(stmt, &policy.EvalContext{ResourceCheck: chk})
		return len(chk.checks())
	}
	run("SELECT * FROM shop.orders WHERE customer = 1 AND id = 5")
	for _, text := range []string{
		"SELECT * FROM shop.orders WHERE customer = 2 AND id = 6",
		"SELECT * FROM shop.orders WHERE customer = 'x' AND id = 7",
	} {
		if n := run(text); n != 1 {
			t.Fatalf("%s: %d checks, want the shared plan", text, n)
		}
	}
	for i, text := range []string{
		"SELECT * FROM shop.orders WHERE customer = 1",
		"SELECT * FROM shop.orders WHERE customer = 2",
		"SELECT * FROM shop.orders WHERE customer = 1 AND id > 5",
		"SELECT * FROM shop.orders WHERE customer = 1 AND id > 6",
	} {
		if n := run(text); n != i+2 {
			t.Fatalf("%s: %d checks, want its own estimate", text, n)
		}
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

func TestAClickHouseKeyExpressionKeepsTheText(t *testing.T) {
	p := &stubProvider{level: analyzer.RiskLow}
	ev := checkEvaluator(t, p, nil)
	chk := &fakeChecker{
		ready: true,
		tables: map[string]inspect.TableFacts{"shop.events": {
			Name: "shop.events", Found: true, Resolved: true, Kind: "table", Rows: 200_000,
			Indexes: []inspect.IndexFacts{{Name: "primary key", Definition: "sparse (toStartOfHour(ts))"}},
		}},
		plan: []inspect.PlanNode{{Node: "Read", Relation: "shop.events", Rows: 8192, Cost: -1}},
	}
	for i, text := range []string{
		"SELECT * FROM shop.events WHERE ts = 1",
		"SELECT * FROM shop.events WHERE ts = 2",
	} {
		stmt := sqlStmt(text, inspect.OpSelect, "shop.events")
		stmt.Protocol = inspect.ClickHouse
		ev.EvaluateWith(stmt, &policy.EvalContext{ResourceCheck: chk})
		if n := len(chk.checks()); n != i+1 {
			t.Fatalf("%s: %d checks", text, n)
		}
	}
}
