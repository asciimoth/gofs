//go:build !linux && !windows

package gofs_test

import (
	"testing"

	"github.com/asciimoth/gofs"
)

func TestOpenLocalUnsupported(t *testing.T) {
	for _, root := range []string{"", t.TempDir()} {
		view, err := gofs.OpenLocal(root, gofs.LocalOptions{})
		code, effect := gofs.Classify(err)
		if view != nil || code != gofs.ErrNotSupported || effect != gofs.EffectNone {
			t.Fatalf("OpenLocal(%q) = (%v, %v), classified (%v, %v)", root, view, err, code, effect)
		}
	}
}
