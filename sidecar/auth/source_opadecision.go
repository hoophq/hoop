package auth

import (
	"context"
	"errors"

	"github.com/hoophq/hoop/sidecar/daemon"
	"github.com/hoophq/hoop/sidecar/policy"
)

type decisionValueKey struct{}

// withDecisionValue returns ctx carrying the value the lane's policy gave
// beside the credential it named. The lane's selection sets it for one
// read of a source; only opaDecisionSource reads it.
func withDecisionValue(ctx context.Context, value policy.Secret) context.Context {
	if value.IsZero() {
		return ctx
	}

	return context.WithValue(ctx, decisionValueKey{}, value)
}

func decisionValue(ctx context.Context) policy.Secret {
	value, _ := ctx.Value(decisionValueKey{}).(policy.Secret)

	return value
}

// opaDecisionSource presents the value the policy decision gave. It reads
// no store and keeps nothing: every login or request is a new decision.
type opaDecisionSource struct{}

func buildOPADecisionSource(cfg *daemon.CredentialSourcesConfig) (daemon.CredentialSource, error) {
	if cfg == nil || cfg.OPADecision == nil {
		return nil, errors.New("credentials.opa_decision is not configured")
	}

	return opaDecisionSource{}, nil
}

// Credential returns the decision's value as the header value. The lane
// writes it as it is into the entry's header.
func (opaDecisionSource) Credential(ctx context.Context, e daemon.CredentialEntry) (daemon.Credential, error) {
	value := decisionValue(ctx)
	if value.IsZero() {
		return daemon.Credential{}, daemon.Refused(
			"the policy named credential %q and gave no credential_value", e.Name)
	}

	return daemon.Credential{Password: value.Reveal()}, nil
}
