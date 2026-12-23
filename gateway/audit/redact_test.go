package audit

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestRedactNilMap(t *testing.T) {
	assert.Nil(t, Redact(nil))
}

func TestRedactEmptyMap(t *testing.T) {
	result := Redact(map[string]any{})
	assert.NotNil(t, result)
	assert.Empty(t, result)
}

func TestRedactNoSensitiveKeys(t *testing.T) {
	input := map[string]any{
		"name":        "my-conn",
		"type":        "postgres",
		"description": "production db",
	}

	result := Redact(input)

	assert.Equal(t, "my-conn", result["name"])
	assert.Equal(t, "postgres", result["type"])
	assert.Equal(t, "production db", result["description"])
}

func TestRedactSensitiveKeys(t *testing.T) {
	for _, key := range []string{
		"password", "hashed_password", "client_secret",
		"secret", "secrets", "api_key", "token", "key",
		"env", "envs", "rollout_api_key", "hosts_key",
	} {
		t.Run(key, func(t *testing.T) {
			input := map[string]any{key: "super-secret-value"}
			result := Redact(input)
			assert.Equal(t, "[REDACTED]", result[key])
		})
	}
}

func TestRedactMixedKeys(t *testing.T) {
	input := map[string]any{
		"name":     "my-service",
		"password": "s3cret",
		"token":    "tok-abc",
		"type":     "postgres",
	}

	result := Redact(input)

	assert.Equal(t, "my-service", result["name"])
	assert.Equal(t, "[REDACTED]", result["password"])
	assert.Equal(t, "[REDACTED]", result["token"])
	assert.Equal(t, "postgres", result["type"])
}

func TestRedactNestedMap(t *testing.T) {
	input := map[string]any{
		"config": map[string]any{
			"host":     "localhost",
			"password": "nested-secret",
		},
	}

	result := Redact(input)

	nested, ok := result["config"].(map[string]any)
	assert.True(t, ok)
	assert.Equal(t, "localhost", nested["host"])
	assert.Equal(t, "[REDACTED]", nested["password"])
}

func TestRedactInlineLicenseInsideSidecarConfiguration(t *testing.T) {
	input := map[string]any{
		"name": "payments-sidecar",
		"configuration": map[string]any{
			"log_level": "info",
			"license":   `{"payload":"...","signature":"..."}`,
		},
	}

	result := Redact(input)

	nested, ok := result["configuration"].(map[string]any)
	assert.True(t, ok)
	assert.Equal(t, "info", nested["log_level"])
	assert.Equal(t, "[REDACTED]", nested["license"])
}

func TestRedactDeeplyNestedMap(t *testing.T) {
	input := map[string]any{
		"level1": map[string]any{
			"level2": map[string]any{
				"api_key": "deep-secret",
				"name":    "safe",
			},
		},
	}

	result := Redact(input)

	l1 := result["level1"].(map[string]any)
	l2 := l1["level2"].(map[string]any)
	assert.Equal(t, "[REDACTED]", l2["api_key"])
	assert.Equal(t, "safe", l2["name"])
}

func TestRedactSliceOfMaps(t *testing.T) {
	input := map[string]any{
		"connections": []map[string]any{
			{"name": "db1", "password": "p1"},
			{"name": "db2", "password": "p2", "token": "tok"},
		},
	}

	result := Redact(input)

	items, ok := result["connections"].([]map[string]any)
	assert.True(t, ok)
	assert.Len(t, items, 2)
	assert.Equal(t, "db1", items[0]["name"])
	assert.Equal(t, "[REDACTED]", items[0]["password"])
	assert.Equal(t, "db2", items[1]["name"])
	assert.Equal(t, "[REDACTED]", items[1]["password"])
	assert.Equal(t, "[REDACTED]", items[1]["token"])
}

func TestRedactDoesNotMutateOriginal(t *testing.T) {
	input := map[string]any{
		"password": "original",
		"name":     "test",
	}

	_ = Redact(input)

	assert.Equal(t, "original", input["password"])
	assert.Equal(t, "test", input["name"])
}

func TestRedactStructValue(t *testing.T) {
	type sshConfig struct {
		ListenAddress string `json:"listen_address"`
		HostsKey      string `json:"hosts_key"`
	}

	input := map[string]any{
		"ssh_server_config": sshConfig{
			ListenAddress: "0.0.0.0:22",
			HostsKey:      "private-key-material",
		},
	}

	result := Redact(input)

	nested, ok := result["ssh_server_config"].(map[string]any)
	assert.True(t, ok, "struct should be converted to map via JSON round-trip")
	assert.Equal(t, "0.0.0.0:22", nested["listen_address"])
	assert.Equal(t, "[REDACTED]", nested["hosts_key"])
}

func TestRedactStructPointerValue(t *testing.T) {
	type rdpConfig struct {
		ListenAddress string `json:"listen_address"`
		Password      string `json:"password"`
	}

	input := map[string]any{
		"rdp_config": &rdpConfig{
			ListenAddress: "0.0.0.0:3389",
			Password:      "s3cret",
		},
	}

	result := Redact(input)

	nested, ok := result["rdp_config"].(map[string]any)
	assert.True(t, ok, "struct pointer should be converted to map via JSON round-trip")
	assert.Equal(t, "0.0.0.0:3389", nested["listen_address"])
	assert.Equal(t, "[REDACTED]", nested["password"])
}

func TestRedactNonStringValues(t *testing.T) {
	input := map[string]any{
		"count":   42,
		"enabled": true,
		"tags":    []string{"a", "b"},
		"secret":  12345,
	}

	result := Redact(input)

	assert.Equal(t, 42, result["count"])
	assert.Equal(t, true, result["enabled"])
	assert.Equal(t, []string{"a", "b"}, result["tags"])
	assert.Equal(t, "[REDACTED]", result["secret"])
}

// ENG-1465: the sidecar YAML editor sends its configuration as one text.
func TestRedactYAMLText(t *testing.T) {
	text := `license: '{"payload":"SIGNED"}'
listeners:
  - name: pg
    protocol: postgres
`
	out := Redact(map[string]any{"yaml": text, "revision": "r1"})
	assert.Equal(t, "r1", out["revision"])
	assert.NotContains(t, out["yaml"], "SIGNED")
	assert.Contains(t, out["yaml"], "license: '[REDACTED]'")
	assert.Contains(t, out["yaml"], "name: pg", "the rest of the text is kept")

	nested := Redact(map[string]any{"yaml": "listeners:\n  - name: pg\n    http:\n      token: abc\n"})
	assert.NotContains(t, nested["yaml"], "abc", "any depth, as for JSON keys")

	anchored := Redact(map[string]any{"yaml": "x-lic: &lic SIGNED\nlicense: *lic\n"})
	assert.NotContains(t, anchored["yaml"], "SIGNED", "the anchor an alias names is redacted too")

	aliasKey := Redact(map[string]any{"yaml": "x-k: &k license\n*k : SIGNED\n"})
	assert.NotContains(t, aliasKey["yaml"], "SIGNED", "a key written as an alias reads as its anchor")

	assert.Equal(t, yamlUnparsed, Redact(map[string]any{"yaml": "license: SIGNED\n  bad: [\n"})["yaml"])
	assert.Equal(t, yamlUnparsed, Redact(map[string]any{"yaml": "license: SIGN\x00ED\n"})["yaml"],
		"a NUL byte does not parse, so no NUL reaches the audit row")
	escaped := Redact(map[string]any{"yaml": "name: \"a\\0b\"\n"})["yaml"].(string)
	assert.NotContains(t, escaped, "\x00", "a NUL escape stays an escape")

	upper := Redact(map[string]any{"yaml": "LICENSE: SIGNED\n"})
	assert.NotContains(t, upper["yaml"], "SIGNED", "the decoder reads a key in any case")

	upperField := Redact(map[string]any{"YAML": "license: SIGNED\n"})
	assert.NotContains(t, upperField["YAML"], "SIGNED", "the body binds the yaml field in any case")

	plain := "# a comment\nlisteners:\n  - name: pg\n"
	assert.Equal(t, "listeners:\n  - name: pg\n", Redact(map[string]any{"yaml": plain})["yaml"],
		"a text with nothing to redact is kept, without its comments")
}

// A comment or a document after the first can hold a value no key names in
// the first document; the audit keeps neither.
func TestRedactYAMLTextCommentsAndDocuments(t *testing.T) {
	for name, text := range map[string]string{
		"a comment line":                "# license: SIGNED\nlisteners: []\n",
		"a comment alone":               "# license: SIGNED\n",
		"a comment after a value":       "listeners: [] # license: SIGNED\n",
		"a comment under a key":         "listeners:\n  # password: SIGNED\n  - name: pg\n",
		"a second document":             "listeners: []\n---\nlicense: SIGNED\n",
		"a second document, no key":     "listeners: []\n---\nSIGNED\n",
		"a benign first document":       "name: pg\n---\npassword: SIGNED\n",
		"a comment in a later document": "listeners: []\n---\n# SIGNED\nname: pg\n",
	} {
		out := Redact(map[string]any{"yaml": text})["yaml"]
		assert.NotContains(t, out, "# ", name)
		if name == "a second document, no key" {
			assert.Contains(t, out, "SIGNED", "a value no key names is kept, as in the first document")
			continue
		}
		assert.NotContains(t, out, "SIGNED", name)
	}
	assert.Equal(t, yamlUnparsed, Redact(map[string]any{"yaml": "listeners: []\n---\nlicense: SIGNED\n  bad: [\n"})["yaml"],
		"a later document that does not parse")
	assert.Equal(t, "", Redact(map[string]any{"yaml": ""})["yaml"], "an empty text")
	assert.Equal(t, "", Redact(map[string]any{"yaml": "# license: SIGNED\n"})["yaml"], "a text with comments only")
}
