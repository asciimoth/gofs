package gofs

import (
	"context"
	"errors"
	"os"
	"strconv"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// Compare each native outcome with and without an independent failure
// closing the selected directory after the syscall.
var mutationFailures = []struct {
	errno syscall.Errno
	code  error
}{
	{0, nil}, {syscall.EEXIST, ErrExist}, {syscall.ENOTEMPTY, ErrNotEmpty},
	{syscall.EXDEV, ErrCrossDevice}, {syscall.ENOSYS, ErrNotSupported},
	{syscall.EOPNOTSUPP, ErrNotSupported}, {syscall.EROFS, ErrPermission},
	{syscall.EPERM, ErrPermission}, {syscall.EACCES, ErrPermission},
	{syscall.ENOENT, ErrNotExist}, {syscall.ENOTDIR, ErrNotDir},
	{syscall.EISDIR, ErrIsDir}, {syscall.ENAMETOOLONG, ErrNameTooLong},
	{syscall.EINVAL, nil}, {syscall.EIO, nil},
}

func TestLinuxMutationFailures(t *testing.T) {
	for i := range mutationFailures {
		checkLinuxMutationFailure(t, byte(i), false)
		checkLinuxMutationFailure(t, byte(i), true)
	}
	fd, err := os.Open(".")
	if err != nil {
		t.Fatal(err)
	}
	if err := fd.Close(); err != nil {
		t.Fatal(err)
	}
	releaseChange(fd, "Rename", Root(), EffectNone, &err)
	expectLinuxFailure(t, err, nil, os.ErrClosed, EffectNone)
}

func FuzzLinuxMutationFailures(f *testing.F) {
	for i := range mutationFailures {
		f.Add(byte(i), true)
		f.Add(byte(i), false)
	}
	f.Fuzz(checkLinuxMutationFailure)
}

func checkLinuxMutationFailure(t *testing.T, index byte, cleanup bool) {
	t.Helper()
	tc := mutationFailures[int(index)%len(mutationFailures)]
	effect := EffectApplied
	var err error
	if tc.errno != 0 {
		err = changeFailure("Rename", Root(), "submit", tc.errno)
		effect = EffectNone
		if tc.code == nil {
			effect = EffectUnknown
		}
		expectLinuxFailure(t, err, tc.code, tc.errno, effect)
	}
	if cleanup {
		fd, openErr := os.Open(".")
		if openErr != nil {
			t.Fatal(openErr)
		}
		if closeErr := fd.Close(); closeErr != nil {
			t.Fatal(closeErr)
		}
		releaseChange(fd, "Rename", Root(), EffectApplied, &err)
		expectLinuxFailure(t, err, nil, os.ErrClosed, effect)
		if tc.errno != 0 && !errors.Is(err, tc.errno) {
			t.Fatalf("lost cause %v in %v", tc.errno, err)
		}
	}
	switch tc.errno {
	case syscall.EINVAL, syscall.ENOSYS, syscall.EOPNOTSUPP:
		expectLinuxFailure(t, metadataResult("Chown", Root(), tc.errno), ErrNotSupported, tc.errno, EffectNone)
	case syscall.EPERM, syscall.EIO:
		expectLinuxFailure(t, metadataResult("Chown", Root(), tc.errno), tc.code, tc.errno, effect)
	}
	switch tc.errno {
	case syscall.EPERM, syscall.EIO, syscall.EINVAL, syscall.ENOSYS, syscall.EOPNOTSUPP:
		cause := &os.PathError{Op: "truncate", Path: "file", Err: tc.errno}
		expectLinuxFailure(t, truncateFailure(Root(), cause), tc.code, cause, effect)
	}
}

func TestLinuxRetiredDescriptor(t *testing.T) {
	fd, err := os.CreateTemp(t.TempDir(), "file")
	if err != nil {
		t.Fatal(err)
	}
	// A successful release preserves the original error identity. A
	// second release must report both failures.
	if err := joinLocalClose(syscall.EIO, fd); err != syscall.EIO {
		t.Fatalf("release changed the original error: %v", err)
	}
	if err := joinLocalClose(syscall.EIO, fd); !errors.Is(err, syscall.EIO) || !errors.Is(err, os.ErrClosed) {
		t.Fatalf("lost a release or operation error: %v", err)
	}
	checkRetiredFile(t, fd, []byte("payload"))
	view := &localFS{root: fd}
	_, err = view.Sub(context.Background(), Root())
	expectLinuxFailure(t, err, nil, syscall.EBADF, EffectNone)
	expectLinuxFailure(t, view.Close(), ErrClosed, os.ErrClosed, EffectNone)
	if err := view.Close(); err != ErrClosed {
		t.Fatalf("repeat close = %v", err)
	}
}

func checkRetiredFile(t *testing.T, fd *os.File, data []byte) {
	t.Helper()
	ctx := context.Background()
	p := MustPath("/file")
	checkStage := func(err error, op, stage string) {
		t.Helper()
		var failure *OpError
		if !errors.As(err, &failure) || failure.Op != op || failure.Path != p || failure.Stage != stage {
			t.Fatalf("%s on retired descriptor: got %v, want path %q and stage %q", op, err, p, stage)
		}
	}
	f := &localFile{file: fd, path: p, read: true, write: true}
	if n, err := f.Read(make([]byte, 1)); n != 0 {
		t.Fatalf("read %d bytes from retired descriptor", n)
	} else {
		expectLinuxFailure(t, err, ErrClosed, os.ErrClosed, EffectNone)
		checkStage(err, "Read", "read")
	}
	size, err := f.Size(ctx)
	if size != 0 {
		t.Fatalf("Size on retired descriptor returned %d", size)
	}
	expectLinuxFailure(t, err, nil, syscall.EBADF, EffectNone)
	checkStage(err, "Size", "filesystem")
	err = f.Truncate(ctx, int64(len(data)))
	expectLinuxFailure(t, err, nil, os.ErrClosed, EffectUnknown)
	checkStage(err, "Truncate", "truncate")
	n, err := f.Write(data)
	if n != 0 {
		t.Fatalf("wrote %d bytes to retired descriptor", n)
	}
	expectLinuxFailure(t, err, nil, os.ErrClosed, EffectUnknown)
	checkStage(err, "Write", "write")
	err = f.Close()
	expectLinuxFailure(t, err, nil, os.ErrClosed, EffectUnknown)
	checkStage(err, "Close", "close")
	if f.path.IsValid() {
		t.Fatal("failed Close retained the file path")
	}
	if err := f.Close(); err != ErrClosed {
		t.Fatalf("repeat close = %v", err)
	}
	d := &localDir{file: fd}
	expectLinuxFailure(t, d.Close(), ErrClosed, os.ErrClosed, EffectNone)
	for _, canceled := range []bool{false, true} {
		ctx, cancel := context.WithCancel(ctx)
		if canceled {
			cancel()
		}
		got, err := admitLocal(ctx, fd, p, OpenOptions{Write: true, Truncate: true})
		cancel()
		if got != nil || errors.Is(err, context.Canceled) != canceled {
			t.Fatalf("truncate (canceled %t) = %v, %v", canceled, got, err)
		}
		effect := EffectUnknown
		if canceled {
			effect = EffectNone
		}
		expectLinuxFailure(t, err, nil, os.ErrClosed, effect)
	}
	_, err = readLocalTarget(fd)
	if !errors.Is(err, syscall.EBADF) {
		t.Fatalf("readlink on retired fd: %v", err)
	}
}

func TestLinuxTimeOutsideTime32(t *testing.T) {
	if strconv.IntSize != 32 {
		t.Skip("requires a 32-bit timespec")
	}
	fd, err := os.CreateTemp(t.TempDir(), "time")
	if err != nil {
		t.Fatal(err)
	}
	defer fd.Close()
	before, err := fd.Stat()
	if err != nil {
		t.Fatal(err)
	}
	for _, seconds := range []int64{-1<<31 - 1, 1 << 31} {
		if err := linuxSetTime(fd, time.Unix(seconds, 0)); err != ErrNotSupported {
			t.Fatalf("set seconds %d: %v", seconds, err)
		}
		if after, err := fd.Stat(); err != nil || !after.ModTime().Equal(before.ModTime()) {
			t.Fatalf("timestamp changed after refusal: %v, %v", after, err)
		}
	}
}

func FuzzLinuxPermissionBits(f *testing.F) {
	for _, bits := range []Mode{0, 0751, os.ModeSetuid | os.ModeSetgid | os.ModeSticky | 0777, os.ModeSymlink} {
		f.Add(uint32(bits))
	}
	f.Fuzz(func(t *testing.T, raw uint32) {
		mode := Mode(raw)
		bits, ok := linuxPermissionBits(mode)
		if ok != (mode&^(os.ModeSetuid|os.ModeSetgid|os.ModeSticky|0777) == 0) {
			t.Fatalf("accepted %v for %v", ok, mode)
		}
		if ok {
			kind, roundTrip := localMode(unix.S_IFREG | bits)
			if kind != KindFile || roundTrip != mode {
				t.Fatalf("%v => %#o => %v", mode, bits, roundTrip)
			}
		}
	})
}

func FuzzLinuxID(f *testing.F) {
	for _, id := range []string{"", "0", "01", "-1", "2147483648", "4294967294", "4294967295", "4294967296"} {
		f.Add(id)
	}
	f.Fuzz(func(t *testing.T, id string) {
		p := WithPrincipal(PrincipalID{Authority: "local", Scheme: "unix-uid", ID: id})
		got, ok := linuxID(p, "local", "unix-uid")
		// Only canonical decimal strings below the reserved all-ones ID
		// can be passed to fchownat, including on a 32-bit host.
		valid := len(id) > 0 && (len(id) == 1 || id[0] != '0') &&
			(len(id) < 10 || len(id) == 10 && id < "4294967295")
		for i := 0; i < len(id) && valid; i++ {
			valid = id[i] >= '0' && id[i] <= '9'
		}
		if valid != ok || ok && strconv.FormatUint(uint64(uint32(got)), 10) != id {
			t.Fatalf("linuxID(%q) = %d, %v", id, got, ok)
		}
		for _, scheme := range []string{"unix-gid", "unix-user"} {
			if _, ok := linuxID(p, "local", scheme); ok {
				t.Fatalf("user ID accepted under scheme %q", scheme)
			}
		}
		for _, authority := range []string{"foreign", "remote"} {
			if _, ok := linuxID(p, authority, "unix-uid"); ok {
				t.Fatalf("ID accepted under authority %q", authority)
			}
		}
	})
}

func TestLinuxCreationModesBeforeUmask(t *testing.T) {
	for _, tc := range []struct {
		security  CreateSecurity
		file, dir Mode
	}{
		{CreateSecurity{}, 0666, 0777},
		{CreateSecurity{Access: OwnerOnly}, 0600, 0700},
		{CreateSecurity{Perm: WithMode(0)}, 0, 0},
		{CreateSecurity{Perm: WithMode(0751)}, 0751, 0751},
	} {
		file, dir := linuxCreateMode(tc.security), directoryMode(tc.security)
		if file != tc.file || dir != tc.dir {
			t.Errorf("%+v: file %v, directory %v, want %v and %v", tc.security, file, dir, tc.file, tc.dir)
		}
	}
}

func TestLocalSizeRequiresKnownLength(t *testing.T) {
	// A directory has a native st_size but no regular-file length.
	fd, err := os.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer fd.Close()
	f := &localFile{file: fd, path: Root()}
	if size, err := f.Size(context.Background()); size != 0 || err != ErrNotSupported {
		t.Fatalf("unknown length = %d, %v", size, err)
	}
}
