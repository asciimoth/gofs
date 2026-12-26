package gofs_test

import (
	"errors"
	"testing"

	"github.com/asciimoth/gofs"
	"golang.org/x/sys/windows"
)

func TestUserBaseDirsRejectInvalidPaths(t *testing.T) {
	// filepath.IsAbs accepts a non-letter before the colon. Cleaning
	// must never turn such a prefix into a path on the current drive.
	for dir, want := range map[string]error{
		"":               gofs.ErrInvalidPath,
		`C:relative`:     gofs.ErrInvalidPath,
		`\rooted`:        gofs.ErrInvalidPath,
		`\:\..\work`:     gofs.ErrInvalidPath,
		`/:/../work`:     gofs.ErrInvalidPath,
		`\\server\share`: gofs.ErrNotSupported,
		`\\?\C:\dir`:     gofs.ErrInvalidPath,
		`D:\NUL.txt`:     gofs.ErrInvalidName,
	} {
		t.Setenv("USERPROFILE", dir)
		t.Setenv("APPDATA", dir)
		t.Setenv("LOCALAPPDATA", dir)
		for _, get := range []func() (gofs.Path, error){
			gofs.UserHomeDir, gofs.UserConfigDir, gofs.UserDataDir, gofs.UserStateDir, gofs.UserCacheDir,
		} {
			if p, err := get(); p.IsValid() || !errors.Is(err, want) {
				t.Errorf("base directory %q = %q, %v, want %v", dir, p, err, want)
			}
		}
		if p, err := gofs.ExpandHostPath(`~\notes`); p.IsValid() || !errors.Is(err, want) {
			t.Errorf("tilde with USERPROFILE=%q = %q, %v, want %v", dir, p, err, want)
		}
	}
}

func TestExpandHostPathInvalidInput(t *testing.T) {
	// A malformed expression must fail before even consulting a UNC home.
	t.Setenv("USERPROFILE", `\\server\share`)
	if p, err := gofs.ExpandHostPath("~/bad\x00/../ok"); p.IsValid() || !errors.Is(err, gofs.ErrInvalidPath) {
		t.Fatalf("tilde with NUL = %q, %v", p, err)
	}
	if p, err := gofs.ExpandHostPath("~/ok"); p.IsValid() || !errors.Is(err, gofs.ErrNotSupported) {
		t.Fatalf("tilde with UNC home = %q, %v", p, err)
	}
}

func TestUserKnownFolders(t *testing.T) {
	for _, tc := range []struct {
		get  func() (gofs.Path, error)
		id   *windows.KNOWNFOLDERID
		name string
	}{
		{gofs.UserDesktopDir, windows.FOLDERID_Desktop, "Desktop"},
		{gofs.UserDocumentsDir, windows.FOLDERID_Documents, "Documents"},
		{gofs.UserDownloadsDir, windows.FOLDERID_Downloads, "Downloads"},
	} {
		dir, err := windows.KnownFolderPath(tc.id, windows.KF_FLAG_DONT_VERIFY)
		var want gofs.Path
		if err != nil {
			want, err = gofs.ExpandHostPath(`~\` + tc.name)
		} else {
			want, err = gofs.FromHostPath(dir)
		}
		// Separate calls can wrap the same sentinel in distinct errors.
		wantCode, _ := gofs.Classify(err)
		if p, gotErr := tc.get(); p != want || !errors.Is(gotErr, wantCode) {
			t.Errorf("%s = %q, %v, want %q, %v", tc.name, p, gotErr, want, err)
		}
	}
}
