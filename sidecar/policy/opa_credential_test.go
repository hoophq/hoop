package policy_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/hoophq/hoop/sidecar/inspect"
	"github.com/hoophq/hoop/sidecar/policy"
)

// decisionValue is a value a policy hands over as credential_value.
const decisionValue = "k-7f3a-decision-value"

// An allow hands the credential's value to the one caller that reveals it.
// A verdict written whole, in any of the forms the gate, a log line or a
// test failure may print it, holds a mark in its place.
func TestTheCredentialValueOfADecisionIsNeverPrinted(t *testing.T) {
	url, _ := countingOPA(t, `{"result":{"allow":true,"credential":"key","credential_value":"`+decisionValue+`"}}`)

	v := (&policy.OPAClient{URL: url}).Evaluate(stmt("login", inspect.OpOther))
	if v.Denied || v.Credential != "key" || v.CredentialValue.Reveal() != decisionValue {
		t.Fatalf("verdict = %+v; want the allow with its credential and value", v)
	}

	marshalled, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}

	var logged bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&logged, nil))
	log.Info("verdict", "verdict", v, "value", v.CredentialValue)
	slog.New(slog.NewTextHandler(&logged, nil)).Info("verdict", "verdict", v, "value", v.CredentialValue)

	for form, text := range map[string]string{
		"%v":   fmt.Sprintf("%v", v),
		"%+v":  fmt.Sprintf("%+v", v),
		"%#v":  fmt.Sprintf("%#v", v),
		"%s":   fmt.Sprintf("%s", v.CredentialValue),
		"%q":   fmt.Sprintf("%q", v.CredentialValue),
		"json": string(marshalled),
		"slog": logged.String(),
	} {
		if strings.Contains(text, decisionValue) {
			t.Errorf("%s prints the value: %s", form, text)
		}
	}
}

// A result the client cannot read is quoted in the error, which reaches
// the log and the audit trail. The quote holds no credential value.
func TestAnUnreadableDecisionDoesNotQuoteTheCredentialValue(t *testing.T) {
	for name, result := range map[string]string{
		"no allow and no denied":  `{"credential":"key","credential_value":"` + decisionValue + `"}`,
		"a field of another type": `{"allow":"yes","credential_value":"` + decisionValue + `"}`,
		"a value of another type": `{"allow":true,"credential_value":["` + decisionValue + `"]}`,
	} {
		t.Run(name, func(t *testing.T) {
			url, _ := countingOPA(t, `{"result":`+result+`}`)

			v := (&policy.OPAClient{URL: url}).Evaluate(stmt("login", inspect.OpOther))
			if !v.Denied || v.Err == nil {
				t.Fatalf("verdict = %+v; want a failure that denies", v)
			}

			if strings.Contains(v.Err.Error(), decisionValue) || strings.Contains(v.Message, decisionValue) {
				t.Errorf("the failure quotes the value: %v / %s", v.Err, v.Message)
			}

			if !v.CredentialValue.IsZero() {
				t.Error("a denial carries a credential value")
			}

			// The rest of the result stays in the error: it is what the
			// policy author reads to fix the policy.
			if !strings.Contains(v.Err.Error(), "credential_value") {
				t.Errorf("the failure does not show the result's shape: %v", v.Err)
			}
		})
	}
}
