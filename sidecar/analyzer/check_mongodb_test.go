package analyzer_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/hoophq/hoop/sidecar/analyzer"
	"github.com/hoophq/hoop/sidecar/inspect"
	"github.com/hoophq/hoop/sidecar/policy"
)

func mongoStmt(command, text string, op inspect.Operation, tables ...string) inspect.Statement {
	return inspect.Statement{
		Protocol:  inspect.MongoDB,
		Direction: inspect.FromClient,
		Text:      text,
		Operation: op,
		Database:  "shop",
		Tables:    tables,
		Metadata:  map[string]string{"mongodb.command": command},
	}
}

func mongoOrders(indexes ...inspect.IndexFacts) *fakeChecker {
	if indexes == nil {
		indexes = []inspect.IndexFacts{
			{Name: "_id_", Primary: true, Unique: true, Definition: "(_id)"},
			{Name: "customer_total", Definition: "(customer, total desc)"},
		}
	}
	return &fakeChecker{
		ready: true,
		scope: "connection 1",
		tables: map[string]inspect.TableFacts{"shop.Orders": {
			Name: "shop.Orders", Found: true, Resolved: true, Kind: "collection", Rows: 1_234_567, Bytes: 180 << 20, Indexes: indexes,
		}},
		plan: []inspect.PlanNode{
			{Node: "FETCH", Rows: -1, Cost: -1},
			{Depth: 1, Node: "IXSCAN", Relation: "shop.Orders", Index: "customer_total", Rows: -1, Cost: -1},
		},
	}
}

func TestAMongoDBCheckNamesCollectionsAsWritten(t *testing.T) {
	p := &stubProvider{level: analyzer.RiskLow}
	ev := checkEvaluator(t, p, nil)
	chk := &fakeChecker{ready: true}
	text := `{"aggregate":"Orders","pipeline":[` +
		`{"$lookup":{"from":"Customers","pipeline":[{"$unionWith":"archive.2024"}],"as":"c"}},` +
		`{"$facet":{"b":[{"$lookup":{"from":"B","as":"x"}}],"a":[{"$unionWith":{"coll":"A"}}]}},` +
		`{"$lookup":{"from":{"db":"Hist","coll":"Old"},"as":"h"}},` +
		`{"$lookup":{"from":"Orders","as":"self"}}],"cursor":{},"$db":"shop"}`
	ev.EvaluateWith(mongoStmt("aggregate", text, inspect.OpSelect, "shop.orders", "shop.customers"), &policy.EvalContext{ResourceCheck: chk})
	want := []string{"shop.Orders", "shop.Customers", "shop.archive.2024", "shop.A", "shop.B", "Hist.Old"}
	if w := chk.checks(); len(w) != 1 || !slices.Equal(w[0].Tables, want) {
		t.Fatalf("checks = %+v, want tables %q", w, want)
	}
}

func TestAMongoDBCommandWithoutItsCollectionGetsNoCheck(t *testing.T) {
	p := &stubProvider{level: analyzer.RiskLow}
	ev := checkEvaluator(t, p, nil)
	chk := &fakeChecker{ready: true}
	for _, text := range []string{`{"find":`, `{"find":1,"$db":"shop"}`} {
		ev.EvaluateWith(mongoStmt("find", text, inspect.OpSelect, "archive.2024"), &policy.EvalContext{ResourceCheck: chk})
	}
	if w := chk.checks(); len(w) != 0 {
		t.Fatalf("checks = %+v, want none: stmt.Tables folds names and drops the database", w)
	}
}

func TestAMongoDBBlockNamesCollectionsAndDocuments(t *testing.T) {
	p := &stubProvider{level: analyzer.RiskLow}
	ev := checkEvaluator(t, p, nil)
	chk := mongoOrders()
	chk.tables["shop.gone"] = inspect.TableFacts{Name: "shop.gone", Kind: "collection"}
	text := `{"find":"Orders","filter":{"customer":"a"},"$db":"shop"}`
	ev.EvaluateWith(mongoStmt("find", text, inspect.OpSelect, "shop.orders"), &policy.EvalContext{ResourceCheck: chk})
	got := lastContent(p)
	for _, want := range []string{
		"Collection shop.Orders: about 1.2M documents, 180 MB, indexes: _id_ (primary key (_id)), customer_total ((customer, total desc))",
		"Plan:\n  FETCH\n    IXSCAN on shop.Orders using customer_total",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("model input lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "(rows") {
		t.Errorf("a plan without estimates shows rows:\n%s", got)
	}

	ev.EvaluateWith(mongoStmt("find", `{"find":"gone","$db":"shop"}`, inspect.OpSelect, "shop.gone"), &policy.EvalContext{ResourceCheck: chk})
	if got := lastContent(p); !strings.Contains(got, "Collection shop.gone: not found") {
		t.Errorf("model input:\n%s", got)
	}

	rec := ev.EvaluateWith(mongoStmt("insert", `{"insert":"Orders","documents":[],"$db":"shop"}`, inspect.OpInsert, "shop.orders"),
		&policy.EvalContext{ResourceCheck: chk}).Annotations
	if rec[analyzer.MetadataResourceCheckReason] != "a MongoDB insert is not checked" {
		t.Errorf("insert: %+v", rec)
	}
}

func TestAMongoDBPlanServesItsShape(t *testing.T) {
	p := &stubProvider{level: analyzer.RiskLow}
	ev := checkEvaluator(t, p, nil)
	chk := mongoOrders()
	ec := &policy.EvalContext{ResourceCheck: chk}
	find := func(rest string) {
		ev.EvaluateWith(mongoStmt("find", `{"find":"Orders",`+rest+`"$db":"shop"}`, inspect.OpSelect, "shop.orders"), ec)
	}

	find(`"filter":{"customer":"a"},"lsid":{"id":{"$binary":{"base64":"AQ==","subType":"04"}}},"$clusterTime":{"clusterTime":{"$timestamp":{"t":1,"i":1}}},`)
	find(`"filter":{"customer":"b"},"lsid":{"id":{"$binary":{"base64":"Ag==","subType":"04"}}},"$clusterTime":{"clusterTime":{"$timestamp":{"t":2,"i":1}}},"maxTimeMS":100,`)
	find(`"filter":{"customer":"c","total":{"$gt":5}},`)
	find(`"filter":{"customer":"d","total":{"$gt":9}},`)
	if w := chk.checks(); len(w) != 2 {
		t.Fatalf("%d checks, want one per shape", len(w))
	}

	for _, rest := range []string{
		`"filter":{"customer":"a"},"limit":1,`,
		`"filter":{"customer":"a"},"limit":2,`,
		`"filter":{"total":"a"},`,
		`"filter":{"customer":"a"},"hint":"customer_total",`,
		`"filter":{"customer":"b"},"hint":"customer_total",`,
		`"filter":{"customer":"a"},"collation":{"locale":"fr"},`,
	} {
		find(rest)
	}
	if w := chk.checks(); len(w) != 8 {
		t.Fatalf("%d checks, want a plan per limit, field, hint value and collation", len(w))
	}

	ev.EvaluateWith(mongoStmt("distinct", `{"distinct":"Orders","key":"customer","$db":"shop"}`, inspect.OpSelect, "shop.orders"), ec)
	ev.EvaluateWith(mongoStmt("distinct", `{"distinct":"Orders","key":"total","$db":"shop"}`, inspect.OpSelect, "shop.orders"), ec)
	ev.EvaluateWith(mongoStmt("aggregate", `{"aggregate":"Orders","pipeline":[{"$group":{"_id":"$customer"}}],"$db":"shop"}`, inspect.OpSelect, "shop.orders"), ec)
	ev.EvaluateWith(mongoStmt("aggregate", `{"aggregate":"Orders","pipeline":[{"$group":{"_id":"$total"}}],"$db":"shop"}`, inspect.OpSelect, "shop.orders"), ec)
	if w := chk.checks(); len(w) != 12 {
		t.Fatalf("%d checks, want a plan per distinct key and group field", len(w))
	}
}

func TestAMongoDBPlanKeepsSortProjectionAndRegexValues(t *testing.T) {
	p := &stubProvider{level: analyzer.RiskLow}
	ev := checkEvaluator(t, p, nil)
	chk := mongoOrders()
	ec := &policy.EvalContext{ResourceCheck: chk}
	for _, text := range []string{
		`{"find":"Orders","filter":{"customer":"a"},"sort":{"customer":1,"total":-1},"$db":"shop"}`,
		`{"find":"Orders","filter":{"customer":"b"},"sort":{"customer":1,"total":-1},"$db":"shop"}`,
		`{"find":"Orders","filter":{"customer":"a"},"sort":{"customer":1,"total":1},"$db":"shop"}`,
		`{"find":"Orders","filter":{"customer":"a"},"projection":{"customer":1,"_id":0},"$db":"shop"}`,
		`{"find":"Orders","filter":{"customer":"a"},"projection":{"customer":0},"$db":"shop"}`,
		`{"find":"Orders","filter":{"customer":{"$exists":true}},"$db":"shop"}`,
		`{"find":"Orders","filter":{"customer":{"$exists":false}},"$db":"shop"}`,
		`{"find":"Orders","filter":{"customer":{"$regex":"^a"}},"$db":"shop"}`,
		`{"find":"Orders","filter":{"customer":{"$regex":"a"}},"$db":"shop"}`,
		`{"find":"Orders","filter":{"customer":{"$regex":"^a","$options":"i"}},"$db":"shop"}`,
		`{"find":"Orders","filter":{"customer":{"$regularExpression":{"pattern":"^a","options":""}}},"$db":"shop"}`,
		`{"find":"Orders","filter":{"customer":{"$regularExpression":{"pattern":"a","options":""}}},"$db":"shop"}`,
		`{"aggregate":"Orders","pipeline":[{"$sort":{"total":1}}],"cursor":{},"$db":"shop"}`,
		`{"aggregate":"Orders","pipeline":[{"$sort":{"total":-1}}],"cursor":{},"$db":"shop"}`,
	} {
		command, _, _ := strings.Cut(strings.TrimPrefix(text, `{"`), `"`)
		ev.EvaluateWith(mongoStmt(command, text, inspect.OpSelect, "shop.orders"), ec)
	}
	if w := chk.checks(); len(w) != 13 {
		t.Fatalf("%d checks, want one per sort direction, projection flag, $exists and regex", len(w))
	}
}

func TestAMongoDBPartialIndexKeepsTheValues(t *testing.T) {
	for name, idx := range map[string]inspect.IndexFacts{
		"partial":  {Name: "p", Definition: "(status) partial"},
		"sparse":   {Name: "s", Definition: "(ref) sparse"},
		"wildcard": {Name: "w", Definition: "($**)"},
	} {
		p := &stubProvider{level: analyzer.RiskLow}
		ev := checkEvaluator(t, p, nil)
		chk := mongoOrders(inspect.IndexFacts{Name: "_id_", Primary: true, Definition: "(_id)"}, idx)
		ec := &policy.EvalContext{ResourceCheck: chk}
		for _, v := range []string{"1", "2", "1"} {
			ev.EvaluateWith(mongoStmt("find", `{"find":"Orders","filter":{"total":`+v+`},"lsid":{"id":`+v+`},"$db":"shop"}`, inspect.OpSelect, "shop.orders"), ec)
		}
		if w := chk.checks(); len(w) != 2 {
			t.Errorf("%s: %d checks, want one per value", name, len(w))
		}
	}
}
