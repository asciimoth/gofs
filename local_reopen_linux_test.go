package gofs

import (
	"context"
	"errors"
	"io"
	"os"
	"syscall"
	"testing"

	pathrs "github.com/cyphar/filepath-securejoin/pathrs-lite"
	"golang.org/x/sys/unix"
)

// Exercise the compatibility path on modern CI kernels while still using
// the real kernel for scoped selection, procfs reopening and all stream I/O.
func withoutRegularFlag(dir *os.File, name string, flags uint64, mode uint32) (*os.File, error) {
	if flags&linuxRegular != 0 {
		return nil, syscall.EINVAL
	}
	return linuxOpenat2(dir, name, flags, mode)
}

func TestLocalStreamRequiresRegularType(t *testing.T) {
	// An eventfd has permissions but no S_IFMT bits. Go's FileMode can
	// look regular in that case, even though Linux did not report S_IFREG.
	fd, err := unix.Eventfd(0, unix.EFD_CLOEXEC)
	if err != nil {
		t.Fatal(err)
	}
	f := os.NewFile(uintptr(fd), "eventfd")
	defer f.Close()
	info, err := statLocalAt(f, "")
	if err != nil || info.Kind != KindOther {
		t.Fatalf("eventfd metadata = %+v, %v", info, err)
	}
	for _, cause := range []error{nil, linuxWrongType(), syscall.ENXIO} {
		err := checkLocalKind(f, MustPath("/special"), cause)
		expectLinuxFailure(t, err, ErrNotSupported, cause, EffectNone)
	}
}

func TestLocalPinnedReopen(t *testing.T) {
	host := t.TempDir()
	target := host + "/file"
	if err := os.WriteFile(target, []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	original, err := os.Open(target)
	if err != nil {
		t.Fatal(err)
	}
	defer original.Close()
	root, err := os.Open(host)
	if err != nil {
		t.Fatal(err)
	}
	var reader *os.File
	reopen := func(pin *os.File, flags int) (*os.File, error) {
		if flags&(syscall.O_CREAT|syscall.O_EXCL|syscall.O_TRUNC) != 0 {
			t.Fatalf("unexpected reopen flags %#x", flags)
		}
		if err := os.Remove(target); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(target, []byte("replacement"), 0600); err != nil {
			t.Fatal(err)
		}
		reader, err = pathrs.Reopen(pin, syscall.O_RDONLY)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := reader.Close(); err != nil {
				t.Error(err)
			}
		})
		return pathrs.Reopen(pin, flags)
	}
	h, err := openLocalStream(context.Background(), root, MustPath("/file"), OpenOptions{Read: true, Write: true, Truncate: true, Create: true}, withoutRegularFlag, reopen)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	if st, err := original.Stat(); err != nil || st.Size() != 0 {
		t.Fatal(st, err)
	}
	if _, err = h.Write([]byte("pinned")); err != nil {
		t.Fatal(err)
	}
	for _, r := range []*os.File{original, reader} {
		got, err := io.ReadAll(r)
		if err != nil || string(got) != "pinned" {
			t.Fatal(string(got), err)
		}
	}
	got, err := os.ReadFile(target)
	if err != nil || string(got) != "replacement" {
		t.Fatal(string(got), err)
	}
}

// Some wrappers expose a typed nil through errors.As. Its fields are unavailable.
type missingPathError struct{}

func (missingPathError) Error() string { return "missing" }
func (missingPathError) Unwrap() error { return syscall.ENOENT }
func (missingPathError) As(target any) bool {
	if p, ok := target.(**os.PathError); ok {
		*p = nil
		return true
	}
	return false
}

func FuzzLocalReopenFailure(f *testing.F) {
	cases := []struct{ cause, code error }{
		{syscall.ENOENT, nil},
		{missingPathError{}, nil},
		{syscall.EIO, nil},
		{syscall.EACCES, ErrPermission},
		{&os.PathError{Op: "open", Path: "/proc", Err: syscall.ENOENT}, ErrNotSupported},
		{ErrNotSupported, ErrNotSupported},
		{syscall.ENOSYS, ErrNotSupported},
		{syscall.EOPNOTSUPP, ErrNotSupported},
		{&os.PathError{Op: "open", Path: "/proc", Err: syscall.ENOTDIR}, ErrNotSupported},
		{errors.Join(syscall.EACCES, syscall.EIO), nil},
		{errors.Join(ErrNotSupported, syscall.EIO), nil},
		{errors.Join(&os.PathError{Op: "open", Path: "/proc", Err: syscall.EIO}, syscall.ENOENT), nil},
		{errors.Join(&os.PathError{Op: "open", Path: "/proc", Err: syscall.ENOENT}), ErrNotSupported},
		{&os.PathError{Op: "stat", Path: "/proc", Err: syscall.ENOENT}, nil},
		{&os.PathError{Op: "lstat", Path: "/proc", Err: syscall.ENOENT}, nil},
		{&os.PathError{Op: "open", Path: "/dev/fd", Err: syscall.ENOENT}, nil},
		{&os.PathError{Op: "open", Path: "/proc/thread-self/fd/7", Err: syscall.ENOENT}, nil},
	}
	for i := range cases {
		f.Add(uint8(i), []byte("retained"))
	}
	f.Fuzz(func(t *testing.T, which uint8, data []byte) {
		if len(data) > 65536 {
			return
		}
		host := t.TempDir()
		if err := os.WriteFile(host+"/file", data, 0600); err != nil {
			t.Fatal(err)
		}
		root, err := os.Open(host)
		if err != nil {
			t.Fatal(err)
		}
		open := func(dir *os.File, name string, flags uint64, mode uint32) (*os.File, error) {
			if flags&syscall.O_CREAT != 0 {
				t.Fatal("reopen failure led to insertion")
			}
			return withoutRegularFlag(dir, name, flags, mode)
		}
		tc := cases[int(which)%len(cases)]
		calls := 0
		reopen := func(*os.File, int) (*os.File, error) {
			calls++
			return nil, tc.cause
		}
		h, err := openLocalStream(context.Background(), root, MustPath("/file"), OpenOptions{Write: true, Create: true, Truncate: true}, open, reopen)
		if tc.code == ErrNotSupported {
			// The unavailable reopen is internal. A checked open by name
			// can still truncate the existing regular file.
			if h == nil || err != nil || calls != 1 {
				t.Fatal(h, err, calls)
			}
			if err := h.Close(); err != nil {
				t.Fatal(err)
			}
			if got, err := os.ReadFile(host + "/file"); err != nil || len(got) != 0 {
				t.Fatal(got, err)
			}
			return
		}
		if h != nil || calls != 1 {
			t.Fatal(h, calls)
		}
		expectLinuxFailure(t, err, tc.code, tc.cause, EffectNone)
		var op *OpError
		if !errors.As(err, &op) || op.Op != "Open" || op.Stage != "reopen selected file" || op.Path != MustPath("/file") {
			t.Fatal(err)
		}
		got, err := os.ReadFile(host + "/file")
		if err != nil || string(got) != string(data) {
			t.Fatal(err)
		}
	})
}

// Cancellation can arrive during selection. Check both sides of the native
// mutation: canceling before commit preserves the file or vacant slot, while
// canceling after a successful insertion still hands the opened file back.
func TestLocalCancellationAtCommit(t *testing.T) {
	for _, phase := range []string{"before truncate", "before create", "after create"} {
		t.Run(phase, func(t *testing.T) {
			host := t.TempDir()
			root, err := os.Open(host)
			if err != nil {
				t.Fatal(err)
			}
			path := MustPath("/file")
			ctx, cancel := context.WithCancelCause(context.Background())
			cause := errors.New("selection finished")
			defer cancel(nil)
			opts := OpenOptions{Write: true, Create: true}
			if phase == "before truncate" {
				opts.Truncate = true
				if err = os.WriteFile(host+"/file", []byte("original"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			open := func(dir *os.File, name string, flags uint64, mode uint32) (*os.File, error) {
				f, err := withoutRegularFlag(dir, name, flags, mode)
				if name == "file" && err == syscall.ENOENT && phase == "before create" {
					cancel(cause)
				}
				if flags&syscall.O_CREAT != 0 && err == nil && phase == "after create" {
					cancel(cause)
				}
				return f, err
			}
			reopen := func(pin *os.File, flags int) (*os.File, error) {
				f, err := pathrs.Reopen(pin, flags)
				if err == nil {
					cancel(cause)
				}
				return f, err
			}
			f, err := openLocalStream(ctx, root, path, opts, open, reopen)
			if phase == "after create" {
				if err != nil || f == nil {
					t.Fatal(f, err)
				}
				if _, err = f.Write([]byte("created")); err != nil {
					t.Fatal(err)
				}
				if err = f.Close(); err != nil {
					t.Fatal(err)
				}
			} else {
				if f != nil {
					t.Fatal("canceled open returned a file")
				}
				expectLinuxFailure(t, err, nil, context.Canceled, EffectNone)
				if !errors.Is(err, cause) {
					t.Fatal(err)
				}
				var op, nested *OpError
				if !errors.As(err, &op) || op.Stage != "context" || errors.As(op.Err, &nested) {
					t.Fatalf("expected a single cancellation diagnostic, got %v", err)
				}
			}
			data, err := os.ReadFile(host + "/file")
			switch phase {
			case "before create":
				if !errors.Is(err, os.ErrNotExist) {
					t.Fatal(data, err)
				}
			case "before truncate":
				if err != nil || string(data) != "original" {
					t.Fatal(data, err)
				}
			case "after create":
				if err != nil || string(data) != "created" {
					t.Fatal(data, err)
				}
			}
		})
	}
}

func TestLocalCanceledTruncateReleaseFailure(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "file")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	result, err := admitLocal(ctx, f, MustPath("/file"), OpenOptions{Write: true, Truncate: true})
	var op *OpError
	if result != nil || !errors.As(err, &op) || op.Stage != "release" || !errors.Is(err, os.ErrClosed) {
		t.Fatalf("admitLocal returned %v, %v", result, err)
	}
	expectLinuxFailure(t, err, nil, context.Canceled, EffectNone)
}

// A failure or limitation of the probe describes the probe directory. It
// must neither authorize an unchecked stream open nor become a target errno.
func TestLocalRegularProbeDiagnostics(t *testing.T) {
	host := t.TempDir()
	if err := syscall.Mkfifo(host+"/fifo", 0600); err != nil {
		t.Fatal(err)
	}
	for _, probeErr := range []error{nil, syscall.EACCES, syscall.EINVAL, syscall.EPERM, syscall.EIO, syscall.ENOENT, syscall.EXDEV} {
		root, err := os.Open(host)
		if err != nil {
			t.Fatal(err)
		}
		open := func(dir *os.File, name string, flags uint64, mode uint32) (*os.File, error) {
			if name == "." {
				if probeErr == nil {
					return os.Open(host)
				}
				return nil, probeErr
			}
			if flags&linuxPath == 0 {
				t.Fatal("attempted FIFO stream open or insertion")
			}
			return linuxOpenat2(dir, name, flags, mode)
		}
		f, err := openLocalStream(context.Background(), root, MustPath("/fifo"), OpenOptions{Read: true, Create: true}, open, func(*os.File, int) (*os.File, error) { t.Fatal("attempted FIFO reopen"); return nil, nil })
		if f != nil {
			t.Fatal(f)
		}
		switch probeErr {
		case syscall.EIO, syscall.ENOENT, syscall.EXDEV:
			expectLinuxFailure(t, err, nil, probeErr, EffectNone)
		default:
			expectLinuxFailure(t, err, ErrNotSupported, nil, EffectNone)
			if probeErr != nil && errors.Is(err, probeErr) {
				t.Fatalf("incidental type probe %v attributed to FIFO: %v", probeErr, err)
			}
		}
	}
}

func TestLocalPinnedReopenDenial(t *testing.T) {
	host := t.TempDir()
	target := host + "/denied"
	if err := os.WriteFile(target, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(target, 0); err != nil {
		t.Fatal(err)
	}
	// Capabilities can override mode bits. Check the fixture's effective access.
	if check, err := os.OpenFile(target, os.O_WRONLY, 0); err == nil {
		check.Close()
		t.Skip("credentials can write mode-zero files")
	} else if !errors.Is(err, os.ErrPermission) {
		t.Fatal(err)
	}
	root, err := os.Open(host)
	if err != nil {
		t.Fatal(err)
	}
	h, err := openLocalStream(context.Background(), root, MustPath("/denied"), OpenOptions{Write: true, Truncate: true, Create: true}, withoutRegularFlag, pathrs.Reopen)
	if h != nil {
		t.Fatal(h)
	}
	expectLinuxFailure(t, err, ErrPermission, os.ErrPermission, EffectNone)
	if err = os.Chmod(target, 0600); err != nil {
		t.Fatal(err)
	}
	if content, err := os.ReadFile(target); err != nil || string(content) != "original" {
		t.Fatal(string(content), err)
	}
}

// Replace the name after the metadata check. The fallback must use the
// descriptor selected by the second lookup for both validation and I/O.
func TestLocalCheckedOpenByName(t *testing.T) {
	for _, tc := range []struct {
		kind string
		opts OpenOptions
		code error
	}{
		{"append", OpenOptions{Write: true, Append: true, RegularOnly: true}, nil},
		{"truncate", OpenOptions{Write: true, Create: true, Truncate: true, Coherent: true}, nil},
		{"fifo-reader", OpenOptions{Read: true, RegularOnly: true}, ErrNotSupported},
		{"fifo-writer", OpenOptions{Write: true, Truncate: true}, ErrNotSupported},
		{"fifo-both", OpenOptions{Read: true, Write: true, Truncate: true}, ErrNotSupported},
		{"link", OpenOptions{Write: true, Truncate: true, Create: true}, ErrSymlink},
		{"directory", OpenOptions{Read: true, Coherent: true}, ErrIsDir},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			host := t.TempDir()
			target := host + "/file"
			if err := os.WriteFile(target, []byte("original"), 0600); err != nil {
				t.Fatal(err)
			}
			root, err := os.Open(host)
			if err != nil {
				t.Fatal(err)
			}
			reopen := func(*os.File, int) (*os.File, error) {
				if err := os.Rename(target, host+"/old"); err != nil {
					t.Fatal(err)
				}
				var err error
				switch tc.kind {
				case "link":
					err = os.Symlink("old", target)
				case "directory":
					err = os.Mkdir(target, 0700)
				case "append", "truncate":
					err = os.WriteFile(target, []byte("replacement"), 0600)
				default:
					err = syscall.Mkfifo(target, 0600)
				}
				if err != nil {
					t.Fatal(err)
				}
				return nil, &os.PathError{Op: "open", Path: "/proc", Err: syscall.ENOENT}
			}
			var opened *os.File
			attempts := 0
			open := func(dir *os.File, name string, flags uint64, mode uint32) (*os.File, error) {
				if flags&(linuxRegular|linuxPath) != 0 {
					return withoutRegularFlag(dir, name, flags, mode)
				}
				const required = syscall.O_NOFOLLOW | syscall.O_NONBLOCK | syscall.O_NOCTTY
				if flags&required != required || flags&(syscall.O_TRUNC|syscall.O_CREAT|syscall.O_EXCL) != 0 {
					t.Fatalf("unsafe fallback flags %#x", flags)
				}
				attempts++
				fd, err := linuxOpenat2(dir, name, flags, mode)
				opened = fd
				return fd, err
			}
			f, err := openLocalStream(context.Background(), root, MustPath("/file"), tc.opts, open, reopen)
			if f != nil {
				defer f.Close()
			}
			if attempts != 1 {
				t.Fatalf("stream attempts = %d", attempts)
			}
			if got, err := os.ReadFile(host + "/old"); err != nil || string(got) != "original" {
				t.Fatal(string(got), err)
			}
			if tc.code != nil {
				expectLinuxFailure(t, err, tc.code, nil, EffectNone)
				if f != nil || (opened != nil && opened.Fd() != ^uintptr(0)) {
					t.Fatal("rejected file left open")
				}
				return
			}
			if err != nil || f == nil || f != opened {
				t.Fatal(f, err)
			}
			flags, err := unix.FcntlInt(f.Fd(), unix.F_GETFL, 0)
			if err != nil || flags&unix.O_NONBLOCK != 0 || (flags&unix.O_APPEND != 0) != tc.opts.Append {
				t.Fatalf("returned flags %#x, %v", flags, err)
			}
			if _, err := f.Write([]byte("!")); err != nil {
				t.Fatal(err)
			}
			want := "!"
			if tc.opts.Append {
				want = "replacement!"
			}
			if got, err := os.ReadFile(target); err != nil || string(got) != want {
				t.Fatal(string(got), err)
			}
		})
	}
}

func TestLocalFallbackAndPinCloseFailure(t *testing.T) {
	for _, tc := range []struct {
		replacement string
		cause       error
	}{
		{"missing", syscall.ENOENT},
		{"file", syscall.ENOTDIR},
		{"symlink", syscall.ELOOP},
	} {
		t.Run(tc.replacement, func(t *testing.T) {
			host := t.TempDir()
			parent := host + "/dir"
			if err := os.Mkdir(parent, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(parent+"/file", []byte("original"), 0600); err != nil {
				t.Fatal(err)
			}
			root, err := os.Open(host)
			if err != nil {
				t.Fatal(err)
			}
			reopen := func(pin *os.File, _ int) (*os.File, error) {
				// Leave a vacant leaf or replace its parent before the fallback.
				if err := os.Rename(parent, host+"/saved"); err != nil {
					t.Fatal(err)
				}
				var err error
				switch tc.replacement {
				case "missing":
					err = os.Mkdir(parent, 0700)
				case "file":
					err = os.WriteFile(parent, nil, 0600)
				case "symlink":
					err = os.Symlink("saved", parent)
				}
				if err != nil {
					t.Fatal(err)
				}
				if err := pin.Close(); err != nil {
					t.Fatal(err)
				}
				return nil, ErrNotSupported
			}
			opts := OpenOptions{Write: true, Truncate: true, Create: true}
			f, err := openLocalStream(context.Background(), root, MustPath("/dir/file"), opts, withoutRegularFlag, reopen)
			if f != nil {
				f.Close()
				t.Fatal("returned a file after a failed release")
			}
			expectLinuxFailure(t, err, nil, tc.cause, EffectNone)
			if !errors.Is(err, os.ErrClosed) {
				t.Fatalf("lost pin close error in %v", err)
			}
			if tc.replacement == "missing" {
				if _, err := os.Lstat(parent + "/file"); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("unexpected insertion after failed release: %v", err)
				}
			}
			if data, err := os.ReadFile(host + "/saved/file"); err != nil || string(data) != "original" {
				t.Fatalf("moved file = %q, %v", data, err)
			}
		})
	}
}
