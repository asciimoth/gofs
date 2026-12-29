package native_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/asciimoth/gofs"
	"github.com/asciimoth/gofs/native"
)

func TestMacUserDirectories(t *testing.T) {
	// Keep a real XDG configuration nearby. Neither it nor the environment
	// overrides should affect the macOS paths, even when HOME is unusable.
	config := absoluteTempDir(t)
	t.Setenv("XDG_CONFIG_HOME", config)
	if err := os.WriteFile(filepath.Join(config, "user-dirs.dirs"),
		[]byte(`XDG_DESKTOP_DIR="/elsewhere"`), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_DESKTOP_DIR", "")
	t.Setenv("XDG_DOWNLOAD_DIR", "/elsewhere")
	t.Setenv("XDG_CACHE_HOME", "/elsewhere")

	home := filepath.Join(config, "Jose\u0301 $literal")
	t.Setenv("HOME", home+"/./")
	apps, err := os.UserConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		t.Fatal(err)
	}
	dirs := []struct {
		get  func() (gofs.Path, error)
		want string
	}{
		{native.UserConfigDir, apps},
		{native.UserDataDir, apps},
		{native.UserStateDir, apps},
		{native.UserCacheDir, cache},
		{native.UserDesktopDir, home + "/Desktop"},
		{native.UserDocumentsDir, home + "/Documents"},
		{native.UserDownloadsDir, home + "/Downloads"},
	}
	for _, tc := range dirs {
		p, err := tc.get()
		if err != nil {
			t.Fatal(err)
		}
		if got, err := native.ToHostPath(p); err != nil || got != filepath.Clean(tc.want) {
			t.Errorf("native path = %q, %v, want %q", got, err, filepath.Clean(tc.want))
		}
	}
	if _, err := os.Stat(home); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected home to remain absent, got %v", err)
	}

	t.Setenv("HOME", "relative")
	for _, tc := range dirs {
		if p, err := tc.get(); p.IsValid() || !errors.Is(err, gofs.ErrInvalidPath) {
			t.Errorf("relative home for %q = %q, %v", tc.want, p, err)
		}
	}
}
