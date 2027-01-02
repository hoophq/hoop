package secretsmanager

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	awssm "github.com/aws/aws-sdk-go-v2/service/secretsmanager"
	"github.com/hoophq/hoop/common/log"
	"github.com/hoophq/hoop/common/memory"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const mixedSecretJSON = `{
	"host": "db.internal",
	"password": "s3cr3t-value",
	"empty": "",
	"str_num": "05432",
	"str_null": "null",
	"port": 5432,
	"pin": 12345678,
	"account_id": 123456789012,
	"big_int": 9007199254740993,
	"ratio": 3.14,
	"tls": true,
	"readonly": false,
	"optional": null,
	"meta": {"env": "prod-secret"},
	"tags": ["alpha-secret", "beta"]
}`

var expectedScalarValues = map[string]string{
	"host":       "db.internal",
	"password":   "s3cr3t-value",
	"empty":      "",
	"str_num":    "05432",
	"str_null":   "null",
	"port":       "5432",
	"pin":        "12345678",
	"account_id": "123456789012",
	"big_int":    "9007199254740993",
	"ratio":      "3.14",
	"tls":        "true",
	"readonly":   "false",
}

func rawJSONClient(body string, calls *int) clientFunc {
	return clientFunc(func(req *http.Request) (*http.Response, error) {
		if calls != nil {
			*calls++
		}
		return &http.Response{
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(bytes.NewBufferString(body)),
		}, nil
	})
}

func newTestAwsProvider(t *testing.T, secretString string, calls *int) *awsProvider {
	t.Helper()
	payload, err := json.Marshal(map[string]string{"SecretString": secretString})
	require.NoError(t, err)
	httpClient := clientFunc(func(req *http.Request) (*http.Response, error) {
		if calls != nil {
			*calls++
		}
		return &http.Response{
			Header:     http.Header{"Content-Type": []string{"application/x-amz-json-1.1"}},
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(bytes.NewReader(payload)),
		}, nil
	})
	client := awssm.New(awssm.Options{
		Region:      "us-east-1",
		Credentials: aws.AnonymousCredentials{},
		HTTPClient:  httpClient,
	})
	return &awsProvider{client: client, cache: memory.New()}
}

func assertUnsupportedKeysRejected(t *testing.T, getKey func(key string) (string, error)) {
	t.Helper()
	for _, tc := range []struct {
		key    string
		secret string
	}{
		{key: "optional"},
		{key: "meta", secret: "prod-secret"},
		{key: "tags", secret: "alpha-secret"},
	} {
		val, err := getKey(tc.key)
		assert.Empty(t, val, "key %s should not return a value", tc.key)
		if assert.Error(t, err, "key %s should return an error", tc.key) {
			assert.Contains(t, err.Error(), tc.key)
			if tc.secret != "" {
				assert.NotContains(t, err.Error(), tc.secret, "error must not leak secret value")
			}
		}
	}
}

func TestVaultProviderGetKeyNonStringValues(t *testing.T) {
	t.Setenv("VAULT_TOKEN", "noop")
	t.Setenv("VAULT_ADDR", "http://127.0.0.1:8200")
	log.SetDefaultLoggerLevel(log.LevelWarn)

	cases := []struct {
		name     string
		kvType   secretProviderType
		secretID string
		body     string
	}{
		{
			name:     "kv1",
			kvType:   secretProviderVaultKv1Type,
			secretID: "kv/db",
			body:     `{"data":` + mixedSecretJSON + `}`,
		},
		{
			name:     "kv2",
			kvType:   secretProviderVaultKv2Type,
			secretID: "db",
			body:     `{"data":{"data":` + mixedSecretJSON + `,"metadata":{"version":1}}}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name+"/mixed secret across cache miss and hit", func(t *testing.T) {
			calls := 0
			prov, err := newVaultKeyValProvider(tc.kvType, rawJSONClient(tc.body, &calls))
			require.NoError(t, err)

			// First read (cache miss) reads a string key even though sibling keys are non-strings.
			got, err := prov.GetKey(tc.secretID, "password")
			require.NoError(t, err)
			assert.Equal(t, "s3cr3t-value", got)

			// Subsequent reads hit the cache and preserve exact scalar representations.
			for k, want := range expectedScalarValues {
				v, err := prov.GetKey(tc.secretID, k)
				require.NoError(t, err, "key=%s", k)
				assert.Equal(t, want, v, "key=%s", k)
			}
			assert.Equal(t, 1, calls, "subsequent reads should use cached secret")

			assertUnsupportedKeysRejected(t, func(key string) (string, error) {
				return prov.GetKey(tc.secretID, key)
			})

			_, err = prov.GetKey(tc.secretID, "missing")
			assert.Error(t, err)
		})

		t.Run(tc.name+"/cache miss on numeric and unsupported keys", func(t *testing.T) {
			provNum, err := newVaultKeyValProvider(tc.kvType, rawJSONClient(tc.body, nil))
			require.NoError(t, err)
			got, err := provNum.GetKey(tc.secretID, "account_id")
			require.NoError(t, err)
			assert.Equal(t, "123456789012", got)

			provObj, err := newVaultKeyValProvider(tc.kvType, rawJSONClient(tc.body, nil))
			require.NoError(t, err)
			_, err = provObj.GetKey(tc.secretID, "meta")
			require.Error(t, err)
			assert.NotContains(t, err.Error(), "prod-secret")
		})
	}

	t.Run("kv2/null and empty data payloads", func(t *testing.T) {
		for _, body := range []string{
			`{"data":{"data":null,"metadata":{"destroyed":false}}}`,
			`{"data":{"data":{},"metadata":{"version":1}}}`,
		} {
			prov, err := newVaultKeyValProvider(secretProviderVaultKv2Type, rawJSONClient(body, nil))
			require.NoError(t, err)
			_, err = prov.GetKey("db", "password")
			assert.Error(t, err)
		}
	})
}

func TestEnvJsonProviderGetKeyNonStringValues(t *testing.T) {
	t.Setenv("MYDB_SECRET", mixedSecretJSON)
	prov := &envJsonProvider{}

	for k, want := range expectedScalarValues {
		got, err := prov.GetKey("MYDB_SECRET", k)
		require.NoError(t, err, "key=%s", k)
		assert.Equal(t, want, got, "key=%s", k)
	}

	assertUnsupportedKeysRejected(t, func(key string) (string, error) {
		return prov.GetKey("MYDB_SECRET", key)
	})

	_, err := prov.GetKey("MYDB_SECRET", "missing")
	assert.Error(t, err)

	t.Setenv("EMPTY_JSON", `{}`)
	_, err = prov.GetKey("EMPTY_JSON", "password")
	assert.Error(t, err)

	t.Setenv("UNSET_JSON", "")
	_, err = prov.GetKey("UNSET_JSON", "password")
	assert.Error(t, err)

	t.Setenv("INVALID_JSON", `{not-json`)
	_, err = prov.GetKey("INVALID_JSON", "password")
	assert.Error(t, err)
}

func TestAwsProviderGetKeyNonStringValues(t *testing.T) {
	t.Run("mixed secret across cache miss and hit", func(t *testing.T) {
		calls := 0
		prov := newTestAwsProvider(t, mixedSecretJSON, &calls)

		got, err := prov.GetKey("prod/db", "password")
		require.NoError(t, err)
		assert.Equal(t, "s3cr3t-value", got)

		for k, want := range expectedScalarValues {
			v, err := prov.GetKey("prod/db", k)
			require.NoError(t, err, "key=%s", k)
			assert.Equal(t, want, v, "key=%s", k)
		}
		assert.Equal(t, 1, calls, "subsequent reads should use cached secret")

		assertUnsupportedKeysRejected(t, func(key string) (string, error) {
			return prov.GetKey("prod/db", key)
		})

		_, err = prov.GetKey("prod/db", "missing")
		assert.Error(t, err)
	})

	t.Run("cache miss on large integer and unsupported key", func(t *testing.T) {
		provNum := newTestAwsProvider(t, mixedSecretJSON, nil)
		got, err := provNum.GetKey("prod/db", "pin")
		require.NoError(t, err)
		assert.Equal(t, "12345678", got)

		provObj := newTestAwsProvider(t, mixedSecretJSON, nil)
		_, err = provObj.GetKey("prod/db", "meta")
		require.Error(t, err)
		assert.NotContains(t, err.Error(), "prod-secret")
	})

	t.Run("empty and invalid json", func(t *testing.T) {
		provEmpty := newTestAwsProvider(t, `{}`, nil)
		_, err := provEmpty.GetKey("prod/db", "password")
		assert.Error(t, err)

		provInvalid := newTestAwsProvider(t, `{not-json`, nil)
		_, err = provInvalid.GetKey("prod/db", "password")
		assert.Error(t, err)
	})
}

func TestDecodeEnvVarsWithNonStringSecrets(t *testing.T) {
	t.Setenv("MYDB", mixedSecretJSON)
	b64 := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

	got, err := Decode(map[string]any{
		"envvar:PASS":    b64("_envjson:MYDB:password"),
		"envvar:PORT":    b64("_envjson:MYDB:port"),
		"envvar:ACCOUNT": b64("_envjson:MYDB:account_id"),
		"envvar:TLS":     b64("_envjson:MYDB:tls"),
		"envvar:EMPTY":   b64("_envjson:MYDB:empty"),
		"envvar:PLAIN":   b64("literal-value"),
	})
	require.NoError(t, err)

	assert.Equal(t, b64("s3cr3t-value"), got["envvar:PASS"])
	assert.Equal(t, b64("5432"), got["envvar:PORT"])
	assert.Equal(t, b64("123456789012"), got["envvar:ACCOUNT"])
	assert.Equal(t, b64("true"), got["envvar:TLS"])
	assert.Equal(t, b64(""), got["envvar:EMPTY"])
	assert.Equal(t, b64("literal-value"), got["envvar:PLAIN"])
}
