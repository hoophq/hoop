// Package sidecarbind is the write path shared by the three rule APIs the
// gateway distributes to sidecars.
//
// Guardrails, data masking and the AI analyzer differ in what a rule SAYS and
// not at all in how it is bound, checked and delivered, so the binding lives
// here once instead of three times. The kind parameter is the only thing that
// varies, and it selects the junction table and the validator.
package sidecarbind

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/hoophq/hoop/common/log"
	"github.com/hoophq/hoop/gateway/api/openapi"
	"github.com/hoophq/hoop/gateway/models"
	"github.com/hoophq/hoop/gateway/services"
	"gorm.io/gorm"
)

// Request is the part of a rule request this package reads. The three openapi
// request types carry these two fields under the same names.
type Request struct {
	Kind services.SidecarRuleKind
	// Name the rule is written under, and StoredName the name it currently
	// has. A rename makes them differ, and the bindings sit under the old one
	// until the write cascades them. StoredName is EMPTY on a create, which is
	// what tells the cap check there is no stored version of this rule to leave
	// out of its count.
	Name, StoredName string
	// Spec is the rule in the sidecar's own vocabulary. Nil means the request
	// did not mention it, and StoredSpec stands in for it; an explicit JSON
	// null clears it, which a bound rule is then refused for.
	Spec json.RawMessage
	// StoredSpec is what the rule carries in the database today, so a write
	// that says nothing about the sidecar block keeps it rather than erasing
	// it. Empty on a create.
	StoredSpec json.RawMessage
	// Targets is the listener set. Nil means the request did not mention it,
	// which LEAVES THE BINDINGS ALONE; an empty slice unbinds everywhere.
	Targets *[]openapi.SidecarRuleTarget
}

// EffectiveSpec is the sidecar block this write leaves on the rule.
//
// Omission preserves, for the same reason it does for the targets: a form that
// edits a description, a connection list or an attribute sends the fields it
// owns, and reading its silence as "clear the sidecar block" would unbind a
// fleet's policy from a screen that never mentioned sidecars. An explicit null
// still clears, which is how the block is removed on purpose.
//
// The handler persists THIS value, not req.Spec. Validating one document and
// storing another is how a rule gets saved that no sidecar can run.
func (r Request) EffectiveSpec() json.RawMessage {
	if r.Spec == nil {
		return r.StoredSpec
	}
	return r.Spec
}

// Refuse validates a rule against what a sidecar can run and reports whether
// it answered the request.
//
// It runs on every write to a bound rule, not only when the binding is
// created: editing a compliant rule into a non-compliant one would otherwise
// walk straight past it. And it runs before the rule row is written, so a
// refused rule is not half-saved.
func Refuse(c *gin.Context, orgID string, req Request) bool {
	org, err := uuid.Parse(orgID)
	if err != nil {
		abort(c, err)
		return true
	}

	targets, err := effectiveTargets(req.Targets, func() ([]models.SidecarRuleTarget, error) {
		return storedTargets(req.Kind, org, bindingName(req))
	})
	if err != nil {
		// A malformed list is the admin's; a stored list that would not read
		// is ours. Both refuse, and the second one says so.
		if _, bad := err.(malformedTargets); bad {
			c.JSON(http.StatusUnprocessableEntity, gin.H{"message": err.Error()})
		} else {
			abort(c, err)
		}
		return true
	}
	// AI rule options (ENG-662) are checked bound or not: the license does not
	// depend on where the rule runs. A library name resolves against the
	// organization's library, or the rule_library of each target.
	if req.Kind == services.SidecarRuleAnalyzer &&
		answerValidation(c, services.ValidateAnalyzerAIRules(models.DB, orgID, req.Name, req.EffectiveSpec(), targets)) {
		return true
	}
	// A rule bound nowhere is stored and reaches nobody, which is a valid
	// state and not one to check against a sidecar it never touches. It is
	// also the state an admin unbinding a broken rule is trying to reach, so
	// refusing it here would leave them unable to.
	if len(targets) == 0 {
		return false
	}

	spec := req.EffectiveSpec()
	if err := services.ValidateSidecarRuleSpec(req.Kind, req.Name, spec); err != nil {
		c.JSON(http.StatusUnprocessableEntity, gin.H{"message": err.Error()})
		return true
	}
	err = services.ValidateSidecarRuleTargets(models.DB, orgID, req.Kind, req.Name, req.StoredName, spec, targets)
	return answerValidation(c, err)
}

// answerValidation answers a refused write and reports whether it did.
func answerValidation(c *gin.Context, err error) bool {
	switch {
	case err == nil:
		return false
	case errors.Is(err, services.ErrSidecarRulesUnavailable):
		// The check could not run. It still refuses -- a gate that passes when
		// it could not read is the failure it exists to prevent -- but it says
		// 500, because there is nothing in the form for the admin to fix.
		abort(c, err)
	default:
		c.JSON(http.StatusUnprocessableEntity, gin.H{"message": err.Error()})
	}
	return true
}

// effectiveTargets is where the rule will be bound AFTER this write, which is
// what the write has to be valid against.
//
// A request that names targets replaces the set. One that does not keeps the
// set the rule already has -- and those bindings go on serving the spec this
// write stores, so they are what it is checked against. Reading the absent
// list as "no targets" instead is an edit that walks past every listener,
// protocol and cap check while the fleet keeps enforcing the result.
//
// stored is a func rather than a slice so the caller does not read the
// junction table on a write that replaces it anyway.
func effectiveTargets(requested *[]openapi.SidecarRuleTarget, stored func() ([]models.SidecarRuleTarget, error)) ([]models.SidecarRuleTarget, error) {
	if requested != nil {
		return toModelTargets(requested)
	}
	return stored()
}

// bindingName is the name the rule's bindings sit under right now. A rename
// makes it differ from the name being written, and the junction rows follow
// the rule row through the foreign key's ON UPDATE CASCADE afterwards.
func bindingName(req Request) string {
	if req.StoredName != "" {
		return req.StoredName
	}
	return req.Name
}

// ErrBindingsMoved is a mask rule write that found the rule bound to a
// sidecar it did not lock: another write bound it between the read and the
// mask lock. The attempt rolls back, and Transaction runs it again.
var ErrBindingsMoved = errors.New("the sidecars of this data masking rule changed during the write; try again")

// maskRuleAttempts is how many times Transaction runs a mask rule write.
const maskRuleAttempts = 3

// Transaction runs a mask rule write in a transaction, and again, up to
// maskRuleAttempts times, while it fails with ErrBindingsMoved.
func Transaction(db *gorm.DB, write func(tx *gorm.DB) error) error {
	var err error
	for range maskRuleAttempts {
		if err = db.Transaction(write); !errors.Is(err, ErrBindingsMoved) {
			return err
		}
	}
	return err
}

// LockMaskRuleTx takes the locks of a mask rule write (create, edit or
// delete) of the rule ruleID, before it writes a row, in the lock order
// (services.maskLockTx): FOR KEY SHARE the rows of every sidecar the write
// changes, in id order, then the mask lock exclusive. ruleID is empty, or
// names no row, on a create.
//
// The sidecars are the targets it binds, the ones the rule is bound to now
// (an absent list keeps them, and the write checks its spec on them), and
// those whose listener mirror connectionIDs or the rule's stored connection
// list names: a sidecar write deletes a mirror before it takes the mask lock.
// Under the mask lock no other write binds the rule to a sidecar. One bound
// between the read and the lock is not locked: the attempt fails with
// ErrBindingsMoved.
func LockMaskRuleTx(tx *gorm.DB, orgID, ruleID string, targets *[]openapi.SidecarRuleTarget, connectionIDs []string) error {
	var ids []string
	if targets != nil {
		for _, t := range *targets {
			// As the database writes it, so the check below compares alike.
			if id, err := uuid.Parse(t.SidecarID); err == nil {
				ids = append(ids, id.String())
			}
		}
	}
	stored, err := models.SidecarsOfDataMaskingRule(tx, orgID, ruleID)
	if err != nil {
		return err
	}
	mirrored, err := models.SidecarsOfConnections(tx, orgID, connectionIDs)
	if err != nil {
		return err
	}
	ids = append(append(ids, stored...), mirrored...)
	if err := models.LockSidecarsForBindingTx(tx, orgID, ids); err != nil {
		return err
	}
	if err := services.LockMaskDefaultsTx(tx, orgID); err != nil {
		return err
	}
	now, err := models.SidecarsOfDataMaskingRule(tx, orgID, ruleID)
	if err != nil {
		return err
	}
	for _, id := range now {
		if !slices.Contains(ids, id) {
			return ErrBindingsMoved
		}
	}
	return nil
}

// PersistTx replaces the rule's target set inside the caller's transaction,
// after the rule row is written in that same transaction so the junction's
// foreign key has something to point at.
//
// The transaction is the point. Refuse checks the INCOMING spec against the
// INCOMING target set, so committing the rule row before the bindings leaves
// the OLD bindings serving the NEW spec whenever this write fails -- a sidecar
// deleted a moment ago, a constraint, a dropped connection. That pairing is
// the one Refuse exists to reject, and a half-applied write reaches it behind
// a 500 the admin reads as "nothing happened".
//
// An ABSENT target list is not an empty one: it leaves the bindings alone, so
// a write that says nothing about sidecars changes nothing about them. An
// explicit [] is the admin unbinding the rule.
//
// A mask rule write took LockMaskRuleTx before it wrote the rule row.
func PersistTx(tx *gorm.DB, orgID string, kind services.SidecarRuleKind, ruleName string, targets *[]openapi.SidecarRuleTarget) error {
	org, err := uuid.Parse(orgID)
	if err != nil {
		return err
	}
	if targets == nil {
		if kind != services.SidecarRuleMask {
			return nil
		}
		// An edit of the spec alone can still need the free slot on its sidecars.
		kept, err := models.ListDataMaskingRuleTargets(tx, org, ruleName)
		if err != nil {
			return err
		}
		return services.YieldMaskDefaultsTx(tx, orgID, kept)
	}
	rows, err := toModelTargets(targets)
	if err != nil {
		return err
	}
	switch kind {
	case services.SidecarRuleGuardrail:
		return models.SetGuardrailRuleListenersTx(tx, org, ruleName, rows)
	case services.SidecarRuleMask:
		if err := models.SetDataMaskingRuleListenersTx(tx, org, ruleName, rows); err != nil {
			return err
		}
		return services.YieldMaskDefaultsTx(tx, orgID, rows)
	case services.SidecarRuleAnalyzer:
		return models.SetAnalyzerRuleListenersTx(tx, org, ruleName, rows)
	}
	return fmt.Errorf("unknown sidecar rule kind %q", kind)
}

// Load renders back where a rule is bound, so a round-trip through the API
// returns what was saved. Without it an edit form opens with the picker empty
// and the next save unbinds the rule from every sidecar it reached.
//
// A failed read is returned, never an empty list: an empty list is that same
// empty picker, and the same unbinding save.
func Load(db *gorm.DB, orgID string, kind services.SidecarRuleKind, ruleName string) ([]openapi.SidecarRuleTarget, error) {
	org, err := uuid.Parse(orgID)
	if err != nil {
		return nil, err
	}
	rows, err := listTargets(db, kind, org, ruleName)
	if err != nil {
		return nil, fmt.Errorf("failed reading the sidecar targets of %s rule %q: %w", kind, ruleName, err)
	}
	out := make([]openapi.SidecarRuleTarget, 0, len(rows))
	for _, r := range rows {
		out = append(out, openapi.SidecarRuleTarget{SidecarID: r.SidecarID, ListenerName: r.ListenerName})
	}
	return out, nil
}

// bindingKinds maps a kind to the name ListSidecarRuleBindings reports.
var bindingKinds = map[services.SidecarRuleKind]string{
	services.SidecarRuleGuardrail: "guardrail",
	services.SidecarRuleMask:      "datamasking",
	services.SidecarRuleAnalyzer:  "analyzer",
}

// LoadAll is Load for every rule of one kind in the organization, keyed by
// rule name, in one query: the list pages read it to tell which traffic a
// rule protects. A rule bound nowhere has no entry.
func LoadAll(db *gorm.DB, orgID string, kind services.SidecarRuleKind) (map[string][]openapi.SidecarRuleTarget, error) {
	org, err := uuid.Parse(orgID)
	if err != nil {
		return nil, err
	}
	rows, err := models.ListSidecarRuleBindings(db, org, "")
	if err != nil {
		return nil, fmt.Errorf("failed reading the sidecar targets of the %s rules: %w", kind, err)
	}
	out := map[string][]openapi.SidecarRuleTarget{}
	for _, r := range rows {
		if r.Kind != bindingKinds[kind] {
			continue
		}
		out[r.RuleName] = append(out[r.RuleName], openapi.SidecarRuleTarget{SidecarID: r.SidecarID, ListenerName: r.ListenerName})
	}
	return out, nil
}

// storedTargets is where the rule is bound today.
func storedTargets(kind services.SidecarRuleKind, orgID uuid.UUID, ruleName string) ([]models.SidecarRuleTarget, error) {
	if ruleName == "" {
		return nil, nil
	}
	return listTargets(models.DB, kind, orgID, ruleName)
}

func listTargets(db *gorm.DB, kind services.SidecarRuleKind, orgID uuid.UUID, ruleName string) ([]models.SidecarRuleTarget, error) {
	switch kind {
	case services.SidecarRuleGuardrail:
		return models.ListGuardrailRuleTargets(db, orgID, ruleName)
	case services.SidecarRuleMask:
		return models.ListDataMaskingRuleTargets(db, orgID, ruleName)
	case services.SidecarRuleAnalyzer:
		return models.ListAnalyzerRuleTargets(db, orgID, ruleName)
	}
	return nil, fmt.Errorf("unknown sidecar rule kind %q", kind)
}

// malformedTargets is a target list the CLIENT sent wrong, as opposed to one
// that could not be read. The first reads 422, the second 500.
type malformedTargets struct{ reason string }

func (e malformedTargets) Error() string { return e.reason }

// toModelTargets refuses a malformed entry rather than dropping it.
//
// Dropping is what makes it dangerous: a list of nothing but malformed entries
// then reads as an empty list, which is the admin unbinding the rule
// everywhere -- so a client bug that sends a target with no sidecar_id deletes
// a fleet's bindings and answers 200.
func toModelTargets(in *[]openapi.SidecarRuleTarget) ([]models.SidecarRuleTarget, error) {
	if in == nil {
		return nil, nil
	}
	out := make([]models.SidecarRuleTarget, 0, len(*in))
	for i, t := range *in {
		if t.SidecarID == "" {
			return nil, malformedTargets{fmt.Sprintf("sidecar target %d names no sidecar; "+
				"every target is one listener on one sidecar", i+1)}
		}
		// Such a listener has no mirror, and no binding index holds its name.
		if n := len(t.ListenerName); n > models.MaxSidecarListenerNameBytes {
			return nil, malformedTargets{fmt.Sprintf("sidecar target %d: the listener name is %d bytes, over %d; "+
				"rename the listener to bind a rule to it", i+1, n, models.MaxSidecarListenerNameBytes)}
		}
		out = append(out, models.SidecarRuleTarget{SidecarID: t.SidecarID, ListenerName: t.ListenerName})
	}
	return out, nil
}

func abort(c *gin.Context, err error) {
	log.Errorf("failed reading the rule's sidecar bindings, reason=%v", err)
	c.JSON(http.StatusInternalServerError, gin.H{"message": "failed reading the rule's sidecar bindings"})
}
