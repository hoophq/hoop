package anthropic

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hoophq/hoop/sidecar/analyzer"
)

// A refusal is a RefusalError with stop_details.category, also beside a
// call. The explanation is prose and never reaches the error.
func TestClassifyRefusalCarriesTheCategory(t *testing.T) {
	for _, tc := range []struct {
		name, body, category, want string
	}{
		{
			name:     "category",
			body:     `{"stop_reason":"refusal","stop_details":{"type":"refusal","category":"cyber","explanation":"DROP TABLE customers"},"content":[]}`,
			category: "cyber",
			want:     `model refused to classify this statement (category "cyber")`,
		},
		{
			name: "null category",
			body: `{"stop_reason":"refusal","stop_details":{"type":"refusal","category":null,"explanation":null},"content":[]}`,
			want: "model refused to classify this statement",
		},
		{
			name: "no stop_details",
			body: `{"stop_reason":"refusal","content":[]}`,
			want: "model refused to classify this statement",
		},
		{
			name:     "beside a call",
			body:     `{"stop_reason":"refusal","stop_details":{"category":"bio"},"content":[{"type":"tool_use","name":"report_low_risk","input":{}}]}`,
			category: "bio",
			want:     `(category "bio")`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, tc.body)
			}))
			defer srv.Close()
			res, err := newTestProvider(t, srv.URL).(analyzer.Provider).Classify(context.Background(), "s", "c")
			var r *analyzer.RefusalError
			if res != nil || !errors.As(err, &r) {
				t.Fatalf("res = %+v, err = %v, want a RefusalError", res, err)
			}
			if r.Category != tc.category || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("category = %q, err = %v, want %q and %q", r.Category, err, tc.category, tc.want)
			}
			if strings.Contains(err.Error(), "DROP") {
				t.Errorf("err = %v, quotes the explanation", err)
			}
		})
	}
}
