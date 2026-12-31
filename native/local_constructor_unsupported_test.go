//go:build !linux && (!darwin || ios) && !windows

package native_test

import (
	"testing"

	"github.com/asciimoth/gofs"
	"github.com/asciimoth/gofs/native"
)

func TestOpenLocalUnsupported(t *testing.T) {
	for _, root := range []string{"", t.TempDir()} {
		view, err := native.OpenLocal(root, native.LocalOptions{})
		code, effect := gofs.Classify(err)
		if view != nil || code != gofs.ErrNotSupported || effect != gofs.EffectNone {
			t.Fatalf("OpenLocal(%q) = (%v, %v), classified (%v, %v)", root, view, err, code, effect)
		}
	}
}
