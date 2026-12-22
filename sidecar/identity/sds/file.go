package sds

import (
	"fmt"
	"path/filepath"
	"strings"

	discoveryv3 "github.com/envoyproxy/go-control-plane/envoy/service/discovery/v3"
	configyaml "github.com/hoophq/hoop/sidecar/config/yaml"
	"google.golang.org/protobuf/encoding/protojson"
)

// fromFile reads a secret from Envoy's file-based SDS: a DiscoveryResponse
// in YAML or JSON. The file is read at every login, so a rotated one needs
// no restart.
func fromFile(path, name string) (material, error) {
	data, mode, err := readFile(path)
	if err != nil {
		return material{}, err
	}

	resp, err := decodeResponse(path, data)
	if err != nil {
		return material{}, err
	}

	sec, err := find(resp.GetResources(), name)
	if err != nil {
		return material{}, fmt.Errorf("%s: %w", path, err)
	}

	if sec == nil {
		return material{}, fmt.Errorf("%s holds no secret named %q", path, name)
	}

	// A file that only names other files may be readable; one that holds
	// the key or the value itself may not.
	return resolve(sec, func() error { return privateMode(path, mode) })
}

// decodeResponse decodes a DiscoveryResponse, strictly: an unknown field is
// an error. The decoder's own error is not returned, since it quotes the
// value it refused and that value may be the secret.
func decodeResponse(path string, data []byte) (*discoveryv3.DiscoveryResponse, error) {
	if ext := strings.ToLower(filepath.Ext(path)); ext != ".json" {
		converted, err := configyaml.ToJSON(data)
		if err != nil {
			return nil, fmt.Errorf("%s is not YAML", path)
		}

		data = converted
	}

	resp := &discoveryv3.DiscoveryResponse{}
	if err := protojson.Unmarshal(data, resp); err == nil {
		return resp, nil
	}

	// Decoding again without the unknown fields tells a misspelled field
	// from a value of the wrong type.
	lenient := protojson.UnmarshalOptions{DiscardUnknown: true}
	if err := lenient.Unmarshal(data, &discoveryv3.DiscoveryResponse{}); err == nil {
		return nil, fmt.Errorf("%s holds a field an Envoy DiscoveryResponse does not have", path)
	}

	return nil, fmt.Errorf("%s is not an Envoy DiscoveryResponse; write strings in quotes and bytes in base64", path)
}
