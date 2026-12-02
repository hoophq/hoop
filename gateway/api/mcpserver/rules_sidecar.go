package mcpserver

import (
	"database/sql"
	"encoding/json"

	"github.com/hoophq/hoop/common/featureflag"
	"github.com/hoophq/hoop/gateway/api/openapi"
	"github.com/hoophq/hoop/gateway/services"
)

// ruleOwnerRefusal is the ownership check of the HTTP rule handlers; verb is
// "modified" or "deleted".
func ruleOwnerRefusal(orgID string, managedBy *string, rulepackID sql.NullString, verb string) string {
	if managedBy != nil {
		return "this rule is managed by Hoop and cannot be " + verb + " directly"
	}
	if featureflag.IsEnabled(orgID, services.RulepackFlagName) && rulepackID.Valid {
		return "this rule is owned by a rulepack and cannot be " + verb + " directly"
	}
	return ""
}

func addSidecarFields(m map[string]any, spec json.RawMessage, targets []openapi.SidecarRuleTarget) {
	if len(spec) > 0 && string(spec) != "null" {
		m["sidecar_spec"] = spec
	}
	if len(targets) > 0 {
		m["sidecar_targets"] = targets
	}
}
