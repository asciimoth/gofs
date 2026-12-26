package gofs_test

import (
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/asciimoth/gofs"
)

func TestNameHelpers(t *testing.T) {
	for _, s := range spellings {
		checkNameHelpers(t, s)
	}
	for _, tc := range []struct{ name, stem, ext string }{
		{".env", ".env", ""},
		{".env.local", ".env", ".local"},
		{"archive.tar.gz", "archive.tar", ".gz"},
		{"file.", "file", "."},
		{"...", "..", "."},
		{"\xff.\xfe", "\xff", ".\xfe"},
	} {
		n := gofs.MustName(tc.name)
		if stem, ext := n.SplitExt(); stem != tc.stem || ext != tc.ext {
			t.Errorf("SplitExt(%q) = (%q, %q), want (%q, %q)", tc.name, stem, ext, tc.stem, tc.ext)
		}
	}
}

func checkNameHelpers(t *testing.T, s string) {
	t.Helper()
	n, err := gofs.ParseName(s)
	if err != nil {
		if n.IsValid() || n.Ext() != "" {
			t.Fatalf("zero name is valid or has a nonempty extension")
		}
		defer func() {
			err, _ := recover().(error)
			checkRejection(t, err, gofs.ErrInvalidName, s)
		}()
		gofs.MustName(s)
		t.Fatalf("MustName(%q) returned", s)
	}
	if !n.IsValid() || n != gofs.MustName(s) {
		t.Fatalf("MustName(%q) disagrees with ParseName", s)
	}
	stem, ext := n.SplitExt()
	tokens := strings.Split(s, ".")
	want := ""
	if len(tokens) > 2 || (len(tokens) == 2 && tokens[0] != "") {
		want = "." + tokens[len(tokens)-1]
	}
	if ext != want || n.Ext() != want || stem+ext != s {
		t.Fatalf("SplitExt(%q) = (%q, %q), want extension %q", s, stem, ext, want)
	}
}

func TestPathHelpers(t *testing.T) {
	checkRelative(t, gofs.Path{}, gofs.Path{}, false, nil)
	for _, s := range spellings {
		checkPathHelpers(t, s, "/a")
		checkPathHelpers(t, "/"+s, "/a")
	}
	checkPathHelpers(t, "/a", "/ab")
	checkPathHelpers(t, "/A/b", "/a")
	checkPathHelpers(t, "/a/b", "/A")
	checkPathHelpers(t, "/é/b", "/e\u0301")
	checkPathHelpers(t, "/\xff/b", "/\xff")

	p, base := gofs.MustPath("/a/b/c"), gofs.MustPath("/a")
	want := []gofs.Name{gofs.MustName("b"), gofs.MustName("c")}
	checkRelative(t, p, base, true, want)
	names, _, err := p.RelativeTo(base)
	if err != nil {
		t.Fatal(err)
	}
	saved, _, err := p.RelativeTo(base)
	if err != nil {
		t.Fatal(err)
	}
	names[0] = gofs.Name{}
	if !slices.Equal(saved, want) {
		t.Fatalf("mutating one RelativeTo result changed the other to %q", saved)
	}
}

func TestJoinLengthOverflow(t *testing.T) {
	if strconv.IntSize != 32 {
		t.Skip("exercised on 32-bit targets")
	}
	// Each reference adds 64 KiB including its slash, for a total of 2 GiB.
	name := gofs.MustName(strings.Repeat("a", (1<<16)-1))
	names := make([]gofs.Name, 1<<15)
	for i := range names {
		names[i] = name
	}
	p, err := gofs.Root().Join(names...)
	checkJoinError(t, p, err, gofs.ErrInvalidPath)
	p, err = gofs.Root().Join(append(names, gofs.Name{})...)
	checkJoinError(t, p, err, gofs.ErrInvalidName)
}

func FuzzPathHelpers(f *testing.F) {
	for _, s := range spellings {
		f.Add(s, "/a", uint(1))
	}
	const deep = "a/\xff/é/.env/tail"
	for _, depth := range []uint{0, 2, 5} {
		f.Add(deep, "/a", depth)
	}
	f.Fuzz(func(t *testing.T, s, base string, splitAt uint) {
		checkNameHelpers(t, s)
		checkPathHelpers(t, s, base)
		checkPathHelpers(t, "/"+s, base)

		// Build valid components from the input bytes, with empty input
		// representing the root. Keep the components as the suffix oracle.
		var parts []string
		if s != "" {
			parts = strings.Split(s, "/")
		}
		for i, part := range parts {
			part = strings.ReplaceAll(part, "\x00", "_")
			switch part {
			case "", ".", "..":
				part = "_" + part
			}
			parts[i] = part
		}
		depth := int(splitAt % (uint(len(parts)) + 1))
		p := gofs.MustPath("/" + strings.Join(parts, "/"))
		ancestor := gofs.MustPath("/" + strings.Join(parts[:depth], "/"))
		suffix := make([]gofs.Name, len(parts)-depth)
		for i, part := range parts[depth:] {
			suffix[i] = gofs.MustName(part)
		}
		checkRelative(t, p, ancestor, true, suffix)
	})
}

func checkPathHelpers(t *testing.T, s, base string) {
	t.Helper()
	p, parseErr := gofs.ParsePath(s)
	other, _ := gofs.ParsePath(base)
	var zeroPath gofs.Path
	var zeroName gofs.Name
	name := gofs.MustName("\xff\\child")
	if p.IsValid() != (parseErr == nil) {
		t.Fatalf("IsValid(%q) disagrees with ParsePath", s)
	}
	if p.HasPrefix(zeroPath) || zeroPath.HasPrefix(p) {
		t.Fatal("unexpected prefix match for zero path")
	}
	if parseErr != nil {
		if names, err := p.Components(); names != nil || !errors.Is(err, gofs.ErrInvalidPath) {
			t.Fatalf("zero path components = %v, %v", names, err)
		}
		joined, err := p.Join()
		checkJoinError(t, joined, err, gofs.ErrInvalidPath)
		joined, err = p.Join(zeroName, name)
		checkJoinError(t, joined, err, gofs.ErrInvalidPath)
		joined, err = p.Join(zeroName)
		checkJoinError(t, joined, err, gofs.ErrInvalidPath)
		child, err := p.Child(zeroName)
		checkJoinError(t, child, err, gofs.ErrInvalidPath)
		checkRelative(t, p, other, false, nil)
		return
	}

	var parts []string
	if s != "/" {
		parts = strings.Split(s[1:], "/")
	}
	components, err := p.Components()
	if err != nil {
		t.Fatal(err)
	}
	if len(components) != len(parts) || len(parts) == 0 && components != nil {
		t.Fatalf("Components(%q) = %q, want %q", s, components, parts)
	}
	for i, component := range components {
		if !component.IsValid() || component.String() != parts[i] {
			t.Fatalf("Components(%q)[%d] = %q, want %q", s, i, component, parts[i])
		}
	}
	if joined, err := gofs.Root().Join(components...); joined != p || err != nil {
		t.Fatalf("rejoining components of %q = %q, %v", s, joined, err)
	}
	if joined, err := p.Join(); joined != p || err != nil {
		t.Fatalf("Join() on %q = %q, %v", s, joined, err)
	}
	child, err := p.Child(name)
	want := strings.TrimSuffix(s, "/") + "/" + name.String()
	if err != nil || child.String() != want || child.Parent() != p {
		t.Fatalf("Child(%q, %q) = %q, %v, want %q", s, name, child, err, want)
	}
	if joined, err := p.Join(name); joined != child || err != nil {
		t.Fatalf("Join(%q, %q) = %q, %v, want %q", s, name, joined, err, child)
	}
	joined, err := p.Join(name, zeroName)
	checkJoinError(t, joined, err, gofs.ErrInvalidName)
	joined, err = p.Join(zeroName)
	checkJoinError(t, joined, err, gofs.ErrInvalidName)
	child, err = p.Child(zeroName)
	checkJoinError(t, child, err, gofs.ErrInvalidName)

	checkRelative(t, p, gofs.Root(), true, components)
	checkRelative(t, p, p, true, nil)
	checkRelative(t, p, zeroPath, false, nil)
	if len(parts) != 0 {
		checkRelative(t, p, p.Parent(), true, components[len(parts)-1:])
	}
	var baseParts []string
	if other.IsValid() && !other.IsRoot() {
		baseParts = strings.Split(other.String()[1:], "/")
	}
	if other.IsValid() && len(baseParts) <= len(parts) && slices.Equal(baseParts, parts[:len(baseParts)]) {
		checkRelative(t, p, other, true, components[len(baseParts):])
	} else {
		checkRelative(t, p, other, false, nil)
	}

	if len(components) != 0 {
		saved, err := p.Components()
		if err != nil {
			t.Fatal(err)
		}
		components[0] = zeroName
		if saved[0].String() != parts[0] {
			t.Fatal("mutating one Components result changed the other")
		}
	}
}

func checkJoinError(t *testing.T, p gofs.Path, err, want error) {
	t.Helper()
	code, effect := gofs.Classify(err)
	if p != (gofs.Path{}) || !errors.Is(err, want) || code != want || effect != gofs.EffectNone {
		t.Fatalf("got path %q and error %v (%v / %v), want zero path and %v / EffectNone", p, err, code, effect, want)
	}
}

func checkRelative(t *testing.T, p, base gofs.Path, wantMatch bool, want []gofs.Name) {
	t.Helper()
	names, match, err := p.RelativeTo(base)
	if !p.IsValid() || !base.IsValid() {
		if names != nil || match || !errors.Is(err, gofs.ErrInvalidPath) {
			t.Fatalf("RelativeTo(%q, %q) = %v, %v, %v", p, base, names, match, err)
		}
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	if p.HasPrefix(base) != wantMatch || match != wantMatch || !slices.Equal(names, want) ||
		len(want) == 0 && names != nil {
		t.Fatalf("RelativeTo(%q, %q) = (%q, %v), want (%q, %v)", p, base, names, match, want, wantMatch)
	}
	sub, ok, err := p.InSubview(base)
	if err != nil || ok != wantMatch || sub.IsValid() != ok {
		t.Fatalf("%q.InSubview(%q) = %q, %t, %v, want match %t", p, base, sub, ok, err, wantMatch)
	}
	if match {
		if local, err := gofs.Root().Join(want...); err != nil || local != sub {
			t.Fatalf("%q.InSubview(%q) = %q, want %q (%v)", p, base, sub, local, err)
		}
		if parent, err := sub.InParentView(base); err != nil || parent != p {
			t.Fatalf("%q.InParentView(%q) = %q, %v, want %q", sub, base, parent, err, p)
		}
		if joined, err := base.Join(names...); joined != p || err != nil {
			t.Fatalf("joining %q to %q gave %q, %v, want %q", names, base, joined, err, p)
		}
	}
}
