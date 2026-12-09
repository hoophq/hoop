package apiai

import (
	"testing"

	"github.com/hoophq/hoop/gateway/api/openapi"
)

func TestValidateProviderRequest(t *testing.T) {
	url := "https://example.com/v1"
	for _, tc := range []struct {
		name string
		req  openapi.AIProviderRequest
		ok   bool
	}{
		{"hoop needs no model, url or key", openapi.AIProviderRequest{Provider: "hoop"}, true},
		{"openai with a model", openapi.AIProviderRequest{Provider: "openai", Model: "gpt-4o"}, true},
		{"openai without a model", openapi.AIProviderRequest{Provider: "openai"}, false},
		{"custom without a url", openapi.AIProviderRequest{Provider: "custom", Model: "m"}, false},
		{"custom with a url", openapi.AIProviderRequest{Provider: "custom", Model: "m", ApiUrl: &url}, true},
		{"unknown provider", openapi.AIProviderRequest{Provider: "other", Model: "m"}, false},
	} {
		if err := validateProviderRequest(tc.req); (err == nil) != tc.ok {
			t.Errorf("%s: err = %v", tc.name, err)
		}
	}
}
