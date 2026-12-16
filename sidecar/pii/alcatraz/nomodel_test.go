package alcatraz_test

import (
	"testing"

	"github.com/hoophq/hoop/sidecar/pii"
	"github.com/hoophq/hoop/sidecar/pii/alcatraz"
)

// The control plane sends masks naming pii.NoModelEntities to every sidecar,
// with or without a pii.ner block. Each name must resolve with no NER model,
// or that mask stops the sidecar.
func TestNoModelEntitiesNeedNoModel(t *testing.T) {
	d, err := alcatraz.NewDetector(alcatraz.Options{Entities: pii.NoModelEntities})
	if err != nil {
		t.Fatalf("detector without NER: %v", err)
	}
	rule := alcatraz.Rule{Name: "pack", Entities: pii.NoModelEntities, Strategy: alcatraz.StrategyMask}
	if _, err := alcatraz.NewMasker(d, []alcatraz.Rule{rule}); err != nil {
		t.Fatalf("masker without NER: %v", err)
	}
}
