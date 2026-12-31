package native

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/asciimoth/gofs"
	"github.com/asciimoth/gofs/internal/fssupport"
)

func checkWin(t *testing.T, err, want error) {
	t.Helper()
	code, effect := gofs.Classify(err)
	if want == nil && err != nil || want != nil && (code != want || effect != gofs.EffectNone) {
		t.Fatalf("got %v (%v, %v), want %v", err, code, effect, want)
	}
}

// WindowsLegacyUnlinkRename exposes the bound fixture's capabilities to
// the external Windows tests without probing by deleting an open file.
func WindowsLegacyUnlinkRename(v gofs.FS) bool {
	return v.(*winView).root.legacyUnlinkRename()
}

func TestWindowsLegacyUnlinkRename(t *testing.T) {
	ctx := context.Background()
	host := t.TempDir()
	view, err := OpenLocal(host, LocalOptions{})
	checkWin(t, err, nil)
	defer view.Close()
	v := view.(*winView)
	// Force old NTFS on a private binding, including on modern hosts.
	v.root.localNTFS = true
	v.root.flags = 0x400
	if v.root.legacyUnlinkRename() {
		t.Fatal("ignored POSIX unlink and rename support")
	}
	v.root.flags = windows.FILE_PERSISTENT_ACLS
	if !v.root.legacyUnlinkRename() {
		t.Fatal("expected classic disposition and rename")
	}
	dir, p := gofs.MustPath("/dir"), gofs.MustPath("/dir/file")
	checkWin(t, v.Mkdir(ctx, dir, gofs.CreateSecurity{}), nil)
	sub, err := v.Sub(ctx, dir)
	checkWin(t, err, nil)
	if !WindowsLegacyUnlinkRename(sub) {
		t.Fatal("subview lost volume capabilities")
	}
	checkWin(t, sub.Close(), nil)
	file := filepath.Join(host, "dir", "file")
	checkWin(t, os.WriteFile(file, []byte("old"), 0600), nil)
	checkWin(t, v.Remove(ctx, dir), gofs.ErrNotEmpty)
	reader, err := v.Open(ctx, p, gofs.OpenOptions{})
	checkWin(t, err, nil)
	err = v.Remove(ctx, p)
	checkWin(t, reader.Close(), nil)
	if code, effect := gofs.Classify(err); code != nil || effect != gofs.EffectNone || !errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
		t.Fatalf("remove with open reader: %v (%v, %v)", err, code, effect)
	}
	checkWin(t, os.WriteFile(filepath.Join(host, "source"), []byte("new"), 0600), nil)
	source := gofs.MustPath("/source")
	checkWin(t, v.Rename(ctx, source, p, gofs.RenameOptions{}), gofs.ErrExist)
	checkWin(t, v.Rename(ctx, source, p, gofs.RenameOptions{Replace: true}), nil)
	data, err := os.ReadFile(file)
	if err != nil || string(data) != "new" {
		t.Fatalf("replacement = %q, %v", data, err)
	}
	checkWin(t, v.Remove(ctx, p), nil)
	checkWin(t, v.Remove(ctx, p), gofs.ErrNotExist)
	reused, err := v.Open(ctx, p, gofs.OpenOptions{Create: true, Exclusive: true})
	checkWin(t, err, nil)
	checkWin(t, reused.Close(), nil)
	checkWin(t, v.Remove(ctx, p), nil)
	checkWin(t, v.Remove(ctx, dir), nil)
	checkWin(t, v.Mkdir(ctx, dir, gofs.CreateSecurity{}), nil)
}

func TestWindowsLegacyRemovalReclaimedName(t *testing.T) {
	host := t.TempDir()
	v, err := OpenLocal(host, LocalOptions{})
	checkWin(t, err, nil)
	defer v.Close()
	s := winSlot{winBinding: v.(*winView).root, name: "reused"}
	s.localNTFS, s.flags = true, 0
	// Another creator claimed the name after deleting close.
	file := filepath.Join(host, s.name)
	checkWin(t, os.WriteFile(file, []byte("keep"), 0600), nil)
	w := winWalk{op: "Remove", path: gofs.MustPath("/reused")}
	err = w.finishRemoval(s, nil, nil)
	if code, effect := gofs.Classify(err); err == nil || code != nil || effect != gofs.EffectUnknown || w.applied {
		t.Fatalf("unconfirmed removal: %v (%v, %v)", err, code, effect)
	}
	data, err := os.ReadFile(file)
	if err != nil || string(data) != "keep" {
		t.Fatalf("reclaimed name = %q, %v", data, err)
	}
}

func TestWindowsSymlinkWithoutReparseSupport(t *testing.T) {
	ctx := context.Background()
	host := t.TempDir()
	checkWin(t, os.Mkdir(filepath.Join(host, "dir"), 0700), nil)
	v, err := OpenLocal(host, LocalOptions{})
	checkWin(t, err, nil)
	defer v.Close()
	v.(*winView).root.canReparse = false

	target := gofs.NewLinkTarget("missing")
	checkWin(t, v.CreateSymlink(ctx, gofs.MustPath("/dir"), target, gofs.SymlinkOptions{}), gofs.ErrExist)
	for _, directory := range []bool{false, true} {
		opts := gofs.SymlinkOptions{Directory: directory}
		checkWin(t, v.CreateSymlink(ctx, gofs.MustPath("/dir/new"), target, opts), gofs.ErrNotSupported)
	}
	entries, err := os.ReadDir(filepath.Join(host, "dir"))
	checkWin(t, err, nil)
	if len(entries) != 0 {
		t.Fatalf("unexpected publication or staging entry: %v", entries)
	}
}

func TestWindowsAnchorWithoutReadControl(t *testing.T) {
	ctx := context.Background()
	host := t.TempDir()
	name := filepath.Join(host, "data")
	checkWin(t, os.Mkdir(name, 0700), nil)
	view, err := OpenLocal(host, LocalOptions{})
	checkWin(t, err, nil)
	defer view.Close()
	parent := view.(*winView).root.h
	// Keep a handle with WRITE_DAC so cleanup can restore the original
	// descriptor even while fresh opens cannot read it.
	h, err := winExisting(parent, "data", windows.READ_CONTROL|windows.WRITE_DAC, winShare)
	checkWin(t, err, nil)
	defer windows.CloseHandle(h)
	old, err := windows.GetSecurityInfo(h, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	checkWin(t, err, nil)
	original, _, err := old.DACL()
	checkWin(t, err, nil)
	sd, err := windows.SecurityDescriptorFromString("D:(D;;RC;;;WD)(A;;FA;;;OW)")
	checkWin(t, err, nil)
	acl, _, err := sd.DACL()
	checkWin(t, err, nil)
	set := func(acl *windows.ACL) {
		t.Helper()
		checkWin(t, windows.SetSecurityInfo(h, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION, nil, nil, acl, nil), nil)
	}
	set(acl)
	defer set(original)
	probe, err := winExisting(parent, "data", winTraverse|windows.READ_CONTROL, winShare)
	if err == nil {
		checkWin(t, windows.CloseHandle(probe), nil)
		t.Skip("host does not enforce the owner rights denial")
	}
	checkWin(t, winFailure("Sub", gofs.Root(), err, false), gofs.ErrPermission)
	child, err := view.Sub(ctx, gofs.MustPath("/data"))
	checkWin(t, err, nil)
	defer child.Close()
	info, err := child.Lstat(ctx, gofs.Root())
	checkWin(t, err, nil)
	if !info.IsDir() || info.Owner.Set || info.Group.Set {
		t.Fatalf("expected a directory with unknown principals, got %+v", info)
	}
}

// Substitute disposable directories for drive anchors. Moving the drive
// table to another view must retain both failed and successful bindings.
func TestWindowsDriveTable(t *testing.T) {
	ctx := context.Background()
	drive := func(marker string) winBinding {
		dir := t.TempDir()
		checkWin(t, os.WriteFile(filepath.Join(dir, "marker"), []byte(marker), 0600), nil)
		v, err := OpenLocal(dir, LocalOptions{})
		checkWin(t, err, nil)
		return v.(*winView).root // transfer ownership
	}
	const mask = 1<<2 | 1<<3 | 1<<4
	c, d := drive("C"), drive("D")
	bind := func(letter byte) winBinding {
		switch letter {
		case 'C':
			return c
		case 'D':
			return d
		}
		return winBinding{err: windows.ERROR_ACCESS_DENIED}
	}
	v := winDriveTable(mask, bind)
	defer v.Close()
	// A stream guarantee only applies after routing. Even a drive that
	// failed to bind is a known directory at the virtual root.
	for _, tc := range []struct {
		name string
		want error
	}{
		{"/diskC", gofs.ErrIsDir},
		{"/diskE", gofs.ErrIsDir},
		{"/diskE/child", gofs.ErrPermission},
		{"/diskc/child", gofs.ErrNotExist},
		{"/diskC/marker", gofs.ErrNotSupported},
	} {
		f, err := v.Open(ctx, gofs.MustPath(tc.name), gofs.OpenOptions{Coherent: true})
		if f != nil {
			f.Close()
			t.Fatalf("coherent open of %q returned a file", tc.name)
		}
		checkWin(t, err, tc.want)
	}
	for _, p := range []gofs.Path{gofs.MustPath("/diskc"), gofs.MustPath("/diskC-old"), gofs.MustPath("/diskA"), gofs.MustPath("/C:/work")} {
		_, err := v.Lstat(ctx, p)
		checkWin(t, err, gofs.ErrNotExist)
	}
	for _, p := range []gofs.Path{gofs.MustPath("/absent"), gofs.MustPath("/diskC"), gofs.MustPath("/diskE")} {
		_, err := v.Open(ctx, p, gofs.OpenOptions{Create: true})
		checkWin(t, err, gofs.ErrPermission)
		checkWin(t, v.Mkdir(ctx, p, gofs.CreateSecurity{}), gofs.ErrPermission)
		checkWin(t, v.CreateSymlink(ctx, p, gofs.NewLinkTarget("x"), gofs.SymlinkOptions{}), gofs.ErrPermission)
		checkWin(t, v.Remove(ctx, p), gofs.ErrPermission)
		checkWin(t, v.Chmod(ctx, p, 0600), gofs.ErrPermission)
		checkWin(t, v.SetModTime(ctx, p, time.Now()), gofs.ErrPermission)
		for _, replace := range []bool{false, true} {
			opts := gofs.RenameOptions{Replace: replace}
			for _, q := range []gofs.Path{gofs.Root(), p, gofs.MustPath("/diskC/marker")} {
				checkWin(t, v.Rename(ctx, p, q, opts), gofs.ErrPermission)
				checkWin(t, v.Rename(ctx, q, p, opts), gofs.ErrPermission)
			}
		}
	}
	checkWin(t, v.Chmod(ctx, gofs.Root(), 0), gofs.ErrPermission)
	checkWin(t, v.SetModTime(ctx, gofs.Root(), time.Now()), gofs.ErrPermission)
	foreign := gofs.WithPrincipal(gofs.PrincipalID{Authority: "foreign", Scheme: "user", ID: "42"})
	checkWin(t, v.Chown(ctx, gofs.Root(), foreign, gofs.OptionalPrincipal{}), gofs.ErrPermission)
	work := gofs.MustPath("/diskC/diskD")
	checkWin(t, v.Mkdir(ctx, work, gofs.CreateSecurity{}), nil)
	nested, err := v.Sub(ctx, work)
	checkWin(t, err, nil)
	rootInfo, err := nested.Lstat(ctx, gofs.Root())
	checkWin(t, err, nil)
	checkWin(t, nested.Close(), nil)
	if rootInfo.MountProtected {
		t.Fatal("nested directory inherited drive protection")
	}
	file, err := v.Open(ctx, gofs.MustPath("/diskC/diskD/file"), gofs.OpenOptions{Write: true, Create: true})
	checkWin(t, err, nil)
	_, err = file.Write([]byte("nested"))
	checkWin(t, err, nil)
	checkWin(t, file.Close(), nil)
	checkWin(t, v.Rename(ctx, gofs.MustPath("/diskC/diskD/file"), gofs.MustPath("/diskC/moved"), gofs.RenameOptions{}), nil)
	checkWin(t, v.Remove(ctx, work), nil)
	_, err = v.Lstat(ctx, gofs.MustPath("/diskD/file"))
	checkWin(t, err, gofs.ErrNotExist)
	for _, pair := range [][2]string{{"/diskC/marker", "/diskD/new"}, {"/diskD/marker", "/diskC/new"}} {
		checkWin(t, v.Rename(ctx, gofs.MustPath(pair[0]), gofs.MustPath(pair[1]), gofs.RenameOptions{}), gofs.ErrCrossDevice)
	}
	_, err = v.Lstat(ctx, gofs.MustPath("/diskD/new"))
	checkWin(t, err, gofs.ErrNotExist)
	_, err = v.Sub(ctx, gofs.MustPath("/diskE"))
	checkWin(t, err, gofs.ErrPermission)
	_, err = v.Open(ctx, gofs.MustPath("/diskE/child"), gofs.OpenOptions{})
	checkWin(t, err, gofs.ErrPermission)
	for _, tc := range []struct {
		name string
		want error
	}{
		{"/diskE", gofs.ErrPermission},
		{"/diskc", gofs.ErrNotExist},
		{"/unmapped", gofs.ErrNotExist},
	} {
		p := gofs.MustPath(tc.name + "/folder/data")
		_, err := v.Lstat(ctx, p)
		checkWin(t, err, tc.want)
		var failure *gofs.OpError
		if !errors.As(err, &failure) || failure.Path != p || failure.Component != gofs.MustPath(tc.name) {
			t.Fatalf("lost drive prefix: %v", err)
		}
	}
	from, to := gofs.MustPath("/diskC/marker"), gofs.MustPath("/diskC/missing/deeper/file")
	err = v.Rename(ctx, from, to, gofs.RenameOptions{})
	checkWin(t, err, gofs.ErrNotExist)
	var failure *gofs.OpError
	if !errors.As(err, &failure) || failure.Path != from || failure.NewPath != to || failure.Component != gofs.MustPath("/diskC/missing") {
		t.Fatalf("missing destination prefix: %v", err)
	}
	for _, name := range []string{"/diskC", "/diskD", "/diskE"} {
		info, err := v.Lstat(ctx, gofs.MustPath(name))
		checkWin(t, err, nil)
		if !info.IsDir() || !info.MountProtected {
			t.Fatalf("%s: %+v", name, info)
		}
	}
	cur, err := v.OpenDir(ctx, gofs.Root())
	checkWin(t, err, nil)
	other, err := v.OpenDir(ctx, gofs.Root())
	checkWin(t, err, nil)
	peer, err := v.Sub(ctx, gofs.Root())
	checkWin(t, err, nil)
	defer peer.Close()
	sub, err := v.Sub(ctx, gofs.MustPath("/diskC"))
	checkWin(t, err, nil)
	defer sub.Close()
	checkWin(t, v.Close(), nil)
	c = drive("replacement")
	fresh := winDriveTable(1<<2, bind)
	defer fresh.Close()
	for _, name := range []string{"diskC", "diskD", "diskE"} {
		for _, cursor := range []gofs.Dir{cur, other} {
			batch, err := cursor.ReadDir(ctx, 1)
			checkWin(t, err, nil)
			if len(batch) != 1 || batch[0].Name.String() != name || !batch[0].Info.MountProtected || !batch[0].Info.IsDir() {
				t.Fatalf("drive %s: %+v", name, batch)
			}
		}
	}
	for _, cursor := range []gofs.Dir{cur, other} {
		if _, err := cursor.ReadDir(ctx, 1); err != io.EOF {
			t.Fatal(err)
		}
		checkWin(t, cursor.Close(), nil)
	}
	for _, tc := range []struct {
		v          gofs.FS
		name, want string
	}{{sub, "/marker", "C"}, {sub, "/moved", "nested"}, {peer, "/diskC/marker", "C"}, {fresh, "/diskC/marker", "replacement"}} {
		f, err := tc.v.Open(ctx, gofs.MustPath(tc.name), gofs.OpenOptions{})
		checkWin(t, err, nil)
		data, err := io.ReadAll(f)
		checkWin(t, err, nil)
		checkWin(t, f.Close(), nil)
		if string(data) != tc.want {
			t.Fatalf("got %q, want %q", data, tc.want)
		}
	}
	info, err := sub.Lstat(ctx, gofs.Root())
	checkWin(t, err, nil)
	if !info.MountProtected {
		t.Fatal("lost drive protection")
	}
	checkWin(t, peer.Remove(ctx, gofs.MustPath("/diskC/moved")), nil)
	_, err = sub.Lstat(ctx, gofs.MustPath("/moved"))
	checkWin(t, err, gofs.ErrNotExist)
	checkWin(t, peer.Close(), nil)
	checkWin(t, sub.Close(), nil)
}

func TestWindowsFileCloseFailure(t *testing.T) {
	v, err := OpenLocal(t.TempDir(), LocalOptions{})
	checkWin(t, err, nil)
	defer v.Close()
	p := gofs.MustPath("/data")
	for _, writable := range []bool{false, true} {
		file, err := v.Open(context.Background(), p, gofs.OpenOptions{Create: true, Write: writable})
		checkWin(t, err, nil)
		// Protect a real handle so CloseHandle fails without racing
		// another goroutine that might reuse a stale handle value.
		h := file.(*winFile).h
		const protectFromClose = 2
		checkWin(t, windows.SetHandleInformation(h, protectFromClose, protectFromClose), nil)
		err = file.Close()
		if err == nil {
			t.Fatal("closed a protected handle")
		}
		checkWin(t, windows.SetHandleInformation(h, protectFromClose, 0), nil)
		checkWin(t, windows.CloseHandle(h), nil)
		want := gofs.EffectNone
		if writable {
			want = gofs.EffectUnknown
		}
		code, effect := gofs.Classify(err)
		var failure *gofs.OpError
		if code != nil || effect != want || !errors.As(err, &failure) || failure.Op != "Close" || failure.Stage != "CloseHandle" || failure.Path != p || failure.Err == nil {
			t.Fatalf("writable %t: Close returned %v (%v, %v)", writable, err, code, effect)
		}
		checkWin(t, file.Close(), gofs.ErrClosed)
		if n, err := file.Read(nil); n != 0 || err != gofs.ErrClosed {
			t.Fatalf("read after failed close: %d, %v", n, err)
		}
		if n, err := file.Write(nil); n != 0 || err != gofs.ErrClosed {
			t.Fatalf("write after failed close: %d, %v", n, err)
		}
	}
}

func TestWindowsNativeFailures(t *testing.T) {
	p := gofs.MustPath("/dir/entry")
	// Several distinct NT failures project to ERROR_ACCESS_DENIED. A
	// pending deletion must never become evidence of an ACL refusal.
	for _, status := range []windows.NTStatus{windows.STATUS_DELETE_PENDING, windows.STATUS_FILE_DELETED, windows.STATUS_CANNOT_DELETE} {
		err := winFailure("Open", p, status, false)
		if code, effect := gofs.Classify(err); code != nil || effect != gofs.EffectNone ||
			!errors.Is(err, status) || !errors.Is(err, status.Errno()) {
			t.Errorf("status %#x: %v (%v, %v)", uint32(status), err, code, effect)
		}
	}
	for _, status := range []windows.NTStatus{windows.STATUS_FILE_IS_A_DIRECTORY, windows.STATUS_NOT_A_DIRECTORY, windows.STATUS_OBJECT_NAME_COLLISION} {
		err := winCreateFailure("Open", p, status)
		checkWin(t, err, gofs.ErrExist)
		if !errors.Is(err, status) || !errors.Is(err, status.Errno()) {
			t.Fatalf("lost native status or Win32 error: %v", err)
		}
	}
	binding := winCloseError("OpenLocal", gofs.Path{}, gofs.ErrNotDir, io.ErrClosedPipe, false)
	failure := winFailure("Open", p, binding, false).(*gofs.OpError)
	if failure.Op != "Open" || failure.Path != p || binding.(*gofs.OpError).Op != "OpenLocal" ||
		!errors.Is(failure, io.ErrClosedPipe) || !errors.Is(failure, gofs.ErrNotDir) {
		t.Fatalf("lost public operands or changed stored failure: %v, %v", binding, failure)
	}
	for _, tc := range []struct{ native, code error }{
		{windows.ERROR_DIR_NOT_EMPTY, gofs.ErrNotEmpty}, {windows.ERROR_INVALID_NAME, gofs.ErrInvalidName}, {windows.ERROR_DIRECTORY, gofs.ErrNotDir},
		{windows.ERROR_NOT_SUPPORTED, gofs.ErrNotSupported}, {windows.ERROR_FILENAME_EXCED_RANGE, gofs.ErrNameTooLong},
		{windows.ERROR_NOT_SAME_DEVICE, gofs.ErrCrossDevice}, {windows.STATUS_ACCESS_DENIED, gofs.ErrPermission},
		{windows.STATUS_OBJECT_NAME_COLLISION, gofs.ErrExist}, {windows.ERROR_PRIVILEGE_NOT_HELD, gofs.ErrPermission},
	} {
		err := winFailure("Open", gofs.Root(), tc.native, true)
		checkWin(t, err, tc.code)
		if !errors.Is(err, tc.native) {
			t.Fatalf("lost %v", tc.native)
		}
	}
	removal := winWalk{op: "Remove", path: p}
	for _, tc := range []struct {
		err  error
		want gofs.Effect
	}{
		{winFailure("Rename", gofs.Root(), windows.STATUS_SHARING_VIOLATION, true), gofs.EffectNone},
		{winFailure("Rename", gofs.Root(), windows.STATUS_DELETE_PENDING, true), gofs.EffectNone},
		{winFailure("Rename", gofs.Root(), windows.STATUS_IO_DEVICE_ERROR, true), gofs.EffectUnknown},
		{winWriteFailure(p, windows.ERROR_NOT_SUPPORTED, 1), gofs.EffectPartial},
		{removal.finishRemoval(winSlot{}, nil, io.ErrClosedPipe), gofs.EffectUnknown},
		{removal.finishRemoval(winSlot{}, gofs.ErrPermission, io.ErrClosedPipe), gofs.EffectNone},
		{winCloseError("Open", gofs.Root(), gofs.ErrPermission, io.ErrClosedPipe, false), gofs.EffectNone},
	} {
		if code, effect := gofs.Classify(tc.err); code != nil || effect != tc.want {
			t.Errorf("%v: got %v, %v", tc.err, code, effect)
		}
	}
	if removal.applied {
		t.Fatal("reported removal before a successful deleting close")
	}
	checkWin(t, removal.finishRemoval(winSlot{}, nil, nil), nil)
	err := winCloseError("Remove", p, nil, io.ErrClosedPipe, removal.applied)
	if code, effect := gofs.Classify(err); code != nil || effect != gofs.EffectApplied {
		t.Fatalf("parent close after removal: %v (%v, %v)", err, code, effect)
	}
	if winSize(windows.ByHandleFileInformation{FileSizeHigh: 1 << 31}) >= 0 {
		t.Fatal("negative native size accepted")
	}
	if winSize(windows.ByHandleFileInformation{FileSizeHigh: 1, FileSizeLow: 5}) != 1<<32+5 {
		t.Fatal("lost part of a 64-bit size")
	}
	if winChunk(1<<30+1) != 1<<30 || winChunk(1<<30-1) != 1<<30-1 {
		t.Fatal("oversized native transfer")
	}
	for _, count := range []int{0, 1} {
		err := winWriteFailure(p, windows.ERROR_ACCESS_DENIED, count)
		want := gofs.EffectNone
		if count != 0 {
			want = gofs.EffectPartial
		}
		if code, effect := gofs.Classify(err); code != gofs.ErrPermission || effect != want {
			t.Fatalf("write after %d bytes: %v, %v", count, code, effect)
		}
	}
}

func TestWindowsMissingLeaf(t *testing.T) {
	p := gofs.MustPath("/dir/file")
	for _, tc := range []struct {
		cause  error
		vacant bool
	}{
		{windows.STATUS_NO_SUCH_FILE, true},
		{windows.STATUS_OBJECT_NAME_NOT_FOUND, true},
		{windows.ERROR_FILE_NOT_FOUND, true},
		{windows.STATUS_OBJECT_PATH_NOT_FOUND, false},
		{windows.ERROR_PATH_NOT_FOUND, false},
	} {
		err := winFailure("Lstat", p, tc.cause, false)
		checkWin(t, err, gofs.ErrNotExist)
		if !errors.Is(err, tc.cause) || winMissingLeaf(tc.cause) != tc.vacant || winMissingLeaf(err) {
			t.Errorf("lookup %v: got %v, want raw leaf absence %v", tc.cause, err, tc.vacant)
		}
	}
}

func TestWindowsHandleFailureIsNotVacancy(t *testing.T) {
	p := gofs.MustPath("/dir/file")
	for _, cause := range []error{windows.ERROR_FILE_NOT_FOUND, windows.STATUS_OBJECT_NAME_NOT_FOUND} {
		// The same native status at the name lookup does establish absence.
		checkWin(t, winFailure("Open", p, cause, false), gofs.ErrNotExist)
		err := winHandleError("FileAttributeTagInfo", cause, false)
		if winCode(err) != nil {
			t.Fatalf("type check can trigger creation or skip a child: %v", err)
		}
		for _, failure := range []error{
			winFailure("Open", p, err, false),
			winLookupFailure("ReadDir", p.Parent(), p, err),
		} {
			code, effect := gofs.Classify(failure)
			if code != nil || effect != gofs.EffectNone || !errors.Is(failure, cause) || failure.(*gofs.OpError).Stage != "FileAttributeTagInfo" {
				t.Fatalf("lost handle failure: %v (%v, %v)", failure, code, effect)
			}
		}
		writeErr := winWriteFailure(p, winHandleError("WriteFile", cause, true), 0)
		if code, effect := gofs.Classify(writeErr); code != nil || effect != gofs.EffectUnknown || !errors.Is(writeErr, cause) {
			t.Fatalf("write failure: %v (%v, %v)", writeErr, code, effect)
		}
	}
}

func TestWindowsRenameFailure(t *testing.T) {
	const stage = "FileRenameInformation"
	for _, tc := range []struct {
		status windows.NTStatus
		code   error
		effect gofs.Effect
	}{
		{windows.STATUS_OBJECT_NAME_COLLISION, gofs.ErrExist, gofs.EffectNone},
		{windows.STATUS_NOT_SAME_DEVICE, gofs.ErrCrossDevice, gofs.EffectNone},
		{windows.STATUS_INVALID_INFO_CLASS, gofs.ErrNotSupported, gofs.EffectNone},
		{windows.STATUS_SHARING_VIOLATION, nil, gofs.EffectNone},
		{windows.STATUS_OBJECT_NAME_NOT_FOUND, nil, gofs.EffectUnknown},
		{windows.STATUS_OBJECT_PATH_NOT_FOUND, nil, gofs.EffectUnknown},
		{windows.STATUS_NO_SUCH_FILE, nil, gofs.EffectUnknown},
	} {
		for _, op := range []string{"Rename", "CreateSymlink"} {
			path := gofs.MustPath("/dir/file")
			err := winFailure(op, path, winRenameError(stage, tc.status), true)
			var failure *gofs.OpError
			code, effect := gofs.Classify(err)
			if code != tc.code || effect != tc.effect || !errors.Is(err, tc.status) || !errors.Is(err, tc.status.Errno()) ||
				!errors.As(err, &failure) || failure.Stage != stage || failure.Op != op || failure.Path != path {
				t.Errorf("%s status %#x: %v (%v, %v)", op, tc.status, err, code, effect)
			}
		}
	}
}

func TestWindowsDispositionFailure(t *testing.T) {
	p := gofs.MustPath("/dir/file")
	for _, tc := range []struct {
		status windows.NTStatus
		code   error
		effect gofs.Effect
	}{
		{windows.STATUS_DIRECTORY_NOT_EMPTY, gofs.ErrNotEmpty, gofs.EffectNone},
		{windows.STATUS_INVALID_INFO_CLASS, gofs.ErrNotSupported, gofs.EffectNone},
		{windows.STATUS_ACCESS_DENIED, gofs.ErrPermission, gofs.EffectNone},
		{windows.STATUS_SHARING_VIOLATION, nil, gofs.EffectNone},
		{windows.STATUS_OBJECT_NAME_NOT_FOUND, nil, gofs.EffectUnknown},
		{windows.STATUS_OBJECT_PATH_NOT_FOUND, nil, gofs.EffectUnknown},
	} {
		const stage = "FileDispositionInformationEx"
		err := winFailure("Remove", p, winDispositionError(stage, tc.status), true)
		var failure *gofs.OpError
		code, effect := gofs.Classify(err)
		if code != tc.code || effect != tc.effect || !errors.Is(err, tc.status) || !errors.Is(err, tc.status.Errno()) ||
			!errors.As(err, &failure) || failure.Op != "Remove" || failure.Path != p || failure.Stage != stage {
			t.Errorf("status %#x: %v (%v, %v)", uint32(tc.status), err, code, effect)
		}
	}
}

func TestWindowsCleanupPreservesOperands(t *testing.T) {
	from, to := gofs.MustPath("/file"), gofs.MustPath("/missing/new")
	prior := winLookupFailure("Rename", from, to.Parent(), windows.STATUS_OBJECT_NAME_NOT_FOUND).(*gofs.OpError)
	prior.NewPath = to
	err := winCloseError("Rename", from, prior, io.ErrClosedPipe, false)
	var failure *gofs.OpError
	if code, effect := gofs.Classify(err); code != nil || effect != gofs.EffectNone ||
		!errors.Is(err, io.ErrClosedPipe) || !errors.Is(err, gofs.ErrNotExist) || !errors.As(err, &failure) ||
		failure.Path != from || failure.NewPath != to || failure.Component != to.Parent() {
		t.Fatalf("lost rename diagnostic on cleanup: %v (%v, %v)", err, code, effect)
	}
}

func TestWindowsProtectedRenameOperands(t *testing.T) {
	v := winDriveTable(0, nil)
	defer v.Close()
	from, to := gofs.MustPath("/diskC/old"), gofs.MustPath("/new")
	for _, pair := range [][2]gofs.Path{{from, to}, {to, from}, {gofs.Root(), from}, {from, gofs.Root()}} {
		err := v.Rename(context.Background(), pair[0], pair[1], gofs.RenameOptions{})
		checkWin(t, err, gofs.ErrPermission)
		var failure *gofs.OpError
		if !errors.As(err, &failure) || failure.Op != "Rename" || failure.Path != pair[0] || failure.NewPath != pair[1] {
			t.Fatalf("lost operands for %v: %v", pair, err)
		}
	}
}

// Exercise both owner policies even on hosts where the current token
// defaults to a group and the public API must decline private creation.
func TestWindowsOwnerDescriptor(t *testing.T) {
	user, err := windows.StringToSid("S-1-5-21-111-222-333-1001")
	checkWin(t, err, nil)
	group, err := windows.StringToSid("S-1-5-32-544")
	checkWin(t, err, nil)
	want := gofs.WithPrincipal(gofs.PrincipalID{Authority: "windows", Scheme: "windows-sid", ID: "S-1-5-21-111-222-333-1001"})
	if winPrincipal(user) != want || winPrincipal(nil) != (gofs.OptionalPrincipal{}) {
		t.Fatal("incorrect SID projection")
	}
	for _, owner := range []*windows.SID{nil, group} {
		sd, err := winOwnerDescriptor(user, owner)
		checkWin(t, err, gofs.ErrNotSupported)
		if sd != nil {
			t.Fatal("descriptor issued for missing or group owner")
		}
	}
	sd, err := winOwnerDescriptor(user, user)
	checkWin(t, err, nil)
	owner, _, err := sd.Owner()
	checkWin(t, err, nil)
	control, _, err := sd.Control()
	checkWin(t, err, nil)
	acl, _, err := sd.DACL()
	checkWin(t, err, nil)
	if !user.Equals(owner) || control&windows.SE_DACL_PROTECTED == 0 || acl == nil || acl.AceCount != 1 {
		t.Fatal(sd.String())
	}
	var ace *windows.ACCESS_ALLOWED_ACE
	checkWin(t, windows.GetAce(acl, 0, &ace), nil)
	const fullAccess = 0x1f01ff // FILE_ALL_ACCESS
	if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE || ace.Header.AceFlags != 0 ||
		ace.Mask != fullAccess || !user.Equals((*windows.SID)(unsafe.Pointer(&ace.SidStart))) {
		t.Fatal(sd.String())
	}
}

func TestWindowsDirectoryResult(t *testing.T) {
	buf := make([]byte, 128)
	for _, count := range []uintptr{1, 127, 128} {
		data, err := winDirectoryResult(buf, count, 0)
		if err != nil || uintptr(len(data)) != count || &data[0] != &buf[0] {
			t.Fatalf("successful query for %d bytes: %d, %v", count, len(data), err)
		}
	}
	for _, tc := range []struct {
		status windows.NTStatus
		count  uintptr
		code   error
	}{
		{windows.STATUS_OBJECT_NAME_NOT_FOUND, 0, nil},
		{windows.STATUS_OBJECT_PATH_NOT_FOUND, 0, nil},
		{windows.STATUS_ACCESS_DENIED, 0, gofs.ErrPermission},
		{windows.STATUS_BUFFER_OVERFLOW, 128, gofs.ErrNameTooLong},
		{windows.STATUS_BUFFER_TOO_SMALL, 0, gofs.ErrNameTooLong},
		{0, 0, nil},
		{0, ^uintptr(0), nil},
	} {
		data, err := winDirectoryResult(buf, tc.count, tc.status)
		var cause error = tc.status
		if tc.status == 0 {
			cause = io.ErrUnexpectedEOF
		}
		code, effect := gofs.Classify(err)
		if data != nil || code != tc.code || effect != gofs.EffectNone || !errors.Is(err, cause) {
			t.Errorf("status %#x, count %d: got %d bytes, %v (%v, %v)", tc.status, tc.count, len(data), err, code, effect)
		}
	}
}

func TestWindowsCursorFailure(t *testing.T) {
	ctx := context.Background()
	host := t.TempDir()
	checkWin(t, os.WriteFile(filepath.Join(host, "good"), nil, 0600), nil)
	v, err := OpenLocal(host, LocalOptions{})
	checkWin(t, err, nil)
	defer v.Close()
	for _, limit := range []int{0, 2} {
		dir, err := v.OpenDir(ctx, gofs.Root())
		checkWin(t, err, nil)
		d := dir.(*winDir)
		d.pending = append(winTestRecord("vanished", 80), winTestRecord("good", 72)...)
		bad := winTestRecord("NUL", 0)
		if limit == 0 {
			// Unpaired high surrogate followed by an ordinary letter.
			bad[64], bad[65] = 0, 0xd8
		}
		d.pending = append(d.pending, bad...)
		entries, err := d.ReadDir(ctx, limit)
		if len(entries) != 1 || entries[0].Name.String() != "good" {
			t.Fatal(entries)
		}
		if limit > 0 {
			checkWin(t, err, nil)
			_, err = d.ReadDir(ctx, 1)
		}
		checkWin(t, err, gofs.ErrInvalidName)
		var failure *gofs.OpError
		if !errors.As(err, &failure) || failure.Path != gofs.Root() ||
			limit > 0 && failure.Component != gofs.MustPath("/NUL") || limit == 0 && failure.Component.IsValid() {
			t.Fatalf("bad entry diagnostic: %+v", failure)
		}
		if limit == 0 && !strings.Contains(err.Error(), "00d855004c00") {
			t.Fatalf("lost malformed UTF-16 name: %v", err)
		}
		if _, again := d.ReadDir(ctx, 0); again != err {
			t.Fatalf("terminal error changed: %v", again)
		}
		checkWin(t, d.Close(), nil)
		checkWin(t, d.Close(), gofs.ErrClosed)
		_, err = d.ReadDir(ctx, 1)
		checkWin(t, err, gofs.ErrClosed)
	}
}

func TestWindowsModTimeRefusal(t *testing.T) {
	v, err := OpenLocal(t.TempDir(), LocalOptions{})
	checkWin(t, err, nil)
	defer v.Close()
	ctx := context.Background()
	before, err := v.Lstat(ctx, gofs.Root())
	checkWin(t, err, nil)
	for _, stamp := range []time.Time{time.Time{}, time.Unix(-11644473600, 0), time.Unix(-11644473600, 99), time.Unix(1<<60, 0)} {
		checkWin(t, v.SetModTime(ctx, gofs.Root(), stamp), gofs.ErrNotSupported)
		after, err := v.Lstat(ctx, gofs.Root())
		checkWin(t, err, nil)
		if !after.ModTimeKnown || !after.ModTime.Equal(before.ModTime) {
			t.Fatalf("refusing %v changed the root timestamp from %v to %v", stamp, before.ModTime, after.ModTime)
		}
	}
}

func FuzzWindowsDriveTable(f *testing.F) {
	f.Add(uint32(1<<25), "diskZ")
	f.Add(uint32(0), "diskA")
	for _, name := range []string{"diskA", "diskC", "diskD", "diskB", "diskc", "diskC-old", "diskZ", "NUL", "\xff"} {
		f.Add(uint32(13), name)
	}
	f.Fuzz(func(t *testing.T, mask uint32, name string) {
		if !fssupport.ValidName(name) || len(name) > 256 {
			return
		}
		ctx := context.Background()
		v := winDriveTable(mask, func(byte) winBinding { return winBinding{err: windows.ERROR_ACCESS_DENIED} })
		d, err := v.OpenDir(ctx, gofs.Root())
		checkWin(t, err, nil)
		peer, err := v.Sub(ctx, gofs.Root())
		checkWin(t, err, nil)
		checkWin(t, v.Close(), nil)
		defer peer.Close()
		entries, err := d.ReadDir(ctx, 0)
		checkWin(t, err, nil)
		checkWin(t, d.Close(), nil)
		present := false
		for i := 0; i < 26; i++ {
			if mask&(1<<i) == 0 {
				continue
			}
			want := "disk" + string(rune('A'+i))
			if len(entries) == 0 || entries[0].Name.String() != want || !entries[0].Info.IsDir() || !entries[0].Info.MountProtected {
				t.Fatalf("mask %#x: expected protected %s, got %v", mask, want, entries)
			}
			present = present || want == name
			entries = entries[1:]
		}
		if len(entries) != 0 {
			t.Fatalf("mask %#x: extra drives %v", mask, entries)
		}
		p := gofs.MustPath("/" + name)
		_, err = peer.Lstat(ctx, p)
		if present {
			checkWin(t, err, nil)
			_, err = peer.Open(ctx, p, gofs.OpenOptions{})
			checkWin(t, err, gofs.ErrIsDir)
			_, err = peer.Readlink(ctx, p)
			checkWin(t, err, gofs.ErrNotSymlink)
			_, err = peer.Sub(ctx, p)
			checkWin(t, err, gofs.ErrPermission)
			_, err = peer.OpenDir(ctx, p)
			checkWin(t, err, gofs.ErrPermission)
		} else {
			checkWin(t, err, gofs.ErrNotExist)
		}
		checkWin(t, peer.Remove(ctx, p), gofs.ErrPermission)
		checkWin(t, peer.Rename(ctx, p, p, gofs.RenameOptions{Replace: true}), gofs.ErrPermission)
		checkWin(t, peer.Chmod(ctx, gofs.Root(), 0600), gofs.ErrPermission)
	})
}

// Compare both conversions to the host clock representation. A round trip
// through the adapter alone can hide a shared epoch or tick-rate error.
func FuzzWindowsModTime(f *testing.F) {
	f.Add(uint32(0), uint32(0))
	f.Add(uint32(1600000000), uint32(123456789))
	f.Add(uint32(2147483647), uint32(999999999))
	f.Fuzz(func(t *testing.T, seconds, nanos uint32) {
		host := t.TempDir()
		file := filepath.Join(host, "stamp")
		checkWin(t, os.WriteFile(file, nil, 0600), nil)
		v, err := OpenLocal(host, LocalOptions{})
		checkWin(t, err, nil)
		defer v.Close()
		ctx := context.Background()
		p := gofs.MustPath("/stamp")
		stamp := time.Unix(int64(seconds), int64(nanos%1e9))
		checkWin(t, v.SetModTime(ctx, p, stamp), nil)
		native, err := os.Stat(file)
		checkWin(t, err, nil)
		info, err := v.Lstat(ctx, p)
		checkWin(t, err, nil)
		want := stamp.Truncate(100 * time.Nanosecond)
		if !native.ModTime().Equal(want) || !info.ModTimeKnown || !info.ModTime.Equal(want) {
			t.Fatalf("set %v: host %v, view %+v", stamp, native.ModTime(), info)
		}
		if !info.SizeKnown || info.Size != 0 {
			t.Fatalf("empty file size: %+v", info)
		}
	})
}

func TestWindowsFileID(t *testing.T) {
	host := t.TempDir()
	view, err := OpenLocal(host, LocalOptions{})
	checkWin(t, err, nil)
	defer view.Close()
	root := view.(*winView).root.h
	dup, err := winDup(root)
	checkWin(t, err, nil)
	defer windows.CloseHandle(dup)

	file, err := os.CreateTemp(host, "child")
	checkWin(t, err, nil)
	defer file.Close()
	same, err := winSameFile(root, dup)
	checkWin(t, err, nil)
	if !same {
		t.Fatal("duplicate handle has a different file ID")
	}
	same, err = winSameFile(root, windows.Handle(file.Fd()))
	checkWin(t, err, nil)
	if same {
		t.Fatal("directory and its child have the same file ID")
	}
}

func TestWindowsInvalidHandle(t *testing.T) {
	ctx := context.Background()
	p := gofs.MustPath("/file")
	f := winFile{h: windows.InvalidHandle, path: p, read: true, write: true}
	check := func(op, stage string, n int64, err error, effect gofs.Effect) {
		t.Helper()
		var failure *gofs.OpError
		if n != 0 || !errors.As(err, &failure) || failure.Op != op || failure.Stage != stage || failure.Path != p || failure.Effect != effect || failure.Err == nil {
			t.Fatalf("%s: got %d, %+v", op, n, err)
		}
	}
	size, err := f.Size(ctx)
	check("Size", "GetFileInformationByHandle", size, err, gofs.EffectNone)
	check("Truncate", "FileEndOfFileInformation", 0, f.Truncate(ctx, 1), gofs.EffectUnknown)
	n, err := f.Read(make([]byte, 1))
	check("Read", "ReadFile", int64(n), err, gofs.EffectNone)
	n, err = f.Write([]byte("x"))
	check("Write", "WriteFile", int64(n), err, gofs.EffectUnknown)
	f.appendMode = true
	n, err = f.Write([]byte("x"))
	check("Write", "NtWriteFile", int64(n), err, gofs.EffectUnknown)
	if winLocalDisk(f.h) {
		t.Fatal("invalid handle reported as a local disk")
	}
	if info, err := winInfo(f.h, true); info != (gofs.Info{}) || err == nil {
		t.Fatalf("metadata from invalid handle: %+v, %v", info, err)
	}
	v, err := OpenLocal(t.TempDir(), LocalOptions{})
	checkWin(t, err, nil)
	defer v.Close()
	h := v.(*winView).root.h
	for _, pair := range [][2]windows.Handle{{h, f.h}, {f.h, h}} {
		same, err := winSameFile(pair[0], pair[1])
		var failure *gofs.OpError
		if same || !errors.As(err, &failure) || failure.Stage != "FileIdInfo" || failure.Effect != gofs.EffectNone {
			t.Fatalf("comparison with invalid handle: %t, %v", same, err)
		}
	}
}

func TestWindowsObjectName(t *testing.T) {
	// An empty name reopens a directory. Each supplementary rune needs
	// two UTF-16 code units, so byte and rune counts are insufficient.
	full := strings.Repeat("😀", 16383)
	for _, tc := range []struct {
		name string
		size uint16
	}{{"", 0}, {"a😀", 6}, {full, 65532}} {
		text, err := winObjectName(tc.name)
		if err != nil || text == nil || text.Length != tc.size || text.MaximumLength != tc.size+2 {
			t.Fatalf("wrong NT string lengths for %d UTF-8 bytes, error %v", len(tc.name), err)
		}
		wide := unsafe.Slice(text.Buffer, text.MaximumLength/2)
		if wide[len(wide)-1] != 0 || windows.UTF16ToString(wide) != tc.name {
			t.Fatalf("lost name or terminator for %d UTF-8 bytes", len(tc.name))
		}
	}
	for _, name := range []string{full + "x", strings.Repeat("a", 32768)} {
		if text, err := winObjectName(name); text != nil || err != windows.STATUS_NAME_TOO_LONG {
			t.Fatalf("oversized name returned %p, %v", text, err)
		}
	}
}

func TestWindowsNativeNames(t *testing.T) {
	b := winBinding{limit: 2}
	for _, s := range []string{"NUL", "abc", "😀x"} {
		if h, err := b.anchor(s); h != 0 || err != gofs.ErrNameTooLong {
			t.Fatalf("anchor %q: %v, %v", s, h, err)
		}
		if h, err := b.directory(s, winTraverse, winShare); h != 0 || err != gofs.ErrNameTooLong {
			t.Fatalf("directory %q: %v, %v", s, h, err)
		}
	}
	if h, err := winOpenAt(0, "a\x00b", winRequest{}); h != 0 || err == nil {
		t.Fatalf("invalid native open: %v, %v", h, err)
	}
	if err := winRename(windows.InvalidHandle, winSlot{name: "a\x00b"}, false); err == nil {
		t.Fatal("accepted embedded NUL")
	}
}
