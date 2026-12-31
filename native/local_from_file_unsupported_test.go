//go:build !linux && (!darwin || ios)

package native_test

import (
	"os"
	"testing"

	"github.com/asciimoth/gofs"
	"github.com/asciimoth/gofs/native"
)

func TestOpenLocalFromFileUnsupported(t *testing.T) {
	dir, err := os.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	for input, want := range map[*os.File]error{nil: gofs.ErrInvalidOptions, dir: gofs.ErrNotSupported} {
		view, err := native.OpenLocalFromFile(input, native.LocalOptions{})
		if code, effect := gofs.Classify(err); view != nil || code != want || effect != gofs.EffectNone {
			t.Fatal(view, err, code, effect)
		}
	}
	if _, err := dir.Stat(); err != nil {
		t.Fatal(err)
	}
}
