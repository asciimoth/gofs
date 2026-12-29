package native_test

import (
	"errors"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/asciimoth/gofs"
	"github.com/asciimoth/gofs/internal/testfs"
	"github.com/asciimoth/gofs/native"
)

// A relative TMPDIR is valid for t.TempDir but not for HOME or XDG overrides.
func absoluteTempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.Abs(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

// Match the variable read by os.UserHomeDir on the test host.
func homeEnvKey() string {
	switch runtime.GOOS {
	case "windows":
		return "USERPROFILE"
	case "plan9":
		return "home"
	default:
		return "HOME"
	}
}

func TestUserDirectories(t *testing.T) {
	homeKey, home := homeEnvKey(), "/home/test"
	if runtime.GOOS == "windows" {
		home = "/diskC/Users/test"
		t.Setenv(homeKey, `C:\Users\test`)
		t.Setenv("APPDATA", `R:\roaming`)
		t.Setenv("LOCALAPPDATA", `D:\local`)
	} else {
		t.Setenv(homeKey, home)
		t.Setenv("XDG_CONFIG_HOME", absoluteTempDir(t))
	}
	if p, err := native.UserHomeDir(); err != nil || p.String() != home {
		t.Fatalf("UserHomeDir = %q, %v", p, err)
	}
	for _, tc := range []struct {
		get                         func() (gofs.Path, error)
		key, fallback, windows, mac string
	}{
		{native.UserConfigDir, "XDG_CONFIG_HOME", "/.config", "/diskR/roaming", "/Library/Application Support"},
		{native.UserDataDir, "XDG_DATA_HOME", "/.local/share", "/diskD/local", "/Library/Application Support"},
		{native.UserStateDir, "XDG_STATE_HOME", "/.local/state", "/diskD/local", "/Library/Application Support"},
		{native.UserCacheDir, "XDG_CACHE_HOME", "/.cache", "/diskD/local", "/Library/Caches"},
		{native.UserDesktopDir, "XDG_DESKTOP_DIR", "/Desktop", "", "/Desktop"},
		{native.UserDocumentsDir, "XDG_DOCUMENTS_DIR", "/Documents", "", "/Documents"},
		{native.UserDownloadsDir, "XDG_DOWNLOAD_DIR", "/Downloads", "", "/Downloads"},
	} {
		if runtime.GOOS == "windows" && tc.windows == "" {
			continue // Covered by TestUserKnownFolders.
		}
		t.Run(tc.key, func(t *testing.T) {
			check := func(want string) {
				t.Helper()
				if p, err := tc.get(); err != nil || p.String() != want {
					t.Fatalf("got %q, %v, want %q", p, err, want)
				}
			}
			t.Setenv(tc.key, "/override/old/../$literal")
			switch runtime.GOOS {
			case "windows":
				check(tc.windows)
			case "darwin", "ios":
				check(home + tc.mac)
			default:
				check("/override/$literal")
				t.Setenv(tc.key, "relative")
				check(home + tc.fallback)
				t.Setenv(tc.key, "")
				check(home + tc.fallback)
			}
		})
	}
}

func TestInvalidHomeDirectory(t *testing.T) {
	homes := map[string]error{"relative": gofs.ErrInvalidPath}
	if runtime.GOOS != "android" && runtime.GOOS != "ios" {
		homes[""] = gofs.ErrInvalidPath // No platform default.
	}
	if runtime.GOOS == "plan9" {
		// Cleaning before conversion could discard the invalid component.
		homes["#c/.."] = gofs.ErrNotSupported
		homes["/bad\x00/.."] = gofs.ErrInvalidPath
	}
	for home, want := range homes {
		t.Setenv(homeEnvKey(), home)
		check := func(p gofs.Path, err error) {
			t.Helper()
			if p.IsValid() || !errors.Is(err, want) {
				t.Errorf("with home %q = %q, %v, want %v", home, p, err, want)
			}
			testfs.CheckClass(t, err, want, gofs.EffectNone)
		}
		check(native.UserHomeDir())
		check(native.ExpandHostPath("~/x"))
		if runtime.GOOS != "windows" {
			t.Setenv("XDG_CONFIG_HOME", "")
			check(native.UserConfigDir())
		}
	}
}
