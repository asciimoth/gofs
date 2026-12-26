package gofs

import (
	"errors"
	"strings"
	"testing"
)

// Run the Windows grammar on every host, without requiring a live drive.
func TestWindowsHostPath(t *testing.T) {
	getwd := func() (string, error) { return `C:\work\src`, nil }
	for _, tc := range []struct{ host, virtual, native string }{
		{`d:\`, "/diskD", `D:\`},
		{`z:/a\..\..\..\x`, "/diskZ/x", `Z:\x`},
		{`c:\\a//b\./c\..`, "/diskC/a/b", `C:\a\b`},
		{`C:\diskD\😀`, "/diskC/diskD/😀", `C:\diskD\😀`},
		{`D:\NUL\..\ok`, "/diskD/ok", `D:\ok`},
		{`\top`, "/diskC/top", `C:\top`},
		{`\:stream\..\ok`, "/diskC/ok", `C:\ok`},
		{`/`, "/diskC", `C:\`},
		{`..\file`, "/diskC/work/file", `C:\work\file`},
		{`c:..`, "/diskC/work", `C:\work`},
		{`C:`, "/diskC/work/src", `C:\work\src`},
		{`.`, "/diskC/work/src", `C:\work\src`},
	} {
		p, err := winFromHostPath(tc.host, getwd)
		if err != nil || p.String() != tc.virtual {
			t.Errorf("%q = %q, %v, want %q", tc.host, p, err, tc.virtual)
			continue
		}
		if got, err := winToHostPath(p); err != nil || got != tc.native {
			t.Errorf("%q = %q, %v, want %q", p, got, err, tc.native)
		}
	}
	for host, want := range map[string]error{
		"": ErrInvalidPath, "D:/bad\x00/../ok": ErrInvalidPath,
		`\\.`: ErrInvalidPath, `//?`: ErrInvalidPath, `\??`: ErrInvalidPath,
		`\:stream`: ErrInvalidName, `//.server/share`: ErrNotSupported,
		`//server/share`: ErrNotSupported, `\\?\C:\x`: ErrInvalidPath,
		`\??\C:\work`: ErrInvalidPath, `/??/D:/../../ok`: ErrInvalidPath,
		`\\.\NUL`: ErrInvalidPath, `1:\x`: ErrInvalidPath, "D:x": ErrNotSupported,
		`C:\a:b`: ErrInvalidName, `C:\NUL.txt`: ErrInvalidName, "C:/\xff": ErrInvalidName,
	} {
		if p, err := winFromHostPath(host, getwd); p.IsValid() || !errors.Is(err, want) {
			t.Errorf("%q = %q, %v, want %v", host, p, err, want)
		}
	}
	for virtual, want := range map[string]error{
		"/": ErrNotSupported, "/diskc": ErrInvalidPath, "/diskCC": ErrInvalidPath, "/C:/x": ErrInvalidPath,
		`/diskC/a\b`: ErrInvalidName, "/diskC/a.": ErrInvalidName, "/diskX/aux": ErrInvalidName,
	} {
		if s, err := winToHostPath(MustPath(virtual)); s != "" || !errors.Is(err, want) {
			t.Errorf("%q = %q, %v, want %v", virtual, s, err, want)
		}
	}
}

func TestWindowsHostPathWorkingDirectory(t *testing.T) {
	// Only components that survive lexical cleaning need a virtual spelling.
	getwd := func() (string, error) { return `c:\work\trailing.`, nil }
	for s, want := range map[string]string{
		`\top`:     "/diskC/top",
		`..\file`:  "/diskC/work/file",
		`C:..\dir`: "/diskC/work/dir",
	} {
		if p, err := winFromHostPath(s, getwd); err != nil || p.String() != want {
			t.Errorf("%q = %q, %v, want %q", s, p, err, want)
		}
	}
	if p, err := winFromHostPath("file", getwd); p.IsValid() || !errors.Is(err, ErrInvalidName) {
		t.Errorf("retained trailing period = %q, %v", p, err)
	}
}

func TestWindowsHostPathNameLimit(t *testing.T) {
	// Each supplementary character takes two UTF-16 code units.
	name := strings.Repeat("😀", 16383) + "a"
	if p, err := winFromHostPath("C:/"+name, nil); p.IsValid() || !errors.Is(err, ErrNameTooLong) {
		t.Fatalf("oversized host name: valid=%t, err=%v", p.IsValid(), err)
	}
	if s, err := winToHostPath(MustPath("/diskC/" + name)); s != "" || !errors.Is(err, ErrNameTooLong) {
		t.Fatalf("oversized virtual name: len=%d, err=%v", len(s), err)
	}
	if p, err := winFromHostPath("C:/"+name+"/../ok", nil); err != nil || p.String() != "/diskC/ok" {
		t.Fatalf("discarded oversized name = %q, %v", p, err)
	}
}

func TestWindowsHostPathMissingDrive(t *testing.T) {
	missing := errors.New("no working directory")
	for _, tc := range []struct {
		dir       string
		err, want error
	}{
		{"", missing, missing},
		{`\\server\share`, nil, ErrNotSupported},
		{`\\?\C:\work`, nil, ErrInvalidPath},
		{`C:`, nil, ErrInvalidPath},
		{`C:work`, nil, ErrInvalidPath},
		{"C:/bad\x00/../work", nil, ErrInvalidPath},
		{`\rooted`, nil, ErrInvalidPath},
		{`\:\..\work`, nil, ErrInvalidPath},
		{`/:/../work`, nil, ErrInvalidPath},
	} {
		if tc.err == nil {
			if p, err := winUserDir(tc.dir); p.IsValid() || !errors.Is(err, tc.want) {
				t.Errorf("user directory %q = %q, %v, want %v", tc.dir, p, err, tc.want)
			}
		}
		getwd := func() (string, error) { return tc.dir, tc.err }
		for _, s := range []string{`relative`, `\rooted`, `C:relative`} {
			if p, err := winFromHostPath(s, getwd); p.IsValid() || !errors.Is(err, tc.want) {
				t.Errorf("%q from %q = %q, %v, want %v", s, tc.dir, p, err, tc.want)
			}
		}
	}
}

func TestWindowsUserDir(t *testing.T) {
	p, err := winUserDir(`d:/old\..\custom`)
	if err != nil || p.String() != "/diskD/custom" {
		t.Fatalf("user directory = %q, %v", p, err)
	}
	if p, err := winUserDir(`C:\NUL`); p.IsValid() || !errors.Is(err, ErrInvalidName) {
		t.Fatalf("reserved name = %q, %v", p, err)
	}
}

func TestWindowsExpandEnv(t *testing.T) {
	t.Setenv("APPDATA", `D:\%literal%`)
	t.Setenv("sub", `\test`)
	got, err := expandHostEnv("", `%APPDATA%%sub%\100%\%%`, true)
	if err != nil || got != `D:\%literal%\test\100%\%%` {
		t.Fatalf("expanded to %q, %v", got, err)
	}

	t.Setenv("GOFS_\ufffd", "literal")
	if got, err := expandHostEnv("", "%GOFS_\xff%", true); got != "" || !errors.Is(err, ErrInvalidPath) {
		t.Errorf("invalid UTF-8 variable = %q, %v", got, err)
	}
	if got, err := expandHostEnv("", "%GOFS_\ufffd%", true); got != "literal" || err != nil {
		t.Errorf("literal U+FFFD variable = %q, %v", got, err)
	}
}

func TestWindowsEnvNameLimit(t *testing.T) {
	// Check the parser before lookup. An OS lookup can truncate long
	// keys, and an unset variable would mask that error.
	for _, name := range []string{
		strings.Repeat("x", 32767),
		strings.Repeat("😀", 16383) + "x",
	} {
		got, width, err := hostEnvName(name+"%tail", true)
		if err != nil || got != name || width != len(name)+1 {
			t.Fatalf("exact fit: got %d bytes, width %d, err %v", len(got), width, err)
		}
	}
	for _, name := range []string{
		strings.Repeat("x", 32768),
		strings.Repeat("😀", 16384),
	} {
		if _, _, err := hostEnvName(name+"%", true); !errors.Is(err, ErrInvalidPath) {
			t.Errorf("oversized name (%d bytes): %v", len(name), err)
		}
	}
}

func FuzzWindowsHostPath(f *testing.F) {
	for _, s := range []string{"", "a\x00/../b", `d:\`, `C:..`, `..\../a//b`, `\top`, `\\share\x`, "C:/\xff", `D:\NUL`, `C:\%x%\😀`, `\??\D:\..\..\ok`} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		p, err := winFromHostPath(s, func() (string, error) { return `C:\work`, nil })
		if (s == "" || strings.ContainsRune(s, 0)) && !errors.Is(err, ErrInvalidPath) {
			t.Fatalf("invalid input %q = %q, %v", s, p, err)
		}
		if err != nil {
			if p.IsValid() {
				t.Fatalf("path %q returned with %v", p, err)
			}
			return
		}
		native, err := winToHostPath(p)
		if err != nil {
			t.Fatalf("cannot convert %q via %q: %v", s, p, err)
		}
		if _, _, err := winHostRoot(native); err != nil {
			t.Fatalf("invalid native spelling %q: %v", native, err)
		}
		// Absolute output must round-trip independently of the current drive.
		back, err := winFromHostPath(native, nil)
		if err != nil || back != p {
			t.Fatalf("%q via %q = %q, %v", p, native, back, err)
		}
	})
}
