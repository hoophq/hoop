//go:build integration

package integration

import (
	"bytes"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/hoophq/hoop/gateway/api/apiroutes"
	"github.com/hoophq/hoop/gateway/integration/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ENG-1249: a Terraform apply writes a listener, then the rules bound to it.
// The listener carries required_rules, so no handshake between the two writes
// serves it without them.

// handshakeListeners runs the sidecar handshake with its token and returns
// the status and the names of the listeners served.
func handshakeListeners(t *testing.T, token string) (int, []string, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, testServer.BaseURL+"/api/sidecars/handshake",
		bytes.NewReader([]byte(`{"version":"1.191.0"}`)))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(apiroutes.SidecarTokenHeader, token)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	body := testutil.ReadBody(t, resp)
	if resp.StatusCode != http.StatusOK {
		return resp.StatusCode, nil, body
	}
	var doc struct {
		Listeners []struct {
			Name string `json:"name"`
		} `json:"listeners"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &doc))
	var names []string
	for _, l := range doc.Listeners {
		names = append(names, l.Name)
	}
	return resp.StatusCode, names, body
}

func TestASidecarListenerWaitsForItsRequiredRulesOverHTTP(t *testing.T) {
	admin := adminToken(t)

	resp := testServer.Post(t, "/sidecars", admin, map[string]any{
		"name": "eng1249-held",
		"configuration": json.RawMessage(`{"listeners":[
			{"name":"api","protocol":"postgres","listen":"127.0.0.1:15432","upstream":"db:5432"},
			{"name":"appdb","protocol":"postgres","listen":"127.0.0.1:15433","upstream":"db2:5432"}]}`),
		"required_rules": []map[string]string{{"kind": "datamasking", "rule_name": "eng1249-own", "listener_name": "appdb"}},
	})
	defer resp.Body.Close()
	testutil.RequireStatus(t, resp, http.StatusCreated)
	var sc struct {
		ID            string            `json:"id"`
		Token         string            `json:"token"`
		RequiredRules []json.RawMessage `json:"required_rules"`
	}
	testutil.DecodeJSON(t, resp, &sc)
	t.Cleanup(func() { testServer.Delete(t, "/sidecars/"+sc.ID, admin).Body.Close() })
	require.Len(t, sc.RequiredRules, 1)

	status, served, body := handshakeListeners(t, sc.Token)
	require.Equal(t, http.StatusOK, status, body)
	assert.Equal(t, []string{"api"}, served, "appdb waits for its rule")

	rule := testServer.Post(t, "/datamasking-rules", admin, map[string]any{
		"name":                   "eng1249-own",
		"supported_entity_types": []any{},
		"custom_entity_types":    []any{},
		"sidecar_spec":           json.RawMessage(`{"rules":[{"name":"own","entities":["EMAIL_ADDRESS"],"strategy":"redact"}]}`),
		"sidecar_targets":        []map[string]string{{"sidecar_id": sc.ID, "listener_name": "appdb"}},
	})
	defer rule.Body.Close()
	testutil.RequireStatus(t, rule, http.StatusCreated)
	var created struct {
		ID string `json:"id"`
	}
	testutil.DecodeJSON(t, rule, &created)
	t.Cleanup(func() { testServer.Delete(t, "/datamasking-rules/"+created.ID, admin).Body.Close() })

	status, served, body = handshakeListeners(t, sc.Token)
	require.Equal(t, http.StatusOK, status, body)
	assert.Equal(t, []string{"api", "appdb"}, served, "the rule is bound, so appdb is served with it")
}
