package analyzer

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/hoophq/hoop/sidecar/inspect"
)

func TestAMongoDBFacetReadsTheLastBranchOfAName(t *testing.T) {
	text := `{"aggregate":"o","pipeline":[{"$facet":{"b":[{"$unionWith":"x"}],"a":[{"$unionWith":"y"}],"b":[{"$unionWith":"z"}]}}],"$db":"s"}`
	got, _ := mongodbCollections(inspect.Statement{Text: text, Database: "s", Metadata: map[string]string{"mongodb.command": "aggregate"}})
	if want := []string{"s.o", "s.y", "s.z"}; !slices.Equal(got, want) {
		t.Fatalf("collections = %q, want %q", got, want)
	}
}

func BenchmarkMongoDBCollectionsOfAWideFacet(b *testing.B) {
	var text strings.Builder
	text.WriteString(`{"aggregate":"o","pipeline":[{"$facet":{`)
	for i := range 50_000 {
		fmt.Fprintf(&text, `"f%d":[],`, i)
	}
	text.WriteString(`"z":[]}}],"$db":"s"}`)
	stmt := inspect.Statement{Text: text.String(), Database: "s", Metadata: map[string]string{"mongodb.command": "aggregate"}}
	for b.Loop() {
		mongodbCollections(stmt)
	}
}
