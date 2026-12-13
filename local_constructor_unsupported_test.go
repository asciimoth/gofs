//go:build !linux

package gofs_test

import (
	"testing"

	"github.com/asciimoth/gofs"
)

func TestOpenLocalUnsupported(t *testing.T) {
	view, err := gofs.OpenLocal(t.TempDir(), gofs.LocalOptions{})
	code, effect := gofs.Classify(err)
	if view != nil || code != gofs.ErrNotSupported || effect != gofs.EffectNone {
		t.Fatalf("OpenLocal = (%v, %v), classified (%v, %v)", view, err, code, effect)
	}
}
