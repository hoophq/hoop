package openapi

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNullableUnmarshal(t *testing.T) {
	type body struct {
		N Nullable[int] `json:"n"`
	}
	seven := 7
	for _, tt := range []struct {
		name    string
		in      string
		want    Nullable[int]
		wantErr bool
	}{
		{name: "absent key", in: `{}`, want: Nullable[int]{}},
		{name: "null", in: `{"n":null}`, want: Nullable[int]{Set: true}},
		{name: "integer", in: `{"n":7}`, want: Nullable[int]{Set: true, Value: &seven}},
		{name: "string", in: `{"n":"abc"}`, wantErr: true},
		{name: "float", in: `{"n":1.5}`, wantErr: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var got body
			err := json.Unmarshal([]byte(tt.in), &got)
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got.N)
		})
	}
}

func TestNullableMarshal(t *testing.T) {
	seven := 7
	for wantJSON, n := range map[string]Nullable[int]{
		`null`: {Set: true},
		`7`:    {Set: true, Value: &seven},
	} {
		out, err := json.Marshal(n)
		require.NoError(t, err)
		assert.JSONEq(t, wantJSON, string(out))
	}
}
