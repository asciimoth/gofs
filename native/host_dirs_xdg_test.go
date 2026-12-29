//go:build !windows && !darwin

package native_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asciimoth/gofs"
	"github.com/asciimoth/gofs/native"
)

func TestXDGUserDirectories(t *testing.T) {
	config := absoluteTempDir(t)
	home := filepath.Join(config, "absent", "home")
	t.Setenv(homeEnvKey(), home)
	t.Setenv("XDG_CONFIG_HOME", config)
	t.Setenv("XDG_DESKTOP_DIR", "relative")
	t.Setenv("XDG_DOCUMENTS_DIR", "")
	t.Setenv("XDG_DOWNLOAD_DIR", "")
	file := filepath.Join(config, "user-dirs.dirs")
	write := func(contents string) {
		t.Helper()
		if err := os.WriteFile(file, []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
	}
	check := func(get func() (gofs.Path, error), want string) {
		t.Helper()
		if p, err := get(); err != nil || p.String() != want {
			t.Fatalf("got %q, %v, want %q", p, err, want)
		}
	}

	check(native.UserDesktopDir, home+"/Desktop")
	write(`# XDG_DESKTOP_DIR="/ignored"
 XDG_DESKTOP_DIR = "$HOME/old/../Bureau privé" # translated
XDG_DOCUMENTS_DIR="/offline/missing/Docs = \"work\""
XDG_DOWNLOAD_DIR="$HOME/"
XDG_DESKTOP_DIR="relative"
XDG_DESKTOP_DIR="$HOMELESS/Bureau"
XDG_DESKTOP_DIR="\$HOME/Bureau"
XDG_DESKTOP_DIR="$HOME/unclosed
XDG_DESKTOP_DIR="/invalid" trailing
`)
	check(native.UserDesktopDir, home+"/Bureau privé")
	check(native.UserDocumentsDir, `/offline/missing/Docs = "work"`)
	check(native.UserDownloadsDir, home)
	if _, err := os.Stat(filepath.Dir(home)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unexpected parent of home: %v", err)
	}

	write(`XDG_DESKTOP_DIR="$HOME"
XDG_DOCUMENTS_DIR="$OTHER/documents"
XDG_DOWNLOAD_DIR="/first"
XDG_DOWNLOAD_DIR="/second/\\/\$HOME"
`)
	check(native.UserDesktopDir, home)
	check(native.UserDocumentsDir, home+"/Documents")
	check(native.UserDownloadsDir, `/second/\/$HOME`)

	// The assignment syntax uses spaces and tabs. Other whitespace
	// belongs to the filename only when it is inside the quotes.
	write("\tXDG_DESKTOP_DIR\t=\t\"/My\u00a0Desktop\"\t# custom\r\n" +
		"\u00a0XDG_DESKTOP_DIR=\"/bad-key\"\n" +
		"XDG_DESKTOP_DIR=\u00a0\"/bad-value\"\n" +
		"XDG_DESKTOP_DIR=\"/bad-tail\"\u00a0\n")
	check(native.UserDesktopDir, "/My\u00a0Desktop")

	// A long comment must not hide the last assignment, even at EOF.
	write("XDG_DOWNLOAD_DIR=\"/first\"\n#" + strings.Repeat("x", 1<<16) +
		"\nXDG_DOWNLOAD_DIR=\"/last\"")
	check(native.UserDownloadsDir, "/last")

	// Broken escapes and NUL bytes cannot replace a valid setting.
	write("XDG_DESKTOP_DIR=\"/valid\xff\"\r\n" +
		"XDG_DESKTOP_DIR=\"/bad\x00\"\n" +
		"XDG_DESKTOP_DIR=\"/bad\\\x00\"\n" +
		"XDG_DESKTOP_DIR=\"/bad\\")
	check(native.UserDesktopDir, "/valid\xff")

	t.Setenv("XDG_DOWNLOAD_DIR", "/override")
	check(native.UserDownloadsDir, "/override")
	t.Setenv("XDG_DOWNLOAD_DIR", "")

	// The selected path is lexical even if a parent is a regular file.
	// Keep the temp path out of the line-based config: it can contain LF.
	t.Setenv(homeEnvKey(), file)
	write(`XDG_DOCUMENTS_DIR="$HOME/unreachable/dir"`)
	check(native.UserDocumentsDir, file+"/unreachable/dir")

	// Only a leading $HOME needs a usable home directory.
	t.Setenv(homeEnvKey(), "relative")
	write(`XDG_DOCUMENTS_DIR="/archive/$HOME"
XDG_DOWNLOAD_DIR="$HOME/Downloads"`)
	check(native.UserDocumentsDir, "/archive/$HOME")
	if p, err := native.UserDownloadsDir(); p.IsValid() || !errors.Is(err, gofs.ErrInvalidPath) {
		t.Fatalf("home-relative setting with relative home = %q, %v", p, err)
	}
	if p, err := native.UserDesktopDir(); p.IsValid() || !errors.Is(err, gofs.ErrInvalidPath) {
		t.Fatalf("default with relative home = %q, %v", p, err)
	}
	t.Setenv("XDG_CONFIG_HOME", "")
	if p, err := native.UserDocumentsDir(); p.IsValid() || !errors.Is(err, gofs.ErrInvalidPath) {
		t.Fatalf("missing config base with relative home = %q, %v", p, err)
	}
	t.Setenv("XDG_DOCUMENTS_DIR", "/absolute")
	check(native.UserDocumentsDir, "/absolute")
}

func TestXDGUserDirectoriesDefaultConfig(t *testing.T) {
	home := absoluteTempDir(t)
	t.Setenv(homeEnvKey(), home)
	t.Setenv("XDG_CONFIG_HOME", "relative")
	t.Setenv("XDG_DESKTOP_DIR", "")
	config := filepath.Join(home, ".config")
	if err := os.Mkdir(config, 0700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(config, "user-dirs.dirs")
	if err := os.WriteFile(file, []byte(`XDG_DESKTOP_DIR="$HOME/Custom"`), 0600); err != nil {
		t.Fatal(err)
	}
	if p, err := native.UserDesktopDir(); err != nil || p.String() != home+"/Custom" {
		t.Fatalf("desktop = %q, %v", p, err)
	}
	t.Setenv("XDG_CONFIG_HOME", file)
	var pathErr *os.PathError
	if p, err := native.UserDesktopDir(); p.IsValid() || !errors.As(err, &pathErr) {
		t.Fatalf("non-directory config base = %q, %v", p, err)
	}
	t.Setenv("XDG_CONFIG_HOME", config)
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(file, 0700); err != nil {
		t.Fatal(err)
	}
	if p, err := native.UserDesktopDir(); err == nil || p.IsValid() {
		t.Fatalf("unreadable config = %q, %v", p, err)
	}
	t.Setenv("XDG_DESKTOP_DIR", "/override")
	if p, err := native.UserDesktopDir(); err != nil || p.String() != "/override" {
		t.Fatalf("override with unreadable config = %q, %v", p, err)
	}
}

func TestXDGUserDirectoriesSizeLimit(t *testing.T) {
	config := absoluteTempDir(t)
	t.Setenv("XDG_CONFIG_HOME", config)
	t.Setenv("XDG_DESKTOP_DIR", "")
	file := filepath.Join(config, "user-dirs.dirs")
	const first = "XDG_DESKTOP_DIR=\"/first\"\n#"
	contents := first + strings.Repeat("x", (1<<20)-len(first))
	if err := os.WriteFile(file, []byte(contents), 0600); err != nil {
		t.Fatal(err)
	}
	if p, err := native.UserDesktopDir(); err != nil || p.String() != "/first" {
		t.Fatalf("config at limit = %q, %v", p, err)
	}

	// One extra byte must invalidate the whole read, including earlier matches.
	if err := os.WriteFile(file, []byte(contents+"x"), 0600); err != nil {
		t.Fatal(err)
	}
	var pathErr *os.PathError
	if p, err := native.UserDesktopDir(); p.IsValid() || !errors.As(err, &pathErr) || pathErr.Path != file {
		t.Fatalf("oversized config = %q, %v", p, err)
	}
}
