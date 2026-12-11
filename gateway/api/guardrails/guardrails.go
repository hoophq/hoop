package apiguardrails

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/hoophq/hoop/common/featureflag"
	"github.com/hoophq/hoop/common/license"
	"github.com/hoophq/hoop/common/log"
	"github.com/hoophq/hoop/gateway/api/httputils"
	"github.com/hoophq/hoop/gateway/api/openapi"
	"github.com/hoophq/hoop/gateway/api/sidecarbind"
	"github.com/hoophq/hoop/gateway/models"
	"github.com/hoophq/hoop/gateway/services"
	"github.com/hoophq/hoop/gateway/storagev2"
	"gorm.io/gorm"
)

func getLicenseType(ctx *storagev2.Context) string {
	licenseType := license.OSSType
	if ctx.OrgLicenseData != nil && len(*ctx.OrgLicenseData) > 0 {
		var l license.License
		if err := json.Unmarshal(*ctx.OrgLicenseData, &l); err == nil {
			licenseType = l.Payload.Type
		}
	}
	return licenseType
}

func countRules(ruleMap map[string]any) int {
	if ruleMap == nil {
		return 0
	}
	rules, ok := ruleMap["rules"]
	if !ok {
		return 0
	}
	list, ok := rules.([]interface{})
	if !ok {
		return 0
	}
	return len(list)
}

// countedOSSRules counts the org's guardrail rules the OSS limit counts: not
// a rulepack's, not an unedited catalog default (the plane added it, not the
// admin), and not the rule exceptID.
func countedOSSRules(orgID, exceptID string) (int, error) {
	rules, err := models.ListGuardRailRules(orgID, models.GuardRailListOption{IncludeAllRulepackOwned: false})
	if err != nil {
		return 0, err
	}
	rules = slices.DeleteFunc(rules, func(r *models.GuardRailRules) bool {
		return r.ID == exceptID || services.IsUnchangedDefaultGuardrail(r)
	})
	return len(rules), nil
}

func validateOssRulesLimitations(req *openapi.GuardRailRuleRequest) error {
	if countRules(req.Input) > 1 {
		return fmt.Errorf("input rules are limited to 1 rule in OSS version")
	}
	if countRules(req.Output) > 1 {
		return fmt.Errorf("output rules are limited to 1 rule in OSS version")
	}
	return nil
}

// CreateGuardRailRules
//
//	@Summary		Create Guard Rail Rules
//	@Description	Create Guard Rail Rules
//	@Tags			Guard Rails
//	@Accept			json
//	@Produce		json
//	@Param			request		body		openapi.GuardRailRuleRequest	true	"The request body resource"
//	@Success		201			{object}	openapi.GuardRailRuleResponse
//	@Failure		400,409,500	{object}	openapi.HTTPError
//	@Router			/guardrails [post]
func Post(c *gin.Context) {
	ctx := storagev2.ParseContext(c)
	req := parseRequestPayload(c)
	if req == nil {
		return
	}

	if getLicenseType(ctx) == license.OSSType {
		counted, err := countedOSSRules(ctx.GetOrgID(), "")
		if err != nil {
			httputils.AbortWithErr(c, http.StatusInternalServerError, err, "failed listing guardrail rules: %v", err)
			return
		}
		if counted >= 1 {
			c.JSON(http.StatusForbidden, gin.H{"message": "guardrail rules are limited to 1 rule in OSS version"})
			return
		}
		if err := validateOssRulesLimitations(req); err != nil {
			c.JSON(http.StatusForbidden, gin.H{"message": err.Error()})
			return
		}
	}

	// Filter out empty connection IDs
	validConnectionIDs := filterEmptyIDs(req.ConnectionIDs)

	rule := &models.GuardRailRules{
		ID:          uuid.NewString(),
		OrgID:       ctx.GetOrgID(),
		Name:        req.Name,
		Description: req.Description,
		Input:       req.Input,
		Output:      req.Output,
		SidecarSpec: req.SidecarSpec,
		CreatedAt:   time.Now().UTC(),
		UpdatedAt:   time.Now().UTC(),
	}

	if sidecarbind.Refuse(c, ctx.GetOrgID(), sidecarbind.Request{
		Kind: services.SidecarRuleGuardrail, Name: req.Name, StoredName: "",
		Spec: req.SidecarSpec, Targets: req.SidecarTargets,
	}) {
		return
	}

	// One transaction: the rule, its attributes and its sidecar bindings. A
	// binding that fails after the rule row commits leaves the OLD bindings
	// serving the NEW spec, which is the pairing sidecarbind.Refuse rejects.
	var attrErr, bindErr error
	err := models.DB.Transaction(func(tx *gorm.DB) error {
		if err := models.UpsertGuardRailRuleWithConnectionsTx(tx, rule, validConnectionIDs, true); err != nil {
			return err
		}
		if attrErr = upsertGuardrailRuleAttributes(tx, ctx, rule.Name, req.Attributes); attrErr != nil {
			return attrErr
		}
		bindErr = sidecarbind.PersistTx(tx, ctx.GetOrgID(), services.SidecarRuleGuardrail, rule.Name, req.SidecarTargets)
		return bindErr
	})
	switch {
	case attrErr != nil:
		httputils.AbortWithErr(c, http.StatusInternalServerError, attrErr, "Failed upserting guard rail rule attributes: %v", attrErr)
		return
	case bindErr != nil:
		httputils.AbortWithErr(c, http.StatusInternalServerError, bindErr, "Failed binding the rule to its sidecars: %v", bindErr)
		return
	}
	switch err {
	case models.ErrAlreadyExists:
		c.JSON(http.StatusConflict, gin.H{"message": err.Error()})
		return
	case nil:
		targets, loadErr := sidecarbind.Load(models.DB, ctx.GetOrgID(), services.SidecarRuleGuardrail, rule.Name)
		if loadErr != nil {
			httputils.AbortWithErr(c, http.StatusInternalServerError, loadErr, "the rule was saved, but reading its sidecar targets failed: %v", loadErr)
			return
		}
		c.JSON(http.StatusCreated, &openapi.GuardRailRuleResponse{
			ID:             rule.ID,
			Name:           rule.Name,
			Description:    rule.Description,
			Input:          rule.Input,
			Output:         rule.Output,
			ConnectionIDs:  rule.ConnectionIDs,
			Attributes:     req.Attributes,
			SidecarSpec:    req.SidecarSpec,
			CatalogDefault: services.IsUnchangedDefaultGuardrail(rule),
			SidecarTargets: targets,
			CreatedAt:      rule.CreatedAt,
			UpdatedAt:      rule.UpdatedAt,
		})
	default:
		httputils.AbortWithErr(c, http.StatusInternalServerError, err, "Failed creating guard rail rule: %v", err)
	}
}

// UpdateGuardRailRules
//
//	@Summary		Update Guard Rail Rules
//	@Description	Update Guard Rail Rules
//	@Tags			Guard Rails
//	@Accept			json
//	@Produce		json
//	@Param			request	body		openapi.GuardRailRuleRequest	true	"The request body resource"
//	@Success		200		{object}	openapi.GuardRailRuleResponse
//	@Failure		400,500	{object}	openapi.HTTPError
//	@Router			/guardrails/{id} [put]
func Put(c *gin.Context) {
	ctx := storagev2.ParseContext(c)
	req := parseRequestPayload(c)
	if req == nil {
		return
	}

	ruleID := c.Param("id")
	existing, err := models.GetGuardRailRules(ctx.GetOrgID(), ruleID)
	switch err {
	case models.ErrNotFound:
		c.JSON(http.StatusNotFound, gin.H{"message": "resource not found"})
		return
	case nil:
		if existing.ManagedBy != nil {
			c.JSON(http.StatusBadRequest, gin.H{"message": "this rule is managed by Hoop and cannot be modified directly"})
			return
		}
		if featureflag.IsEnabled(ctx.GetOrgID(), services.RulepackFlagName) && existing.RulepackID.Valid {
			c.JSON(http.StatusBadRequest, gin.H{"message": "this rule is owned by a rulepack and cannot be modified directly"})
			return
		}
	default:
		httputils.AbortWithErr(c, http.StatusInternalServerError, err, "failed fetching guardrail rule: %v", err)
		return
	}

	if getLicenseType(ctx) == license.OSSType {
		if err := validateOssRulesLimitations(req); err != nil {
			c.JSON(http.StatusForbidden, gin.H{"message": err.Error()})
			return
		}
	}

	// Filter out empty connection IDs
	validConnectionIDs := filterEmptyIDs(req.ConnectionIDs)

	// The sidecar block this write leaves on the rule, which is what the gate
	// checks and what the row stores. A request that says nothing about it
	// keeps the stored one rather than clearing it, so an edit to the
	// description or the connections does not silently disarm a bound rule.
	bind := sidecarbind.Request{
		Kind: services.SidecarRuleGuardrail, Name: req.Name, StoredName: existing.Name,
		Spec: req.SidecarSpec, StoredSpec: existing.SidecarSpec, Targets: req.SidecarTargets,
	}
	if sidecarbind.Refuse(c, ctx.GetOrgID(), bind) {
		return
	}

	// An edit that turns an uncounted default into the admin's own rule must
	// fit the limit, as a new rule must.
	if getLicenseType(ctx) == license.OSSType && services.IsUnchangedDefaultGuardrail(existing) &&
		!services.IsUnchangedDefaultGuardrail(&models.GuardRailRules{
			Name: req.Name, SidecarSpec: bind.EffectiveSpec(), Input: req.Input, Output: req.Output,
		}) {
		counted, err := countedOSSRules(ctx.GetOrgID(), existing.ID)
		if err != nil {
			httputils.AbortWithErr(c, http.StatusInternalServerError, err, "failed listing guardrail rules: %v", err)
			return
		}
		if counted >= 1 {
			c.JSON(http.StatusForbidden, gin.H{"message": "guardrail rules are limited to 1 rule in OSS version"})
			return
		}
	}

	rule := &models.GuardRailRules{
		OrgID:       ctx.GetOrgID(),
		ID:          ruleID,
		Name:        req.Name,
		Description: req.Description,
		Input:       req.Input,
		Output:      req.Output,
		SidecarSpec: bind.EffectiveSpec(),
		RulepackID:  existing.RulepackID,
		UpdatedAt:   time.Now().UTC(),
	}

	// Update the guardrail, its connections, its attributes and its sidecar
	// bindings in a single transaction.
	var attrErr, bindErr error
	err = models.DB.Transaction(func(tx *gorm.DB) error {
		if err := models.UpsertGuardRailRuleWithConnectionsTx(tx, rule, validConnectionIDs, false); err != nil {
			return err
		}
		if attrErr = upsertGuardrailRuleAttributes(tx, ctx, rule.Name, req.Attributes); attrErr != nil {
			return attrErr
		}
		bindErr = sidecarbind.PersistTx(tx, ctx.GetOrgID(), services.SidecarRuleGuardrail, rule.Name, req.SidecarTargets)
		return bindErr
	})
	switch {
	case attrErr != nil:
		httputils.AbortWithErr(c, http.StatusInternalServerError, attrErr, "Failed upserting guard rail rule attributes: %v", attrErr)
		return
	case bindErr != nil:
		httputils.AbortWithErr(c, http.StatusInternalServerError, bindErr, "Failed binding the rule to its sidecars: %v", bindErr)
		return
	}
	switch err {
	case models.ErrNotFound:
		c.JSON(http.StatusNotFound, gin.H{"message": err.Error()})
		return
	case nil:
		targets, loadErr := sidecarbind.Load(models.DB, ctx.GetOrgID(), services.SidecarRuleGuardrail, rule.Name)
		if loadErr != nil {
			httputils.AbortWithErr(c, http.StatusInternalServerError, loadErr, "the rule was saved, but reading its sidecar targets failed: %v", loadErr)
			return
		}
		c.JSON(http.StatusOK, &openapi.GuardRailRuleResponse{
			ID:             rule.ID,
			Name:           rule.Name,
			Description:    rule.Description,
			Input:          rule.Input,
			Output:         rule.Output,
			ConnectionIDs:  rule.ConnectionIDs,
			Attributes:     req.Attributes,
			SidecarSpec:    rule.SidecarSpec,
			CatalogDefault: services.IsUnchangedDefaultGuardrail(rule),
			SidecarTargets: targets,
			CreatedAt:      rule.CreatedAt,
			UpdatedAt:      rule.UpdatedAt,
		})
	default:
		httputils.AbortWithErr(c, http.StatusInternalServerError, err, "Failed updating guard rail rule: %v", err)
	}
}

// ListGuardRailRules
//
//	@Summary		List Guard Rail Rules
//	@Description	List Guard Rail Rules
//	@Tags			Guard Rails
//	@Accept			json
//	@Produce		json
//	@Success		200	{array}		openapi.GuardRailRuleResponse
//	@Failure		500	{object}	openapi.HTTPError
//	@Router			/guardrails [get]
func List(c *gin.Context) {
	ctx := storagev2.ParseContext(c)
	ruleList, err := models.ListGuardRailRules(ctx.GetOrgID())
	if err != nil {
		httputils.AbortWithErr(c, http.StatusInternalServerError, err, "failed listing guard rail rules: %v", err)
		return
	}
	// The web app reads the sidecar block and the targets to show which
	// traffic the rule protects.
	targets, err := sidecarbind.LoadAll(models.DB, ctx.GetOrgID(), services.SidecarRuleGuardrail)
	if err != nil {
		httputils.AbortWithErr(c, http.StatusInternalServerError, err, "failed reading the sidecar targets of the rules: %v", err)
		return
	}

	rules := []openapi.GuardRailRuleResponse{}
	for _, rule := range ruleList {
		rules = append(rules, openapi.GuardRailRuleResponse{
			ID:             rule.ID,
			Name:           rule.Name,
			Description:    rule.Description,
			ManagedBy:      rule.ManagedBy,
			Input:          rule.Input,
			Output:         rule.Output,
			ConnectionIDs:  rule.ConnectionIDs,
			Attributes:     rule.Attributes,
			SidecarSpec:    rule.SidecarSpec,
			CatalogDefault: services.IsUnchangedDefaultGuardrail(rule),
			SidecarTargets: targets[rule.Name],
			CreatedAt:      rule.CreatedAt,
			UpdatedAt:      rule.UpdatedAt,
		})
	}
	c.JSON(http.StatusOK, rules)
}

// GetGuardRailRules
//
//	@Summary		Get Guard Rail Rules
//	@Description	Get Guard Rail Rules
//	@Tags			Guard Rails
//	@Accept			json
//	@Produce		json
//	@Param			id			path		string	true	"The unique identifier of the resource"
//	@Success		200			{object}	openapi.GuardRailRuleResponse
//	@Failure		400,404,500	{object}	openapi.HTTPError
//	@Router			/guardrails/{id} [get]
func Get(c *gin.Context) {
	ctx := storagev2.ParseContext(c)
	rule, err := models.GetGuardRailRules(ctx.GetOrgID(), c.Param("id"))
	switch err {
	case models.ErrNotFound:
		c.JSON(http.StatusNotFound, gin.H{"message": "resource not found"})
	case nil:
		// Read back on the single-rule route, which is what the edit form
		// loads. Without it the form opens empty and the next save unbinds
		// the rule from every sidecar it reached, so a failed read answers
		// 500 rather than a rule bound nowhere.
		targets, loadErr := sidecarbind.Load(models.DB, ctx.GetOrgID(), services.SidecarRuleGuardrail, rule.Name)
		if loadErr != nil {
			httputils.AbortWithErr(c, http.StatusInternalServerError, loadErr, "failed reading the sidecar targets of the rule")
			return
		}
		c.JSON(http.StatusOK, &openapi.GuardRailRuleResponse{
			ID:             rule.ID,
			Name:           rule.Name,
			Description:    rule.Description,
			ManagedBy:      rule.ManagedBy,
			Input:          rule.Input,
			Output:         rule.Output,
			ConnectionIDs:  rule.ConnectionIDs,
			Attributes:     rule.Attributes,
			SidecarSpec:    rule.SidecarSpec,
			CatalogDefault: services.IsUnchangedDefaultGuardrail(rule),
			SidecarTargets: targets,
			CreatedAt:      rule.CreatedAt,
			UpdatedAt:      rule.UpdatedAt,
		})
	default:
		httputils.AbortWithErr(c, http.StatusInternalServerError, err, "failed listing guard rail rules: %v", err)
	}
}

// DeleteRule
//
//	@Summary		Delete a Rule
//	@Description	Delete a Guard Rail Rule resource.
//	@Tags			Guard Rails
//	@Produce		json
//	@Param			id	path	string	true	"The unique identifier of the resource"
//	@Success		204
//	@Failure		404,500	{object}	openapi.HTTPError
//	@Router			/guardrails/{id} [delete]
func Delete(c *gin.Context) {
	ctx := storagev2.ParseContext(c)
	ruleID := c.Param("id")

	existing, gerr := models.GetGuardRailRules(ctx.GetOrgID(), ruleID)
	switch gerr {
	case models.ErrNotFound:
		c.JSON(http.StatusNotFound, gin.H{"message": "resource not found"})
		return
	case nil:
		if existing.ManagedBy != nil {
			c.JSON(http.StatusBadRequest, gin.H{"message": "this rule is managed by Hoop and cannot be deleted directly"})
			return
		}
		if featureflag.IsEnabled(ctx.GetOrgID(), services.RulepackFlagName) && existing.RulepackID.Valid {
			c.JSON(http.StatusBadRequest, gin.H{"message": "this rule is owned by a rulepack and cannot be deleted directly"})
			return
		}
	default:
		httputils.AbortWithErr(c, http.StatusInternalServerError, gerr, "failed fetching guardrail rule: %v", gerr)
		return
	}

	err := models.DeleteGuardRailRules(ctx.GetOrgID(), ruleID)
	switch err {
	case models.ErrNotFound:
		c.JSON(http.StatusNotFound, gin.H{"message": "resource not found"})
	case nil:
		c.Writer.WriteHeader(http.StatusNoContent)
	default:
		httputils.AbortWithErr(c, http.StatusInternalServerError, err, "failed removing guard rail rules: %v", err)
	}
}

func parseRequestPayload(c *gin.Context) *openapi.GuardRailRuleRequest {
	req := openapi.GuardRailRuleRequest{}
	if err := c.ShouldBindJSON(&req); err != nil {
		log.Errorf("failed parsing request payload, err=%v", err)
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return nil
	}
	return &req
}

// Helper to filter out empty connection IDs
func filterEmptyIDs(ids []string) []string {
	result := make([]string, 0, len(ids))
	for _, id := range ids {
		if id != "" {
			result = append(result, id)
		}
	}
	return result
}

func upsertGuardrailRuleAttributes(db *gorm.DB, ctx *storagev2.Context, ruleName string, attributeNames []string) error {
	orgID := uuid.MustParse(ctx.GetOrgID())
	return models.UpsertGuardrailRuleAttributes(db, orgID, ruleName, attributeNames)
}
