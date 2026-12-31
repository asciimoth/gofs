package native_test

import (
	"errors"
	"io"
	"testing"

	"github.com/asciimoth/gofs"
	"github.com/asciimoth/gofs/internal/testfs"
	"github.com/asciimoth/gofs/mem"
)

// An empty result means success. A native failure can have a nil public
// code, in particular when enumeration fails on a deleted directory.
type lifetimeResult struct {
	code, cause error
}

func (want lifetimeResult) check(t *testing.T, op string, path gofs.Path, err error) {
	t.Helper()
	if want.cause == nil {
		testfs.CheckMutation(t, err, want.code)
		return
	}
	var failure *gofs.OpError
	code, effect := gofs.Classify(err)
	if !errors.As(err, &failure) || failure == nil || failure.Op != op || failure.Path != path ||
		code != want.code || effect != gofs.EffectNone || !errors.Is(failure.Err, want.cause) {
		t.Fatalf("%s(%s) = %v (code %v, effect %v), want code %v, cause %v and no effect",
			op, path, err, code, effect, want.code, want.cause)
	}
}

type directoryLifetime struct {
	remove, lookup, read, reopen, mkdir lifetimeResult
}

func TestMemoryDeletedDirectory(t *testing.T) {
	parent := mem.NewMemory()
	testfs.OwnHandle(t, parent)
	testfs.CheckMutation(t, parent.Mkdir(ctx, gofs.MustPath("/a"), gofs.CreateSecurity{}), nil)
	want := directoryLifetime{lookup: lifetimeResult{code: gofs.ErrNotExist}}
	want.check(t, parent, nil)
}

// The fixture supplies an empty /a. A late binding uses a native handle
// acquired before removal, once the replacement already contains its marker.
func (want directoryLifetime) check(t *testing.T, parent gofs.FS, bindLate func() gofs.FS) {
	slot := gofs.MustPath("/a")
	old, err := parent.Sub(ctx, slot)
	testfs.CheckMutation(t, err, nil)
	testfs.OwnHandle(t, old)
	openDir := func(v gofs.FS, expected lifetimeResult) gofs.Dir {
		t.Helper()
		d, err := v.OpenDir(ctx, gofs.Root())
		expected.check(t, "OpenDir", gofs.Root(), err)
		if err != nil {
			if d != nil {
				t.Fatal("failed OpenDir returned a cursor")
			}
			return nil
		}
		testfs.OwnHandle(t, d)
		return d
	}
	before := openDir(old, lifetimeResult{})
	err = parent.Remove(ctx, slot)
	t.Logf("Remove with subview and cursor open = %v", err)
	want.remove.check(t, "Remove", slot, err)
	removed := err == nil
	marker := gofs.MustPath("/a/marker")
	if removed {
		testfs.CheckMutation(t, parent.Mkdir(ctx, slot, gofs.CreateSecurity{}), nil)
		f, err := parent.Open(ctx, marker, gofs.OpenOptions{Write: true, Create: true, Exclusive: true})
		testfs.CheckMutation(t, err, nil)
		closeFile := testfs.OwnHandle(t, f)
		testfs.WriteBytes(t, f, []byte("replacement"))
		closeFile()
	}

	want.checkCursor(t, before)
	if bindLate != nil {
		old = bindLate()
		testfs.OwnHandle(t, old)
	}
	checkDir := func(v gofs.FS, p gofs.Path) {
		t.Helper()
		if info, err := v.Lstat(ctx, p); err != nil || !info.IsDir() {
			t.Fatalf("Lstat(%s) = %+v, %v, want directory", p, info, err)
		}
	}
	checkDir(old, gofs.Root())
	missing := gofs.MustPath("/marker")
	_, err = old.Lstat(ctx, missing)
	want.lookup.check(t, "Lstat", missing, err)
	if after := openDir(old, want.reopen); after != nil {
		want.checkCursor(t, after)
	}

	newDir := gofs.MustPath("/new")
	err = old.Mkdir(ctx, newDir, gofs.CreateSecurity{})
	t.Logf("Mkdir through retained directory = %v", err)
	want.mkdir.check(t, "Mkdir", newDir, err)
	if err == nil {
		checkDir(old, newDir)
	} else {
		_, err = old.Lstat(ctx, newDir)
		want.lookup.check(t, "Lstat", newDir, err)
	}
	visible := gofs.MustPath("/a/new")
	if !removed {
		// Creation through the original binding must still reach the parent.
		checkDir(parent, visible)
		return
	}
	_, err = parent.Lstat(ctx, visible)
	testfs.CheckMutation(t, err, gofs.ErrNotExist)
	f, err := parent.Open(ctx, marker, gofs.OpenOptions{})
	testfs.CheckMutation(t, err, nil)
	testfs.OwnHandle(t, f)
	testfs.CheckRemaining(t, f, "replacement")
}

func (want directoryLifetime) checkCursor(t *testing.T, d gofs.Dir) {
	t.Helper()
	entries, terminal := d.ReadDir(ctx, -1)
	want.read.check(t, "ReadDir", gofs.Root(), terminal)
	if len(entries) != 0 || terminal == nil && entries == nil {
		t.Fatalf("retained listing = %#v, %v", entries, terminal)
	}
	for _, limit := range []int{1, -1} {
		expected := terminal
		if expected == nil && limit > 0 {
			expected = io.EOF
		}
		entries, err := d.ReadDir(ctx, limit)
		if len(entries) != 0 || err != expected || err == nil && entries == nil {
			t.Fatalf("repeated ReadDir(%d) = %#v, %v, want no entries and %v", limit, entries, err, expected)
		}
	}
}
