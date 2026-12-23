package audit

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"

	"gopkg.in/yaml.v3"
)

// redactKeys are request payload keys that must be redacted before storing.
//
// "license" holds a signed Hoop license document when a sidecar configuration
// carries one inline (sidecar/daemon.Config.License), and that document is
// replayable on any host it allows, so an audit reader must not receive it.
var redactKeys = map[string]struct{}{
	"password": {}, "hashed_password": {}, "client_secret": {},
	"secret": {}, "secrets": {}, "api_key": {}, "token": {}, "key": {},
	"env": {}, "envs": {}, "rollout_api_key": {}, "hosts_key": {},
	"license": {},
}

const redactedPlaceholder = "[REDACTED]"

func Redact(m map[string]any) map[string]any {
	if m == nil {
		return nil
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		if _, ok := redactKeys[k]; ok {
			out[k] = redactedPlaceholder
			continue
		}
		// Folded: the JSON decoder binds a key in any case.
		if text, ok := v.(string); ok && strings.EqualFold(k, yamlTextKey) {
			out[k] = redactYAMLText(text)
			continue
		}
		switch val := v.(type) {
		case map[string]any:
			out[k] = Redact(val)
		case []map[string]any:
			items := make([]map[string]any, len(val))
			for i, item := range val {
				items[i] = Redact(item)
			}
			out[k] = items
		default:
			// Try JSON round-trip to handle structs/pointers
			data, err := json.Marshal(val)
			if err == nil {
				var nested map[string]any
				if json.Unmarshal(data, &nested) == nil {
					out[k] = Redact(nested)
					continue
				}
			}
			out[k] = v
		}
	}
	return out
}

// yamlTextKey is the request key that carries a configuration as YAML text
// (the sidecar YAML editor). Its keys are not JSON keys, so Redact reads the
// text and redacts in it the keys redactKeys names.
const yamlTextKey = "yaml"

// yamlUnparsed stands for a text that does not parse: it can hold a key
// redactKeys names, and no key can be found in it.
const yamlUnparsed = "[REDACTED: the YAML text does not parse]"

// redactYAMLText is text with the value of each key redactKeys names, at any
// depth and in every document, replaced, and with no comment: a comment can
// hold a value (`# license: ...`) that no key names. A key written as an
// alias is read as the anchor it names, as the YAML decoder reads it, and an
// alias a redacted key points to has its anchor redacted too, so the value is
// not kept where it was written. The text is always written again from what
// the decoder read, so nothing the decoder did not read is kept.
func redactYAMLText(text string) string {
	dec := yaml.NewDecoder(strings.NewReader(text))
	var docs []*yaml.Node
	for {
		var doc yaml.Node
		err := dec.Decode(&doc)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return yamlUnparsed
		}
		stripYAMLComments(&doc)
		redactYAMLNode(&doc)
		docs = append(docs, &doc)
	}
	if len(docs) == 0 {
		// An empty text, or one with comments only: nothing is left.
		return ""
	}
	var out bytes.Buffer
	enc := yaml.NewEncoder(&out)
	enc.SetIndent(2)
	for _, doc := range docs {
		if err := enc.Encode(doc); err != nil {
			return yamlUnparsed
		}
	}
	if err := enc.Close(); err != nil {
		return yamlUnparsed
	}
	return out.String()
}

// stripYAMLComments removes every comment from n and the nodes under it.
func stripYAMLComments(n *yaml.Node) {
	n.HeadComment, n.LineComment, n.FootComment = "", "", ""
	for _, c := range n.Content {
		stripYAMLComments(c)
	}
}

// redactYAMLNode reports whether it redacted anything.
func redactYAMLNode(n *yaml.Node) bool {
	redacted := false
	if n.Kind != yaml.MappingNode {
		for _, c := range n.Content {
			redacted = redactYAMLNode(c) || redacted
		}
		return redacted
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		key, value := n.Content[i], n.Content[i+1]
		if key.Kind == yaml.AliasNode && key.Alias != nil {
			key = key.Alias
		}
		if !isRedactKeyFolded(key.Value) {
			redacted = redactYAMLNode(value) || redacted
			continue
		}
		redacted = true
		if value.Kind == yaml.AliasNode && value.Alias != nil {
			*value.Alias = yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: redactedPlaceholder, Anchor: value.Alias.Anchor}
			continue
		}
		n.Content[i+1] = &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: redactedPlaceholder}
	}
	return redacted
}

// isRedactKeyFolded reports whether k names a key redactKeys holds, in any
// case: the editor's text decodes through JSON, whose decoder binds a key in
// any case, so `LICENSE:` is read as the license.
func isRedactKeyFolded(k string) bool {
	if _, ok := redactKeys[k]; ok {
		return true
	}
	for name := range redactKeys {
		if strings.EqualFold(k, name) {
			return true
		}
	}
	return false
}
