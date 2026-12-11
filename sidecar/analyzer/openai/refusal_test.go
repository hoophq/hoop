package openai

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

// A refusal or a content filter is a RefusalError with no category, also
// beside a call. The refusal text is prose and never reaches the error.
func TestClassifyRefusalIsARefusalError(t *testing.T) {
	for name, body := range map[string]string{
		"refusal":        `{"choices":[{"message":{"refusal":"I can't help with DROP TABLE customers."},"finish_reason":"stop"}]}`,
		"content filter": `{"choices":[{"message":{},"finish_reason":"content_filter"}]}`,
		"beside a call":  `{"choices":[{"message":{"refusal":"DROP","tool_calls":[{"function":{"name":"report_low_risk","arguments":"{}"}}]}}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, body)
			}))
			defer srv.Close()
			res, err := newTestProvider(t, srv.URL).(analyzer.Provider).Classify(context.Background(), "s", "c")
			var r *analyzer.RefusalError
			if res != nil || !errors.As(err, &r) {
				t.Fatalf("res = %+v, err = %v, want a RefusalError", res, err)
			}
			if r.Category != "" {
				t.Errorf("category = %q, want none", r.Category)
			}
			if !strings.Contains(err.Error(), "model refused to classify this statement") || strings.Contains(err.Error(), "DROP") {
				t.Errorf("err = %v", err)
			}
		})
	}
}
