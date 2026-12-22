package models

import (
	"database/sql/driver"
	"encoding/json"
	"fmt"

	"github.com/lib/pq"
	"gorm.io/gorm"
)

// SidecarRequiredRule is one rule a listener must have bound before the plane
// serves the listener (ENG-1249). The rule need not exist yet: a Terraform
// apply writes the listener before the rule that binds to it.
type SidecarRequiredRule struct {
	// Kind is the name ListSidecarRuleBindings reports: guardrail,
	// datamasking or analyzer.
	Kind         string `json:"kind"`
	RuleName     string `json:"rule_name"`
	ListenerName string `json:"listener_name"`
}

// SidecarRequiredRules is the sidecars.required_rules JSONB column.
type SidecarRequiredRules []SidecarRequiredRule

func (r SidecarRequiredRules) Value() (driver.Value, error) {
	if r == nil {
		return "[]", nil
	}
	b, err := json.Marshal(r)
	return string(b), err
}

func (r *SidecarRequiredRules) Scan(value any) error {
	var data []byte
	switch v := value.(type) {
	case nil:
		*r = nil
		return nil
	case []byte:
		data = v
	case string:
		data = []byte(v)
	default:
		return fmt.Errorf("failed to scan sidecar required rules, got=%T", value)
	}
	var out SidecarRequiredRules
	if err := json.Unmarshal(data, &out); err != nil {
		return fmt.Errorf("failed to scan sidecar required rules: %w", err)
	}
	*r = out
	return nil
}

// SetSidecarRequiredRulesTx replaces the required rules of a sidecar. The
// caller holds the sidecar row (GetSidecarByNameOrIDForUpdate).
func SetSidecarRequiredRulesTx(tx *gorm.DB, orgID, sidecarID string, rules SidecarRequiredRules) error {
	return tx.Exec(`UPDATE private.sidecars SET required_rules = ?::jsonb WHERE org_id = ? AND id = ?`,
		rules, orgID, sidecarID).Error
}

// PruneSidecarRequiredRulesTx drops the entries of listeners that are not in
// keep, so a removed or renamed listener does not hold a future listener that
// takes its name.
func PruneSidecarRequiredRulesTx(tx *gorm.DB, orgID, sidecarID string, keep []string) error {
	return tx.Exec(`
	UPDATE private.sidecars SET required_rules = COALESCE((
		SELECT jsonb_agg(e ORDER BY n) FROM jsonb_array_elements(required_rules) WITH ORDINALITY AS x(e, n)
		WHERE e->>'listener_name' = ANY(?::text[])), '[]'::jsonb)
	WHERE org_id = ? AND id = ? AND required_rules <> '[]'::jsonb`,
		pq.StringArray(keep), orgID, sidecarID).Error
}

// RecordSidecarServedListeners stores the listener names of the document the
// handshake serves. Stored, not cached per replica, so a gateway restart or
// another replica still keeps a served listener served.
func RecordSidecarServedListeners(db *gorm.DB, sidecarID string, names []string) error {
	if names == nil {
		names = []string{}
	}
	return db.Exec(`UPDATE private.sidecars SET served_listeners = ? WHERE id = ?`,
		pq.StringArray(names), sidecarID).Error
}
