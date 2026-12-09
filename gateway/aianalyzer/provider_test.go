package aianalyzer

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	laia "github.com/hoophq/hoop/common/aianalyzer"
	"github.com/hoophq/hoop/gateway/models"
	sidecaranalyzer "github.com/hoophq/hoop/sidecar/analyzer"
	"github.com/hoophq/libhoop/hostedllm"
)

// The SDK posts to <base>chat/completions: that must be the hosted endpoint,
// or the request reaches another path than the one signed and served.
func TestHostedBaseURLReachesHostedEndpoint(t *testing.T) {
	if got := hostedBaseURL + "chat/completions"; got != sidecaranalyzer.HostedEndpoint {
		t.Fatalf("base URL %q does not reach %q", hostedBaseURL, sidecaranalyzer.HostedEndpoint)
	}
}

func TestProviderConfigKeepsStoredProvider(t *testing.T) {
	url, key := "https://api.example.com/v1", "sk-test"
	cfg := ProviderConfig(&models.AIProvider{Provider: "custom", ApiUrl: &url, ApiKey: &key, Model: "m"})
	if cfg.Provider != "custom" || cfg.APIURL != &url || cfg.APIKey != &key || cfg.Model != "m" || cfg.HTTPClient != nil {
		t.Fatalf("stored provider changed: %+v", cfg)
	}
}

// A request to the hosted model carries a signature the proxy accepts.
func TestHoopProviderSignsRequests(t *testing.T) {
	verified := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if err := hostedllm.Verify(r, body, time.Now(), hostedllm.Key()); err != nil {
			http.Error(w, err.Error(), http.StatusUnauthorized)
			return
		}
		verified = true
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"1","object":"chat.completion","created":1,"model":"qwen3-4b",`+
			`"choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"ok"}}]}`)
	}))
	defer srv.Close()

	cfg := ProviderConfig(&models.AIProvider{Provider: models.AIProviderHoop})
	if cfg.Model != sidecaranalyzer.HostedModel {
		t.Fatalf("model = %q, want %q", cfg.Model, sidecaranalyzer.HostedModel)
	}
	base := srv.URL + "/v1/"
	cfg.APIURL = &base
	client, err := laia.NewLLMClient(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Chat(context.Background(), laia.ChatRequest{Messages: []laia.Message{{Role: laia.RoleUser, Content: "hi"}}}); err != nil {
		t.Fatalf("chat: %v", err)
	}
	if !verified {
		t.Fatal("the request reached the model without a valid signature")
	}
}
