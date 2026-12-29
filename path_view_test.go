package gofs_test

import (
	"testing"

	"github.com/asciimoth/gofs"
	"github.com/asciimoth/gofs/internal/testfs"
	"github.com/asciimoth/gofs/mem"
)

func TestTranslateNestedSubviews(t *testing.T) {
	root := mem.NewMemory()
	testfs.OwnHandle(t, root)
	newChild := func(parent gofs.FS, dir gofs.Path) gofs.FS {
		t.Helper()
		testfs.CheckMutation(t, parent.Mkdir(ctx, dir, gofs.CreateSecurity{}), nil)
		child, err := parent.Sub(ctx, dir)
		testfs.CheckMutation(t, err, nil)
		testfs.OwnHandle(t, child)
		return child
	}
	foo, bar := gofs.MustPath("/foo"), gofs.MustPath("/bar")
	parent := newChild(root, foo)
	child := newChild(parent, bar)
	fileInRoot := func(parentRoot gofs.Path) gofs.Path {
		t.Helper()
		childRoot, err := bar.InParentView(parentRoot)
		if err != nil {
			t.Fatal(err)
		}
		p, ok, err := testfs.FilePath.Translate(childRoot, gofs.Root())
		if err != nil || !ok {
			t.Fatalf("translate from %q to root = %q, %t, %v", childRoot, p, ok, err)
		}
		return p
	}

	// Write through the child, read through the top view and remove through
	// the middle view. All three paths must select the same file.
	testfs.WriteBytes(t, testfs.OpenFile(t, child, gofs.OpenOptions{Create: true, Write: true}), []byte("shared"))
	original := fileInRoot(foo)
	_, err := root.Lstat(ctx, original)
	testfs.CheckMutation(t, err, nil)

	// Moving the parent leaves both subviews bound to their directories.
	// The old translation is stale until we update their recorded roots.
	moved := gofs.MustPath("/moved")
	testfs.CheckMutation(t, root.Rename(ctx, foo, moved, gofs.RenameOptions{}), nil)
	_, err = root.Lstat(ctx, original)
	testfs.CheckMutation(t, err, gofs.ErrNotExist)
	inRoot := fileInRoot(moved)
	reader, err := root.Open(ctx, inRoot, gofs.OpenOptions{})
	testfs.CheckMutation(t, err, nil)
	testfs.OwnHandle(t, reader)
	testfs.CheckRemaining(t, reader, "shared")
	inParent, ok, err := inRoot.Translate(gofs.Root(), moved)
	if err != nil || !ok {
		t.Fatalf("translate to parent = %q, %t, %v", inParent, ok, err)
	}
	testfs.CheckMutation(t, parent.Remove(ctx, inParent), nil)
	_, err = child.Lstat(ctx, testfs.FilePath)
	testfs.CheckMutation(t, err, gofs.ErrNotExist)
}

func TestPathTranslate(t *testing.T) {
	for _, tc := range []struct{ from, to, path, want string }{
		{"/", "/", "/", "/"},
		{"/", "/foo", "/foo/bar", "/bar"},
		{"/", "/foo", "/foo", "/"},
		{"/foo", "/", "/", "/foo"},
		{"/foo", "/foo", "/bar", "/bar"},
		{"/foo", "/foo/a/b", "/a/b/c", "/c"},
		{"/foo/a/b", "/foo", "/c/d", "/a/b/c/d"},
		{"/foo/a/b", "/foo", "/", "/a/b"},
		{"/\xff", "/\xff/\\", "/\\/\xfe", "/\xfe"},
		{"/", "/foo", "/foobar", ""},
		{"/foo", "/foo/bar", "/barista", ""},
		{"/foo", "/foo/bar", "/", ""},
		{"/foo/a", "/foo/b", "/b", ""},
		{"/foo", "/foobar", "/bar", ""},
		{"/Foo", "/foo", "/", ""},
	} {
		from, to := gofs.MustPath(tc.from), gofs.MustPath(tc.to)
		p := gofs.MustPath(tc.path)
		got, ok, err := p.Translate(from, to)
		if err != nil || ok != (tc.want != "") || got.String() != tc.want {
			t.Errorf("%q.Translate(%q, %q) = %q, %t, %v, want %q", p, from, to, got, ok, err, tc.want)
			continue
		}
		if !ok {
			continue
		}
		if back, match, err := got.Translate(to, from); err != nil || !match || back != p {
			t.Errorf("%q.Translate(%q, %q) = %q, %t, %v, want %q", got, to, from, back, match, err, p)
		}
	}
}

func FuzzPathTranslate(f *testing.F) {
	f.Add("foo", "foo/bar", "bar/file")
	f.Add("foo/bar", "foo", "")
	f.Add("foo/bar", "foo", "dir/file")
	f.Add("a", "ab", "b")
	f.Add("", "", "a/\xff")
	f.Add(".", "a", "b")
	f.Add("a", ".", "b")
	f.Add("a", "b", ".")
	f.Add(".", ".", ".")
	f.Fuzz(func(t *testing.T, source, destination, path string) {
		from, _ := gofs.ParsePath("/" + source)
		to, _ := gofs.ParsePath("/" + destination)
		p, _ := gofs.ParsePath("/" + path)
		got, ok, err := p.Translate(from, to)
		if !from.IsValid() || !to.IsValid() || !p.IsValid() {
			if ok || got != (gofs.Path{}) {
				t.Fatalf("%q.Translate(%q, %q) = %q, %t, %v", p, from, to, got, ok, err)
			}
			checkRejection(t, err, gofs.ErrInvalidPath, "")
			return
		}
		if err != nil {
			t.Fatalf("%q.Translate(%q, %q) failed: %v", p, from, to, err)
		}

		// Build the expected path from components, independently of the
		// view helpers used by Translate.
		parts, err := p.Components()
		if err != nil {
			t.Fatal(err)
		}
		full, err := from.Join(parts...)
		if err != nil {
			t.Fatal(err)
		}
		suffix, visible, err := full.RelativeTo(to)
		if err != nil {
			t.Fatal(err)
		}
		var want gofs.Path
		if visible {
			want, err = gofs.Root().Join(suffix...)
			if err != nil {
				t.Fatal(err)
			}
		}
		if got != want || ok != visible {
			t.Fatalf("%q.Translate(%q, %q) = %q, %t, want %q, %t", p, from, to, got, ok, want, visible)
		}
	})
}

func TestViewPathsInvalid(t *testing.T) {
	var zero gofs.Path
	a := gofs.MustPath("/a")
	for _, pair := range [][2]gofs.Path{{zero, a}, {a, zero}, {zero, zero}} {
		p, root := pair[0], pair[1]
		got, err := p.InParentView(root)
		if got != zero {
			t.Fatalf("%q.InParentView(%q) = %q, %v", p, root, got, err)
		}
		checkRejection(t, err, gofs.ErrInvalidPath, "")
		got, ok, err := p.InSubview(root)
		if ok || got != zero {
			t.Fatalf("%q.InSubview(%q) = %q, %t, %v", p, root, got, ok, err)
		}
		checkRejection(t, err, gofs.ErrInvalidPath, "")
	}
}
