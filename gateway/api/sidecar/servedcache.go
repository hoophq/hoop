package apisidecar

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/hoophq/hoop/gateway/models"
	"github.com/hoophq/hoop/gateway/services"
	"github.com/hoophq/hoop/sidecar/daemon"
	"github.com/hoophq/hoop/sidecar/license"
)

// servedDocument is one handshake answer: the bytes the sidecar receives and
// the revision that names them. The revision is the hash of the bytes, as
// configRevision always computed it; the bytes are kept so a steady-state
// handshake writes them instead of composing, checking and encoding the
// document again.
type servedDocument struct {
	body     []byte
	revision string
}

// servedDocuments is the last document served to each sidecar, by sidecar
// id, with the fingerprint of what it was built from. It is never
// invalidated: every handshake recomputes the fingerprint from what it
// already loaded (the stored document's hash from the row, the bound rules,
// the license and its verdict, the build's version and capabilities) and
// takes the entry only when it matches. A rule edit, a config write, a
// license renewal or a lapse, an upgraded sidecar: each changes an input,
// so the next handshake misses and composes. Per replica, so two gateways
// agree by construction, through the fingerprint.
//
// Bounded by clearing: a fleet larger than servedDocumentsMax starts over,
// which costs it one composition each rather than memory without end.
var servedDocuments = struct {
	sync.Mutex
	m map[string]servedEntry
}{m: map[string]servedEntry{}}

const servedDocumentsMax = 50_000

type servedEntry struct {
	fingerprint [32]byte
	servedDocument
}

// servedFingerprint names every input the served document is a function of.
// An empty configuration hash is a row read by a query that did not compute
// it; the caller must not consult the cache with that, see cachedServed.
func servedFingerprint(sc *models.Sidecar, bound models.SidecarBoundRules, library services.RuleLibraryRows, licenseData json.RawMessage, state license.State, hs daemon.Handshake) [32]byte {
	h := sha256.New()
	write := func(s string) {
		var n [8]byte
		binary.BigEndian.PutUint64(n[:], uint64(len(s)))
		h.Write(n[:])
		h.Write([]byte(s))
	}
	write(sc.ConfigurationHash)
	for _, rules := range [][]models.BoundRule{bound.Guardrails, bound.Masking, bound.Analyzers} {
		write("")
		for _, r := range rules {
			write(r.ListenerName)
			write(r.RuleName)
			write(string(r.Spec))
		}
	}
	// The organization library rows the levels select (rule_library).
	for _, rows := range library {
		write("")
		for _, r := range rows {
			write(r.Name)
			write(string(r.Spec))
		}
	}
	write(string(licenseData))
	write(string(state))
	write(hs.Version)
	caps := append([]string(nil), hs.Capabilities...)
	sort.Strings(caps)
	write(strings.Join(caps, ","))
	var out [32]byte
	h.Sum(out[:0])
	return out
}

// cachedServed returns the document served to this sidecar last time when
// it was built from the same inputs.
func cachedServed(sc *models.Sidecar, fingerprint [32]byte) (servedDocument, bool) {
	if sc.ConfigurationHash == "" {
		return servedDocument{}, false
	}
	servedDocuments.Lock()
	defer servedDocuments.Unlock()
	e, ok := servedDocuments.m[sc.ID]
	if !ok || e.fingerprint != fingerprint {
		return servedDocument{}, false
	}
	return e.servedDocument, true
}

func rememberServed(sc *models.Sidecar, fingerprint [32]byte, doc servedDocument) {
	if sc.ConfigurationHash == "" {
		return
	}
	servedDocuments.Lock()
	defer servedDocuments.Unlock()
	if len(servedDocuments.m) >= servedDocumentsMax {
		servedDocuments.m = map[string]servedEntry{}
	}
	servedDocuments.m[sc.ID] = servedEntry{fingerprint: fingerprint, servedDocument: doc}
}

// resolvedAttributes is the last attribute resolution of each sidecar, by
// sidecar id, with the fingerprint of its inputs. Resolution folds the
// document once per rule an attribute reaches, and it runs before the served
// cache can answer (its result is part of that cache's key), so without
// this every steady-state handshake would pay for it again. Same lifecycle
// and bound as servedDocuments.
var resolvedAttributes = struct {
	sync.Mutex
	m map[string]resolvedEntry
}{m: map[string]resolvedEntry{}}

type resolvedEntry struct {
	fingerprint [32]byte
	merged      models.SidecarBoundRules
	outcomes    []services.AttributeRuleOutcome
}

// resolveAttributeRules is services.ResolveSidecarAttributeRules behind a
// cache keyed by every input it reads.
func resolveAttributeRules(sc *models.Sidecar, hand models.SidecarBoundRules, rows []models.SidecarAttributeRuleRow, licenseData json.RawMessage, hs daemon.Handshake) (models.SidecarBoundRules, []services.AttributeRuleOutcome) {
	if sc.ConfigurationHash == "" {
		return services.ResolveSidecarAttributeRules(sc, hand, rows, licenseData, hs)
	}
	fp := servedFingerprint(sc, hand, services.RuleLibraryRows{}, licenseData, services.SidecarLicenseState(licenseData), hs)
	h := sha256.New()
	h.Write(fp[:])
	for _, r := range rows {
		for _, s := range []string{r.Kind, r.ListenerName, r.AttributeName, r.RuleName, string(r.Spec)} {
			var n [8]byte
			binary.BigEndian.PutUint64(n[:], uint64(len(s)))
			h.Write(n[:])
			h.Write([]byte(s))
		}
	}
	var key [32]byte
	h.Sum(key[:0])

	resolvedAttributes.Lock()
	e, ok := resolvedAttributes.m[sc.ID]
	resolvedAttributes.Unlock()
	if ok && e.fingerprint == key {
		// Copies, so a caller that appends cannot write into the entry.
		return models.SidecarBoundRules{
			Guardrails: slices.Clone(e.merged.Guardrails),
			Masking:    slices.Clone(e.merged.Masking),
			Analyzers:  slices.Clone(e.merged.Analyzers),
		}, slices.Clone(e.outcomes)
	}
	merged, outcomes := services.ResolveSidecarAttributeRules(sc, hand, rows, licenseData, hs)
	resolvedAttributes.Lock()
	defer resolvedAttributes.Unlock()
	if len(resolvedAttributes.m) >= servedDocumentsMax {
		resolvedAttributes.m = map[string]resolvedEntry{}
	}
	resolvedAttributes.m[sc.ID] = resolvedEntry{fingerprint: key, merged: merged, outcomes: outcomes}
	return merged, outcomes
}
