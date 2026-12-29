package mem_test

import (
	"errors"
	"fmt"
	"io/fs"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/asciimoth/gofs"
	"github.com/asciimoth/gofs/internal/testfs"
	"github.com/asciimoth/gofs/mem"
)

func TestMemoryDirectoryRights(t *testing.T) {
	v := mem.NewMemory()
	testfs.OwnHandle(t, v)
	dir, p := gofs.MustPath("/dir"), gofs.MustPath("/dir/file")
	private := gofs.CreateSecurity{Access: gofs.OwnerOnly}
	testfs.CheckMutation(t, v.Mkdir(ctx, dir, private), nil)
	f, err := v.Open(ctx, p, gofs.OpenOptions{Write: true, Create: true})
	testfs.CheckMutation(t, err, nil)
	testfs.OwnHandle(t, f)
	testfs.CheckMutation(t, v.Chmod(ctx, p, 0), nil)
	testfs.WriteBytes(t, f, []byte("retained"))
	testfs.CheckMutation(t, f.Truncate(ctx, 3), nil)
	_, err = v.Open(ctx, p, gofs.OpenOptions{})
	testfs.CheckMutation(t, err, gofs.ErrPermission)
	testfs.CheckMutation(t, v.Chmod(ctx, dir, 0100), nil)
	_, err = v.OpenDir(ctx, dir)
	testfs.CheckMutation(t, err, gofs.ErrPermission)
	testfs.CheckMutation(t, v.Remove(ctx, p), gofs.ErrPermission)
	testfs.CheckMutation(t, v.Rename(ctx, p, p, gofs.RenameOptions{}), gofs.ErrPermission)
	testfs.CheckMutation(t, v.Rename(ctx, p, testfs.FilePath, gofs.RenameOptions{}), gofs.ErrPermission)
	testfs.CheckMutation(t, v.Mkdir(ctx, gofs.MustPath("/dir/new"), private), gofs.ErrPermission)
	_, err = v.Open(ctx, gofs.MustPath("/dir/new"), gofs.OpenOptions{Create: true})
	testfs.CheckMutation(t, err, gofs.ErrPermission)
	testfs.CheckMutation(t, v.Chmod(ctx, dir, 0400), nil)
	_, err = v.Lstat(ctx, p)
	testfs.CheckMutation(t, err, gofs.ErrPermission)
	testfs.CheckMutation(t, v.Chmod(ctx, dir, 0700), nil)
	info, err := v.Lstat(ctx, p)
	if err != nil || info.Size != 3 || info.Mode != 0 {
		t.Fatalf("remaining entry = %+v, %v", info, err)
	}
	testfs.CheckMutation(t, v.Remove(ctx, p), nil)
	testfs.CheckMutation(t, v.Remove(ctx, dir), nil)
}

func TestMemoryResizeRefusal(t *testing.T) {
	checkResizeRefusal(t, []byte("before"))
}

func FuzzMemoryResizeRefusal(f *testing.F) {
	f.Add([]byte("before"))
	f.Add([]byte{})
	f.Fuzz(checkResizeRefusal)
}

func checkResizeRefusal(t *testing.T, data []byte) {
	t.Helper()
	v := mem.NewMemory()
	testfs.OwnHandle(t, v)
	f := testfs.OpenFile(t, v, gofs.OpenOptions{Write: true, Read: true, Create: true})
	testfs.WriteBytes(t, f, data)
	err := f.Truncate(ctx, math.MaxInt64)
	if _, effect := gofs.Classify(err); err == nil || effect != gofs.EffectNone {
		t.Fatalf("oversize resize: %v, effect %v", err, effect)
	}
	if math.MaxInt < math.MaxInt64 {
		// Reject lengths that would wrap when converted to a slice index.
		testfs.CheckMutation(t, err, gofs.ErrNotSupported)
	} else {
		var op *gofs.OpError
		if !errors.As(err, &op) || op.Op != "Truncate" || op.Err == nil || op.Err.Error() == "" {
			t.Fatalf("missing allocation diagnostic: %v", err)
		}
	}
	testfs.WriteBytes(t, f, []byte("!"))
	testfs.CheckRemaining(t, testfs.OpenFile(t, v, gofs.OpenOptions{}), string(data)+"!")
	testfs.CheckMutation(t, f.Truncate(ctx, 0), nil)
	testfs.WriteBytes(t, f, []byte("x"))
	testfs.CheckRemaining(t, testfs.OpenFile(t, v, gofs.OpenOptions{}), strings.Repeat("\x00", len(data)+1)+"x")
}

// The owner bits independently testfs.Control listing, lookup and mutation.
// Exercise both parents of a rename through a retained subview.
func FuzzMemoryDirectoryRights(f *testing.F) {
	for owner := range 8 {
		f.Add(uint16(owner<<6 | 0077))
	}
	f.Fuzz(func(t *testing.T, bits uint16) {
		v := mem.NewMemory()
		testfs.OwnHandle(t, v)
		dir := gofs.MustPath("/dir")
		testfs.CheckMutation(t, v.Mkdir(ctx, dir, gofs.CreateSecurity{}), nil)
		sub, err := v.Sub(ctx, dir)
		testfs.CheckMutation(t, err, nil)
		testfs.OwnHandle(t, sub)
		testfs.WriteBytes(t, testfs.OpenFile(t, sub, gofs.OpenOptions{Create: true, Write: true}), []byte("kept"))
		mode := gofs.Mode(bits & 0777)
		testfs.CheckMutation(t, v.Chmod(ctx, dir, mode), nil)
		d, err := sub.OpenDir(ctx, gofs.Root())
		if mode&0400 == 0 {
			testfs.CheckMutation(t, err, gofs.ErrPermission)
			if d != nil {
				t.Fatal("denied scan returned a cursor")
			}
		} else {
			testfs.CheckMutation(t, err, nil)
			testfs.OwnHandle(t, d)
			entries, err := d.ReadDir(ctx, 0)
			if err != nil || len(entries) != 1 || entries[0].Name.String() != "file" {
				t.Fatalf("directory mode %v: %v, %v", mode, entries, err)
			}
		}
		var lookup, change error
		if mode&0100 == 0 {
			lookup = gofs.ErrPermission
		}
		if mode&0300 != 0300 {
			change = gofs.ErrPermission
		}
		_, err = sub.Lstat(ctx, testfs.FilePath)
		testfs.CheckMutation(t, err, lookup)
		newPath := gofs.MustPath("/new")
		testfs.CheckMutation(t, sub.Mkdir(ctx, newPath, gofs.CreateSecurity{}), change)
		other := gofs.MustPath("/other")
		h, err := sub.Open(ctx, other, gofs.OpenOptions{Create: true})
		testfs.CheckMutation(t, err, change)
		if (h == nil) != (change != nil) {
			t.Fatalf("mode %v: create returned %v, %v", mode, h, err)
		}
		if h != nil {
			testfs.OwnHandle(t, h)
		}
		source := gofs.MustPath("/dir/file")
		testfs.CheckMutation(t, v.Rename(ctx, source, testfs.FilePath, gofs.RenameOptions{}), change)
		if change == nil {
			testfs.CheckMutation(t, v.Rename(ctx, testfs.FilePath, source, gofs.RenameOptions{}), nil)
		} else {
			testfs.CheckMutation(t, sub.Remove(ctx, testfs.FilePath), change)
			// Reverse the direction with a writable source parent. Neither
			// insertion nor replacement may change either directory.
			testfs.WriteBytes(t, testfs.OpenFile(t, v, gofs.OpenOptions{Create: true, Write: true}), []byte("outside"))
			testfs.CheckMutation(t, v.Rename(ctx, testfs.FilePath, gofs.MustPath("/dir/new"), gofs.RenameOptions{}), change)
			testfs.CheckMutation(t, v.Rename(ctx, testfs.FilePath, source, gofs.RenameOptions{Replace: true}), change)
			testfs.CheckRemaining(t, testfs.OpenFile(t, v, gofs.OpenOptions{}), "outside")
			testfs.CheckMutation(t, v.Remove(ctx, testfs.FilePath), nil)
		}
		testfs.CheckMutation(t, sub.Chmod(ctx, gofs.Root(), 0700), nil)
		testfs.CheckRemaining(t, testfs.OpenFile(t, sub, gofs.OpenOptions{}), "kept")
		var want error
		if change != nil {
			want = gofs.ErrNotExist
		}
		for _, p := range []gofs.Path{newPath, other} {
			_, err := sub.Lstat(ctx, p)
			testfs.CheckMutation(t, err, want)
		}
		_, err = v.Lstat(ctx, testfs.FilePath)
		testfs.CheckMutation(t, err, gofs.ErrNotExist)
	})
}

func TestMemorySnapshotAfterRename(t *testing.T) {
	v := mem.NewMemory()
	testfs.OwnHandle(t, v)
	for i := 0; i < 24; i++ {
		testfs.CheckMutation(t, v.Mkdir(ctx, gofs.MustPath(fmt.Sprintf("/%02d", i)), gofs.CreateSecurity{}), nil)
	}
	open := func() gofs.Dir {
		d, err := v.OpenDir(ctx, gofs.Root())
		testfs.CheckMutation(t, err, nil)
		testfs.OwnHandle(t, d)
		return d
	}
	before := open()
	original := gofs.MustPath("/01")
	sub, err := v.Sub(ctx, original)
	testfs.CheckMutation(t, err, nil)
	testfs.OwnHandle(t, sub)
	testfs.CheckMutation(t, v.Rename(ctx, original, gofs.MustPath("/z"), gofs.RenameOptions{}), nil)
	testfs.CheckMutation(t, v.Remove(ctx, gofs.MustPath("/00")), nil)
	testfs.CheckMutation(t, sub.Chmod(ctx, gofs.Root(), 0500), nil)
	testfs.CheckMutation(t, sub.SetModTime(ctx, gofs.Root(), time.Time{}), nil)
	old, err := before.ReadDir(ctx, 0)
	if err != nil || len(old) != 24 || old[1].Name.String() != "01" || old[1].Info.Mode.Perm() != 0700 || old[1].Info.ModTimeKnown {
		t.Fatalf("old snapshot: %v, %v", old, err)
	}
	for range 2 {
		current, err := open().ReadDir(ctx, 0)
		if err != nil || len(current) != 23 || current[0].Name.String() != "02" || current[22].Name.String() != "z" {
			t.Fatalf("new snapshot: %v, %v", current, err)
		}
		info := current[22].Info
		if !info.ModTimeKnown || !info.ModTime.IsZero() || info.Mode != fs.ModeDir|0500 {
			t.Fatalf("new metadata = %+v", info)
		}
	}
}

// Run the same byte-level model against both backends. A held handle
// remains live when a link replaces the original name and after unlink.
func FuzzMemoryMutations(f *testing.F) {
	testfs.FuzzMutations(f, func(*testing.T) gofs.FS { return mem.NewMemory() }, false)
}

func FuzzMemoryLinkMetadata(f *testing.F) {
	for _, m := range []uint32{0, 0700, 0777, 01000, math.MaxUint32} {
		f.Add("a\x00/../\xff", m, int64(m))
	}
	f.Fuzz(func(t *testing.T, raw string, bits uint32, seconds int64) {
		v := mem.NewMemory()
		testfs.OwnHandle(t, v)
		s := gofs.CreateSecurity{Access: gofs.OwnerOnly}
		target := gofs.NewLinkTarget(raw)
		testfs.CheckMutation(t, v.CreateSymlink(ctx, testfs.FilePath, target, gofs.SymlinkOptions{Security: s}), nil)
		mode := gofs.Mode(bits)
		var want error
		if bits > 0777 {
			want = gofs.ErrNotSupported
			mode = 0700
		}
		testfs.CheckMutation(t, v.Chmod(ctx, testfs.FilePath, gofs.Mode(bits)), want)
		stamp := time.Unix(seconds, int64(bits))
		testfs.CheckMutation(t, v.SetModTime(ctx, testfs.FilePath, stamp), nil)
		info, err := v.Lstat(ctx, testfs.FilePath)
		if err != nil || info.Mode != fs.ModeSymlink|mode || !info.ModTimeKnown || info.ModTime != stamp {
			t.Fatalf("link metadata: %+v, %v", info, err)
		}
		got, err := v.Readlink(ctx, testfs.FilePath)
		if err != nil || got != target {
			t.Fatalf("Readlink = %q, %v", got, err)
		}
	})
}

func TestMemoryCreationPermissions(t *testing.T) {
	v := mem.NewMemory()
	testfs.OwnHandle(t, v)
	checkMode := func(p gofs.Path, want gofs.Mode) {
		t.Helper()
		info, err := v.Lstat(ctx, p)
		if err != nil || !info.ModeKnown || info.Mode != want {
			t.Fatalf("Lstat(%v) = %+v, %v, want mode %v", p, info, err, want)
		}
	}
	checkMode(gofs.Root(), fs.ModeDir|0700)
	for _, tc := range []struct {
		security  gofs.CreateSecurity
		dir, link gofs.Mode
	}{
		{gofs.CreateSecurity{}, 0700, 0777},
		{gofs.CreateSecurity{Access: gofs.OwnerOnly}, 0700, 0700},
		{gofs.CreateSecurity{Perm: gofs.WithMode(0)}, 0, 0},
		{gofs.CreateSecurity{Perm: gofs.WithMode(0751)}, 0751, 0751},
	} {
		testfs.CheckMutation(t, v.Mkdir(ctx, testfs.FilePath, tc.security), nil)
		checkMode(testfs.FilePath, fs.ModeDir|tc.dir)
		testfs.CheckMutation(t, v.Remove(ctx, testfs.FilePath), nil)
		testfs.CheckMutation(t, v.CreateSymlink(ctx, testfs.FilePath, gofs.NewLinkTarget("dest"), gofs.SymlinkOptions{Security: tc.security}), nil)
		checkMode(testfs.FilePath, fs.ModeSymlink|tc.link)
		testfs.CheckMutation(t, v.Remove(ctx, testfs.FilePath), nil)
	}
}
