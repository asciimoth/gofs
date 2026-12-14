package gofs_test

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/asciimoth/gofs"
)

func checkMutation(t *testing.T, err, want error) {
	t.Helper()
	if err == nil && want == nil {
		return
	}
	code, effect := gofs.Classify(err)
	if code != want || effect != gofs.EffectNone || !errors.Is(err, want) {
		t.Fatalf("got %v (code %v, effect %v), want %v without effects", err, code, effect, want)
	}
}

func TestMemoryDirectoryRights(t *testing.T) {
	v := gofs.NewMemory()
	ownHandle(t, v)
	dir, p := gofs.MustPath("/dir"), gofs.MustPath("/dir/file")
	private := gofs.CreateSecurity{Access: gofs.OwnerOnly}
	checkMutation(t, v.Mkdir(ctx, dir, private), nil)
	f, err := v.Open(ctx, p, gofs.OpenOptions{Write: true, Create: true})
	checkMutation(t, err, nil)
	ownHandle(t, f)
	checkMutation(t, v.Chmod(ctx, p, 0), nil)
	writeBytes(t, f, []byte("retained"))
	checkMutation(t, f.Truncate(ctx, 3), nil)
	_, err = v.Open(ctx, p, gofs.OpenOptions{})
	checkMutation(t, err, gofs.ErrPermission)
	checkMutation(t, v.Chmod(ctx, dir, 0100), nil)
	_, err = v.OpenDir(ctx, dir)
	checkMutation(t, err, gofs.ErrPermission)
	checkMutation(t, v.Remove(ctx, p), gofs.ErrPermission)
	checkMutation(t, v.Rename(ctx, p, p, gofs.RenameOptions{}), gofs.ErrPermission)
	checkMutation(t, v.Rename(ctx, p, filePath, gofs.RenameOptions{}), gofs.ErrPermission)
	checkMutation(t, v.Mkdir(ctx, gofs.MustPath("/dir/new"), private), gofs.ErrPermission)
	_, err = v.Open(ctx, gofs.MustPath("/dir/new"), gofs.OpenOptions{Create: true})
	checkMutation(t, err, gofs.ErrPermission)
	checkMutation(t, v.Chmod(ctx, dir, 0400), nil)
	_, err = v.Lstat(ctx, p)
	checkMutation(t, err, gofs.ErrPermission)
	checkMutation(t, v.Chmod(ctx, dir, 0700), nil)
	info, err := v.Lstat(ctx, p)
	if err != nil || info.Size != 3 || info.Mode != 0 {
		t.Fatalf("remaining entry = %+v, %v", info, err)
	}
	checkMutation(t, v.Remove(ctx, p), nil)
	checkMutation(t, v.Remove(ctx, dir), nil)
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
	v := gofs.NewMemory()
	ownHandle(t, v)
	f := openFile(t, v, gofs.OpenOptions{Write: true, Read: true, Create: true})
	writeBytes(t, f, data)
	err := f.Truncate(ctx, math.MaxInt64)
	if _, effect := gofs.Classify(err); err == nil || effect != gofs.EffectNone {
		t.Fatalf("oversize resize: %v, effect %v", err, effect)
	}
	if math.MaxInt < math.MaxInt64 {
		// Reject lengths that would wrap when converted to a slice index.
		checkMutation(t, err, gofs.ErrNotSupported)
	} else {
		var op *gofs.OpError
		if !errors.As(err, &op) || op.Op != "Truncate" || op.Err == nil || op.Err.Error() == "" {
			t.Fatalf("missing allocation diagnostic: %v", err)
		}
	}
	writeBytes(t, f, []byte("!"))
	checkRemaining(t, openFile(t, v, gofs.OpenOptions{}), string(data)+"!")
	checkMutation(t, f.Truncate(ctx, 0), nil)
	writeBytes(t, f, []byte("x"))
	checkRemaining(t, openFile(t, v, gofs.OpenOptions{}), strings.Repeat("\x00", len(data)+1)+"x")
}

// The owner bits independently control listing, lookup and mutation.
// Exercise both parents of a rename through a retained subview.
func FuzzMemoryDirectoryRights(f *testing.F) {
	for owner := range 8 {
		f.Add(uint16(owner<<6 | 0077))
	}
	f.Fuzz(func(t *testing.T, bits uint16) {
		v := gofs.NewMemory()
		ownHandle(t, v)
		dir := gofs.MustPath("/dir")
		checkMutation(t, v.Mkdir(ctx, dir, gofs.CreateSecurity{}), nil)
		sub, err := v.Sub(ctx, dir)
		checkMutation(t, err, nil)
		ownHandle(t, sub)
		writeBytes(t, openFile(t, sub, gofs.OpenOptions{Create: true, Write: true}), []byte("kept"))
		mode := gofs.Mode(bits & 0777)
		checkMutation(t, v.Chmod(ctx, dir, mode), nil)
		d, err := sub.OpenDir(ctx, gofs.Root())
		if mode&0400 == 0 {
			checkMutation(t, err, gofs.ErrPermission)
			if d != nil {
				t.Fatal("denied scan returned a cursor")
			}
		} else {
			checkMutation(t, err, nil)
			ownHandle(t, d)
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
		_, err = sub.Lstat(ctx, filePath)
		checkMutation(t, err, lookup)
		newPath := gofs.MustPath("/new")
		checkMutation(t, sub.Mkdir(ctx, newPath, gofs.CreateSecurity{}), change)
		other := gofs.MustPath("/other")
		h, err := sub.Open(ctx, other, gofs.OpenOptions{Create: true})
		checkMutation(t, err, change)
		if (h == nil) != (change != nil) {
			t.Fatalf("mode %v: create returned %v, %v", mode, h, err)
		}
		if h != nil {
			ownHandle(t, h)
		}
		source := gofs.MustPath("/dir/file")
		checkMutation(t, v.Rename(ctx, source, filePath, gofs.RenameOptions{}), change)
		if change == nil {
			checkMutation(t, v.Rename(ctx, filePath, source, gofs.RenameOptions{}), nil)
		} else {
			checkMutation(t, sub.Remove(ctx, filePath), change)
			// Reverse the direction with a writable source parent. Neither
			// insertion nor replacement may change either directory.
			writeBytes(t, openFile(t, v, gofs.OpenOptions{Create: true, Write: true}), []byte("outside"))
			checkMutation(t, v.Rename(ctx, filePath, gofs.MustPath("/dir/new"), gofs.RenameOptions{}), change)
			checkMutation(t, v.Rename(ctx, filePath, source, gofs.RenameOptions{Replace: true}), change)
			checkRemaining(t, openFile(t, v, gofs.OpenOptions{}), "outside")
			checkMutation(t, v.Remove(ctx, filePath), nil)
		}
		checkMutation(t, sub.Chmod(ctx, gofs.Root(), 0700), nil)
		checkRemaining(t, openFile(t, sub, gofs.OpenOptions{}), "kept")
		var want error
		if change != nil {
			want = gofs.ErrNotExist
		}
		for _, p := range []gofs.Path{newPath, other} {
			_, err := sub.Lstat(ctx, p)
			checkMutation(t, err, want)
		}
		_, err = v.Lstat(ctx, filePath)
		checkMutation(t, err, gofs.ErrNotExist)
	})
}

func TestMemorySnapshotAfterRename(t *testing.T) {
	v := gofs.NewMemory()
	ownHandle(t, v)
	for i := 0; i < 24; i++ {
		checkMutation(t, v.Mkdir(ctx, gofs.MustPath(fmt.Sprintf("/%02d", i)), gofs.CreateSecurity{}), nil)
	}
	open := func() gofs.Dir {
		d, err := v.OpenDir(ctx, gofs.Root())
		checkMutation(t, err, nil)
		ownHandle(t, d)
		return d
	}
	before := open()
	original := gofs.MustPath("/01")
	sub, err := v.Sub(ctx, original)
	checkMutation(t, err, nil)
	ownHandle(t, sub)
	checkMutation(t, v.Rename(ctx, original, gofs.MustPath("/z"), gofs.RenameOptions{}), nil)
	checkMutation(t, v.Remove(ctx, gofs.MustPath("/00")), nil)
	checkMutation(t, sub.Chmod(ctx, gofs.Root(), 0500), nil)
	checkMutation(t, sub.SetModTime(ctx, gofs.Root(), time.Time{}), nil)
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
func fuzzMutations(f *testing.F, fresh func(*testing.T) gofs.FS, native bool) {
	f.Add("", "", []byte{}, false)
	f.Add("a", "./../missing/", []byte{0, 1, 2, 3, 4, 5, 6, 7}, true)
	f.Add("\xff", "a\x00b", []byte{255, 1, 13, 99, 9, 0, 0}, false)
	f.Add("a\\b", strings.Repeat("x", 256), []byte{1, 0, 4, 8, 3, 10, 6, 10, 11}, false)
	f.Add("x", "/absolute", []byte{0, 0, 1, 2, 3, 4, 5, 6, 7, 8, 9}, true)
	f.Fuzz(func(t *testing.T, name, target string, steps []byte, appendMode bool) {
		v := fresh(t)
		ownHandle(t, v)
		if len(name) > 80 {
			name = name[:80]
		}
		if len(target) > 512 {
			target = target[:512]
		}
		if len(steps) > 48 {
			steps = steps[:48]
		}
		dir := gofs.MustPath("/dir")
		checkMutation(t, v.Mkdir(ctx, dir, gofs.CreateSecurity{Access: gofs.OwnerOnly}), nil)
		p, err := dir.Child(gofs.MustName("entry-" + strings.NewReplacer("/", "_", "\x00", "_").Replace(name)))
		checkMutation(t, err, nil)
		h, err := v.Open(ctx, p, gofs.OpenOptions{Write: true, Read: true, Create: true, Append: appendMode, Coherent: true})
		checkMutation(t, err, nil)
		ownHandle(t, h)
		writeBytes(t, h, []byte("abc"))
		checkMutation(t, v.Rename(ctx, p, filePath, gofs.RenameOptions{}), nil)
		opts := gofs.SymlinkOptions{Directory: appendMode}
		if !native {
			opts.Security = gofs.CreateSecurity{Access: gofs.OwnerOnly, Perm: gofs.WithMode(0400)}
		}
		err = v.CreateSymlink(ctx, p, gofs.NewLinkTarget(target), opts)
		if native && (target == "" || strings.IndexByte(target, 0) >= 0) {
			checkMutation(t, err, gofs.ErrInvalidLink)
			_, err = v.Lstat(ctx, p)
			checkMutation(t, err, gofs.ErrNotExist)
		} else {
			checkMutation(t, err, nil)
			text, err := v.Readlink(ctx, p)
			if err != nil || text.String() != target {
				t.Fatalf("Readlink = %q, %v, want %q", text, err, target)
			}
			checkMutation(t, v.Rename(ctx, p, filePath, gofs.RenameOptions{}), gofs.ErrExist)
			checkMutation(t, v.Remove(ctx, p), nil)
		}
		r, err := v.Open(ctx, filePath, gofs.OpenOptions{Coherent: true})
		checkMutation(t, err, nil)
		ownHandle(t, r)
		checkMutation(t, v.Remove(ctx, filePath), nil)
		checkMutation(t, v.Mkdir(ctx, filePath, gofs.CreateSecurity{}), nil)
		data, offset := []byte("abc"), 3
		for i, b := range steps {
			switch b % 5 {
			case 0, 1:
				length := int(b >> 2)
				checkMutation(t, h.Truncate(ctx, int64(length)), nil)
				data = append(data, make([]byte, max(0, length-len(data)))...)[:length]
			case 2:
				if appendMode {
					offset = len(data)
				}
				for len(data) <= offset {
					data = append(data, 0)
				}
				data[offset] = b
				offset++
				writeBytes(t, h, []byte{b})
			case 3:
				checkMutation(t, h.Truncate(ctx, -int64(b)-1), gofs.ErrInvalidOptions)
			case 4:
				var buf [1]byte
				n, err := h.Read(buf[:])
				if offset >= len(data) {
					if n != 0 || err != io.EOF {
						t.Fatalf("step %d: read past end = %d, %v", i, n, err)
					}
				} else {
					if n != 1 || err != nil || buf[0] != data[offset] {
						t.Fatalf("step %d: read at %d = %d, %x, %v", i, offset, n, buf, err)
					}
					offset++
				}
			}
			for _, file := range []gofs.File{h, r} {
				if size, err := file.Size(ctx); err != nil || size != int64(len(data)) {
					t.Fatalf("step %d: Size = %d, %v, want %d", i, size, err, len(data))
				}
			}
		}
		got, err := io.ReadAll(io.LimitReader(r, int64(len(data))+1))
		if err != nil || !bytes.Equal(got, data) {
			t.Fatalf("bytes = %x, %v, want %x", got, err, data)
		}
		checkMutation(t, v.Remove(ctx, filePath), nil)
		checkMutation(t, v.Remove(ctx, dir), nil)
	})
}

func FuzzMemoryMutations(f *testing.F) {
	fuzzMutations(f, func(*testing.T) gofs.FS { return gofs.NewMemory() }, false)
}

func FuzzMemoryLinkMetadata(f *testing.F) {
	for _, m := range []uint32{0, 0700, 0777, 01000, math.MaxUint32} {
		f.Add("a\x00/../\xff", m, int64(m))
	}
	f.Fuzz(func(t *testing.T, raw string, bits uint32, seconds int64) {
		v := gofs.NewMemory()
		ownHandle(t, v)
		s := gofs.CreateSecurity{Access: gofs.OwnerOnly}
		target := gofs.NewLinkTarget(raw)
		checkMutation(t, v.CreateSymlink(ctx, filePath, target, gofs.SymlinkOptions{Security: s}), nil)
		mode := gofs.Mode(bits)
		var want error
		if bits > 0777 {
			want = gofs.ErrNotSupported
			mode = 0700
		}
		checkMutation(t, v.Chmod(ctx, filePath, gofs.Mode(bits)), want)
		stamp := time.Unix(seconds, int64(bits))
		checkMutation(t, v.SetModTime(ctx, filePath, stamp), nil)
		info, err := v.Lstat(ctx, filePath)
		if err != nil || info.Mode != fs.ModeSymlink|mode || !info.ModTimeKnown || info.ModTime != stamp {
			t.Fatalf("link metadata: %+v, %v", info, err)
		}
		got, err := v.Readlink(ctx, filePath)
		if err != nil || got != target {
			t.Fatalf("Readlink = %q, %v", got, err)
		}
	})
}

func TestMemoryCreationPermissions(t *testing.T) {
	v := gofs.NewMemory()
	ownHandle(t, v)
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
		checkMutation(t, v.Mkdir(ctx, filePath, tc.security), nil)
		checkMode(filePath, fs.ModeDir|tc.dir)
		checkMutation(t, v.Remove(ctx, filePath), nil)
		checkMutation(t, v.CreateSymlink(ctx, filePath, gofs.NewLinkTarget("dest"), gofs.SymlinkOptions{Security: tc.security}), nil)
		checkMode(filePath, fs.ModeSymlink|tc.link)
		checkMutation(t, v.Remove(ctx, filePath), nil)
	}
}
