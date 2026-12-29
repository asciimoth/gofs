//go:build !linux

package gofs_test

import (
	"os"
	"testing"

	"github.com/asciimoth/gofs"
)

func TestOpenLocalFromFileUnsupported(t *testing.T) {
	dir, err := os.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	for input, want := range map[*os.File]error{nil: gofs.ErrInvalidOptions, dir: gofs.ErrNotSupported} {
		view, err := gofs.OpenLocalFromFile(input, gofs.LocalOptions{})
		if code, effect := gofs.Classify(err); view != nil || code != want || effect != gofs.EffectNone {
			t.Fatal(view, err, code, effect)
		}
	}
	if _, err := dir.Stat(); err != nil {
		t.Fatal(err)
	}
}
