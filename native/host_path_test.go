package native_test

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/asciimoth/gofs"
	"github.com/asciimoth/gofs/internal/testfs"
	"github.com/asciimoth/gofs/native"
)

func TestHostPath(t *testing.T) {
	dir, err := syscall.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "windows" {
		dir = strings.ToUpper(dir[:1]) + dir[1:]
	}
	for _, name := range []string{".", "./", "..", "../sibling", "missing/../new//./leaf/", "~", "$HOME", "%APPDATA%"} {
		p, err := native.FromHostPath(name)
		if err != nil {
			t.Fatalf("FromHostPath(%q): %v", name, err)
		}
		want := filepath.Join(dir, name)
		got, err := native.ToHostPath(p)
		if err != nil || got != want {
			t.Errorf("%q via %q = %q, %v, want %q", name, p, got, err, want)
		}
		if back, err := native.FromHostPath(got); err != nil || back != p {
			t.Errorf("FromHostPath(%q) = %q, %v, want %q", got, back, err, p)
		}
	}

	for _, name := range []string{"", "bad\x00/../good"} {
		p, err := native.FromHostPath(name)
		if p.IsValid() || !errors.Is(err, gofs.ErrInvalidPath) {
			t.Errorf("FromHostPath(%q) = %q, %v", name, p, err)
		}
	}
	if s, err := native.ToHostPath(gofs.Path{}); s != "" || !errors.Is(err, gofs.ErrInvalidPath) {
		t.Errorf("ToHostPath(zero) = %q, %v", s, err)
	}
}

func TestHostPathNative(t *testing.T) {
	if runtime.GOOS == "plan9" {
		if p, err := native.FromHostPath("#c/cons"); p.IsValid() || !errors.Is(err, gofs.ErrNotSupported) {
			t.Fatalf("device path = %q, %v", p, err)
		}
	}
	if runtime.GOOS == "windows" {
		if s, err := native.ToHostPath(gofs.Root()); s != "" || !errors.Is(err, gofs.ErrNotSupported) {
			t.Fatalf("synthetic root = %q, %v", s, err)
		}
		p, err := native.FromHostPath(`z:\missing/../dfs`)
		if err != nil || p.String() != "/diskZ/dfs" {
			t.Fatalf("Windows drive = %q, %v", p, err)
		}
		if s, err := native.ToHostPath(p); err != nil || s != `Z:\dfs` {
			t.Fatalf("Windows spelling = %q, %v", s, err)
		}
		return
	}
	// Composed and decomposed names must keep their original bytes even
	// when a host filesystem would treat the two spellings as equivalent.
	for _, s := range []string{"/", "/a/\xff", `/C:\dfs`, "/$HOME/%APPDATA%", "/café", "/cafe\u0301"} {
		p, err := native.FromHostPath("/../../." + s + "//")
		if err != nil || p.String() != s {
			t.Fatalf("Unix path = %q, %v, want %q", p, err, s)
		}
		if got, err := native.ToHostPath(p); err != nil || got != s {
			t.Fatalf("Unix spelling = %q, %v, want %q", got, err, s)
		}
	}
}

func TestExpandHostPath(t *testing.T) {
	home, want := "/missing/$HOME", "/missing/$HOME"
	prefixes := []string{"~", "$HOME", "${HOME}"}
	missing, empty := "$GOFS_UNSET_VARIABLE", "$GOFS_EMPTY"
	if runtime.GOOS == "windows" {
		home, want = `D:\missing\%APPDATA%`, "/diskD/missing/%APPDATA%"
		t.Setenv("APPDATA", home)
		prefixes = []string{"~", "%APPDATA%", "%appdata%"}
		missing, empty = "%GOFS_UNSET_VARIABLE%", "%GOFS_EMPTY%"
	} else if runtime.GOOS == "plan9" {
		// The tilde uses $home, while $HOME is an explicit reference.
		t.Setenv("HOME", home)
	}
	t.Setenv(homeEnvKey(), home)
	for _, prefix := range prefixes {
		for suffix, tail := range map[string]string{"": "", "/new/../file": "/file"} {
			p, err := native.ExpandHostPath(prefix + filepath.FromSlash(suffix))
			if err != nil || p.String() != want+tail {
				t.Errorf("ExpandHostPath(%q) = %q, %v", prefix+suffix, p, err)
			}
		}
	}
	t.Setenv("GOFS_UNSET_VARIABLE", "")
	if err := os.Unsetenv("GOFS_UNSET_VARIABLE"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOFS_EMPTY", "")
	// The failed reference should be identifiable even when several
	// variables occur in the same expression.
	p, err := native.ExpandHostPath(empty + missing)
	if p.IsValid() || !errors.Is(err, gofs.ErrInvalidPath) || !strings.Contains(err.Error(), "GOFS_UNSET_VARIABLE") {
		t.Errorf("missing variable after empty value = %q, %v", p, err)
	}
	for _, s := range []string{"", "~/bad\x00/../ok", empty, missing + "/file", "prefix/" + missing + "/../ok"} {
		p, err := native.ExpandHostPath(s)
		if p.IsValid() || !errors.Is(err, gofs.ErrInvalidPath) {
			t.Errorf("ExpandHostPath(%q) = %q, %v", s, p, err)
		}
		testfs.CheckClass(t, err, gofs.ErrInvalidPath, gofs.EffectNone)
	}
}

func TestExpandHostPathSyntax(t *testing.T) {
	t.Setenv("GOFS_PART_2", "folder")
	t.Setenv("GOFS-LITERAL", "~")
	t.Setenv("GOFS_EMPTY", "")
	check := func(s, literal string) {
		t.Helper()
		want, err := native.FromHostPath(literal)
		if err != nil {
			t.Fatal(err)
		}
		if p, err := native.ExpandHostPath(s); err != nil || p != want {
			t.Errorf("ExpandHostPath(%q) = %q, %v, want %q", s, p, err, want)
		}
	}
	check("~user", "~user")
	check("dir/~", "dir/~")
	if runtime.GOOS == "windows" {
		t.Setenv("USERPROFILE", `D:\%GOFS_PART_2%`)
		check(`~\%GOFS_PART_2%\file`, `D:\%GOFS_PART_2%\folder\file`)
		check("prefix/%GOFS_EMPTY%file", "prefix/file")
		check("%GOFS-LITERAL%/%GOFS_PART_2%", "~/folder")
		check("%GOFS_PART_2%%GOFS_EMPTY%%GOFS_PART_2%", "folderfolder")
		check("100%/%%", "100%/%%")
		check("prefix/%GOFS_PART_2%/%GOFS_PART_2%.txt", "prefix/folder/folder.txt")
		check("100%/%GOFS_PART_2%", "100%/folder")
		check("%%GOFS_PART_2%", "%%GOFS_PART_2%")
		check("%%%GOFS_PART_2%!", "%%folder!")
		check("$GOFS_PART_2", "$GOFS_PART_2")
		return
	}
	t.Setenv(homeEnvKey(), "/$GOFS_PART_2")
	t.Setenv("_azAZ09", "range")
	t.Setenv("GOFS_$PART", "braced")
	check("$_azAZ09.é", "range.é")
	check("${GOFS_$PART}suffix", "bracedsuffix")
	check("$0/$9/$", "$0/$9/$")
	check("~/$GOFS_PART_2/file", "/$GOFS_PART_2/folder/file")
	check("${GOFS-LITERAL}/$GOFS_PART_2", "~/folder")
	check("$GOFS_PART_2$GOFS_EMPTY$GOFS_PART_2", "folderfolder")
	check("${GOFS_PART_2}$GOFS_PART_2", "folderfolder")
	check("prefix/${GOFS_EMPTY}file", "prefix/file")
	check("prefix/$GOFS_PART_2/${GOFS_PART_2}.txt", "prefix/folder/folder.txt")
	check("cost $5", "cost $5")
	check("%GOFS_PART_2%", "%GOFS_PART_2%")
	for _, s := range []string{"${}/file", "part/${GOFS_PART_2"} {
		if p, err := native.ExpandHostPath(s); p.IsValid() || !errors.Is(err, gofs.ErrInvalidPath) {
			t.Errorf("ExpandHostPath(%q) = %q, %v", s, p, err)
		}
	}
}

func TestExpandHostPathLengthOverflow(t *testing.T) {
	if strconv.IntSize != 32 {
		t.Skip("exercised on 32-bit targets")
	}
	// The input and variable fit comfortably. Their expansion needs 2 GiB.
	t.Setenv("GOFS_PART", strings.Repeat("x", 1<<14))
	ref := "${GOFS_PART}"
	if runtime.GOOS == "windows" {
		ref = "%GOFS_PART%"
	}
	// Check both a substitution and a trailing literal crossing the limit.
	prefix := strings.Repeat(ref, (1<<17)-1)
	for _, tail := range []string{ref, strings.Repeat("y", 1<<14)} {
		p, err := native.ExpandHostPath(prefix + tail)
		if p.IsValid() || !errors.Is(err, gofs.ErrInvalidPath) {
			t.Fatalf("oversized expansion: valid=%t, err=%v", p.IsValid(), err)
		}
		testfs.CheckClass(t, err, gofs.ErrInvalidPath, gofs.EffectNone)
	}
}

func FuzzExpandHostPath(f *testing.F) {
	for _, s := range []string{
		"", ".", "~/", "~user/file", "$HOME/../file", "${HOME}",
		"$5", "${}", "${UNCLOSED", "$GOFS_FUZZ_UNSET/../x",
		"name%APPDATA%", "bad\x00/../path", "a//b/./c/../d",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		p, err := native.ExpandHostPath(s)
		if (s == "" || strings.IndexByte(s, 0) >= 0) && !errors.Is(err, gofs.ErrInvalidPath) {
			t.Fatalf("invalid input %q = %q, %v", s, p, err)
		}
		// Round trips alone cannot detect changes to literal filenames.
		if !strings.HasPrefix(s, "~") && !strings.ContainsAny(s, "$%") {
			want, wantErr := native.FromHostPath(s)
			if p != want || (err == nil) != (wantErr == nil) {
				t.Fatalf("literal %q = %q, %v, want %q, %v", s, p, err, want, wantErr)
			}
		}
		if err != nil {
			if p.IsValid() {
				t.Fatalf("ExpandHostPath(%q) returned path %q with error %v", s, p, err)
			}
			return
		}
		if !p.IsValid() {
			t.Fatalf("ExpandHostPath(%q) returned an invalid path", s)
		}
		host, err := native.ToHostPath(p)
		if err != nil {
			t.Fatalf("ToHostPath(%q): %v", p, err)
		}
		back, err := native.FromHostPath(host)
		if err != nil || back != p {
			t.Fatalf("round trip %q -> %q = %q, %v", p, host, back, err)
		}
	})
}
