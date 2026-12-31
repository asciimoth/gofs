package native

import (
	"context"
	"errors"
	"io"
	"os"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/asciimoth/gofs"
)

func expectLinuxFailure(t *testing.T, err, errorCode, errorCause error, effect gofs.Effect) {
	t.Helper()
	expectLocalFailure(t, err, errorCode, errorCause, effect)
}

func TestLinuxOpenOperandBounds(t *testing.T) {
	root, err := os.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	for _, tc := range []struct {
		name string
		want error
	}{
		{linuxRelative(gofs.Path{}), gofs.ErrInvalidPath},
		{strings.Repeat("a", unix.PathMax), syscall.ENAMETOOLONG},
		{strings.Repeat("\x00", unix.PathMax+1), syscall.ENAMETOOLONG},
	} {
		fd, err := linuxOpenat2(root, tc.name, linuxPath, 0)
		if fd != nil || err != tc.want {
			t.Fatalf("open operand of length %d = (%v, %v), want (nil, %v)", len(tc.name), fd, err, tc.want)
		}
	}
}

func TestLinuxStreamAccessFlags(t *testing.T) {
	for _, tc := range []struct {
		opts   gofs.OpenOptions
		access int
	}{
		{gofs.OpenOptions{}, unix.O_RDONLY},
		{gofs.OpenOptions{Read: true}, unix.O_RDONLY},
		{gofs.OpenOptions{Write: true}, unix.O_WRONLY},
		{gofs.OpenOptions{Read: true, Write: true}, unix.O_RDWR},
	} {
		flags := streamFlags(tc.opts)
		for _, mode := range []uint64{flags.regular, flags.nonblock, flags.create, uint64(flags.reopen)} {
			if int(mode&unix.O_ACCMODE) != tc.access {
				t.Errorf("stream flags for %+v = %#x, want access %#x", tc.opts, mode, tc.access)
			}
		}
	}
}

func TestLinuxStreamDiagnosticQuotesOperand(t *testing.T) {
	host := t.TempDir()
	const name = "line\nraw\xff"
	if err := os.WriteFile(host+"/"+name, nil, 0600); err != nil {
		t.Fatal(err)
	}
	root, err := os.Open(host)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	// Read on a metadata descriptor deterministically produces a PathError.
	fd, err := linuxOpenat2(root, name, linuxLstatFlags, 0)
	if err != nil {
		t.Fatal(err)
	}
	p := gofs.MustPath("/" + name)
	f := localFile{file: fd, path: p, read: true}
	defer f.Close()
	_, err = f.Read(make([]byte, 1))
	expectLinuxFailure(t, err, nil, syscall.EBADF, gofs.EffectNone)
	var native *os.PathError
	if !errors.As(err, &native) || !strings.Contains(err.Error(), strconv.Quote(p.String())) || strings.Contains(err.Error(), name) {
		t.Fatalf("expected quoted operand and native cause, got %q", err)
	}
}

func TestLinuxProbeFailures(t *testing.T) {
	dir, err := os.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	for _, tc := range []struct {
		errno syscall.Errno
		code  error
	}{
		{syscall.ENOSYS, gofs.ErrNotSupported}, {syscall.EINVAL, gofs.ErrNotSupported}, {syscall.EACCES, gofs.ErrPermission},
		{syscall.EIO, nil}, {syscall.ENOENT, nil}, {syscall.EXDEV, nil}, {syscall.ENOTDIR, nil},
	} {
		count := 0
		probe := func(dir *os.File, name string, flags uint64, mode uint32) (*os.File, error) {
			count++
			if name != "." || flags != linuxPath|syscall.O_DIRECTORY || mode != 0 {
				t.Fatal(name, flags, mode)
			}
			return nil, tc.errno
		}
		fd, err := bindLocal(gofs.Root(), probe)
		if fd != nil || count != 1 {
			t.Fatal(fd, count)
		}
		expectLinuxFailure(t, err, tc.code, tc.errno, gofs.EffectNone)

		base, err := localBorrow(dir)
		if err != nil {
			t.Fatal(err)
		}
		fd, err = bindLocalBase(base, "OpenLocalFromFile", gofs.Root(), probe)
		if fd != nil || count != 2 || base.Fd() != ^uintptr(0) {
			t.Fatal(fd, count, base)
		}
		expectLinuxFailure(t, err, tc.code, tc.errno, gofs.EffectNone)
	}
}

// A failed descriptor handoff must never publish a view backed by a nil file.
func TestLinuxBindMissingDescriptor(t *testing.T) {
	fd, err := bindLocal(gofs.Root(), func(*os.File, string, uint64, uint32) (*os.File, error) {
		return nil, nil
	})
	if fd != nil || !errors.Is(err, syscall.EBADF) {
		t.Fatalf("bindLocal returned (%v, %v), want nil and EBADF", fd, err)
	}
}

// A bad descriptor at any selection step must stop the operation before
// insertion. In particular a failed confirmation cannot establish vacancy.
var retiredSelections = []string{"bind", "probe", "parent", "pin", "confirmation"}

func TestLinuxRetiredSelection(t *testing.T) {
	for _, stage := range retiredSelections {
		t.Run(stage, func(t *testing.T) {
			checkRetiredSelection(t, stage, syscall.ENOENT)
		})
	}
}

func FuzzLinuxRetiredSelection(f *testing.F) {
	for i := range retiredSelections {
		f.Add(byte(i), byte(i))
	}
	f.Fuzz(func(t *testing.T, stage, cause byte) {
		causes := [...]error{syscall.ENOENT, syscall.EISDIR, syscall.ELOOP, syscall.EXDEV, syscall.ENXIO, linuxWrongType()}
		checkRetiredSelection(t, retiredSelections[int(stage)%len(retiredSelections)], causes[int(cause)%len(causes)])
	})
}

func checkRetiredSelection(t *testing.T, stage string, cause error) {
	t.Helper()
	host := t.TempDir()
	fd, err := os.Open(host)
	if err != nil {
		t.Fatal(err)
	}
	if err := fd.Close(); err != nil {
		t.Fatal(err)
	}
	open := func(_ *os.File, name string, flags uint64, _ uint32) (*os.File, error) {
		if flags&syscall.O_CREAT != 0 {
			t.Fatal("attempted insertion after failed selection")
		}
		if name == "." && stage == "pin" {
			return nil, syscall.EINVAL // Require a pinned reopen.
		}
		if stage == "confirmation" && flags&linuxRegular != 0 {
			if name == "." {
				return nil, linuxWrongType()
			}
			return nil, cause
		}
		return fd, nil
	}
	p := gofs.MustPath("/dir/file")
	var result *os.File
	if stage == "bind" {
		result, err = bindLocal(p, open)
		var op *gofs.OpError
		if !errors.As(err, &op) || op.Op != "OpenLocal" || op.Path != p || op.Stage != "release probe" {
			t.Fatalf("failed probe release = %v", err)
		}
	} else {
		root, openErr := os.Open(host)
		if openErr != nil {
			t.Fatal(openErr)
		}
		opts := gofs.OpenOptions{Write: true, Create: true, Exclusive: stage == "parent"}
		result, err = openLocalStream(context.Background(), root, p, opts, open, linuxReopen)
	}
	if result != nil {
		result.Close()
		t.Fatal("published invalid descriptor")
	}
	if stage == "pin" || stage == "confirmation" {
		// Both stat and cleanup failed, so neither cause describes the whole operation.
		expectLinuxFailure(t, err, nil, syscall.EBADF, gofs.EffectNone)
		if !errors.Is(err, os.ErrClosed) {
			t.Fatalf("lost cleanup failure: %v", err)
		}
	} else {
		expectLinuxFailure(t, err, gofs.ErrClosed, os.ErrClosed, gofs.EffectNone)
	}
	if stage == "confirmation" && !errors.Is(err, cause) {
		t.Fatalf("lost original failure %v: %v", cause, err)
	}
}

func TestLinuxBindFailedDescriptor(t *testing.T) {
	probe, err := os.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = probe.Close() })
	fd, err := bindLocal(gofs.Root(), func(*os.File, string, uint64, uint32) (*os.File, error) {
		return probe, syscall.EIO
	})
	if fd != nil || !errors.Is(err, syscall.EIO) {
		t.Fatalf("bindLocal returned (%v, %v), want nil and EIO", fd, err)
	}
	if probe.Fd() != ^uintptr(0) {
		t.Fatal("failed handoff left the probe descriptor open")
	}
}

func FuzzLinuxBind(f *testing.F) {
	for _, errno := range []syscall.Errno{0, syscall.ENOSYS, syscall.EACCES, syscall.EXDEV, syscall.ENOENT, syscall.EINVAL} {
		f.Add(uint16(errno), true, false)
		f.Add(uint16(errno), true, true)
		f.Add(uint16(errno), false, true)
		f.Add(uint16(errno), false, false)
	}
	f.Fuzz(func(t *testing.T, number uint16, probe, supplyFD bool) {
		// The same errno can mean a missing facility at probe time or
		// a failure of the requested operand during scoped lookup.
		p := gofs.MustPath("/selected")
		if probe {
			p = gofs.Root()
		}
		var supplied *os.File
		cause := syscall.Errno(number)
		fd, err := bindLocal(p, func(dir *os.File, name string, flags uint64, mode uint32) (*os.File, error) {
			if !probe && name == "." {
				return linuxOpenat2(dir, name, flags, mode)
			}
			if supplyFD {
				var err error
				supplied, err = os.Open(".")
				if err != nil {
					t.Fatal(err)
				}
			}
			if cause == 0 {
				return supplied, nil
			}
			return supplied, cause
		})
		if cause == 0 && supplyFD {
			if fd != supplied || err != nil {
				t.Fatalf("bind = %v, %v", fd, err)
			}
			if err := fd.Close(); err != nil {
				t.Fatal(err)
			}
			return
		}
		if fd != nil || supplied != nil && supplied.Fd() != ^uintptr(0) {
			t.Fatalf("descriptor survived failed bind: %v, %v", fd, err)
		}
		if cause == 0 {
			cause = syscall.EBADF
		}
		var code error
		switch {
		case probe && !supplyFD && (cause == syscall.ENOSYS || cause == syscall.EINVAL):
			code = gofs.ErrNotSupported
		case cause == syscall.EPERM || cause == syscall.EACCES || cause == syscall.EROFS:
			code = gofs.ErrPermission
		case !probe && !supplyFD:
			code = map[syscall.Errno]error{
				syscall.EXDEV: gofs.ErrEscape, syscall.ENOENT: gofs.ErrNotExist, syscall.ENOTDIR: gofs.ErrNotDir,
				syscall.ELOOP: gofs.ErrSymlink, syscall.ENAMETOOLONG: gofs.ErrNameTooLong,
			}[cause]
		}
		expectLinuxFailure(t, err, code, cause, gofs.EffectNone)
		stage := "lookup"
		if probe {
			stage = "probe"
		}
		var op *gofs.OpError
		if !errors.As(err, &op) || op.Op != "OpenLocal" || op.Path != p || op.Stage != stage {
			t.Fatalf("binding %v at %s = %v", p, stage, err)
		}
	})
}

func TestLinuxBindReleasesProbeBeforeLookup(t *testing.T) {
	host := t.TempDir()
	var probe *os.File
	fd, err := bindLocal(gofs.MustPath(host), func(dir *os.File, name string, flags uint64, mode uint32) (*os.File, error) {
		if name == "." {
			var err error
			probe, err = linuxOpenat2(dir, name, flags, mode)
			return probe, err
		}
		if probe == nil || probe.Fd() != ^uintptr(0) {
			t.Fatalf("probe must be released before selecting %q", name)
		}
		return linuxOpenat2(dir, name, flags, mode)
	})
	if err != nil {
		t.Fatal(err)
	}
	defer fd.Close()
	info, err := fd.Stat()
	if err != nil || !info.IsDir() {
		t.Fatal(info, err)
	}
}

// A successful lookup still owns the result until the bootstrap
// descriptor has been released. A failed handoff must retire both.
func TestLinuxBindReleaseFailure(t *testing.T) {
	var selected *os.File
	fd, err := bindLocal(gofs.Root(), func(base *os.File, name string, flags uint64, mode uint32) (*os.File, error) {
		var err error
		selected, err = linuxOpenat2(base, name, flags, mode)
		if err != nil {
			t.Fatal(err)
		}
		if err := base.Close(); err != nil {
			t.Fatal(err)
		}
		return selected, nil
	})
	expectLinuxFailure(t, err, nil, os.ErrClosed, gofs.EffectNone)
	if fd != nil || selected == nil || selected.Fd() != ^uintptr(0) {
		t.Fatalf("failed bind retained a descriptor: %v, %v", fd, selected)
	}
}

func TestLinuxFailureCodes(t *testing.T) {
	for _, tc := range []struct{ cause, code error }{
		{syscall.EXDEV, gofs.ErrEscape}, {syscall.EROFS, gofs.ErrPermission}, {syscall.ENAMETOOLONG, gofs.ErrNameTooLong},
		{syscall.ENOENT, gofs.ErrNotExist}, {syscall.EEXIST, nil}, {syscall.ENOTDIR, gofs.ErrNotDir},
		{syscall.EISDIR, nil}, {syscall.ELOOP, gofs.ErrSymlink}, {syscall.EBADF, nil},
	} {
		expectLinuxFailure(t, linuxLookupFailure("Open", gofs.Root(), "lookup", tc.cause), tc.code, tc.cause, gofs.EffectNone)
	}
	for _, err := range []error{syscall.EXDEV, syscall.ELOOP, syscall.ENOENT, syscall.EEXIST, syscall.ENOTDIR, syscall.EISDIR, syscall.ENAMETOOLONG} {
		cause := &os.PathError{Op: "read", Path: "entry", Err: err}
		expectLinuxFailure(t, localFailure("Read", gofs.Root(), "read", cause, gofs.EffectNone), nil, err, gofs.EffectNone)
	}
	// Neither a late permission error nor a nested sentinel establishes
	// a refusal when the operation may already have taken effect.
	for _, effect := range []gofs.Effect{gofs.EffectUnknown, gofs.EffectApplied} {
		expectLinuxFailure(t, localFailure("Write", gofs.Root(), "write", syscall.EPERM, effect), nil, syscall.EPERM, effect)
	}
	expectLinuxFailure(t, localFailure("Write", gofs.Root(), "write", gofs.ErrClosed, gofs.EffectPartial), nil, gofs.ErrClosed, gofs.EffectPartial)
}

func TestLinuxComponentLengthRefusal(t *testing.T) {
	// Simulate a backend component limit independent of the full path limit.
	var attempts int
	open := func(_ *os.File, name string, _ uint64, _ uint32) (*os.File, error) {
		if name == "." {
			return nil, linuxWrongType()
		}
		attempts++
		return nil, syscall.ENAMETOOLONG
	}
	for _, opts := range []gofs.OpenOptions{{}, {Create: true, Exclusive: true}} {
		attempts = 0
		root, err := os.Open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		f, err := openLocalStream(context.Background(), root, gofs.MustPath("/long"), opts, open, linuxReopen)
		if f != nil {
			f.Close()
			t.Fatal("length refusal returned a file")
		}
		expectLinuxFailure(t, err, gofs.ErrNameTooLong, syscall.ENAMETOOLONG, gofs.EffectNone)
		if attempts != 1 {
			t.Fatalf("Open(%+v) repeated a definitive length refusal %d times", opts, attempts)
		}
	}
}

func TestLinuxOpenKeepsConfirmationFailure(t *testing.T) {
	for _, confirmErr := range []syscall.Errno{syscall.ENOENT, syscall.EIO, syscall.EAGAIN} {
		t.Run(confirmErr.Error(), func(t *testing.T) {
			root, err := os.Open(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			open := func(dir *os.File, name string, flags uint64, mode uint32) (*os.File, error) {
				switch {
				case name == ".":
					return nil, linuxWrongType()
				case flags&linuxRegular != 0:
					return nil, syscall.ENOTDIR
				case flags&linuxPath != 0:
					return nil, confirmErr
				default:
					t.Fatal("unexpected insertion after conflicting observations")
					return nil, nil
				}
			}
			f, err := openLocalStream(context.Background(), root, gofs.MustPath("/file"),
				gofs.OpenOptions{Read: true, Create: true}, open, linuxReopen)
			if f != nil {
				t.Fatal(f)
			}
			if confirmErr == syscall.EAGAIN {
				expectLinuxFailure(t, err, nil, confirmErr, gofs.EffectNone)
				return
			}
			expectLinuxFailure(t, err, nil, syscall.ENOTDIR, gofs.EffectNone)
			if !errors.Is(err, confirmErr) {
				t.Fatalf("missing confirmation error %v in %v", confirmErr, err)
			}
		})
	}
}

func TestLinuxOpenConfirmsEntryKind(t *testing.T) {
	host := t.TempDir()
	if err := os.Mkdir(host+"/dir", 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("dir", host+"/link"); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(host+"/fifo", 0600); err != nil {
		t.Fatal(err)
	}
	// Another process can replace the entry between the stream failure
	// and the literal lookup. Only a compatible observation confirms it.
	for _, tc := range []struct {
		name  string
		cause syscall.Errno
		want  error
	}{
		{"dir", syscall.EISDIR, gofs.ErrIsDir},
		{"link", syscall.ELOOP, gofs.ErrSymlink},
		{"fifo", linuxWrongType(), gofs.ErrNotSupported},
		{"fifo", syscall.ENXIO, gofs.ErrNotSupported},
		{"dir", syscall.ENXIO, nil},
		{"dir", syscall.ENOENT, nil},
		{"link", syscall.EISDIR, nil},
		{"fifo", syscall.ELOOP, nil},
		{"fifo", syscall.EXDEV, nil},
	} {
		t.Run(tc.name+"/"+tc.cause.Error(), func(t *testing.T) {
			root, err := os.Open(host)
			if err != nil {
				t.Fatal(err)
			}
			open := func(dir *os.File, name string, flags uint64, mode uint32) (*os.File, error) {
				switch {
				case name == ".":
					return nil, linuxWrongType()
				case flags&linuxRegular != 0:
					return nil, tc.cause
				case flags == linuxLstatFlags:
					return linuxOpenat2(dir, name, flags, mode)
				default:
					t.Fatal("unexpected stream open or insertion")
					return nil, nil
				}
			}
			opts := gofs.OpenOptions{Write: true, Create: true, Truncate: true}
			f, err := openLocalStream(context.Background(), root, gofs.MustPath("/"+tc.name), opts, open, linuxReopen)
			if f != nil {
				f.Close()
				t.Fatal("failed open returned a handle")
			}
			expectLinuxFailure(t, err, tc.want, tc.cause, gofs.EffectNone)
		})
	}
}

func TestLinuxDirectoryOpenFailure(t *testing.T) {
	for _, cause := range []syscall.Errno{syscall.ENOENT, syscall.ENOTDIR, syscall.ELOOP, syscall.EXDEV, syscall.EACCES, syscall.ENAMETOOLONG} {
		checkDirectoryOpenFailure(t, uint16(cause), true)
		checkDirectoryOpenFailure(t, uint16(cause), false)
	}
}

func FuzzLinuxDirectoryOpenFailure(f *testing.F) {
	for _, errno := range []syscall.Errno{syscall.ENAMETOOLONG, syscall.ENOENT, syscall.ENOTDIR, syscall.ELOOP, syscall.EXDEV, syscall.EIO} {
		f.Add(uint16(errno), true)
		f.Add(uint16(errno), false)
	}
	f.Fuzz(checkDirectoryOpenFailure)
}

func checkDirectoryOpenFailure(t *testing.T, number uint16, present bool) {
	t.Helper()
	host := t.TempDir()
	if present {
		if err := os.Mkdir(host+"/dir", 0700); err != nil {
			t.Fatal(err)
		}
	}
	root, err := os.Open(host)
	if err != nil {
		t.Fatal(err)
	}
	cause := syscall.Errno(number)
	var pin *os.File
	fd, err := openLocalDirectory(root, gofs.MustPath("/dir"), func(dir *os.File, name string, flags uint64, mode uint32) (*os.File, error) {
		if flags == linuxReadDirFlags {
			return nil, cause
		}
		selected, err := linuxOpenat2(dir, name, flags, mode)
		pin = selected
		return selected, err
	})
	if fd != nil || root.Fd() != ^uintptr(0) || (pin != nil && pin.Fd() != ^uintptr(0)) {
		t.Fatalf("failed directory open leaked a descriptor: %v, %v", fd, err)
	}
	var code error
	switch cause {
	case syscall.EACCES, syscall.EPERM, syscall.EROFS:
		code = gofs.ErrPermission
	case syscall.ENAMETOOLONG:
		code = gofs.ErrNameTooLong
	case syscall.ENOENT:
		if !present {
			code = gofs.ErrNotExist
		}
	case syscall.ENOTDIR, syscall.ELOOP, syscall.EXDEV:
		if !present && !errors.Is(err, syscall.ENOENT) {
			t.Fatalf("lost confirmation error: %v", err)
		}
	}
	expectLinuxFailure(t, err, code, cause, gofs.EffectNone)
}

// Exercise the actual Open testfs.Control flow with deterministic syscall outcomes.
// In particular a metadata failure must never authorize a creating syscall.
func TestLinuxOpenFailures(t *testing.T) {
	for i := range lateLookupStart + len(lateLookupErrors) {
		checkLinuxOpenFailure(t, uint8(i), false)
		if i > lateLookupStart {
			checkLinuxOpenFailure(t, uint8(i), true)
		}
	}
}

var lateLookupErrors = []syscall.Errno{syscall.ENOENT, syscall.ENOTDIR, syscall.EISDIR, syscall.ELOOP, syscall.EXDEV, syscall.EEXIST}

const lateLookupStart = 12

func FuzzLinuxOpenFailures(f *testing.F) {
	for i := range lateLookupStart + len(lateLookupErrors) {
		f.Add(uint8(i), false)
		if i > lateLookupStart {
			f.Add(uint8(i), true)
		}
	}
	f.Fuzz(checkLinuxOpenFailure)
}

func checkLinuxOpenFailure(t *testing.T, input uint8, vanished bool) {
	t.Helper()
	scenarios := lateLookupStart + len(lateLookupErrors)
	scenario := int(input) % scenarios
	host := t.TempDir()
	if err := os.WriteFile(host+"/file", nil, 0600); err != nil {
		t.Fatal(err)
	}
	root, err := os.Open(host)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var selections, inserts int
	open := func(dir *os.File, name string, flags uint64, mode uint32) (*os.File, error) {
		if flags&syscall.O_CREAT != 0 {
			inserts++
			switch scenario {
			case 0:
				return nil, syscall.EEXIST
			case 1:
				return nil, syscall.EAGAIN
			case 2:
				return nil, syscall.EIO
			case 3:
				return nil, syscall.EROFS
			}
			t.Fatalf("unexpected insertion in scenario %d", scenario)
		}
		if name == "." && flags&linuxRegular != 0 {
			switch scenario {
			case 6, 9:
				return nil, syscall.EINVAL
			case 8:
				return os.Open(host) // Linux 5.6 silently ignores the flag
			default:
				return nil, linuxWrongType()
			}
		}
		if flags&syscall.O_NONBLOCK != 0 {
			if scenario != 6 {
				t.Fatal("unexpected fallback")
			}
			return nil, syscall.ENOENT // The following literal lookup still finds the entry.
		}
		if flags&linuxRegular != 0 && name == "file" {
			selections++
			if scenario >= lateLookupStart {
				return nil, lateLookupErrors[scenario-lateLookupStart]
			}
			switch scenario {
			case 0, 1, 2, 3:
				return nil, syscall.ENOENT
			case 4:
				return nil, syscall.EAGAIN
			case 5:
				cancel()
				return nil, syscall.EAGAIN
			case 7:
				return nil, syscall.EINVAL
			case 10:
				return nil, linuxWrongType()
			case 11:
				return nil, syscall.EPERM
			default:
				t.Fatal("unchecked stream acquisition")
			}
		}
		if flags&linuxPath != 0 {
			if scenario == 7 || scenario == 11 {
				t.Fatalf("unexpected confirmation after operational failure in scenario %d", scenario)
			}
			if vanished && scenario > lateLookupStart {
				return nil, syscall.ENOENT
			}
			switch scenario {
			case 0, 1, 2, 3:
				return nil, syscall.ENOENT
			case 6, 8, 9:
				selections++
			}
			if scenario == 9 {
				return nil, syscall.EACCES
			}
		}
		return linuxOpenat2(dir, name, flags, mode)
	}
	opts := gofs.OpenOptions{Read: true, Create: true}
	h, err := openLocalStream(ctx, root, gofs.MustPath("/file"), opts, open, func(*os.File, int) (*os.File, error) {
		if scenario == 8 {
			cancel()
		}
		return nil, gofs.ErrNotSupported
	})
	if h != nil {
		t.Fatal(h)
	}
	expectedSelections, expectedInserts := 1, 0
	var code, cause error
	effect := gofs.EffectNone
	switch scenario {
	case 0:
		cause = syscall.EEXIST
		code = gofs.ErrConflict
		expectedSelections = localOpenAttempts
		expectedInserts = localOpenAttempts
	case 1:
		cause = syscall.EAGAIN
		effect = gofs.EffectUnknown
		expectedInserts = 1
	case 2:
		cause = syscall.EIO
		effect = gofs.EffectUnknown
		expectedInserts = 1
	case 3:
		code = gofs.ErrPermission
		cause = syscall.EROFS
		effect = gofs.EffectUnknown
		expectedInserts = 1
	case 4:
		cause = syscall.EAGAIN
		expectedSelections = localOpenAttempts
	case 5:
		cause = context.Canceled
	case 6:
		expectedSelections = 2
		cause = syscall.ENOENT
	case 8:
		cause = context.Canceled
	case 7:
		cause = syscall.EINVAL
	case 9:
		code = gofs.ErrPermission
		cause = syscall.EACCES
	case 10:
		cause = linuxWrongType()
		code = gofs.ErrConflict
		expectedSelections = localOpenAttempts
	case 11:
		code = gofs.ErrPermission
		cause = syscall.EPERM
	default:
		// A late stream error stays operational if the file is still
		// present or if a different refusal preceded the observed absence.
		cause = lateLookupErrors[scenario-lateLookupStart]
	}
	expectLinuxFailure(t, err, code, cause, effect)
	if selections != expectedSelections || inserts != expectedInserts {
		t.Fatalf("scenario %d selected %d inserted %d", scenario, selections, inserts)
	}
}

// Force cleanup of the retained root to fail after acquiring a stream.
// The stream must be retired, and only the truncating open changed the file.
func TestLinuxOpenReleaseAfterSelection(t *testing.T) {
	for _, truncate := range []bool{false, true} {
		host := t.TempDir()
		if err := os.WriteFile(host+"/file", []byte("old"), 0600); err != nil {
			t.Fatal(err)
		}
		root, err := os.Open(host)
		if err != nil {
			t.Fatal(err)
		}
		var selected *os.File
		open := func(dir *os.File, name string, flags uint64, mode uint32) (*os.File, error) {
			if name == "." {
				return nil, linuxWrongType()
			}
			selected, err = linuxOpenat2(dir, name, flags&^linuxRegular, mode)
			if err != nil {
				t.Fatal(err)
			}
			if err := dir.Close(); err != nil {
				t.Fatal(err)
			}
			return selected, nil
		}
		p := gofs.MustPath("/file")
		f, err := openLocalStream(context.Background(), root, p, gofs.OpenOptions{Write: true, Truncate: truncate}, open, linuxReopen)
		if f != nil || selected == nil || selected.Fd() != ^uintptr(0) {
			t.Fatalf("release failure returned %v, selected %v", f, selected)
		}
		effect, want := gofs.EffectNone, "old"
		if truncate {
			effect, want = gofs.EffectApplied, ""
		}
		expectLinuxFailure(t, err, nil, os.ErrClosed, effect)
		var op *gofs.OpError
		if !errors.As(err, &op) || op.Op != "Open" || op.Stage != "release" || op.Path != p {
			t.Fatalf("release diagnostic = %+v", op)
		}
		if data, err := os.ReadFile(host + "/file"); err != nil || string(data) != want {
			t.Fatalf("after failed release: %q, %v, want %q", data, err, want)
		}
	}
}

func TestLinuxFailureAfterInsertion(t *testing.T) {
	for _, errno := range []syscall.Errno{syscall.EACCES, syscall.EAGAIN, syscall.ENOENT, syscall.EROFS} {
		t.Run(errno.Error(), func(t *testing.T) {
			host := t.TempDir()
			root, err := os.Open(host)
			if err != nil {
				t.Fatal(err)
			}
			inserts := 0
			open := func(dir *os.File, name string, flags uint64, mode uint32) (*os.File, error) {
				if flags&syscall.O_CREAT == 0 {
					return linuxOpenat2(dir, name, flags, mode)
				}
				inserts++
				f, err := linuxOpenat2(dir, name, flags, mode)
				if err != nil {
					t.Fatal(err)
				}
				if err := f.Close(); err != nil {
					t.Fatal(err)
				}
				return nil, errno
			}
			h, err := openLocalStream(context.Background(), root, gofs.MustPath("/new"), gofs.OpenOptions{Write: true, Create: true}, open, linuxReopen)
			if h != nil {
				h.Close()
				t.Fatal("failed insertion returned a handle")
			}
			var code error
			if errno == syscall.EACCES || errno == syscall.EROFS {
				code = gofs.ErrPermission
			}
			expectLinuxFailure(t, err, code, errno, gofs.EffectUnknown)
			if inserts != 1 {
				t.Fatalf("submitted insertion %d times", inserts)
			}
			if st, err := os.Stat(host + "/new"); err != nil || st.Size() != 0 {
				t.Fatalf("expected the published empty file, got %v, %v", st, err)
			}
		})
	}
}

var scopedChecks = []struct {
	stage, name string
	exclusive   bool
	want        error
}{
	{"type probe", ".", false, gofs.ErrNotExist},
	{"nested parent", "dir", true, gofs.ErrNotSupported},
	{"occupied slot check", "dir/file", true, gofs.ErrNotSupported},
}

func TestLinuxOpenRetriesScopedChecks(t *testing.T) {
	for i, tc := range scopedChecks {
		t.Run(tc.stage, func(t *testing.T) {
			checkScopedRetries(t, byte(i), 1, false)
			checkScopedRetries(t, byte(i), localOpenAttempts, false)
			checkScopedRetries(t, byte(i), 1, true)
		})
	}
}

func FuzzLinuxScopedRetries(f *testing.F) {
	for i := range scopedChecks {
		f.Add(byte(i), byte(1), false)
		f.Add(byte(i), byte(localOpenAttempts), false)
		f.Add(byte(i), byte(1), true)
	}
	f.Fuzz(checkScopedRetries)
}

// Each retry must recheck the same operand. A definite lookup error ends
// the sequence immediately, even if the retry budget has room left.
func checkScopedRetries(t *testing.T, stage, retries byte, failLookup bool) {
	t.Helper()
	tc := scopedChecks[int(stage)%len(scopedChecks)]
	failures := min(int(retries), localOpenAttempts)
	host := t.TempDir()
	if err := os.Mkdir(host+"/dir", 0700); err != nil {
		t.Fatal(err)
	}
	root, err := os.Open(host)
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	open := func(dir *os.File, name string, flags uint64, mode uint32) (*os.File, error) {
		if flags&syscall.O_CREAT != 0 {
			t.Fatal("unexpected insertion")
		}
		if name == tc.name {
			calls++
			if calls <= failures {
				return nil, syscall.EAGAIN
			}
			if failLookup {
				return nil, syscall.EIO
			}
		}
		return withoutRegularFlag(dir, name, flags, mode)
	}
	p := gofs.MustPath("/dir/file")
	o := gofs.OpenOptions{Read: true, Create: tc.exclusive, Exclusive: tc.exclusive}
	if tc.exclusive {
		// Exercise the occupied-slot check for an unsupported policy.
		o.Security.Owner = gofs.OptionalPrincipal{Set: true, Value: gofs.PrincipalID{Authority: "test", Scheme: "id", ID: "7"}}
	}
	f, err := openLocalStream(context.Background(), root, p, o, open, linuxReopen)
	if f != nil {
		t.Fatal("lookup returned a file")
	}
	if calls != min(failures+1, localOpenAttempts) {
		t.Fatalf("after %d injected failures, observed %d attempts", failures, calls)
	}
	if failures == localOpenAttempts {
		expectLinuxFailure(t, err, nil, syscall.EAGAIN, gofs.EffectNone)
		var op *gofs.OpError
		if !errors.As(err, &op) || op.Op != "Open" || op.Path != p || op.Stage != "retry" {
			t.Fatalf("retry exhaustion for %v returned %v", p, err)
		}
	} else if failLookup {
		expectLinuxFailure(t, err, nil, syscall.EIO, gofs.EffectNone)
	} else {
		expectLinuxFailure(t, err, tc.want, tc.want, gofs.EffectNone)
	}
}

func TestLinuxNestedCreateAfterParentMove(t *testing.T) {
	for _, replacement := range []string{"directory", "symlink"} {
		t.Run(replacement, func(t *testing.T) {
			for _, exclusive := range []bool{false, true} {
				host := t.TempDir()
				view := host + "/view"
				if err := os.MkdirAll(view+"/parent", 0700); err != nil {
					t.Fatal(err)
				}
				root, err := os.Open(view)
				if err != nil {
					t.Fatal(err)
				}
				moved := false
				open := func(dir *os.File, name string, flags uint64, mode uint32) (*os.File, error) {
					if flags&syscall.O_CREAT != 0 && (dir != root || name != "parent/new" || flags&syscall.O_EXCL == 0) {
						t.Fatalf("unexpected insertion: dir=%v name=%q flags=%#x", dir, name, flags)
					}
					fd, err := withoutRegularFlag(dir, name, flags, mode)
					if err == nil && name == "parent" && !moved {
						if err := os.Rename(view+"/parent", host+"/moved"); err != nil {
							t.Fatal(err)
						}
						if replacement == "symlink" {
							err = os.Symlink("../moved", view+"/parent")
						} else {
							err = os.Mkdir(view+"/parent", 0700)
						}
						if err != nil {
							t.Fatal(err)
						}
						moved = true
					}
					return fd, err
				}
				opts := gofs.OpenOptions{Write: true, Create: true, Exclusive: exclusive}
				f, err := openLocalStream(context.Background(), root, gofs.MustPath("/parent/new"), opts, open, linuxReopen)
				if !moved {
					t.Fatal("did not move the parent")
				}
				if replacement == "symlink" {
					if f != nil || !errors.Is(err, syscall.ELOOP) {
						t.Fatalf("create through replacement symlink = %v, %v", f, err)
					}
				} else {
					if err != nil {
						t.Fatal(err)
					}
					if err := f.Close(); err != nil {
						t.Fatal(err)
					}
					if _, err := os.Stat(view + "/parent/new"); err != nil {
						t.Fatal(err)
					}
				}
				if entries, err := os.ReadDir(host + "/moved"); err != nil || len(entries) != 0 {
					t.Fatalf("moved directory changed: %v %v", entries, err)
				}
			}
		})
	}
}

// After a native release fails, every ordering of subsequent calls must
// observe a retired handle. A cleanup failure during handoff must dispose
// of the prospective result and preserve the original operation's effect.
func FuzzLinuxDescriptorFailures(f *testing.F) {
	f.Add([]byte{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14}, []byte("x"))
	f.Add([]byte{4, 2, 3, 5, 1}, []byte{})
	f.Add([]byte{0}, make([]byte, syscall.PathMax-2))
	f.Add([]byte{0}, make([]byte, syscall.PathMax-1))
	f.Fuzz(func(t *testing.T, ops, data []byte) {
		ctx := context.Background()
		host := t.TempDir()
		fd, err := os.Open(host)
		if err != nil {
			t.Fatal(err)
		}
		if err = fd.Close(); err != nil {
			t.Fatal(err)
		}
		view := &localFS{root: fd}
		stream := &localFile{file: fd, read: true, write: true}
		cursor := &localDir{file: fd}
		for _, op := range ops[:min(len(ops), 64)] {
			switch op % 15 {
			case 0:
				operand := string(data) + "\x00"
				want := syscall.EINVAL
				if len(operand) >= syscall.PathMax {
					want = syscall.ENAMETOOLONG
				}
				if _, err = linuxOpenat2(fd, operand, linuxPath, 0); err != want {
					t.Fatalf("operand length %d: got %v, want %v", len(operand), err, want)
				}
			case 1:
				_, err = view.Sub(ctx, gofs.Root())
				if view.root == nil {
					expectLinuxFailure(t, err, gofs.ErrClosed, gofs.ErrClosed, gofs.EffectNone)
				} else {
					expectLinuxFailure(t, err, nil, syscall.EBADF, gofs.EffectNone)
				}
			case 2, 3:
				oper := stream.Read
				if op%15 == 3 {
					oper = stream.Write
				}
				n, err := oper(data)
				if n != 0 || !errors.Is(err, os.ErrClosed) {
					t.Fatal(n, err)
				}
			case 4:
				if err = stream.Close(); err == nil || stream.file != nil {
					t.Fatal(err)
				}
			case 5:
				_, err = cursor.ReadDir(ctx, 1)
				if err == nil || err != cursor.terminal {
					t.Fatal(err)
				}
			case 6, 7:
				// Vary a successful acquisition vs. a refused operation and
				// check which effect survives failure to release the call fd.
				var result *os.File
				var failure error
				wantEffect := gofs.EffectApplied
				if op%15 == 6 {
					result, err = os.Open(host)
					if err != nil {
						t.Fatal(err)
					}
				} else {
					failure = gofs.ErrNotSupported
					wantEffect = gofs.EffectNone
				}
				finishLocal(fd, &result, &failure, "Open", gofs.Root(), gofs.EffectApplied)
				if result != nil {
					t.Fatal("failed handoff retained file")
				}
				expectLinuxFailure(t, failure, nil, os.ErrClosed, wantEffect)
				if op%15 == 7 && !errors.Is(failure, gofs.ErrNotSupported) {
					t.Fatal(failure)
				}
			case 8:
				if err = view.Close(); err == nil || view.root != nil {
					t.Fatal(err)
				}
			case 9:
				_, err = statLocalAt(fd, "")
				if err != syscall.EBADF {
					t.Fatal(err)
				}
			case 10:
				_, err = admitLocal(ctx, fd, gofs.Root(), gofs.OpenOptions{Write: true, Truncate: true})
				if !errors.Is(err, os.ErrClosed) {
					t.Fatal(err)
				}
			case 11:
				_, err = localDup(fd)
				if err != syscall.EBADF {
					t.Fatal(err)
				}
			case 12:
				if _, err = view.Open(ctx, gofs.Path{}, gofs.OpenOptions{Truncate: true}); err != gofs.ErrInvalidOptions {
					t.Fatal(err)
				}
			case 13:
				checkRetiredFile(t, fd, data)
			case 14:
				for _, cause := range []error{syscall.EAGAIN, syscall.ENOENT} {
					var result *os.File
					failure := cause
					finishLocal(fd, &result, &failure, "Open", gofs.Root(), gofs.EffectApplied)
					expectLinuxFailure(t, failure, nil, cause, gofs.EffectNone)
					if !errors.Is(failure, os.ErrClosed) {
						t.Fatal(failure)
					}
				}
			}
		}
	})
}

func TestLinuxDirectoryEnumerationFailure(t *testing.T) {
	// A regular descriptor forces Readdirnames itself to fail, before
	// any child lookup. Later calls must return that same failure.
	fd, err := os.CreateTemp(t.TempDir(), "file")
	if err != nil {
		t.Fatal(err)
	}
	d := localDir{file: fd, path: gofs.MustPath("/dir")}
	defer d.Close()
	batch, err := d.ReadDir(context.Background(), 1)
	expectLinuxFailure(t, err, nil, syscall.ENOTDIR, gofs.EffectNone)
	var op *gofs.OpError
	if len(batch) != 0 || !errors.As(err, &op) || op.Op != "ReadDir" || op.Stage != "enumerate" || op.Path != d.path {
		t.Fatal(batch, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, limit := range []int{0, 1, -1} {
		if batch, again := d.ReadDir(ctx, limit); len(batch) != 0 || again != err {
			t.Fatalf("ReadDir(%d) after enumeration failure = %v, %v", limit, batch, again)
		}
	}
}

func TestLinuxDirectoryKeepsBothReadErrors(t *testing.T) {
	host := t.TempDir()
	for _, name := range []string{"a", "b", "c"} {
		if err := os.WriteFile(host+"/"+name, nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	dir, err := os.Open(host)
	if err != nil {
		t.Fatal(err)
	}
	cursor := localDir{file: dir, path: gofs.Root()}
	defer cursor.Close()
	if _, err := dir.Readdirnames(1); err != nil {
		t.Fatal(err)
	}
	// Keep the buffered names in dir, but make the next getdents fail.
	file, err := os.Open(host + "/a")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if err := unix.Dup3(int(file.Fd()), int(dir.Fd()), unix.O_CLOEXEC); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	var failedName string
	entries, err := cursor.readDir(ctx, 10, func(_ *os.File, name string, _ *localIDs) (gofs.Info, error) {
		failedName = name
		return gofs.Info{}, syscall.EACCES
	})
	expectLinuxFailure(t, err, nil, syscall.EACCES, gofs.EffectNone)
	var op *gofs.OpError
	if !errors.As(err, &op) || op.Component != gofs.MustPath("/"+failedName) {
		t.Fatalf("missing child %q from combined failure: %v", failedName, err)
	}
	if len(entries) != 0 || !errors.Is(err, syscall.ENOTDIR) {
		t.Fatalf("ReadDir returned %v, %v, want the getdents failure too", entries, err)
	}
	if _, again := cursor.ReadDir(ctx, 1); again != err {
		t.Fatalf("ReadDir after failure returned %v, want the latched error %v", again, err)
	}
}

// Pause an Open after it has retained its own descriptor. Move the root,
// close the view and reuse the spelling before resuming file acquisition.
func TestLinuxRetainedRoot(t *testing.T) {
	host := t.TempDir()
	if err := os.Mkdir(host+"/root", 0700); err != nil {
		t.Fatal(err)
	}
	p := gofs.MustPath("/file")
	if err := os.WriteFile(host+"/root/file", []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	v, err := OpenLocal(host+"/root", LocalOptions{})
	if err != nil {
		t.Fatal(err)
	}
	root, err := v.(*localFS).ref(context.Background(), "Open", p)
	if err != nil {
		t.Fatal(err)
	}
	if err = v.Close(); err != nil {
		t.Fatal(err)
	}
	if err = os.Rename(host+"/root", host+"/away"); err != nil {
		t.Fatal(err)
	}
	if err = os.Mkdir(host+"/root", 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(host+"/root/file", []byte("replacement"), 0600); err != nil {
		t.Fatal(err)
	}
	replacement, err := OpenLocal(host+"/root", LocalOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer replacement.Close()
	f, err := openLocalStream(context.Background(), root, p, gofs.OpenOptions{Read: true, RegularOnly: true}, linuxOpenat2, linuxReopen)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	data, err := io.ReadAll(f)
	if err != nil || string(data) != "original" {
		t.Fatal(string(data), err)
	}
}

func TestLinuxBorrowedDirectoryHandoff(t *testing.T) {
	dir, err := os.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	checkCloexec := func(file *os.File) {
		t.Helper()
		if flags, err := unix.FcntlInt(file.Fd(), unix.F_GETFD, 0); err != nil || flags&unix.FD_CLOEXEC == 0 {
			t.Fatal(flags, err)
		}
	}
	for _, probeErr := range []error{nil, unix.ENOSYS, unix.ENOTDIR} {
		base, err := localBorrow(dir)
		if err != nil {
			t.Fatal(err)
		}
		checkCloexec(base)
		var probe *os.File
		fd, err := bindLocalBase(base, "OpenLocalFromFile", gofs.Root(), func(d *os.File, name string, flags uint64, mode uint32) (*os.File, error) {
			if d != base || d.Fd() == dir.Fd() || name != "." || flags != linuxSubFlags || mode != 0 {
				t.Fatal("unexpected directory probe")
			}
			// Simulate a late failure releasing the duplicate, with and
			// without a separate error from the scoped probe.
			if probeErr == nil {
				probe, err = linuxOpenat2(d, name, flags, mode)
				if err != nil {
					t.Fatal(err)
				}
				checkCloexec(probe)
			}
			if err := d.Close(); err != nil {
				t.Fatal(err)
			}
			return probe, probeErr
		})
		expectLinuxFailure(t, err, nil, os.ErrClosed, gofs.EffectNone)
		// A cleanup error must identify the duplicate without exposing
		// the caller's host pathname.
		var pe *os.PathError
		if !errors.As(err, &pe) || pe.Op != "close" || pe.Path != "." {
			t.Fatalf("duplicate close error = %v", err)
		}
		if fd != nil || (probe != nil && probe.Fd() != ^uintptr(0)) {
			t.Fatalf("failed handoff: result=%v probe=%v error=%v", fd, probe, err)
		}
		if probeErr != nil && !errors.Is(err, probeErr) {
			t.Fatalf("cleanup lost probe failure %v: %v", probeErr, err)
		}
		if errors.Is(err, os.ErrInvalid) {
			t.Fatalf("cleanup attempted to close a missing result: %v", err)
		}
		if _, err := dir.Stat(); err != nil {
			t.Fatal(err)
		}
	}
}
