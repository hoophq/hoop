package secretsmanager

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

type secretsGetter interface {
	GetKey(secretID, secretKey string) (string, error)
}

type secretProviderType string

const (
	// fetch secrets from aws secrets manager
	secretProviderAWSSecretsManagerType secretProviderType = "_aws"
	// fetches secrets from environment variables mapped as json in unix environments
	secretProviderEnvJSONType secretProviderType = "_envjson"
	// fetches secrets from vault k/v store version 1
	secretProviderVaultKv1Type secretProviderType = "_vaultkv1"
	// fetches secrets from vault k/v store version 2
	secretProviderVaultKv2Type secretProviderType = "_vaultkv2"
)

// Decode environment variables based on the provider of a certain env.
// When a value contains a _<provider>:<secret-id>:<secret-key> it will load
// the value from an external source. If the provider isn't implemented then
// it will be a noop.
func Decode(envVars map[string]any) (map[string]any, error) {
	providerSingleton := map[secretProviderType]secretsGetter{
		secretProviderAWSSecretsManagerType: nil,
		secretProviderEnvJSONType:           nil,
		secretProviderVaultKv1Type:          nil,
		secretProviderVaultKv2Type:          nil,
	}
	decodedEnvVars := map[string]any{}
	var errors []string
	for envKey, encEnvVal := range envVars {
		attr, err := decodeVal(encEnvVal)
		if err != nil {
			errors = append(errors, fmt.Sprintf("%s %v", envKey, err))
			continue
		}
		if attr == nil {
			// it's not an secrets manager env definition
			decodedEnvVars[envKey] = encEnvVal
			continue
		}
		var provider secretsGetter
		switch attr.provider {
		case secretProviderAWSSecretsManagerType:
			provider = providerSingleton[secretProviderAWSSecretsManagerType]
			if provider == nil {
				awsProv, err := newAwsProvider()
				if err != nil {
					return nil, fmt.Errorf("failed initializing aws provider, err=%v", err)
				}
				providerSingleton[secretProviderAWSSecretsManagerType] = awsProv
				provider = awsProv
			}
		case secretProviderEnvJSONType:
			provider = providerSingleton[secretProviderEnvJSONType]
			if provider == nil {
				envJsonProv := &envJsonProvider{}
				providerSingleton[secretProviderEnvJSONType] = envJsonProv
				provider = envJsonProv
			}
		case secretProviderVaultKv1Type, secretProviderVaultKv2Type:
			provider = providerSingleton[attr.provider]
			if provider == nil {
				vaultProvider, err := newVaultKeyValProvider(attr.provider, nil)
				if err != nil {
					return nil, fmt.Errorf("failed initializing vault provider, err=%v", err)
				}
				providerSingleton[attr.provider] = vaultProvider
				provider = vaultProvider
			}
		default:
			// it's not an secrets manager env definition
			decodedEnvVars[envKey] = encEnvVal
			continue
		}
		val, err := provider.GetKey(attr.secretID, attr.secretKey)
		if err != nil {
			errors = append(errors, fmt.Sprintf("%s %v", envKey, err))
			continue
		}
		decodedEnvVars[envKey] = base64.StdEncoding.EncodeToString([]byte(val))
	}
	if len(errors) > 0 {
		return nil, fmt.Errorf("%q", errors)
	}
	return decodedEnvVars, nil
}

type envValAttribute struct {
	provider  secretProviderType
	secretID  string
	secretKey string
}

func decodeVal(encEnvVal any) (*envValAttribute, error) {
	v, err := base64.StdEncoding.DecodeString(fmt.Sprintf("%v", encEnvVal))
	if err != nil {
		return nil, fmt.Errorf("failed decoding value, %v", err)
	}
	parts := strings.Split(string(v), ":")
	if len(parts) != 3 {
		// it's not an secrets manager env definition
		return nil, nil
	}
	secretProvider, secretID, secretKey := secretProviderType(parts[0]), parts[1], parts[2]
	return &envValAttribute{secretProvider, secretID, secretKey}, nil
}

func decodeSecretValue(secretKey string, raw json.RawMessage) (string, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var val any
	if err := dec.Decode(&val); err != nil {
		return "", fmt.Errorf("failed decoding secret key %q: invalid json value", secretKey)
	}
	switch v := val.(type) {
	case string:
		return v, nil
	case json.Number:
		return v.String(), nil
	case bool:
		return strconv.FormatBool(v), nil
	case nil:
		return "", fmt.Errorf("secret key %q has null value", secretKey)
	case map[string]any:
		return "", fmt.Errorf("secret key %q has unsupported object value", secretKey)
	case []any:
		return "", fmt.Errorf("secret key %q has unsupported array value", secretKey)
	default:
		return "", fmt.Errorf("secret key %q has unsupported value type", secretKey)
	}
}
