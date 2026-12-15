package apisidecar

import (
	"bytes"
	"github.com/hoophq/hoop/common/featureflag"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	apidatamasking "github.com/hoophq/hoop/gateway/api/datamasking"
	"github.com/hoophq/hoop/gateway/models"
	"github.com/hoophq/hoop/gateway/services"
	"github.com/hoophq/hoop/gateway/storagev2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// DES-268: a new listener gets its protocol's default mask rule from the
// catalog (sidecar/masking/templates.json), once, and removing it sticks.

const (
	maskDefault = "hoop-default"
)

const sshLane = `{"name":"jump","protocol":"ssh","listen":":2222",
	"ssh":{"host_key":"/etc/test","trusted_ca":"/etc/trusted_ca","destinations_allowed":["10.30.10.0/24:1234"],
	"identity":{"subject":"key_id","groups":"principals"}}}`

func maskTargets(t *testing.T, rule string) []string {
	t.Helper()
	targets, err := models.ListDataMaskingRuleTargets(models.DB, uuid.MustParse(switchOrgID), rule)
	require.NoError(t, err)
	var out []string
	for _, tg := range targets {
		out = append(out, tg.ListenerName)
	}
	return out
}

func TestANewListenerGetsTheMaskDefault(t *testing.T) {
	startSwitchDB(t)
	sc := newSidecar(t, "maskdefaults")

	w, _ := callAdmin(t, Put, http.MethodPut, sc.ID, `{"listeners":[{"name":"appdb","protocol":"postgres","listen":"127.0.0.1:15432","upstream":"db:5432"}]}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, []string{"appdb"}, maskTargets(t, maskDefault))

	rule, err := models.ListDataMaskingRules(switchOrgID)
	require.NoError(t, err)
	require.Len(t, rule, 1)
	assert.JSONEq(t, `{"rules":[{"name":"hoop-default","entities":["EMAIL_ADDRESS","PHONE_NUMBER","CREDIT_CARD","IBAN_CODE","AWS_ACCESS_KEY","JWT","PRIVATE_KEY"],"strategy":"redact"}]}`,
		string(rule[0].SidecarSpec))

	// The admin removes it.
	require.NoError(t, models.SetDataMaskingRuleListeners(models.DB, uuid.MustParse(switchOrgID), maskDefault, nil))

	// A later write that adds a grpc lane leaves appdb alone, and grpc has no
	// default: it masks only through a descriptor set.
	w, _ = callAdmin(t, Put, http.MethodPut, sc.ID, `{"listeners":[
		{"name":"appdb","protocol":"postgres","listen":"127.0.0.1:15432","upstream":"db:5432"},
		{"name":"api","protocol":"grpc","listen":"127.0.0.1:18443","upstream":"api:50051"}]}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Empty(t, maskTargets(t, maskDefault), "a removed default must not come back")
}

// SSH masking refuses uploads and large transfers, so it is opt-in.
func TestAnSSHListenerGetsNoMaskDefault(t *testing.T) {
	startSwitchDB(t)
	sc := newSidecar(t, "maskssh")

	w, _ := callAdmin(t, Put, http.MethodPut, sc.ID, `{"listeners":[`+sshLane+`]}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Empty(t, maskTargets(t, maskDefault))
}

// Each listener of a free sidecar gets the guardrail default or not by the
// guardrail cap, and the mask default or not by the mask cap. The first
// listener gets both.
func TestTheFreeTierGetsOneMaskDefaultPerSidecar(t *testing.T) {
	startSwitchDB(t)
	sc := newSidecar(t, "maskfree")

	w, _ := callAdmin(t, Put, http.MethodPut, sc.ID, `{"listeners":[
		{"name":"a","protocol":"postgres","listen":"127.0.0.1:15432","upstream":"db:5432"},
		{"name":"b","protocol":"postgres","listen":"127.0.0.1:15433","upstream":"db2:5432"}]}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, []string{"a"}, maskTargets(t, maskDefault), "one mask rule is the free cap")
	assert.Equal(t, []string{"a"}, guardrailTargets(t, pgDefault))
}

func TestALaneThatOptsOutOfMaskingGetsNoDefault(t *testing.T) {
	startSwitchDB(t)
	sc := newSidecar(t, "maskoptout")

	w, _ := callAdmin(t, Put, http.MethodPut, sc.ID, `{"listeners":[{"name":"appdb","protocol":"postgres","listen":"127.0.0.1:15432","upstream":"db:5432","mask":{"rules":[]}}]}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Empty(t, maskTargets(t, maskDefault))
}

// A top-level mask block reaches every lane, so a new lane already masks.
func TestALaneThatInheritsATopLevelMaskGetsNoDefault(t *testing.T) {
	startSwitchDB(t)
	sc := newSidecar(t, "masktoplevel")

	w, _ := callAdmin(t, Put, http.MethodPut, sc.ID, `{"mask":{"rules":[{"name":"own","entities":["EMAIL_ADDRESS"]}]},
		"listeners":[{"name":"appdb","protocol":"postgres","listen":"127.0.0.1:15432","upstream":"db:5432"}]}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Empty(t, maskTargets(t, maskDefault))
}

func TestRemovingAListenerTakesItsMaskDefaultWithIt(t *testing.T) {
	startSwitchDB(t)
	sc := newSidecar(t, "maskremoval")

	w, _ := callAdmin(t, Put, http.MethodPut, sc.ID, `{"listeners":[
		{"name":"appdb","protocol":"postgres","listen":"127.0.0.1:15432","upstream":"db:5432"},
		{"name":"api","protocol":"grpc","listen":"127.0.0.1:18443","upstream":"api:50051"}]}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Equal(t, []string{"appdb"}, maskTargets(t, maskDefault))

	w, _ = callAdmin(t, Put, http.MethodPut, sc.ID, `{"listeners":[
		{"name":"api","protocol":"grpc","listen":"127.0.0.1:18443","upstream":"api:50051"}]}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Empty(t, maskTargets(t, maskDefault))

	// A rename is a new listener: it gets the default again.
	w, _ = callAdmin(t, Put, http.MethodPut, sc.ID, `{"listeners":[
		{"name":"maindb","protocol":"postgres","listen":"127.0.0.1:15432","upstream":"db:5432"}]}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, []string{"maindb"}, maskTargets(t, maskDefault))
}

// Postgres and HTTP share the default, so the binding stays. SSH has none,
// so a move to ssh drops it.
func TestAProtocolChangeKeepsOrSwapsTheMaskDefault(t *testing.T) {
	startSwitchDB(t)
	sc := newSidecar(t, "maskswap")

	w, _ := callAdmin(t, Put, http.MethodPut, sc.ID, `{"listeners":[{"name":"jump","protocol":"postgres","listen":"127.0.0.1:15432","upstream":"db:5432"}]}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Equal(t, []string{"jump"}, maskTargets(t, maskDefault))

	w, _ = callAdmin(t, Put, http.MethodPut, sc.ID, `{"listeners":[{"name":"jump","protocol":"http","listen":"127.0.0.1:18080","upstream":"api:80"}]}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, []string{"jump"}, maskTargets(t, maskDefault), "the default runs on http too")

	w, _ = callAdmin(t, Put, http.MethodPut, sc.ID, `{"listeners":[`+sshLane+`]}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Empty(t, maskTargets(t, maskDefault), "ssh gets no default")
}

func TestAnEmptiedMaskDefaultIsNotBound(t *testing.T) {
	startSwitchDB(t)
	// The admin kept the name and removed the sidecar half: a gateway rule.
	_, err := models.CreateDataMaskingRule(&models.DataMaskingRule{
		ID: uuid.NewString(), OrgID: switchOrgID, Name: maskDefault,
		SupportedEntityTypes: models.SupportedEntityTypesList{{Name: "pii", EntityTypes: []string{"EMAIL_ADDRESS"}}},
		CustomEntityTypes:    models.CustomEntityTypesList{},
	})
	require.NoError(t, err)
	sc := newSidecar(t, "maskemptied")

	w, _ := callAdmin(t, Put, http.MethodPut, sc.ID, `{"listeners":[{"name":"appdb","protocol":"postgres","listen":"127.0.0.1:15432","upstream":"db:5432"}]}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Empty(t, maskTargets(t, maskDefault), "a rule with no sidecar half masks nothing on a lane")
}

// An admin edited the default to partial: the edit is what new lanes get.
func TestAnEditedMaskDefaultIsBoundAsSaved(t *testing.T) {
	startSwitchDB(t)
	_, err := models.CreateDataMaskingRule(&models.DataMaskingRule{
		ID: uuid.NewString(), OrgID: switchOrgID, Name: maskDefault,
		SupportedEntityTypes: models.SupportedEntityTypesList{}, CustomEntityTypes: models.CustomEntityTypesList{},
		SidecarSpec: []byte(`{"rules":[{"name":"cards","entities":["CREDIT_CARD"],"strategy":"partial"}]}`),
	})
	require.NoError(t, err)
	sc := newSidecar(t, "maskedited")

	w, _ := callAdmin(t, Put, http.MethodPut, sc.ID, `{"listeners":[{"name":"appdb","protocol":"postgres","listen":"127.0.0.1:15432","upstream":"db:5432"}]}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, []string{"appdb"}, maskTargets(t, maskDefault))
}

// The wizard's path: the sidecar runs its file, then the admin moves the
// configuration to Hoop. A file lane with no mask rule gets the default.
func TestMovingAFileToHoopBindsTheMaskDefault(t *testing.T) {
	startSwitchDB(t)
	sc := newSidecar(t, "maskwizard")
	file := `{"listeners":[{"name":"appdb","protocol":"postgres","listen":"127.0.0.1:15432","upstream":"db:5432"}]}`
	require.Equal(t, http.StatusOK, reportHandshake(t, sc, reportBody(t, file)).Code)

	w, _ := callAdmin(t, Patch, http.MethodPatch, sc.ID, `{"load_from_disk": false}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, []string{"appdb"}, maskTargets(t, maskDefault))
}

// A pii section that narrows the detector leaves out types the default
// names. Bound, the default would make the sidecar refuse the whole document.
func TestANarrowedDetectorGetsNoMaskDefault(t *testing.T) {
	startSwitchDB(t)
	sc := newSidecar(t, "masknarrow")

	w, _ := callAdmin(t, Put, http.MethodPut, sc.ID, `{"pii":{"entities":["EMAIL_ADDRESS"]},
		"listeners":[{"name":"appdb","protocol":"postgres","listen":"127.0.0.1:15432","upstream":"db:5432"}]}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Empty(t, maskTargets(t, maskDefault))
	assert.Equal(t, []string{"appdb"}, guardrailTargets(t, pgDefault), "the guardrail default is not affected")
}

func callDataMasking(t *testing.T, handler gin.HandlerFunc, method, id, body string) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(method, "/api/datamasking-rules/"+id, bytes.NewReader([]byte(body)))
	c.Request.Header.Set("Content-Type", "application/json")
	// No license data: the free plan.
	c.Set(storagev2.ContextKey, storagev2.NewContext("user-1", switchOrgID).
		WithUserInfo("Admin", "admin@hoop.dev", "active", "", nil))
	if id != "" {
		c.Params = gin.Params{{Key: "id", Value: id}}
	}
	handler(c)
	return w
}

// The free plan's one Data Masking rule does not count the default the plane
// bound, and an edit that makes the default the admin's own counts it.
func TestTheFreePlanDoesNotCountAnUneditedMaskDefault(t *testing.T) {
	startSwitchDB(t)
	sc := newSidecar(t, "maskcount")
	w, _ := callAdmin(t, Put, http.MethodPut, sc.ID, `{"listeners":[{"name":"appdb","protocol":"postgres","listen":"127.0.0.1:15432","upstream":"db:5432"}]}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Equal(t, []string{"appdb"}, maskTargets(t, maskDefault))

	own := `{"name":"own","sidecar_spec":{"rules":[{"name":"own","entities":["BR_CPF"],"strategy":"redact"}]}}`
	w = callDataMasking(t, apidatamasking.Post, http.MethodPost, "", own)
	require.Equal(t, http.StatusCreated, w.Code, "the default does not count: %s", w.Body.String())

	second := `{"name":"second","sidecar_spec":{"rules":[{"name":"second","entities":["UK_NINO"],"strategy":"redact"}]}}`
	w = callDataMasking(t, apidatamasking.Post, http.MethodPost, "", second)
	assert.Equal(t, http.StatusForbidden, w.Code, "the admin's own rule counts: %s", w.Body.String())

	rules, err := models.ListDataMaskingRules(switchOrgID)
	require.NoError(t, err)
	var def *models.DataMaskingRule
	for i := range rules {
		if rules[i].Name == maskDefault {
			def = &rules[i]
		}
	}
	require.NotNil(t, def)
	edit := `{"name":"hoop-default","sidecar_spec":{"rules":[{"name":"hoop-default","entities":["EMAIL_ADDRESS"],"strategy":"redact"}]}}`
	w = callDataMasking(t, apidatamasking.Put, http.MethodPut, def.ID, edit)
	assert.Equal(t, http.StatusForbidden, w.Code, "an edit makes the default count: %s", w.Body.String())
}

// A detector narrowed after the default was bound takes the default with it:
// the plane bound it unasked, and the sidecar refuses a mask rule outside the
// detector's set.
func TestNarrowingTheDetectorUnbindsTheMaskDefault(t *testing.T) {
	startSwitchDB(t)
	sc := newSidecar(t, "masknarrowlater")
	lanes := `"listeners":[{"name":"appdb","protocol":"postgres","listen":"127.0.0.1:15432","upstream":"db:5432"}]`
	w, _ := callAdmin(t, Put, http.MethodPut, sc.ID, `{`+lanes+`}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Equal(t, []string{"appdb"}, maskTargets(t, maskDefault))

	w, _ = callAdmin(t, Put, http.MethodPut, sc.ID, `{"pii":{"entities":["EMAIL_ADDRESS"]},`+lanes+`}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Empty(t, maskTargets(t, maskDefault))
}

// The admin's own rule on a lane the default covers replaces the default
// there: no entity is claimed twice, and the free plan's one rule fits.
func TestTheAdminsMaskRuleDisplacesTheDefault(t *testing.T) {
	startSwitchDB(t)
	sc := newSidecar(t, "maskdisplace")
	w, _ := callAdmin(t, Put, http.MethodPut, sc.ID, `{"listeners":[{"name":"appdb","protocol":"postgres","listen":"127.0.0.1:15432","upstream":"db:5432"}]}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Equal(t, []string{"appdb"}, maskTargets(t, maskDefault))

	own := `{"name":"own","sidecar_spec":{"rules":[{"name":"own","entities":["EMAIL_ADDRESS"],"strategy":"redact"}]},
		"sidecar_targets":[{"sidecar_id":"` + sc.ID + `","listener_name":"appdb"}]}`
	w = callDataMasking(t, apidatamasking.Post, http.MethodPost, "", own)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())

	row, err := models.GetSidecarByNameOrID(models.DB, switchOrgID, sc.ID)
	require.NoError(t, err)
	served, err := services.ComposeSidecarConfiguration(models.DB, row)
	require.NoError(t, err)
	require.Len(t, served.Listeners, 1)
	require.NotNil(t, served.Listeners[0].Mask)
	assert.JSONEq(t, `[{"name":"own","entities":["EMAIL_ADDRESS"],"strategy":"redact"}]`, string(served.Listeners[0].Mask.Rules))
	assert.Equal(t, []string{"appdb"}, maskTargets(t, maskDefault), "the binding stays for when the admin's rule goes")
}

// `enabled: false` is the deprecated spelling of `rules: []`: an opt-out.
func TestALaneThatDisablesMaskingGetsNoDefault(t *testing.T) {
	startSwitchDB(t)
	sc := newSidecar(t, "maskdisabled")

	w, _ := callAdmin(t, Put, http.MethodPut, sc.ID, `{"listeners":[{"name":"appdb","protocol":"postgres","listen":"127.0.0.1:15432","upstream":"db:5432","mask":{"enabled":false}}]}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Empty(t, maskTargets(t, maskDefault))

	sc2 := newSidecar(t, "maskdisabledtop")
	w, _ = callAdmin(t, Put, http.MethodPut, sc2.ID, `{"mask":{"enabled":false},"listeners":[{"name":"other","protocol":"postgres","listen":"127.0.0.1:15433","upstream":"db:5432"}]}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Empty(t, maskTargets(t, maskDefault))
}

// On a free sidecar the default holds the one mask slot; the admin's rule on
// another listener takes it, and the default leaves that sidecar.
func TestTheAdminsRuleTakesTheFreeSlotFromTheDefault(t *testing.T) {
	startSwitchDB(t)
	sc := newSidecar(t, "maskyield")
	w, _ := callAdmin(t, Put, http.MethodPut, sc.ID, `{"listeners":[
		{"name":"a","protocol":"postgres","listen":"127.0.0.1:15432","upstream":"db:5432"},
		{"name":"b","protocol":"postgres","listen":"127.0.0.1:15433","upstream":"db2:5432"}]}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Equal(t, []string{"a"}, maskTargets(t, maskDefault))

	own := `{"name":"own","sidecar_spec":{"rules":[{"name":"own","entities":["BR_CPF"],"strategy":"redact"}]},
		"sidecar_targets":[{"sidecar_id":"` + sc.ID + `","listener_name":"b"}]}`
	w = callDataMasking(t, apidatamasking.Post, http.MethodPost, "", own)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	assert.Empty(t, maskTargets(t, maskDefault), "the default leaves the free sidecar")
}

func TestWithTheSwitchOffTheDefaultKeepsTheFreeSlot(t *testing.T) {
	startSwitchDB(t)
	sc := newSidecar(t, "maskkeep")
	w, _ := callAdmin(t, Put, http.MethodPut, sc.ID, `{"listeners":[
		{"name":"a","protocol":"postgres","listen":"127.0.0.1:15432","upstream":"db:5432"},
		{"name":"b","protocol":"postgres","listen":"127.0.0.1:15433","upstream":"db2:5432"}]}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Equal(t, []string{"a"}, maskTargets(t, maskDefault))

	featureflag.Set(sc.OrgID, services.DefaultMaskingFlag, false)
	t.Cleanup(func() { featureflag.SetAll(sc.OrgID, map[string]bool{}) })
	own := `{"name":"own","sidecar_spec":{"rules":[{"name":"own","entities":["BR_CPF"],"strategy":"redact"}]},
		"sidecar_targets":[{"sidecar_id":"` + sc.ID + `","listener_name":"b"}]}`
	w = callDataMasking(t, apidatamasking.Post, http.MethodPost, "", own)
	assert.NotEqual(t, http.StatusCreated, w.Code, w.Body.String())
	assert.Equal(t, []string{"a"}, maskTargets(t, maskDefault), "off: the default keeps its slot")
}
