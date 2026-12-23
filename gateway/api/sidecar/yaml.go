package apisidecar

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/hoophq/hoop/common/featureflag"
	"github.com/hoophq/hoop/gateway/analytics"
	"github.com/hoophq/hoop/gateway/api/httputils"
	"github.com/hoophq/hoop/gateway/api/openapi"
	"github.com/hoophq/hoop/gateway/models"
	"github.com/hoophq/hoop/gateway/services"
	"github.com/hoophq/hoop/gateway/storagev2"
	sidecaryaml "github.com/hoophq/hoop/sidecar/config/yaml"
	"github.com/hoophq/hoop/sidecar/daemon"
	"gopkg.in/yaml.v3"
	"gorm.io/gorm"
)

// The YAML editor's routes: a sidecar Hoop manages, read and written as YAML.
//
// The text is never stored. GET renders the stored document with the
// sidecar's own renderer; the check and the save convert the text with
// yaml.ToJSON, which checks nothing, and hand the JSON to the write a PUT of
// /sidecars/:nameOrID runs (replaceConfiguration). Never LoadYAMLBytes or
// daemon.Validate: both read the TLS files a config names, which live on the
// sidecar's host, not here.

// maxYAMLText is the largest text the editor's routes read: 1 MiB.
const maxYAMLText = 1 << 20

// maxYAMLBody bounds the request that carries the text. JSON escapes a
// control byte as six, so a text at the limit can arrive six times larger.
const maxYAMLBody = 6*maxYAMLText + 4096

const yamlTooLarge = "the YAML is larger than 1 MiB"

// errSidecarFileOwned refuses the editor for a sidecar that runs its own
// config file: Hoop holds no document for it to edit.
var errSidecarFileOwned = errors.New("this sidecar runs its own config file; the YAML editor edits a sidecar Hoop manages")

// errCheckOnly rolls the check's transaction back once every check passed.
var errCheckOnly = errors.New("check only: nothing is stored")

// errRevisionChanged refuses a save made against a document that another
// write replaced since the editor loaded it.
type errRevisionChanged struct{ current string }

func (e errRevisionChanged) Error() string {
	return "the configuration changed since it was loaded; load it again and apply the change to it"
}

// documentRevision names the document Hoop stores for a sidecar, as the
// editor loaded it. Not the served revision: that one hashes the composed
// document, which also moves when a bound rule changes, and a rule edit
// elsewhere must not refuse the admin's save.
func documentRevision(cfg models.SidecarConfiguration) (string, error) {
	raw, err := json.Marshal(cfg)
	if err != nil {
		return "", err
	}
	return configRevision(raw), nil
}

// renderDocument is the stored document as YAML, with its revision. The
// revision names the document as stored.
func renderDocument(cfg models.SidecarConfiguration) (openapi.SidecarYAMLResponse, error) {
	doc := daemon.Config(cfg)
	// A row written before the license moved to the organization can carry
	// one, and a save refuses it: shown, it would refuse the admin's
	// unchanged text for a line they never wrote. toResponse drops it too.
	doc.License = ""
	text, err := sidecaryaml.Render(&doc, sidecaryaml.RenderOptions{})
	if err != nil {
		return openapi.SidecarYAMLResponse{}, err
	}
	revision, err := documentRevision(cfg)
	if err != nil {
		return openapi.SidecarYAMLResponse{}, err
	}
	return openapi.SidecarYAMLResponse{YAML: string(text), Revision: revision}, nil
}

// yamlEditorOff answers 412 while the organization has the editor off.
func yamlEditorOff(c *gin.Context, orgID string) bool {
	if featureflag.IsEnabled(orgID, featureflag.FlagSidecarConfigEditor) {
		return false
	}
	c.JSON(http.StatusPreconditionFailed, gin.H{"message": "the YAML editor is off for this organization (" +
		featureflag.FlagSidecarConfigEditor + ")"})
	return true
}

// LimitYAMLBody refuses, before a later middleware reads the body, a request
// whose text is larger than the editor's routes read (413) and a body that is
// not the request's JSON (400): the audit middleware stores the body it
// reads, and keeps a body it cannot decode as it came, a license in it
// included. It reads the body itself, up to maxYAMLBody, and hands it on
// unchanged; an empty body is left to the handler's bind to refuse.
func LimitYAMLBody(c *gin.Context) {
	if c.Request.ContentLength > maxYAMLBody {
		c.AbortWithStatusJSON(http.StatusRequestEntityTooLarge, gin.H{"message": yamlTooLarge})
		return
	}
	if c.Request.Body == nil {
		c.Next()
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, maxYAMLBody))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			c.AbortWithStatusJSON(http.StatusRequestEntityTooLarge, gin.H{"message": yamlTooLarge})
			return
		}
		c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	var probe struct {
		YAML string `json:"yaml"`
	}
	if len(bytes.TrimSpace(body)) > 0 {
		// Decoded as the audit decodes it too (audit.LogFromMiddleware): a
		// body the request reads can still fail there, a number out of range
		// for one.
		var audited map[string]any
		err := json.Unmarshal(body, &audited)
		if err == nil {
			err = json.Unmarshal(body, &probe)
		}
		if err != nil {
			c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"message": "the request body does not decode: " + err.Error()})
			return
		}
		// PostgreSQL stores no NUL in JSON, so the audit row of such a body
		// is lost. The text is the exception: the audit stores it through
		// its redactor, which replaces a text that does not parse, and the
		// handler answers a NUL in it as a problem. Both read the key in any
		// case.
		for k := range audited {
			if strings.EqualFold(k, "yaml") {
				delete(audited, k)
			}
		}
		if holdsNUL(audited) {
			c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"message": "the request body holds a NUL character outside the YAML text"})
			return
		}
	}
	if len(probe.YAML) > maxYAMLText {
		c.AbortWithStatusJSON(http.StatusRequestEntityTooLarge, gin.H{"message": yamlTooLarge})
		return
	}
	c.Request.Body = io.NopCloser(bytes.NewReader(body))
	c.Next()
}

// bindYAML reads a request that carries a text, refusing a text over
// maxYAMLText with 413 before anything reads it.
func bindYAML(c *gin.Context, req any, text func() string) bool {
	if c.Request.ContentLength > maxYAMLBody {
		c.JSON(http.StatusRequestEntityTooLarge, gin.H{"message": yamlTooLarge})
		return false
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxYAMLBody)
	if err := c.ShouldBindJSON(req); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			c.JSON(http.StatusRequestEntityTooLarge, gin.H{"message": yamlTooLarge})
			return false
		}
		if errors.Is(err, io.EOF) {
			err = errors.New("the request has no body")
		}
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return false
	}
	if len(text()) > maxYAMLText {
		c.JSON(http.StatusRequestEntityTooLarge, gin.H{"message": yamlTooLarge})
		return false
	}
	return true
}

// errMoreThanOneDocument refuses a text with a second YAML document:
// yaml.ToJSON reads the first one only, so a save would drop the others.
var errMoreThanOneDocument = errors.New(`the text holds more than one YAML document (a "---" line starts each one); ` +
	`Hoop keeps one configuration, so keep only the first document`)

// errNULCharacter refuses a NUL character an escape puts in the
// configuration: PostgreSQL does not store one in JSON, so the check and the
// save would answer 500. A NUL byte in the text itself does not parse.
var errNULCharacter = errors.New(`the text holds a NUL character (an escape such as "\0" or "\u0000"); Hoop cannot store it, so remove it`)

// decodeYAML converts the editor's text into the document a PUT decodes.
func decodeYAML(text string) (daemon.Config, error) {
	raw, err := sidecaryaml.ToJSON([]byte(text))
	if err != nil {
		return daemon.Config{}, err
	}
	if err := oneDocument(text); err != nil {
		return daemon.Config{}, err
	}
	var decoded any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return daemon.Config{}, err
	}
	if holdsNUL(decoded) {
		return daemon.Config{}, errNULCharacter
	}
	return decodeDocument(raw)
}

// holdsNUL reports whether a decoded JSON value holds a NUL in a key or a
// string.
func holdsNUL(v any) bool {
	switch v := v.(type) {
	case string:
		return strings.IndexByte(v, 0) >= 0
	case map[string]any:
		for k, item := range v {
			if strings.IndexByte(k, 0) >= 0 || holdsNUL(item) {
				return true
			}
		}
	case []any:
		for _, item := range v {
			if holdsNUL(item) {
				return true
			}
		}
	}
	return false
}

// oneDocument refuses a text that holds a document after the first one, or
// a later document that does not parse. An empty document (a "---" at the
// end of the text) holds nothing to drop.
func oneDocument(text string) error {
	dec := yaml.NewDecoder(strings.NewReader(text))
	for n := 0; ; n++ {
		var doc yaml.Node
		err := dec.Decode(&doc)
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("parse yaml: %w", err)
		}
		if n > 0 && !emptyDocument(&doc) {
			return errMoreThanOneDocument
		}
	}
}

func emptyDocument(doc *yaml.Node) bool {
	if len(doc.Content) == 0 {
		return true
	}
	if len(doc.Content) > 1 {
		return false
	}
	v := doc.Content[0]
	return v.Kind == yaml.ScalarNode && v.Tag == "!!null" && v.Value == "" && v.Anchor == ""
}

// fileOwnedGuard refuses the write for a sidecar its own file runs.
func fileOwnedGuard(current *models.Sidecar) error {
	if usesConfigFile(current.Configuration) {
		return errSidecarFileOwned
	}
	return nil
}

// Get Sidecar Configuration as YAML
//
//	@Summary		Get Sidecar Configuration as YAML
//	@Description	The configuration Hoop stores for a sidecar it manages, written as YAML by the sidecar's renderer, and the revision a save must name. Hoop keeps the configuration as data, so the text has no comments and no anchors. The rules Hoop binds to the listeners are not in it: GET /sidecars/{nameOrID} lists them in bound_rules. Answers 422 for a sidecar that runs its own config file, and 412 while experimental.sidecar_config_editor is off.
//	@Tags			Sidecars
//	@Produce		json
//	@Param			nameOrID			path		string	true	"Name or UUID of the sidecar"
//	@Success		200					{object}	openapi.SidecarYAMLResponse
//	@Failure		403,404,412,422,500	{object}	openapi.HTTPError
//	@Router			/sidecars/{nameOrID}/configuration/yaml [get]
func GetYAML(c *gin.Context) {
	ctx := storagev2.ParseContext(c)
	if yamlEditorOff(c, ctx.OrgID) {
		return
	}
	item, err := models.GetSidecarByNameOrID(models.DB, ctx.OrgID, c.Param("nameOrID"))
	if err != nil {
		if errors.Is(err, models.ErrNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"message": "sidecar not found"})
			return
		}
		httputils.AbortWithErr(c, http.StatusInternalServerError, err, "failed fetching sidecar")
		return
	}
	if usesConfigFile(item.Configuration) {
		c.JSON(http.StatusUnprocessableEntity, gin.H{"message": errSidecarFileOwned.Error()})
		return
	}
	resp, err := renderDocument(item.Configuration)
	if err != nil {
		httputils.AbortWithErr(c, http.StatusInternalServerError, err, "failed rendering the configuration as YAML")
		return
	}
	c.JSON(http.StatusOK, resp)
}

// checkYAML runs the save of text in a transaction it always rolls back, and
// answers the problems a save would be refused for: none when it passes. An
// error is a check that could not run.
func checkYAML(db *gorm.DB, orgID, nameOrID, text string) ([]string, error) {
	cfg, err := decodeYAML(text)
	if err != nil {
		return []string{err.Error()}, nil
	}
	licenseData, err := models.GetOrgLicenseData(db, orgID)
	if err != nil {
		return nil, fmt.Errorf("failed reading the organization license: %w", err)
	}
	err = db.Transaction(func(tx *gorm.DB) error {
		if _, err := replaceConfiguration(tx, orgID, nameOrID, cfg, licenseData,
			replaceOptions{guard: fileOwnedGuard, laneMasks: true, boundLimits: true}); err != nil {
			return err
		}
		return errCheckOnly
	})
	switch {
	case errors.Is(err, errCheckOnly):
		return []string{}, nil
	case errors.Is(err, errSidecarFileOwned):
		return []string{err.Error()}, nil
	}
	refusal := sidecarWriteRefusal(err)
	switch {
	case refusal.status == http.StatusNotFound:
		return nil, models.ErrNotFound
	case refusal.status >= http.StatusInternalServerError:
		return nil, err
	}
	return editorProblems(err, refusal), nil
}

// editorProblems is a refusal the admin can fix, as the editor lists it: one
// entry per problem, so each finds its own line.
func editorProblems(err error, refusal writeRefusal) []string {
	if len(refusal.problems) > 0 {
		return refusal.problems
	}
	var broken services.ErrSidecarBindingBroken
	if errors.As(err, &broken) && len(broken.Problems) > 0 {
		return broken.Problems
	}
	return []string{refusal.message}
}

// Check Sidecar Configuration as YAML
//
//	@Summary		Check Sidecar Configuration as YAML
//	@Description	Run the checks a save of this YAML runs, the default bindings and the composition with the bound rules included, and store nothing. Answers 200 with each problem a save would be refused for, an empty list when there is none. The sidecar's own validation of host files (TLS keypairs) runs only on the sidecar. A text over 1 MiB is refused with 413 and not checked. Not audited: it stores nothing and runs after each pause in typing.
//	@Tags			Sidecars
//	@Accept			json
//	@Produce		json
//	@Param			nameOrID				path		string							true	"Name or UUID of the sidecar"
//	@Param			request					body		openapi.SidecarYAMLCheckRequest	true	"The request body resource"
//	@Success		200						{object}	openapi.SidecarYAMLCheckResponse
//	@Failure		400,403,404,412,413,500	{object}	openapi.HTTPError
//	@Router			/sidecars/{nameOrID}/configuration/check [post]
func CheckYAML(c *gin.Context) {
	ctx := storagev2.ParseContext(c)
	if yamlEditorOff(c, ctx.OrgID) {
		return
	}
	var req openapi.SidecarYAMLCheckRequest
	if !bindYAML(c, &req, func() string { return req.YAML }) {
		return
	}
	problems, err := checkYAML(models.DB, ctx.OrgID, c.Param("nameOrID"), req.YAML)
	if err != nil {
		if errors.Is(err, models.ErrNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"message": "sidecar not found"})
			return
		}
		httputils.AbortWithErr(c, http.StatusInternalServerError, err, "failed checking the configuration")
		return
	}
	c.JSON(http.StatusOK, openapi.SidecarYAMLCheckResponse{Problems: problems})
}

// Update Sidecar Configuration as YAML
//
//	@Summary		Update Sidecar Configuration as YAML
//	@Description	Replace the configuration of a sidecar Hoop manages with this YAML, through the checks and the default bindings of PUT /sidecars/{nameOrID}. Top-level keys that start with "x-" are dropped and anchors are resolved, as the sidecar does with its file; nothing of the text is kept but the configuration. A text with more than one YAML document is refused. Answers 409 with the stored revision when the configuration changed since the revision sent, 422 when a check refuses it, 413 for a text over 1 MiB, and 412 while experimental.sidecar_config_editor is off. Answers the stored configuration as YAML, with its new revision.
//	@Tags			Sidecars
//	@Accept			json
//	@Produce		json
//	@Param			nameOrID				path		string						true	"Name or UUID of the sidecar"
//	@Param			request					body		openapi.SidecarYAMLRequest	true	"The request body resource"
//	@Success		200						{object}	openapi.SidecarYAMLResponse
//	@Failure		400,403,404,412,413,500	{object}	openapi.HTTPError
//	@Failure		409						{object}	openapi.SidecarYAMLConflict
//	@Failure		422						{object}	openapi.SidecarConfigError
//	@Router			/sidecars/{nameOrID}/configuration/yaml [put]
func PutYAML(c *gin.Context) {
	ctx := storagev2.ParseContext(c)
	if yamlEditorOff(c, ctx.OrgID) {
		return
	}
	var req openapi.SidecarYAMLRequest
	if !bindYAML(c, &req, func() string { return req.YAML }) {
		return
	}
	cfg, err := decodeYAML(req.YAML)
	if err != nil {
		c.JSON(http.StatusUnprocessableEntity, openapi.SidecarConfigError{Message: err.Error(), Problems: []string{err.Error()}})
		return
	}
	licenseData, err := models.GetOrgLicenseData(models.DB, ctx.OrgID)
	if err != nil {
		httputils.AbortWithErr(c, http.StatusInternalServerError, err, "failed reading the organization license")
		return
	}
	// Under the row lock: a form save between the check and the write is
	// seen, not overwritten.
	guard := func(current *models.Sidecar) error {
		if err := fileOwnedGuard(current); err != nil {
			return err
		}
		revision, err := documentRevision(current.Configuration)
		if err != nil {
			return err
		}
		if revision != req.Revision {
			return errRevisionChanged{current: revision}
		}
		return nil
	}
	item, err := replaceConfiguration(models.DB, ctx.OrgID, c.Param("nameOrID"), cfg, licenseData,
		replaceOptions{guard: guard, laneMasks: true, boundLimits: true})
	var changed errRevisionChanged
	switch {
	case errors.As(err, &changed):
		c.JSON(http.StatusConflict, openapi.SidecarYAMLConflict{Message: changed.Error(), Revision: changed.current})
		return
	case errors.Is(err, errSidecarFileOwned):
		c.JSON(http.StatusUnprocessableEntity, openapi.SidecarConfigError{Message: err.Error(), Problems: []string{err.Error()}})
		return
	case err != nil:
		refusal := sidecarWriteRefusal(err)
		if refusal.status == http.StatusNotFound || refusal.status >= http.StatusInternalServerError {
			answerSidecarWrite(c, err)
			return
		}
		// Every refusal the admin can fix is a problem the editor shows, as
		// the check lists it. 409 stays the revision's alone.
		c.JSON(http.StatusUnprocessableEntity, openapi.SidecarConfigError{Message: refusal.message, Problems: editorProblems(err, refusal)})
		return
	}
	trackYAMLSaved(ctx, item)
	resp, err := renderDocument(item.Configuration)
	if err != nil {
		httputils.AbortWithErr(c, http.StatusInternalServerError, err, "failed rendering the configuration as YAML")
		return
	}
	c.JSON(http.StatusOK, resp)
}

// trackYAMLSaved counts a stored save from the editor, after the store:
// TrackRequest on the route runs before the handler and counts refused
// saves too. by_creator tells an admin who created the sidecar from one who
// did not, the stand-in for someone outside the team that set it up.
func trackYAMLSaved(ctx *storagev2.Context, item *models.Sidecar) {
	trackClient := analytics.New()
	defer trackClient.Close()
	trackClient.Track(ctx.UserID, analytics.EventSidecarYAMLSaved, yamlSavedProps(ctx, item))
}

// yamlSavedProps are EventSidecarYAMLSaved's properties.
func yamlSavedProps(ctx *storagev2.Context, item *models.Sidecar) map[string]any {
	return map[string]any{
		"org-id":     ctx.OrgID,
		"sidecar-id": item.ID,
		"by_creator": ctx.UserEmail != "" && item.CreatedBy == ctx.UserEmail,
	}
}
