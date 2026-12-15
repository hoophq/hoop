package models

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

// A sidecar carries attributes through its listener mirrors: each listener
// has a connection row (sidecar_connections.go), and an attribute on that row
// reaches the rules tagged with it, as it does for any Resource. No table of
// its own: the mirror is already the listener's place in the attribute model.

// SidecarAttributeRuleRow is one rule a sidecar listener reaches through an
// attribute on its mirror. Spec is the rule's sidecar_spec; empty for a rule
// with no sidecar half, and always empty for an access request rule.
type SidecarAttributeRuleRow struct {
	Kind          string
	ListenerName  string
	AttributeName string
	RuleName      string
	Spec          json.RawMessage `gorm:"column:sidecar_spec"`
}

// ListSidecarAttributeRules returns every rule the listeners of one sidecar
// reach through attributes, ordered so a composed document is byte-stable.
func ListSidecarAttributeRules(db *gorm.DB, orgID uuid.UUID, sidecarID string) ([]SidecarAttributeRuleRow, error) {
	var out []SidecarAttributeRuleRow
	err := db.Raw(`
	WITH mirrors AS (
		SELECT c.org_id, c.sidecar_listener, ca.attribute_name
		FROM private.connections c
		JOIN private.connections_attributes ca ON ca.org_id = c.org_id AND ca.connection_name = c.name
		WHERE c.org_id = @org AND c.sidecar_id = CAST(@sc AS uuid)
	)
	SELECT 'guardrail' AS kind, m.sidecar_listener AS listener_name, m.attribute_name, r.name AS rule_name, r.sidecar_spec
	FROM mirrors m
	JOIN private.guardrail_rules_attributes j ON j.org_id = m.org_id AND j.attribute_name = m.attribute_name
	JOIN private.guardrail_rules r ON r.org_id = j.org_id AND r.name = j.guardrail_rule_name
	UNION ALL
	SELECT 'datamasking', m.sidecar_listener, m.attribute_name, r.name, r.sidecar_spec
	FROM mirrors m
	JOIN private.datamasking_rules_attributes j ON j.org_id = m.org_id AND j.attribute_name = m.attribute_name
	JOIN private.datamasking_rules r ON r.org_id = j.org_id AND r.name = j.datamasking_rule_name
	UNION ALL
	SELECT 'analyzer', m.sidecar_listener, m.attribute_name, r.name, r.sidecar_spec
	FROM mirrors m
	JOIN private.ai_session_analyzer_rules_attributes j ON j.org_id = m.org_id AND j.attribute_name = m.attribute_name
	JOIN private.ai_session_analyzer_rules r ON r.org_id = j.org_id AND r.name = j.analyzer_rule_name
	UNION ALL
	SELECT 'access_request', m.sidecar_listener, m.attribute_name, j.access_rule_name, NULL::jsonb
	FROM mirrors m
	JOIN private.access_request_rules_attributes j ON j.org_id = m.org_id AND j.attribute_name = m.attribute_name
	ORDER BY kind, listener_name, attribute_name, rule_name`,
		sql.Named("org", orgID), sql.Named("sc", sidecarID)).Scan(&out).Error
	return out, err
}

// ListSidecarAttributes returns the attributes on each listener mirror of one
// sidecar, by listener name. A listener with none is present with an empty
// list.
func ListSidecarAttributes(db *gorm.DB, orgID uuid.UUID, sidecarID string) (map[string][]string, error) {
	var rows []struct {
		Listener      string `gorm:"column:sidecar_listener"`
		AttributeName sql.NullString
	}
	err := db.Raw(`
	SELECT c.sidecar_listener, ca.attribute_name
	FROM private.connections c
	LEFT JOIN private.connections_attributes ca ON ca.org_id = c.org_id AND ca.connection_name = c.name
	WHERE c.org_id = ? AND c.sidecar_id = CAST(? AS uuid)
	ORDER BY c.sidecar_listener, ca.attribute_name`, orgID, sidecarID).Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	out := map[string][]string{}
	for _, r := range rows {
		if _, ok := out[r.Listener]; !ok {
			out[r.Listener] = []string{}
		}
		if r.AttributeName.Valid {
			out[r.Listener] = append(out[r.Listener], r.AttributeName.String)
		}
	}
	return out, nil
}

// ErrSidecarHasNoListener is an attribute write on a sidecar with no
// listener: there is no mirror to carry it.
var ErrSidecarHasNoListener = fmt.Errorf("this sidecar has no listener yet; add a listener before you set attributes")

// SetSidecarAttributesTx replaces the attributes on every listener mirror of
// one sidecar, with the semantics of UpsertConnectionAttributes: a name that
// does not exist is created, and rulepack associations stay.
func SetSidecarAttributesTx(tx *gorm.DB, orgID uuid.UUID, sidecarID string, names []string) error {
	var mirrors []string
	err := tx.Raw(`SELECT name FROM private.connections WHERE org_id = ? AND sidecar_id = CAST(? AS uuid) ORDER BY name`,
		orgID, sidecarID).Scan(&mirrors).Error
	if err != nil {
		return err
	}
	if len(mirrors) == 0 {
		return ErrSidecarHasNoListener
	}
	for _, name := range mirrors {
		if err := UpsertConnectionAttributes(tx, orgID, name, names); err != nil {
			return fmt.Errorf("failed writing the attributes of %q: %w", name, err)
		}
	}
	return nil
}

// AddMirrorAttributesTx tags the mirrors of the named listeners with names,
// keeping what they carry. A new listener uses it to join the attributes of
// its sidecar.
func AddMirrorAttributesTx(tx *gorm.DB, orgID uuid.UUID, sidecarID string, listeners, names []string) error {
	if len(listeners) == 0 || len(names) == 0 {
		return nil
	}
	return tx.Exec(`
	INSERT INTO private.connections_attributes (org_id, connection_name, attribute_name)
	SELECT c.org_id, c.name, a.name
	FROM private.connections c
	JOIN private.attributes a ON a.org_id = c.org_id AND a.name IN ?
	WHERE c.org_id = ? AND c.sidecar_id = CAST(? AS uuid) AND c.sidecar_listener IN ?
	ON CONFLICT DO NOTHING`, names, orgID, sidecarID, listeners).Error
}

// SharedAttributes is the attributes every listener carries: the set a new
// listener of the sidecar joins.
func SharedAttributes(byListener map[string][]string) []string {
	var shared []string
	first := true
	for _, attrs := range byListener {
		if first {
			shared = slices.Clone(attrs)
			first = false
			continue
		}
		shared = slices.DeleteFunc(shared, func(a string) bool { return !slices.Contains(attrs, a) })
	}
	slices.Sort(shared)
	return shared
}
