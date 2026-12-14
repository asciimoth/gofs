package gofs_test

import (
	"errors"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/asciimoth/gofs"
)

var spellings = []string{
	"", "/", ".", "..", "a", "a/b", "a\x00b", "/a", "/a/b/c", "/a//b", "/a/", "//",
	"/a/./b", "/a/..", "/\x00", "/a\\b", "/C:/work", "https://example.org/a",
	"\xff", "\\xff", "é", "e\u0301", "/\xff/\\xff/雪\n", "...", "%2F +\t\x7f",
}

func validComponent(s string) bool {
	return s != "" && s != "." && s != ".." && !strings.ContainsAny(s, "/\x00")
}

func formatText(t *testing.T, format func() (string, error)) string {
	t.Helper()
	text, err := format()
	if err != nil {
		t.Fatal(err)
	}
	return text
}

func checkDisplay(t *testing.T, raw, display string) {
	t.Helper()
	decoded, err := strconv.Unquote(display)
	if err != nil || decoded != raw || !utf8.ValidString(display) || display != strconv.Quote(raw) {
		t.Fatalf("display %q for %q decoded to %q, %v", display, raw, decoded, err)
	}
}

func checkASCII(t *testing.T, raw, ascii string) {
	t.Helper()
	for i := 0; i < len(ascii); i++ {
		if ascii[i] < ' ' || ascii[i] > '~' {
			t.Fatalf("ASCII(%q) = %q contains a nonprintable or non-ASCII byte", raw, ascii)
		}
	}
	decoded, err := url.PathUnescape(ascii)
	if err != nil || decoded != raw {
		t.Fatalf("ASCII(%q) = %q decoded to %q, %v", raw, ascii, decoded, err)
	}
	parts := strings.Split(raw, "/")
	for i, part := range parts {
		parts[i] = url.PathEscape(part)
	}
	if want := strings.Join(parts, "/"); ascii != want {
		t.Fatalf("ASCII(%q) = %q, want %q", raw, ascii, want)
	}
}

func checkRejection(t *testing.T, err, want error, input string) {
	t.Helper()
	code, effect := gofs.Classify(err)
	if !errors.Is(err, want) || code != want || effect != gofs.EffectNone || !strings.Contains(err.Error(), strconv.Quote(input)) {
		t.Fatalf("input %q: got %v (%v, %v), want quoted input and %v / EffectNone", input, err, code, effect, want)
	}
}

func checkMustPanic(t *testing.T, s string) {
	t.Helper()
	defer func() {
		err, _ := recover().(error)
		checkRejection(t, err, gofs.ErrInvalidPath, s)
	}()
	gofs.MustPath(s)
	t.Fatalf("MustPath(%q) returned", s)
}

func checkSpelling(t *testing.T, s string) {
	t.Helper()
	n, err := gofs.ParseName(s)
	if validComponent(s) {
		if err != nil || n.String() != s {
			t.Fatalf("ParseName(%q) = %q, %v", s, n.String(), err)
		}
		checkDisplay(t, n.String(), formatText(t, n.Display))
		checkASCII(t, n.String(), formatText(t, n.ASCII))
		checkText(t, n)
	} else {
		checkRejection(t, err, gofs.ErrInvalidName, s)
		if n != (gofs.Name{}) {
			t.Fatal("rejected name must be zero")
		}
		checkZeroText(t, n, gofs.ErrInvalidName)
	}

	parts := strings.Split(s, "/")
	valid := strings.HasPrefix(s, "/")
	if s != "/" {
		for _, part := range parts[1:] {
			valid = valid && validComponent(part)
		}
	}
	p, err := gofs.ParsePath(s)
	if !valid {
		checkRejection(t, err, gofs.ErrInvalidPath, s)
		checkMustPanic(t, s)
		base, ok := p.Base()
		if p != (gofs.Path{}) || p.IsRoot() || p.Parent() != p || ok || base != (gofs.Name{}) {
			t.Fatalf("invalid path %q acquired a usable value", s)
		}
		checkZeroText(t, p, gofs.ErrInvalidPath)
		return
	}
	if err != nil || p.String() != s || p != gofs.MustPath(s) {
		t.Fatalf("ParsePath(%q) = %q, %v", s, p.String(), err)
	}
	checkDisplay(t, p.String(), formatText(t, p.Display))
	checkASCII(t, p.String(), formatText(t, p.ASCII))
	checkText(t, p)
	// Navigate using the independently split components as the oracle.
	if s != "/" {
		end := len(s)
		for i := len(parts) - 1; i > 0; i-- {
			base, ok := p.Base()
			if !ok || base.String() != parts[i] || p.IsRoot() {
				t.Fatalf("Base(%q) = %q, %v", p, base, ok)
			}
			end -= len(parts[i]) + 1
			parent := p.Parent()
			if want := s[:max(1, end)]; parent.String() != want {
				t.Fatalf("Parent(%q) = %q, want %q", p, parent, want)
			}
			p = parent
		}
	}
	base, ok := p.Base()
	if p != gofs.Root() || p.String() != "/" || !p.IsRoot() || p.Parent() != p || ok || base != (gofs.Name{}) {
		t.Fatalf("invalid root navigation from %q", s)
	}
}

func TestSpellings(t *testing.T) {
	for _, s := range spellings {
		checkSpelling(t, s)
	}
}

func TestPathAndNameRejectDirectConversion(t *testing.T) {
	path, name := reflect.TypeFor[gofs.Path](), reflect.TypeFor[gofs.Name]()
	target := reflect.TypeFor[gofs.LinkTarget]()
	if target.ConvertibleTo(path) || target.ConvertibleTo(name) {
		t.Fatal("direct conversion from LinkTarget bypasses parsing")
	}
	if path.ConvertibleTo(name) || name.ConvertibleTo(path) {
		t.Fatal("direct conversion between Path and Name bypasses their distinct grammars")
	}
}

func TestAllComponentBytes(t *testing.T) {
	for b := 0; b <= 0xff; b++ {
		// Pad the test byte so a dot is an ordinary name byte. A slash
		// is invalid in the name but valid between the two path components.
		s := string([]byte{'a', byte(b), 'b'})
		checkSpelling(t, s)
		checkSpelling(t, "/"+s)
	}
}

func TestASCII(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		want string
	}{
		{"plain-ASCII.txt", "plain-ASCII.txt"},
		{"雪\xff", "%E9%9B%AA%FF"},
		{"%FF", "%25FF"},
		{"%2F +\n\x7f", "%252F%20+%0A%7F"},
	} {
		name, err := gofs.ParseName(tc.raw)
		if err != nil {
			t.Fatal(err)
		}
		if got := formatText(t, name.ASCII); got != tc.want {
			t.Errorf("Name.ASCII(%q) = %q, want %q", tc.raw, got, tc.want)
		}
		path := gofs.MustPath("/dir/" + tc.raw)
		if got, want := formatText(t, path.ASCII), "/dir/"+tc.want; got != want {
			t.Errorf("Path.ASCII(%q) = %q, want %q", path.String(), got, want)
		}
	}
	if got := formatText(t, gofs.Root().ASCII); got != "/" {
		t.Errorf("Root().ASCII() = %q, want /", got)
	}
}

func FuzzSpellings(f *testing.F) {
	for _, s := range spellings {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		checkSpelling(t, s)
		checkSpelling(t, "/"+s)
		checkText(t, gofs.NewLinkTarget(s))
	})
}
