package apisidecar

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/hoophq/hoop/common/featureflag"
	"github.com/hoophq/hoop/common/log"
	"github.com/hoophq/hoop/gateway/analytics"
	"github.com/hoophq/hoop/gateway/api/apiroutes"
	"github.com/hoophq/hoop/gateway/api/httputils"
	"github.com/hoophq/hoop/gateway/api/openapi"
	apivalidation "github.com/hoophq/hoop/gateway/api/validation"
	"github.com/hoophq/hoop/gateway/liveevents"
	"github.com/hoophq/hoop/gateway/models"
	"github.com/hoophq/hoop/gateway/services"
	"github.com/hoophq/hoop/gateway/storagev2"
	"github.com/hoophq/hoop/sidecar/daemon"
	"gorm.io/gorm"
)

// licenseIsNotASidecarKey refuses a license authored per sidecar. One
// organization runs under one license, stored on the organization row and
// served to every sidecar by serveDocument; a copy in this document would
// be a second answer to the same question, stale the day the org's license
// is renewed. Refusing beats accepting and ignoring: an admin who pastes a
// license here has to learn that it did nothing.
const licenseIsNotASidecarKey = `the "license" key does not belong in a sidecar configuration; ` +
	"the organization's license is served to every sidecar automatically. Set it in Settings -> License"

// configRevision names a served document. It is a hash rather than a counter
// because the plane holds no per-sidecar sequence and derives the document on
// every request: two answers built from the same rows must carry the same
// name, or a sidecar that changed nothing would read as lagging forever.
//
// Opaque by contract. The plane issues it, the sidecar echoes it, and the
// plane compares it to itself; nothing parses it. Truncated to 32 hex
// characters because the column is VARCHAR(64) and this is an equality key,
// not a signature.
func configRevision(body []byte) string {
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:16])
}

// recordHandshake stores what the sidecar reported and what it is being
// served. A failure to record is logged and never fails the handshake: the
// sidecar needs its configuration more than the fleet view needs a row, and
// the next tick is a minute away.
//
// It also sets the sidecar's mirrors online; the sidecarmirrorstatus job sets
// them offline when the handshakes stop.
func recordHandshake(sc *models.Sidecar, req openapi.SidecarHandshakeRequest, servedRevision string, capabilities []string) {
	before, err := models.RecordSidecarHandshake(models.DB, sc.ID,
		req.Version, req.AppliedRevision, req.LastOutcome, req.LastError, servedRevision, capabilities)
	// Only a document the plane serves can be refused: a sidecar on its own
	// file is served none (servedRevision is empty).
	if err == nil && servedRevision != "" {
		trackRefusal(sc, before, req.LastOutcome)
	}
	afterHandshake(sc, before.FirstCheckIn, err)
}

// recordHeldHandshake is recordHandshake for a handshake answered 503 because
// every listener waits for a required rule: the sidecar runs, so it is
// recently seen, but nothing was served (RecordSidecarHeldHandshake).
func recordHeldHandshake(sc *models.Sidecar, req openapi.SidecarHandshakeRequest, capabilities []string) {
	firstCheckIn, err := models.RecordSidecarHeldHandshake(models.DB, sc.ID, req.Version, capabilities)
	afterHandshake(sc, firstCheckIn, err)
}

func afterHandshake(sc *models.Sidecar, firstCheckIn bool, err error) {
	if err != nil {
		log.With("sidecar", sc.ID).Warnf("failed recording the sidecar handshake, reason=%v", err)
		return
	}
	if err := models.MarkSidecarConnectionsOnline(models.DB, sc.OrgID, sc.ID); err != nil {
		log.With("sidecar", sc.ID).Warnf("%v", err)
	}
	// The setup wizard waits for the first check-in. A heartbeat would reach
	// every admin's stream, which is open on every page, once a minute per pod.
	if firstCheckIn {
		liveevents.Publish(sc.OrgID, liveevents.Event{Type: liveevents.SidecarCheckedIn, ID: sc.ID})
	}
}

// refusedRevision is the served revision a handshake reports refused for
// the first time, or "" when it reports no new refusal. before is the row as
// it was before this handshake recorded (RecordSidecarHandshake).
//
// A sidecar reports "refused" on each heartbeat while it keeps the old
// document, so only the first report of a document counts: the stored
// outcome was not refused yet, or the document was served at the previous
// check-in. Pods that share one sidecar row check in apart, so a refusal can
// count again when another pod checks in right after a new document was
// served.
func refusedRevision(before models.SidecarCheckInBefore, lastOutcome string) string {
	served := derefOrEmpty(before.ServedRevision)
	if lastOutcome != "refused" || served == "" {
		return ""
	}
	if derefOrEmpty(before.LastOutcome) == "refused" && !before.ServedAtLastCheckIn {
		return ""
	}
	return served
}

// trackRefusal counts a document a sidecar refused, once per document
// (refusedRevision). TrackEvent: the handshake carries no user.
func trackRefusal(sc *models.Sidecar, before models.SidecarCheckInBefore, lastOutcome string) {
	revision := refusedRevision(before, lastOutcome)
	if revision == "" {
		return
	}
	trackRefused(sc, revision)
}

// trackRefused sends EventSidecarConfigRefused. A variable, so a test reads
// what a handshake sends.
var trackRefused = func(sc *models.Sidecar, revision string) {
	trackClient := analytics.New()
	defer trackClient.Close()
	trackClient.TrackEvent(analytics.EventSidecarConfigRefused, refusedProps(sc, revision))
}

// refusedProps are EventSidecarConfigRefused's properties.
func refusedProps(sc *models.Sidecar, revision string) map[string]any {
	return map[string]any{
		"org-id":     sc.OrgID,
		"sidecar-id": sc.ID,
		"revision":   revision,
	}
}

// refuseOverCap answers 422 when a configuration authors more rules than the
// organization's license allows, and reports whether it did.
//
// Every write goes through it. The caps are the sidecar's own
// (sidecar/daemon/limits.go), counted the way the sidecar counts them, so a
// document this accepts is a document a sidecar boots. Refusing here rather
// than only when the document is served is the point: a sidecar that already
// holds an over-cap document keeps its OLD rules and keeps reporting itself
// recently seen, then exits on its next start -- so the whole fleet looks
// healthy until a rescheduling event, and then none of it comes back.
func refuseOverCap(c *gin.Context, orgID string, cfg daemon.Config) bool {
	licenseData, err := models.GetOrgLicenseData(models.DB, orgID)
	if err != nil {
		httputils.AbortWithErr(c, http.StatusInternalServerError, err, "failed reading the organization license")
		return true
	}
	if err := services.CheckSidecarConfigurationLimits(cfg, licenseData); err != nil {
		c.JSON(http.StatusUnprocessableEntity, gin.H{"message": err.Error()})
		return true
	}
	return false
}

// writeSidecarConfiguration commits a configuration edit and refuses one the
// sidecar could not serve.
//
// One transaction around the write and its checks, because they are about the
// document AS STORED: the sidecar's validation reads its values, the cap counts
// what it authors, and the bindings name its listeners. Checking either outside the transaction reads a document
// another writer can replace before the write lands, and then reports on one
// nobody has.
//
// The binding check is the one a listener edit needs. Listener names are the
// binding key, so removing, renaming, or re-protocoling a bound lane breaks
// the NEXT handshake -- and it breaks it for the whole sidecar, not for the
// rule: composition answers an error, and every rule on every other lane stops
// being delivered with it. The sidecar keeps its last good document and goes
// on looking healthy while an admin edits rules that no longer reach it.
//
// write locks the sidecar row and writes the document; rules then changes the
// rule bindings of the sidecar it returned, after its mirrors: the lock order
// (services.maskLockTx) puts the mirrors before the default and mask locks.
// composed, when not nil, runs last, on the document the binding checks
// passed: a check that composes it can then refuse only for its own reason.
func writeSidecarConfiguration(db *gorm.DB, licenseData json.RawMessage, write func(tx *gorm.DB) (*models.Sidecar, sidecarRules, error),
	composed sidecarRules) (*models.Sidecar, error) {
	var item *models.Sidecar
	err := db.Transaction(func(tx *gorm.DB) error {
		sc, rules, err := write(tx)
		if err != nil {
			return err
		}
		if err := services.CheckStoredSidecarConfiguration(tx, sc); err != nil {
			return err
		}
		if err := services.ValidateListenerAIRules(tx, sc); err != nil {
			return err
		}
		if err := services.CheckSidecarConfigurationLimits(daemon.Config(sc.Configuration), licenseData); err != nil {
			return err
		}
		// The mirrors come first in the lock order, but their error comes
		// last: a binding error outranks it. The savepoint keeps the
		// transaction usable for the checks after a mirror error.
		mirrorErr := tx.Transaction(func(tx *gorm.DB) error {
			return services.SyncSidecarListenerConnectionsTx(tx, sc)
		})
		if err := rules(tx, sc); err != nil {
			return err
		}
		if err := services.ValidateSidecarBindingsForConfiguration(tx, sc); err != nil {
			return err
		}
		if err := services.CheckComposedSidecarConfiguration(tx, sc); err != nil {
			return err
		}
		if composed != nil {
			if err := composed(tx, sc); err != nil {
				return err
			}
		}
		// A listener this write removed or renamed takes its Slack channels
		// and its required rules with it, so they never apply to a listener
		// that takes its name later.
		var names []string
		for _, l := range sc.Configuration.Listeners {
			if l.Name != "" {
				names = append(names, l.Name)
			}
		}
		if err := models.PruneSidecarSlackChannels(tx, sc.OrgID, sc.ID, names); err != nil {
			return err
		}
		if err := models.PruneSidecarRequiredRulesTx(tx, sc.OrgID, sc.ID, names); err != nil {
			return err
		}
		if mirrorErr != nil {
			return mirrorErr
		}
		item = sc
		return nil
	})
	return item, err
}

// sidecarRules changes the rule bindings of a sidecar after its document and
// mirrors are written: the defaults of its new lanes, or the owner switch.
type sidecarRules func(tx *gorm.DB, sc *models.Sidecar) error

// bindDefaults is the sidecarRules of an edit: a listener it added gets its
// protocol's defaults.
func bindDefaults(prev *models.SidecarConfiguration, licenseData json.RawMessage) sidecarRules {
	return func(tx *gorm.DB, sc *models.Sidecar) error {
		return services.BindDefaultsTx(tx, sc, prev, licenseData)
	}
}

// answerSidecarWrite maps what writeSidecarConfiguration refused onto a status.
// An over-cap document and a broken binding are the admin's to fix and read
// 422; a check that could not run is ours and reads 500.
func answerSidecarWrite(c *gin.Context, err error) {
	refusal := sidecarWriteRefusal(err)
	switch {
	case refusal.status == http.StatusInternalServerError:
		httputils.AbortWithErr(c, http.StatusInternalServerError, err, "failed writing sidecar configuration")
	case refusal.problems != nil:
		c.JSON(refusal.status, openapi.SidecarConfigError{Message: refusal.message, Problems: refusal.problems})
	default:
		c.JSON(refusal.status, gin.H{"message": refusal.message})
	}
}

// writeRefusal is how a refused write answers: its status, its message, and
// the sidecar's own problems when its validation refused it.
type writeRefusal struct {
	status   int
	message  string
	problems []string
}

// sidecarWriteRefusal classifies what writeSidecarConfiguration refused. The
// YAML check reads the same classification, so a text it passes is a text
// the save stores, and a problem it lists is the one the save answers.
func sidecarWriteRefusal(err error) writeRefusal {
	var overCap services.ErrSidecarConfigOverCap
	var broken services.ErrSidecarBindingBroken
	var configInvalid services.ErrSidecarConfigInvalid
	var missing services.ErrSidecarCapabilityMissing
	var invalid services.ErrSidecarAnalyzerInvalid
	var unmirrored services.ErrSidecarListenerInvalid
	var nameTaken models.ErrSidecarConnectionNameTaken
	var inUse models.ErrSidecarConnectionInUse
	var importInvalid services.ErrImportedRuleInvalid
	var unusable errReportUnusable
	unprocessable := func(e error) writeRefusal {
		return writeRefusal{status: http.StatusUnprocessableEntity, message: e.Error()}
	}
	switch {
	case errors.Is(err, models.ErrNotFound):
		return writeRefusal{status: http.StatusNotFound, message: "sidecar not found"}
	case errors.As(err, &importInvalid):
		return unprocessable(importInvalid)
	case errors.As(err, &unusable):
		return unprocessable(unusable)
	case errors.Is(err, services.ErrImportedRuleConflict):
		return writeRefusal{status: http.StatusConflict, message: services.ErrImportedRuleConflict.Error()}
	case errors.As(err, &configInvalid):
		problems := configInvalid.Problems
		if problems == nil {
			problems = []string{}
		}
		return writeRefusal{status: http.StatusUnprocessableEntity, message: configInvalid.Error(), problems: problems}
	case errors.As(err, &overCap):
		return unprocessable(overCap)
	case errors.As(err, &broken):
		return unprocessable(broken)
	case errors.As(err, &missing):
		return unprocessable(missing)
	case errors.As(err, &invalid):
		return unprocessable(invalid)
	case errors.Is(err, errSwitchNeedsPatch):
		return unprocessable(err)
	case errors.As(err, &unmirrored):
		return unprocessable(unmirrored)
	case errors.As(err, &nameTaken):
		return writeRefusal{status: http.StatusConflict, message: nameTaken.Error()}
	case errors.As(err, &inUse):
		return writeRefusal{status: http.StatusConflict, message: inUse.Error()}
	default:
		return writeRefusal{status: http.StatusInternalServerError, message: err.Error()}
	}
}

// licenseManagedHeader tells a sidecar that this gateway owns the licensing
// decision, so an absent license in the answer means the organization holds
// none rather than "this gateway does not know about the feature".
//
// A HEADER, not a field in the document: the sidecar decodes that body with
// DisallowUnknownFields, so a new key would be a startup failure on every
// build that predates it. The distinction matters because a sidecar can be
// upgraded before the gateway it talks to. Without this, an upgraded sidecar
// against an older gateway would read silence as an unlicensed organization
// and discard the operator's own license, which for a config that needs the
// paid caps is not a downgrade but a refusal to start.
//
// The name comes from the module that parses it, so a rename fails a build
// instead of disabling the signal.
const licenseManagedHeader = daemon.LicenseManagedHeader

// Create Sidecar
//
//	@Summary		Create Sidecar
//	@Description	Register a sidecar. The token is returned only once in this response and cannot be recovered. required_rules holds a listener out of the served document until each rule named for it is bound to it; a listener already served stays served.
//	@Tags			Sidecars
//	@Accept			json
//	@Produce		json
//	@Param			request				body		openapi.SidecarRequest	true	"The request body resource"
//	@Success		201					{object}	openapi.SidecarCreateResponse
//	@Failure		400,403,409,500		{object}	openapi.HTTPError
//	@Failure		422					{object}	openapi.SidecarConfigError
//	@Router			/sidecars [post]
func Post(c *gin.Context) {
	ctx := storagev2.ParseContext(c)
	var req openapi.SidecarRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	if err := apivalidation.ValidateResourceName(req.Name); err != nil {
		c.JSON(http.StatusUnprocessableEntity, gin.H{"message": err.Error()})
		return
	}
	if services.IsReservedSidecarName(req.Name) {
		c.JSON(http.StatusUnprocessableEntity, gin.H{"message": "name \"" + req.Name + "\" is reserved"})
		return
	}

	cfg, err := services.ParseSidecarConfiguration(req.Configuration)
	if err != nil {
		c.JSON(http.StatusUnprocessableEntity, gin.H{"message": err.Error()})
		return
	}
	if cfg.License != "" {
		c.JSON(http.StatusUnprocessableEntity, gin.H{"message": licenseIsNotASidecarKey})
		return
	}
	required := toRequiredRules(req.RequiredRules)
	if err := services.ValidateSidecarRequiredRules(cfg, required); err != nil {
		c.JSON(http.StatusUnprocessableEntity, gin.H{"message": err.Error()})
		return
	}
	if err := services.CheckSidecarConfigurationWithAnalyzers(cfg, nil); err != nil {
		answerSidecarWrite(c, err)
		return
	}
	if refuseOverCap(c, ctx.OrgID, cfg) {
		return
	}

	rawKey, err := services.GenerateSidecarKey()
	if err != nil {
		httputils.AbortWithErr(c, http.StatusInternalServerError, err, "failed creating sidecar")
		return
	}
	sidecar := &models.Sidecar{
		OrgID:         ctx.OrgID,
		Name:          req.Name,
		KeyHash:       models.HashAPIKey(rawKey),
		Configuration: models.SidecarConfiguration(cfg),
		CreatedBy:     ctx.UserEmail,
	}

	licenseData, err := models.GetOrgLicenseData(models.DB, ctx.OrgID)
	if err != nil {
		httputils.AbortWithErr(c, http.StatusInternalServerError, err, "failed reading the organization license")
		return
	}
	err = models.DB.Transaction(func(tx *gorm.DB) error {
		// The row and its mirrors, then the defaults: the lock order
		// (services.maskLockTx).
		if err := services.CreateSidecarWithinSeats(tx, sidecar); err != nil {
			return err
		}
		if len(required) > 0 {
			if err := models.SetSidecarRequiredRulesTx(tx, sidecar.OrgID, sidecar.ID, required); err != nil {
				return err
			}
			sidecar.RequiredRules = required
		}
		// Every listener of a new sidecar is new: each gets its protocol's
		// default guardrail and mask rule.
		return services.BindDefaultsTx(tx, sidecar, nil, licenseData)
	})
	switch {
	case err == nil:
		// With its bindings, as Get answers: the defaults bound above are in
		// them, and a client that records this answer would miss them.
		resp := toResponse(*sidecar)
		bindings, bindingsRead := bindingsBySidecar(ctx.OrgID, sidecar.ID)
		setBoundRules(&resp, bindings, bindingsRead)
		c.JSON(http.StatusCreated, openapi.SidecarCreateResponse{
			SidecarResponse: resp,
			Token:           rawKey,
		})
	case errors.Is(err, services.ErrSidecarSeatLimit):
		c.JSON(http.StatusForbidden, gin.H{"message": err.Error()})
	case errors.Is(err, models.ErrAlreadyExists):
		c.JSON(http.StatusConflict, gin.H{"message": "a sidecar with this name already exists"})
	default:
		answerSidecarWrite(c, err)
	}
}

// List Sidecars
//
//	@Summary		List Sidecars
//	@Description	List all sidecars for the organization. With view=summary, each sidecar has only id, name, version, last_seen_at, last_error, config_state, bound_rules, bound_rules_unavailable, configuration and reported_configuration, and the two configurations keep only: load_from_disk; listeners with name, protocol, analyzer (high, medium, low), guardrails and mask; the top-level guardrails, mask and analyzer (provider, use_hoop_llm_provider, model, prompt); and rule_library. A guardrail rule keeps only its name and type, a mask rule and a rule_library entry only their name. Read the full configuration with GET /sidecars/{nameOrID}.
//	@Tags			Sidecars
//	@Produce		json
//	@Param			view		query		string	false	"summary answers the configurations without rule bodies, addresses or credentials"	Enums(summary)
//	@Success		200			{array}		openapi.SidecarListItem	"With view=summary"
//	@Success		200			{array}		openapi.SidecarResponse	"Array of sidecars. With view=summary, an array of openapi.SidecarListItem"
//	@Failure		400,403,500	{object}	openapi.HTTPError
//	@Router			/sidecars [get]
func List(c *gin.Context) {
	ctx := storagev2.ParseContext(c)
	switch view := c.Query("view"); view {
	case "":
	case listViewSummary:
		listSummary(c, ctx.OrgID)
		return
	default:
		c.JSON(http.StatusBadRequest, gin.H{"message": fmt.Sprintf("unknown view %q, use summary or no view", view)})
		return
	}
	items, err := models.ListSidecars(models.DB, ctx.OrgID)
	if err != nil {
		httputils.AbortWithErr(c, http.StatusInternalServerError, err, "failed listing sidecars")
		return
	}
	bindings, bindingsRead := bindingsBySidecar(ctx.OrgID, "")
	result := []openapi.SidecarResponse{}
	for _, item := range items {
		resp := toResponse(item)
		setBoundRules(&resp, bindings, bindingsRead)
		result = append(result, resp)
	}
	c.JSON(http.StatusOK, result)
}

// listSummary answers GET /sidecars?view=summary.
func listSummary(c *gin.Context, orgID string) {
	rows, err := models.ListSidecarRows(models.DB, orgID)
	if err != nil {
		httputils.AbortWithErr(c, http.StatusInternalServerError, err, "failed listing sidecars")
		return
	}
	bindings, bindingsRead := bindingsBySidecar(orgID, "")
	now := time.Now().UTC()
	result := make([]openapi.SidecarListItem, len(rows))
	for i, row := range rows {
		item := toListItem(row, now)
		item.BoundRules = bindings[item.ID]
		item.BoundRulesUnavailable = !bindingsRead
		result[i] = item
	}
	c.JSON(http.StatusOK, result)
}

// bindingsBySidecar groups the org's rule bindings by sidecar id, for one
// sidecar when id is set and for every one otherwise.
//
// A failure does not fail the request: the bindings annotate a page whose
// subject is the sidecar, and taking that page down over them would hide the
// fleet. It is reported instead (ok false). An empty list reads as "no rule is
// bound here", and the rule lists filter on these bindings.
func bindingsBySidecar(orgID, sidecarID string) (bindings map[string][]openapi.SidecarRuleBinding, ok bool) {
	out := map[string][]openapi.SidecarRuleBinding{}
	org, err := uuid.Parse(orgID)
	if err != nil {
		log.Warnf("failed listing the rules bound to the organization's sidecars, invalid org id, err=%v", err)
		return out, false
	}
	rows, err := models.ListSidecarRuleBindings(models.DB, org, sidecarID)
	if err != nil {
		log.Warnf("failed listing the rules bound to the organization's sidecars, err=%v", err)
		return out, false
	}
	for _, r := range rows {
		out[r.SidecarID] = append(out[r.SidecarID], openapi.SidecarRuleBinding{
			Kind: r.Kind, RuleName: r.RuleName, ListenerName: r.ListenerName,
		})
	}
	return out, true
}

// setBoundRules annotates one answer with its sidecar's bindings, or with the
// fact that they could not be read.
func setBoundRules(resp *openapi.SidecarResponse, bindings map[string][]openapi.SidecarRuleBinding, read bool) {
	resp.BoundRules = bindings[resp.ID]
	resp.BoundRulesUnavailable = !read
}

// Get Sidecar
//
//	@Summary		Get Sidecar
//	@Description	Get a sidecar by name or ID
//	@Tags			Sidecars
//	@Produce		json
//	@Param			nameOrID	path		string	true	"Name or UUID of the sidecar"
//	@Success		200			{object}	openapi.SidecarResponse
//	@Failure		403,404,500	{object}	openapi.HTTPError
//	@Router			/sidecars/{nameOrID} [get]
func Get(c *gin.Context) {
	ctx := storagev2.ParseContext(c)
	item, err := models.GetSidecarByNameOrID(models.DB, ctx.OrgID, c.Param("nameOrID"))
	if err != nil {
		if errors.Is(err, models.ErrNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"message": "sidecar not found"})
			return
		}
		httputils.AbortWithErr(c, http.StatusInternalServerError, err, "failed fetching sidecar")
		return
	}
	c.JSON(http.StatusOK, Response(ctx.OrgID, *item))
}

// Response is what GET /sidecars/:nameOrID answers.
func Response(orgID string, s models.Sidecar) openapi.SidecarResponse {
	resp := toResponse(s)
	bindings, bindingsRead := bindingsBySidecar(orgID, s.ID)
	setBoundRules(&resp, bindings, bindingsRead)
	return resp
}

// Delete Sidecar
//
//	@Summary		Delete Sidecar
//	@Description	Delete a sidecar. The token stops working immediately. A sidecar a service account identity reached has its name recorded, so the identity does not create it again; clear it with DELETE /sidecar-deleted-names/{name}.
//	@Tags			Sidecars
//	@Produce		json
//	@Param			nameOrID	path	string	true	"Name or UUID of the sidecar"
//	@Success		204
//	@Failure		403,404,409,500	{object}	openapi.HTTPError
//	@Router			/sidecars/{nameOrID} [delete]
func Delete(c *gin.Context) {
	ctx := storagev2.ParseContext(c)
	// One transaction: a sidecar deleted without its name recorded would be
	// created again by the next heartbeat of its identity.
	err := models.DB.Transaction(func(tx *gorm.DB) error {
		deleted, err := models.DeleteSidecarByNameOrID(tx, ctx.OrgID, c.Param("nameOrID"))
		if err != nil {
			return err
		}
		if !deleted.IdentityReached {
			return nil
		}
		return models.InsertSidecarDeletedName(tx, ctx.OrgID, deleted.Name, ctx.UserEmail)
	})
	var inUse models.ErrSidecarConnectionInUse
	switch {
	case err == nil:
		c.Writer.WriteHeader(http.StatusNoContent)
	case errors.Is(err, models.ErrNotFound):
		c.JSON(http.StatusNotFound, gin.H{"message": "sidecar not found"})
	case errors.As(err, &inUse):
		c.JSON(http.StatusConflict, gin.H{"message": inUse.Error()})
	default:
		httputils.AbortWithErr(c, http.StatusInternalServerError, err, "failed deleting sidecar")
	}
}

// Clear Sidecar Identity
//
//	@Summary		Clear Sidecar Identity
//	@Description	Remove the binding of a sidecar to the service account identity that reached it first. The next identity a sidecar service account allows is bound to it on its next handshake; a sidecar created with a token is bound again only through a sidecar service account with adopt_existing_sidecars. A token the sidecar has keeps working.
//	@Tags			Sidecars
//	@Produce		json
//	@Param			nameOrID	path	string	true	"Name or UUID of the sidecar"
//	@Success		204
//	@Failure		403,404,500	{object}	openapi.HTTPError
//	@Router			/sidecars/{nameOrID}/identity [delete]
func ClearIdentity(c *gin.Context) {
	ctx := storagev2.ParseContext(c)
	err := models.ClearSidecarIdentity(models.DB, ctx.OrgID, c.Param("nameOrID"))
	if err != nil {
		if errors.Is(err, models.ErrNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"message": "sidecar not found"})
			return
		}
		httputils.AbortWithErr(c, http.StatusInternalServerError, err, "failed clearing the sidecar identity")
		return
	}
	c.Writer.WriteHeader(http.StatusNoContent)
}

// Update Sidecar
//
//	@Summary		Update Sidecar
//	@Description	Replace the configuration a sidecar serves. The sidecar picks it up on its next heartbeat. A change of load_from_disk is refused: use PATCH. required_rules holds a listener out of the served document until each rule named for it is bound to it; a listener already served stays served while a rule is replaced. Omitted keeps the stored list.
//	@Tags			Sidecars
//	@Accept			json
//	@Produce		json
//	@Param			nameOrID			path		string							true	"Name or UUID of the sidecar"
//	@Param			request				body		openapi.SidecarUpdateRequest	true	"The request body resource"
//	@Success		200					{object}	openapi.SidecarResponse
//	@Failure		400,403,404,409,500	{object}	openapi.HTTPError
//	@Failure		422					{object}	openapi.SidecarConfigError
//	@Router			/sidecars/{nameOrID} [put]
func Put(c *gin.Context) {
	ctx := storagev2.ParseContext(c)
	var req openapi.SidecarUpdateRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	cfg, err := decodeDocument(req.Configuration)
	if err != nil {
		c.JSON(http.StatusUnprocessableEntity, gin.H{"message": err.Error()})
		return
	}
	var opts replaceOptions
	if req.RequiredRules != nil {
		required := toRequiredRules(*req.RequiredRules)
		if err := services.ValidateSidecarRequiredRules(cfg, required); err != nil {
			c.JSON(http.StatusUnprocessableEntity, gin.H{"message": err.Error()})
			return
		}
		opts.required = &required
	}
	licenseData, err := models.GetOrgLicenseData(models.DB, ctx.OrgID)
	if err != nil {
		httputils.AbortWithErr(c, http.StatusInternalServerError, err, "failed reading the organization license")
		return
	}
	item, err := replaceConfiguration(models.DB, ctx.OrgID, c.Param("nameOrID"), cfg, licenseData, opts)
	if err != nil {
		answerSidecarWrite(c, err)
		return
	}
	c.JSON(http.StatusOK, writtenResponse(ctx.OrgID, item))
}

// decodeDocument is the decode a full replace runs before it writes: the
// strict decode, and no license.
func decodeDocument(raw json.RawMessage) (daemon.Config, error) {
	cfg, err := services.ParseSidecarConfiguration(raw)
	if err != nil {
		return cfg, err
	}
	if cfg.License != "" {
		return cfg, errors.New(licenseIsNotASidecarKey)
	}
	return cfg, nil
}

// replaceOptions are what the YAML editor adds to a full replace.
type replaceOptions struct {
	// guard runs on the locked row before the write, and its error refuses
	// it.
	guard func(current *models.Sidecar) error
	// laneMasks refuses a listener's own mask block that the rules bound to
	// it replace (services.CheckLaneMasksAgainstBound). Not on the forms'
	// PUT: it keeps its answers while the editor's flag is off.
	laneMasks bool
	// boundLimits counts the rules bound to the sidecar against the plan's
	// caps, as the handshake does (services.CheckComposedSidecarLimits). Not
	// on the forms' PUT, for the same reason.
	boundLimits bool
	// required replaces the stored required_rules list; nil keeps it. The
	// YAML text does not hold the list, so the editor keeps it.
	required *models.SidecarRequiredRules
}

// replaceConfiguration is the write of a full replace: cfg replaces the
// stored document, through writeSidecarConfiguration's checks, and a
// listener it adds gets its protocol's defaults. PUT /sidecars/:nameOrID and
// the YAML editor both write through it, and the YAML check runs it in a
// transaction it rolls back.
func replaceConfiguration(db *gorm.DB, orgID, nameOrID string, cfg daemon.Config, licenseData json.RawMessage,
	opts replaceOptions) (*models.Sidecar, error) {
	var checks []sidecarRules
	if opts.laneMasks {
		checks = append(checks, services.CheckLaneMasksAgainstBound)
	}
	if opts.boundLimits {
		checks = append(checks, func(tx *gorm.DB, sc *models.Sidecar) error {
			return services.CheckComposedSidecarLimits(tx, sc, licenseData)
		})
	}
	var composed sidecarRules
	if len(checks) > 0 {
		composed = func(tx *gorm.DB, sc *models.Sidecar) error { return allBindingProblems(tx, sc, checks) }
	}
	return writeSidecarConfiguration(db, licenseData, func(tx *gorm.DB) (*models.Sidecar, sidecarRules, error) {
		// Locked, so two owner switches cannot both read the old mode and
		// each skip the half of the switch the other one did.
		current, err := models.GetSidecarByNameOrIDForUpdate(tx, orgID, nameOrID)
		if err != nil {
			return nil, nil, err
		}
		if opts.guard != nil {
			if err := opts.guard(current); err != nil {
				return nil, nil, err
			}
		}
		// The owner switch deletes rules and resets documents, which a full
		// replace would do without saying so. PATCH does it and reports it.
		if usesConfigFile(current.Configuration) != usesConfigFile(models.SidecarConfiguration(cfg)) {
			return nil, nil, errSwitchNeedsPatch
		}
		sc, err := models.UpdateSidecarConfiguration(tx, orgID, nameOrID, models.SidecarConfiguration(cfg))
		if err != nil {
			return nil, nil, err
		}
		// In the write that adds the listener, so no handshake serves it
		// before its required rules hold it. nil keeps the stored list.
		if opts.required != nil {
			if err := models.SetSidecarRequiredRulesTx(tx, orgID, sc.ID, *opts.required); err != nil {
				return nil, nil, err
			}
		}
		// A listener this write added gets its protocol's defaults.
		return sc, bindDefaults(&current.Configuration, licenseData), nil
	}, composed)
}

// allBindingProblems runs every check and answers the problems of all of
// them in one refusal, so the editor lists each problem in one pass.
// Any other error stops at once.
func allBindingProblems(tx *gorm.DB, sc *models.Sidecar, checks []sidecarRules) error {
	var problems []string
	for _, check := range checks {
		err := check(tx, sc)
		var broken services.ErrSidecarBindingBroken
		var overCap services.ErrSidecarConfigOverCap
		switch {
		case err == nil:
		case errors.As(err, &broken) && len(broken.Problems) > 0:
			problems = append(problems, broken.Problems...)
		case errors.As(err, &overCap):
			problems = append(problems, overCap.Problems...)
		default:
			return err
		}
	}
	if len(problems) == 0 {
		return nil
	}
	return services.ErrSidecarBindingBroken{Reason: strings.Join(problems, "; "), Problems: problems}
}

// writtenResponse is what a write answers: the sidecar with its bindings and
// runtime columns, as Get answers. The page replaces its record with this,
// and the owner-switch dialog reads it. The write returns only the
// configuration columns.
func writtenResponse(orgID string, item *models.Sidecar) openapi.SidecarResponse {
	if full, err := models.GetSidecarByNameOrID(models.DB, orgID, item.ID); err == nil {
		item = full
	}
	return Response(orgID, *item)
}

// Patch Sidecar Configuration
//
//	@Summary		Patch Sidecar Configuration
//	@Description	Merge a partial configuration into the document a sidecar serves: the keys sent are updated and the rest are left as stored. Unlike PUT it never replaces the whole document, so it cannot overwrite a configuration a sidecar imported meanwhile. load_from_disk true deletes the rules imported from this sidecar that nothing else uses and unbinds the rest; detached_rules lists them. load_from_disk false must be sent alone. It clears the stored document, so the sidecar imports its config file again.
//	@Tags			Sidecars
//	@Accept			json
//	@Produce		json
//	@Param			nameOrID			path		string						true	"Name or UUID of the sidecar"
//	@Param			request				body		openapi.SidecarPatchRequest	true	"The request body resource"
//	@Success		200					{object}	openapi.SidecarResponse
//	@Failure		400,403,404,409,500	{object}	openapi.HTTPError
//	@Failure		422					{object}	openapi.SidecarConfigError
//	@Router			/sidecars/{nameOrID} [patch]
func Patch(c *gin.Context) {
	ctx := storagev2.ParseContext(c)
	var req openapi.SidecarPatchRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	merge, removeLoadFromDisk, err := services.ParseSidecarConfigurationPatch(req.Configuration)
	if err != nil {
		c.JSON(http.StatusUnprocessableEntity, gin.H{"message": err.Error()})
		return
	}
	// The switch back can replace the stored document, so keys merged into
	// it in the same call could be lost without notice.
	if removeLoadFromDisk && !bytes.Equal(bytes.TrimSpace(merge), []byte("{}")) {
		c.JSON(http.StatusUnprocessableEntity, gin.H{"message": switchBackAlone})
		return
	}
	licenseData, err := models.GetOrgLicenseData(models.DB, ctx.OrgID)
	if err != nil {
		httputils.AbortWithErr(c, http.StatusInternalServerError, err, "failed reading the organization license")
		return
	}
	// A patch is a partial document: what it authors in total is only known
	// once the merge has run. So the merge and the checks share one
	// transaction and a refusal rolls the merge back, rather than the gateway
	// reading the stored document first and racing another writer between the
	// read and the write.
	var detached *openapi.SidecarDetachedRules
	item, err := writeSidecarConfiguration(models.DB, licenseData, func(tx *gorm.DB) (*models.Sidecar, sidecarRules, error) {
		// Locked, so two owner switches cannot both read the old mode and
		// each skip the half of the switch the other one did.
		current, err := models.GetSidecarByNameOrIDForUpdate(tx, ctx.OrgID, c.Param("nameOrID"))
		if err != nil {
			return nil, nil, err
		}
		sc, err := models.PatchSidecarConfiguration(tx, ctx.OrgID, c.Param("nameOrID"), merge, removeLoadFromDisk)
		if err != nil {
			return nil, nil, err
		}
		wasFile, isFile := usesConfigFile(current.Configuration), usesConfigFile(sc.Configuration)
		if wasFile == isFile {
			// A listener this patch added gets its protocol's defaults.
			return sc, bindDefaults(&current.Configuration, licenseData), nil
		}
		// A switch of owner. The control-plane rules of this sidecar go: to
		// the config file, they would no longer apply; from it, the file is
		// imported again and brings its own. They go after the mirrors,
		// under the mask lock (services.maskLockTx).
		detach := func(tx *gorm.DB, sc *models.Sidecar) error {
			out, err := services.DetachSidecarRulesTx(tx, ctx.OrgID, sc.ID)
			detached = toDetachedRules(out)
			if err != nil {
				return err
			}
			// The rules that would release a held listener are gone too.
			return models.SetSidecarRequiredRulesTx(tx, ctx.OrgID, sc.ID, nil)
		}
		if isFile {
			return sc, detach, nil
		}
		reset, err := models.ResetSidecarConfigurationTx(tx, ctx.OrgID, sc.ID)
		if err != nil {
			return nil, nil, err
		}
		// The admin's move: the config file the sidecar reported becomes
		// the plane's document now, and the next heartbeat serves it. A
		// build too old to report keeps the reset, and its heartbeat 412
		// pushes the file instead. A report this plane cannot read refuses
		// the move: the push would carry the same file and be refused too.
		report, err := storedReport(current)
		if err != nil {
			return nil, nil, err
		}
		if report == nil {
			return reset, detach, nil
		}
		if err := services.CheckSidecarConfigurationLimits(*report, licenseData); err != nil {
			return nil, nil, err
		}
		adopted, err := services.AdoptSidecarDocumentTx(tx, ctx.OrgID, sc.ID, current.Name, *report)
		if err != nil {
			return nil, nil, err
		}
		// Each rule of the file becomes a rule item on its feature page,
		// bound to the listeners that ran it, once the old ones are gone.
		return adopted, func(tx *gorm.DB, sc *models.Sidecar) error {
			out, err := services.ImportSidecarFileRulesTx(tx, sc, *report, licenseData, true)
			detached = toDetachedRules(out)
			return err
		}, nil
	}, nil)
	if err != nil {
		answerSidecarWrite(c, err)
		return
	}
	// With its bindings and runtime columns, as Get answers: the page replaces
	// its record with this, and the owner-switch dialog reads it. The write
	// returns only the configuration columns.
	if full, err := models.GetSidecarByNameOrID(models.DB, ctx.OrgID, item.ID); err == nil {
		item = full
	}
	resp := toResponse(*item)
	bindings, bindingsRead := bindingsBySidecar(ctx.OrgID, item.ID)
	setBoundRules(&resp, bindings, bindingsRead)
	resp.DetachedRules = detached
	c.JSON(http.StatusOK, resp)
}

var errSwitchNeedsPatch = errors.New("load_from_disk cannot change here: use PATCH")

const switchBackAlone = "send load_from_disk false alone: the switch back replaces the stored document"

// toRequiredRules is the stored form of a required_rules list.
func toRequiredRules(in []openapi.SidecarRuleBinding) models.SidecarRequiredRules {
	out := make(models.SidecarRequiredRules, 0, len(in))
	for _, r := range in {
		out = append(out, models.SidecarRequiredRule{Kind: r.Kind, RuleName: r.RuleName, ListenerName: r.ListenerName})
	}
	return out
}

func fromRequiredRules(in models.SidecarRequiredRules) []openapi.SidecarRuleBinding {
	if len(in) == 0 {
		return nil
	}
	out := make([]openapi.SidecarRuleBinding, 0, len(in))
	for _, r := range in {
		out = append(out, openapi.SidecarRuleBinding{Kind: r.Kind, RuleName: r.RuleName, ListenerName: r.ListenerName})
	}
	return out
}

func toDetachedRules(d models.DetachedSidecarRules) *openapi.SidecarDetachedRules {
	return &openapi.SidecarDetachedRules{
		Deleted: openapi.SidecarRuleNames{Guardrails: d.Guardrails, DataMasking: d.Masking, Analyzers: d.Analyzers},
		Unbound: openapi.SidecarRuleNames{Guardrails: d.Unbound.Guardrails, DataMasking: d.Unbound.Masking, Analyzers: d.Unbound.Analyzers},
	}
}

func usesConfigFile(cfg models.SidecarConfiguration) bool {
	return cfg.LoadFromDisk != nil && *cfg.LoadFromDisk
}

// Sidecar Handshake
//
//	@Summary		Sidecar Handshake
//	@Description	Authenticated with the hoop-sidecar-token or the hoop-sidecar-identity header, never both. Records the reported version and returns the configuration the sidecar must serve. A sidecar whose stored configuration sets load_from_disk receives only that flag and its license, and runs its own config file. A sidecar that sends local_configuration while no configuration is stored gets that answer too: the control plane stores the report and adopts it only when an admin sends load_from_disk false. Otherwise it answers 412 while no configuration with listeners is assigned, recording nothing: a sidecar that cannot run must not show up as recently seen. Answers 422 when the configuration uses a feature the hoop-sidecar-capabilities header does not list. A listener not served before, with a required rule not bound to it, is left out; answers 503 while that holds every listener, and records the sidecar as seen. The answer carries the organization's license in its "license" key; the sidecar verifies that signature itself and the license is never stored per sidecar.
//	@Tags			Sidecars
//	@Accept			json
//	@Produce		json
//	@Param			hoop-sidecar-token			header		string							false	"The token returned when the sidecar was created. Omit it when sending hoop-sidecar-identity."
//	@Param			hoop-sidecar-identity		header		string							false	"A Kubernetes or Google service account JWT, raw, that a sidecar service account mapping allows. Omit it when sending hoop-sidecar-token."
//	@Param			hoop-sidecar-capabilities	header		string							false	"Comma-separated served-document features this sidecar decodes, such as review_mode, and behaviours it has, such as session_events. Absent means a build too old to report."
//	@Param			request						body		openapi.SidecarHandshakeRequest	true	"The request body resource"
//	@Success		200							{object}	map[string]interface{}
//	@Header			200							{string}	hoop-sidecar-license-managed	"Present when this gateway owns the licensing decision, so an answer with no license means the organization holds none. A gateway older than the feature omits it, and the sidecar then keeps its own license sources."
//	@Header			200							{string}	hoop-sidecar-session-events		"Present, as true, when the organization records sidecar sessions (experimental.sidecar_session_events). The sidecar then sends its audit events to POST /sidecars/events, and stops when an answer omits it."
//	@Failure		400,401,403,412,422,500,503		{object}	openapi.HTTPError
//	@Router			/sidecars/handshake [post]
func Handshake(c *gin.Context) {
	sidecar := apiroutes.SidecarFromContext(c)
	if sidecar == nil {
		c.JSON(http.StatusUnauthorized, gin.H{"message": "access denied"})
		return
	}
	var req openapi.SidecarHandshakeRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	capabilities := daemon.ParseCapabilities(c.GetHeader(daemon.CapabilitiesHeader))
	// A sidecar that reports its config file keeps it until an admin moves
	// the configuration to the plane (Patch). For a row with nothing stored
	// the plane answers load_from_disk instead of the 412 that makes a
	// sidecar push its file: the plane never takes the file on its own.
	if report := parseReport(sidecar, req.LocalConfiguration); report != nil {
		if !usesConfigFile(sidecar.Configuration) && len(sidecar.Configuration.Listeners) == 0 {
			started, err := models.StartSidecarInDiskModeTx(models.DB, sidecar.OrgID, sidecar.ID)
			if err != nil {
				httputils.AbortWithErr(c, http.StatusInternalServerError, err, "failed recording the sidecar's config file")
				return
			}
			if started {
				fromFile := true
				sidecar.Configuration = models.SidecarConfiguration{LoadFromDisk: &fromFile}
			}
		}
		// Kept only while the file runs. A plane-owned sidecar ignores its
		// file, and the page would read a kept report as what runs.
		if usesConfigFile(sidecar.Configuration) {
			doc, err := json.Marshal(report)
			if err == nil {
				err = models.RecordSidecarReportedConfiguration(models.DB, sidecar.ID, doc)
			}
			if err != nil {
				log.With("sidecar", sidecar.ID).Warnf("failed recording the sidecar's config file, reason=%v", err)
			}
		}
	}
	// The middleware loaded the organization's license into the context;
	// nothing re-reads it on this path. Every statement here runs once a
	// minute per sidecar, and the fleet's size is the database's load.
	licenseData := orgLicense(c)
	if usesConfigFile(sidecar.Configuration) {
		// The plane serves this sidecar no listener of its own.
		if !recordServedListeners(c, sidecar, nil) {
			return
		}
		// Running fine on its own file, so it is recently seen. The 412
		// below is for a sidecar that cannot run at all.
		//
		// No revision: the plane does not own this sidecar's document, so it
		// has nothing to be converged with. The state renders from
		// load_from_disk instead.
		recordHandshake(sidecar, req, "", capabilities)
		c.Header(licenseManagedHeader, "true")
		offerSessionEvents(c, sidecar)
		c.JSON(http.StatusOK, diskModeConfig{LoadFromDisk: true, License: string(licenseData)})
		return
	}
	// An empty answer would only kill the caller: the sidecar refuses to
	// serve a config with no listeners and exits. The 412 lets it import
	// its local file instead, and skipping recordHandshake keeps a process
	// that cannot run from showing up as recently seen.
	if len(sidecar.Configuration.Listeners) == 0 {
		c.JSON(http.StatusPreconditionFailed, gin.H{"message": "no configuration is assigned to this sidecar; " +
			"start the sidecar with its config file to import it, or author the configuration in the web app"})
		return
	}
	served, err := serveDocument(sidecar, licenseData, daemon.Handshake{Version: req.Version, Capabilities: capabilities})
	if err != nil {
		// Recorded even on refusal, with the reason: a later write knows
		// this build is too old instead of reading it as never seen, and
		// the page shows why the plane refused. Not last_seen_at: a sidecar
		// that cannot run is not recently seen.
		var missing services.ErrSidecarCapabilityMissing
		if errors.As(err, &missing) {
			if rerr := models.RecordSidecarServeRefusal(models.DB, sidecar.ID, req.Version, capabilities, missing.Error()); rerr != nil {
				log.With("sidecar", sidecar.ID).Warnf("failed recording the refused handshake, reason=%v", rerr)
			}
		}
		// A sidecar whose every listener waits runs all the same: a heartbeat
		// keeps its document, a boot retries. The page must not show it as
		// unseen while it waits for a rule.
		var held services.ErrSidecarListenersHeld
		if errors.As(err, &held) {
			recordHeldHandshake(sidecar, req, capabilities)
		}
		answerServeError(c, err)
		return
	}
	if !recordServedListeners(c, sidecar, served.listeners) {
		return
	}
	recordHandshake(sidecar, req, served.revision, capabilities)
	c.Header(licenseManagedHeader, "true")
	c.Header(daemon.ConfigRevisionHeader, served.revision)
	offerSessionEvents(c, sidecar)
	c.Data(http.StatusOK, jsonContentType, served.body)
}

// recordServedListeners stores the listeners this answer serves when they
// changed, before the sidecar receives them. A listener served once must read
// as served at the next handshake, on any replica and after a restart, or a
// rule unbound in between holds it again and closes its port. A failed write
// answers 500, which the sidecar survives by keeping its document.
func recordServedListeners(c *gin.Context, sc *models.Sidecar, names []string) bool {
	if slices.Equal([]string(sc.ServedListeners), names) {
		return true
	}
	if err := models.RecordSidecarServedListeners(models.DB, sc.ID, names); err != nil {
		httputils.AbortWithErr(c, http.StatusInternalServerError, err, "failed recording the listeners served to the sidecar")
		return false
	}
	return true
}

// jsonContentType is what gin's c.JSON writes; the served document is written
// as bytes under the same type, so a sidecar sees no difference between a
// composed answer and a cached one.
const jsonContentType = "application/json; charset=utf-8"

// offerSessionEvents answers SessionEventsHeader while the org flag is on; the
// sidecar follows it on every heartbeat.
func offerSessionEvents(c *gin.Context, sc *models.Sidecar) {
	if featureflag.IsEnabled(sc.OrgID, services.SidecarSessionEventsFlag) {
		c.Header(daemon.SessionEventsHeader, "true")
	}
}

// orgLicense is the organization license SidecarAuthMiddleware loaded, as
// the bytes the handshake serves and checks. Empty when the organization
// holds none.
func orgLicense(c *gin.Context) json.RawMessage {
	ctx := storagev2.ParseContext(c)
	if ctx.OrgLicenseData == nil {
		return nil
	}
	return *ctx.OrgLicenseData
}

// serveDocument answers the config a sidecar must serve, carrying the
// organization's license: the document served last time while its inputs
// stand, composed again when any changed (servedDocuments).
//
// The license is NOT stored per sidecar. It lives in one place, the
// organization row, and is written into the served document here, on the way
// out. The sidecar then verifies that signature itself (daemon.Config's
// UseLicense), so nothing is trusted because of who sent it.
//
// It rides in the document's existing "license" key rather than beside it.
// The sidecar decodes this body with DisallowUnknownFields, so a sibling key
// would be refused by every build that does not know it yet.
//
// The document goes out as it was stored, unverified: PUT /orgs/license
// already checked the signature and the allowed hosts against this API's
// hostname, and a sidecar's hostname is a scheduler-generated pod name that
// no license can name. An expired document still goes out, because the
// sidecar has its own rule for a term that ended and cannot apply it to a
// license it never received.
//
// capabilities is what the requesting sidecar reported. A document it cannot
// decode is refused rather than served: a strict decode would refuse the whole
// of it, at startup or on reload.
func serveDocument(sc *models.Sidecar, licenseData json.RawMessage, hs daemon.Handshake) (servedDocument, error) {
	doc, fingerprint, fresh, err := composeDocument(sc, licenseData, hs)
	if err != nil {
		return servedDocument{}, err
	}
	if fresh {
		rememberServed(sc, fingerprint, doc)
	}
	return doc, nil
}

// EffectiveDocument is what the handshake serves s, built from the version and
// capabilities it last reported. It never writes the served cache.
func EffectiveDocument(s *models.Sidecar, licenseData json.RawMessage) (body []byte, revision string, err error) {
	caps := []string(s.Capabilities)
	if caps == nil {
		caps = []string{}
	}
	doc, _, _, err := composeDocument(s, licenseData, daemon.Handshake{Version: derefOrEmpty(s.ReportedVersion), Capabilities: caps})
	return doc.body, doc.revision, err
}

// composeDocument reports fresh when the document was not in the cache.
func composeDocument(sc *models.Sidecar, licenseData json.RawMessage, hs daemon.Handshake) (doc servedDocument, fingerprint [32]byte, fresh bool, err error) {
	orgID, err := uuid.Parse(sc.OrgID)
	if err != nil {
		return servedDocument{}, fingerprint, false, fmt.Errorf("failed parsing the sidecar organization id: %w", err)
	}
	// The rules an admin bound to this sidecar are folded in here, on the way
	// out, and never stored: the row keeps what an admin authored and the
	// answer is derived on every handshake. Composition touches only the
	// sections the sidecar hot-reloads, so a rule edit reaches a running
	// process without restarting it.
	bound, err := models.ListBoundRulesForSidecar(models.DB, orgID, sc.ID)
	if err != nil {
		return servedDocument{}, fingerprint, false, fmt.Errorf("%w: failed loading the rules bound to this sidecar: %v", services.ErrSidecarRulesUnavailable, err)
	}
	// The library rules the analyzer levels let the AI apply are served in
	// rule_library. They come from the organization's guardrail and data
	// masking rows, not from this sidecar's row or its bindings, so they are
	// read before the cache lookup and are part of its key: a library edit
	// reaches the sidecar at its next handshake. Only the kinds an ai_rules
	// entry names are read, and the bound rules are not folded for it.
	library, err := services.LoadRuleLibraryRowsFor(models.DB, orgID, daemon.Config(sc.Configuration), bound.Analyzers)
	if err != nil {
		return servedDocument{}, fingerprint, false, err
	}
	// Everything below is a pure function of what was just loaded, so the
	// answer served last time stands while its inputs do. The license's
	// verdict is read now: a lapse is a new input.
	fingerprint = servedFingerprint(sc, bound, library, licenseData, services.SidecarLicenseState(licenseData), hs)
	if cached, ok := cachedServed(sc, fingerprint); ok {
		return cached, fingerprint, false, nil
	}
	composed, err := services.ComposeSidecarConfigurationFrom(sc, bound)
	if err != nil {
		return servedDocument{}, fingerprint, false, err
	}
	if composed, err = services.FoldRuleLibrary(composed, library); err != nil {
		return servedDocument{}, fingerprint, false, err
	}
	// A build that does not read approvers gets the held levels under
	// approval_rule, or a refusal that names the capability
	// (ErrSidecarCapabilityMissing). It runs before the license caps: a
	// build that cannot decode the document is refused for that, so the
	// refusal names the upgrade (analyzer_ai_rules, for example) rather than
	// a license the build could not use anyway.
	served := daemon.ServeLevelApprovers(composed, hs)
	if err := daemon.CheckServable(served, hs); err != nil {
		return servedDocument{}, fingerprint, false, services.ErrSidecarCapabilityMissing{Reason: err.Error()}
	}
	// The free tier caps rules PER PROCESS, and it counts what the served
	// document authors -- so bound rules push the count up even though the
	// stored configuration passed the same check when it was written.
	//
	// This is the backstop, and it exists because of how the sidecar fails
	// without it: a document over the cap is refused while the process lives
	// (it keeps the rules it has) and a HARD EXIT on its next boot. The fleet
	// keeps serving stale rules, keeps reporting itself recently seen, and
	// then every pod that reschedules -- a helm upgrade, a node drain --
	// crash-loops at once, hours after the save looked fine.
	//
	// Answering the handshake with an error instead is the one failure the
	// sidecar survives: fetchControlPlaneConfig logs it and keeps running.
	if err := services.CheckSidecarConfigurationLimits(composed, licenseData); err != nil {
		return servedDocument{}, fingerprint, false, err
	}
	body, err := json.Marshal(servedConfig(models.SidecarConfiguration(served), licenseData))
	if err != nil {
		return servedDocument{}, fingerprint, false, fmt.Errorf("failed encoding the sidecar configuration: %w", err)
	}
	names := make([]string, 0, len(served.Listeners))
	for _, l := range served.Listeners {
		names = append(names, l.Name)
	}
	return servedDocument{body: body, revision: configRevision(body), listeners: names}, fingerprint, true, nil
}

// servedConfig is the document itself: the stored configuration with the
// license written in. A copy, never the stored value: the caller holds the
// row the middleware loaded, and a sidecar's row must not grow a license
// because something read it.
func servedConfig(cfg models.SidecarConfiguration, licenseData json.RawMessage) daemon.Config {
	// ServedForm drops review_mode where it holds the default, so a hold
	// lane never carries a key an older build refuses.
	served := daemon.ServedForm(daemon.Config(cfg))
	// Assigned unconditionally, so an organization with no license serves
	// none. A row written before this feature can carry a `license` of its
	// own -- the write routes only started refusing one here -- and letting
	// that through would license a fleet the organization has unlicensed.
	served.License = string(licenseData)
	// A false (or set) load_from_disk is stripped: this answer is the
	// control-plane-owned document, never the instruction. An older
	// sidecar decodes with DisallowUnknownFields and would reject the
	// whole config over a key it does not declare, and could then never
	// recover.
	served.LoadFromDisk = nil
	return served
}

// Import Sidecar Configuration
//
//	@Summary		Import Sidecar Configuration
//	@Description	Authenticated with the hoop-sidecar-token or the hoop-sidecar-identity header, never both. Stores the config document a sidecar carried locally, once. Only a sidecar too old to send local_configuration on the handshake calls it. Each guardrail and mask rule of the file becomes a rule item, and each listener analyzer block an analyzer rule, bound to the listeners that ran it. The import is refused with 409 when the gateway already holds a configuration with listeners, or when the sidecar loads its configuration from disk.
//	@Tags			Sidecars
//	@Accept			json
//	@Produce		json
//	@Param			hoop-sidecar-token		header		string	false	"The token returned when the sidecar was created. Omit it when sending hoop-sidecar-identity."
//	@Param			hoop-sidecar-identity	header		string	false	"A Kubernetes or Google service account JWT, raw, that a sidecar service account mapping allows. Omit it when sending hoop-sidecar-token."
//	@Param			request					body		object	true	"The configuration document, the same shape the handshake answers"
//	@Success		200						{object}	map[string]interface{}
//	@Failure		400,401,403,409,422,500	{object}	openapi.HTTPError
//	@Router			/sidecars/configuration [put]
func ImportConfiguration(c *gin.Context) {
	sidecar := apiroutes.SidecarFromContext(c)
	if sidecar == nil {
		c.JSON(http.StatusUnauthorized, gin.H{"message": "access denied"})
		return
	}
	raw, err := c.GetRawData()
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	cfg, err := services.ParseSidecarConfiguration(raw)
	if err != nil {
		c.JSON(http.StatusUnprocessableEntity, gin.H{"message": err.Error()})
		return
	}
	if len(cfg.Listeners) == 0 {
		c.JSON(http.StatusUnprocessableEntity, gin.H{"message": "an imported configuration must declare at least one listener"})
		return
	}
	// Dropped rather than refused, unlike the admin routes above. A
	// standalone sidecar legitimately names a license in its config file,
	// and the connect journey must not fail over a key this row will never
	// hold. The sidecar strips it before pushing; this is the second
	// barrier, for a client that does not.
	cfg.License = ""
	// Checked on the way in, against the ORGANIZATION's license rather than
	// whatever the sidecar was running under. A file that booted on a
	// sidecar with its own license can be over the cap for the org that
	// adopts it, and storing it would make the plane serve a document the
	// sidecar then refuses on its next start. The sidecar renders this 422
	// as "the control plane refused the imported config", and keeps running
	// its local file meanwhile.
	if refuseOverCap(c, sidecar.OrgID, cfg) {
		return
	}
	licenseData, err := models.GetOrgLicenseData(models.DB, sidecar.OrgID)
	if err != nil {
		httputils.AbortWithErr(c, http.StatusInternalServerError, err, "failed reading the organization license")
		return
	}
	// Only a build older than the handshake's local_configuration reaches
	// this route: a current sidecar reports its file and waits for an admin
	// (Handshake). The older build fails its boot when the handshake after
	// the push carries no listeners, so its push is still adopted.
	var item *models.Sidecar
	var invalid services.ErrImportedRuleInvalid
	err = models.DB.Transaction(func(tx *gorm.DB) error {
		// Locked first, in the lock order (services.maskLockTx): a mask rule
		// write that binds this sidecar waits for the import.
		if _, err := models.GetSidecarByNameOrIDForUpdate(tx, sidecar.OrgID, sidecar.ID); err != nil {
			return err
		}
		item, err = services.AdoptSidecarFileTx(tx, sidecar.OrgID, sidecar.ID, sidecar.Name, cfg, licenseData)
		return err
	})
	var unmirrored services.ErrSidecarListenerInvalid
	var nameTaken models.ErrSidecarConnectionNameTaken
	switch {
	case err == nil:
		c.JSON(http.StatusOK, item.Configuration)
	case errors.As(err, &invalid):
		c.JSON(http.StatusUnprocessableEntity, gin.H{"message": invalid.Error()})
	// Both 422: the sidecar reads an import 409 as "the plane already holds
	// a configuration" and fetches it, which would hide the reason.
	case errors.As(err, &unmirrored):
		c.JSON(http.StatusUnprocessableEntity, gin.H{"message": unmirrored.Error()})
	case errors.As(err, &nameTaken):
		c.JSON(http.StatusUnprocessableEntity, gin.H{"message": nameTaken.Error()})
	case errors.Is(err, services.ErrImportedRuleConflict):
		c.JSON(http.StatusConflict, gin.H{"message": services.ErrImportedRuleConflict.Error()})
	case errors.Is(err, models.ErrAlreadyExists):
		c.JSON(http.StatusConflict, gin.H{"message": "the gateway already holds a configuration for this sidecar; edit it in the web app"})
	default:
		httputils.AbortWithErr(c, http.StatusInternalServerError, err, "failed importing sidecar configuration")
	}
}

// storedReport is the config file a sidecar last reported, nil when it never
// reported one. A stored report this plane cannot adopt is errReportUnusable.
func storedReport(sc *models.Sidecar) (*daemon.Config, error) {
	if sc.ReportedConfiguration == nil {
		return nil, nil
	}
	cfg, err := services.ParseSidecarConfiguration(json.RawMessage(*sc.ReportedConfiguration))
	if err == nil && len(cfg.Listeners) == 0 {
		err = errors.New("it declares no listeners")
	}
	if err != nil {
		return nil, errReportUnusable{err: err}
	}
	return &cfg, nil
}

// errReportUnusable refuses a move to the plane whose reported config file
// this gateway cannot adopt. Answered 422, and the switch rolls back.
type errReportUnusable struct{ err error }

func (e errReportUnusable) Error() string {
	return "the config file this sidecar reported cannot be moved to Hoop: " + e.err.Error() +
		"; fix the file on the sidecar, or upgrade the gateway, then try again"
}

// parseReport reads the config file a sidecar reported on its handshake. It
// returns nil when there is nothing to keep: no report, or one this plane
// could not adopt, which is logged and then handled as no report (the 412,
// and the import of an older build).
func parseReport(sc *models.Sidecar, raw json.RawMessage) *daemon.Config {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	cfg, err := services.ParseSidecarConfiguration(raw)
	if err == nil && cfg.LoadFromDisk != nil {
		err = errors.New(`a config file cannot set "load_from_disk"`)
	}
	if err == nil && len(cfg.Listeners) == 0 {
		err = errors.New("the config file declares no listeners")
	}
	if err != nil {
		log.With("sidecar", sc.ID).Warnf("ignored the config file the sidecar reported, reason=%v", err)
		return nil
	}
	cfg.License = ""
	return &cfg
}

// Sidecar Configuration
//
//	@Summary		Sidecar Configuration
//	@Description	Authenticated with the hoop-sidecar-token or the hoop-sidecar-identity header, never both. Returns the configuration the sidecar must serve, carrying the organization's license in its "license" key, or only the load_from_disk flag and the license when the sidecar loads its configuration from disk. Unlike the handshake it records nothing, so a poll never overwrites what the sidecar last reported about itself.
//	@Tags			Sidecars
//	@Produce		json
//	@Param			hoop-sidecar-token			header		string	false	"The token returned when the sidecar was created. Omit it when sending hoop-sidecar-identity."
//	@Param			hoop-sidecar-identity		header		string	false	"A Kubernetes or Google service account JWT, raw, that a sidecar service account mapping allows. Omit it when sending hoop-sidecar-token."
//	@Param			hoop-sidecar-capabilities	header		string	false	"See the handshake."
//	@Success		200							{object}	map[string]interface{}
//	@Header			200							{string}	hoop-sidecar-license-managed	"Present when this gateway owns the licensing decision; see the handshake."
//	@Failure		401,403,422,500,503				{object}	openapi.HTTPError
//	@Router			/sidecars/configuration [get]
func Configuration(c *gin.Context) {
	sidecar := apiroutes.SidecarFromContext(c)
	if sidecar == nil {
		c.JSON(http.StatusUnauthorized, gin.H{"message": "access denied"})
		return
	}
	licenseData := orgLicense(c)
	if sidecar.Configuration.LoadFromDisk != nil && *sidecar.Configuration.LoadFromDisk {
		c.Header(licenseManagedHeader, "true")
		c.JSON(http.StatusOK, diskModeConfig{LoadFromDisk: true, License: string(licenseData)})
		return
	}
	served, err := serveDocument(sidecar, licenseData, daemon.Handshake{Version: derefOrEmpty(sidecar.ReportedVersion), Capabilities: daemon.ParseCapabilities(c.GetHeader(daemon.CapabilitiesHeader))})
	if err != nil {
		answerServeError(c, err)
		return
	}
	c.Header(licenseManagedHeader, "true")
	c.Data(http.StatusOK, jsonContentType, served.body)
}

// answerServeError answers a document the plane will not serve. A missing
// capability is 422, which a sidecar reports as a config it cannot build and
// survives by keeping its current rules; the refusal names the upgrade.
// Every listener held is 503: the sidecar boot retries it and a heartbeat
// keeps its document, while a document with no listener makes it exit.
func answerServeError(c *gin.Context, err error) {
	var missing services.ErrSidecarCapabilityMissing
	if errors.As(err, &missing) {
		c.JSON(http.StatusUnprocessableEntity, gin.H{"message": missing.Error()})
		return
	}
	var held services.ErrSidecarListenersHeld
	if errors.As(err, &held) {
		c.JSON(http.StatusServiceUnavailable, gin.H{"message": held.Error()})
		return
	}
	httputils.AbortWithErr(c, http.StatusInternalServerError, err, "failed composing the sidecar configuration")
}

// diskModeConfig is the whole answer a released sidecar receives: the
// instruction to run its own file, and the license to run it under. Nothing
// that could configure a lane, and no zero-valued config fields -- an answer
// naming a null listener list or an empty audit block would read as a
// configuration rather than an instruction.
type diskModeConfig struct {
	LoadFromDisk bool   `json:"load_from_disk"`
	License      string `json:"license,omitempty"`
}

func toResponse(s models.Sidecar) openapi.SidecarResponse {
	resp := openapi.SidecarResponse{
		ID:            s.ID,
		OrgID:         s.OrgID,
		Name:          s.Name,
		CreatedBy:     s.CreatedBy,
		CreatedAt:     s.CreatedAt,
		Configuration: daemon.Config(s.Configuration),
	}
	// A row written before this feature can carry one, and Put refuses it:
	// handing it back would 422 an admin for a field they never authored
	// and cannot see the purpose of. The license belongs to the
	// organization, so it is not part of this document in either direction.
	resp.Configuration.License = ""
	resp.LastSeenAt = s.LastSeenAt
	// Each stays empty when the column is NULL, so a sidecar that has never
	// handshaken, and one too old to report, both read as unknown. Rendering
	// a zero value as a real answer here would report convergence nobody
	// claimed.
	resp.Version = derefOrEmpty(s.ReportedVersion)
	resp.ServedRevision = derefOrEmpty(s.ServedRevision)
	resp.AppliedRevision = derefOrEmpty(s.AppliedRevision)
	resp.LastOutcome = derefOrEmpty(s.LastOutcome)
	resp.LastError = derefOrEmpty(s.LastError)
	resp.ConfigState = configState(s, time.Now().UTC())
	resp.Deprecations = configDeprecations(s.Configuration)
	resp.IdentityIssuer = derefOrEmpty(s.IdentityIssuer)
	resp.IdentitySubject = derefOrEmpty(s.IdentitySubject)
	resp.Capabilities = s.Capabilities
	resp.RequiredRules = fromRequiredRules(s.RequiredRules)
	resp.ServedListeners = s.ServedListeners
	// Lenient: the page shows what the file runs, and a strict decode would
	// hide the whole report over one key this gateway does not know.
	if s.ReportedConfiguration != nil {
		var reported daemon.Config
		if err := json.Unmarshal([]byte(*s.ReportedConfiguration), &reported); err == nil {
			reported.License = ""
			resp.ReportedConfiguration = &reported
			resp.ReportedConfigurationAt = s.ReportedConfigurationAt
		}
	}
	return resp
}

// configDeprecations names the deprecated spellings a stored document uses,
// through the daemon's own fold. A document the fold refuses, one written in
// both spellings, is not a list of accepted keys, so it lists nothing here:
// the write refuses such a document, and a row from before that check reads
// as refused through the sidecar's own report.
func configDeprecations(cfg models.SidecarConfiguration) []string {
	raw, err := json.Marshal(cfg)
	if err != nil {
		return nil
	}
	deps, err := daemon.Deprecations(raw)
	if err != nil {
		return nil
	}
	return deps
}

func derefOrEmpty(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
