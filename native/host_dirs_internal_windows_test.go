package native

import (
	"errors"
	"testing"

	"golang.org/x/sys/windows"

	"github.com/asciimoth/gofs"
)

func TestKnownFolderFallback(t *testing.T) {
	// An unregistered ID exercises query failure even on a host where
	// all three standard folders are configured.
	unknown := new(windows.KNOWNFOLDERID)
	t.Setenv("USERPROFILE", `D:\absent\%literal%`)
	if p, err := userFolder(unknown, "Downloads"); err != nil || p.String() != "/diskD/absent/%literal%/Downloads" {
		t.Fatalf("fallback = %q, %v", p, err)
	}
	t.Setenv("USERPROFILE", `D:relative`)
	if p, err := userFolder(unknown, "Downloads"); p.IsValid() || !errors.Is(err, gofs.ErrInvalidPath) {
		t.Fatalf("fallback with relative home = %q, %v", p, err)
	}
}
