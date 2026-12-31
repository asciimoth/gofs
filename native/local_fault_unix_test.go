//go:build linux || (darwin && !ios)

package native

import (
	"context"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/asciimoth/gofs"
	"github.com/asciimoth/gofs/internal/testfs"
)

func expectLocalFailure(t *testing.T, err, errorCode, errorCause error, effect gofs.Effect) {
	t.Helper()
	code, got := gofs.Classify(err)
	if err == nil || code != errorCode || got != effect || errorCause != nil && !errors.Is(err, errorCause) {
		t.Fatalf("got %v classified (%v,%v), want (%v,%v) with cause %v", err, code, got, errorCode, effect, errorCause)
	}
}

func TestLocalCancellationWhileWaitingForView(t *testing.T) {
	dir, err := filepath.Abs(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	host, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	view, err := OpenLocal(host, LocalOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer view.Close()
	v := view.(*localFS)
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	observed := &testfs.SignalContext{Context: ctx, Observed: make(chan struct{})}
	result := make(chan error, 1)
	v.mu.Lock()
	go func() {
		_, err := v.Lstat(observed, gofs.Root())
		result <- err
	}()
	cause := errors.New("canceled before retaining the view")
	select {
	case <-observed.Observed:
		cancel(cause)
	case <-time.After(5 * time.Second):
		v.mu.Unlock()
		t.Fatal("Lstat did not consult the context before waiting for the view")
	}
	v.mu.Unlock()
	err = <-result
	expectLocalFailure(t, err, nil, context.Canceled, gofs.EffectNone)
	if !errors.Is(err, cause) {
		t.Fatal(err)
	}
}

func TestLocalDirectoryCancellationBetweenChildren(t *testing.T) {
	host := t.TempDir()
	for _, name := range []string{"a", "b", "c"} {
		if err := os.WriteFile(host+"/"+name, nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	fd, err := os.Open(host)
	if err != nil {
		t.Fatal(err)
	}
	d := localDir{file: fd, path: gofs.Root()}
	t.Cleanup(func() {
		if err := d.Close(); err != nil {
			t.Error(err)
		}
		if d.pending != nil || d.terminal != nil || d.path.IsValid() || d.ids != (localIDs{}) {
			t.Error("closed directory retained names, error, path or principals")
		}
	})
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	cause := errors.New("inspection canceled")
	batch, err := d.readDir(ctx, 3, func(dir *os.File, name string, ids *localIDs) (gofs.Info, error) {
		if ctx.Err() != nil {
			t.Fatal("inspected another child after cancellation")
		}
		info, err := statLocalOnThread(dir, name, ids)
		cancel(cause)
		return info, err
	})
	if len(batch) != 1 || cap(batch) != 1 || batch[0].Info.Kind != gofs.KindFile || err != nil {
		t.Fatal(batch, err)
	}
	first := batch[0]
	if batch, err := d.ReadDir(ctx, 1); len(batch) != 0 || !errors.Is(err, cause) {
		t.Fatal(batch, err)
	} else {
		expectLocalFailure(t, err, nil, context.Canceled, gofs.EffectNone)
	}
	remaining := map[string]bool{"a": true, "b": true, "c": true}
	delete(remaining, first.Name.String())
	for range 2 {
		next, err := d.ReadDir(context.Background(), 1)
		if err != nil || len(next) != 1 || !remaining[next[0].Name.String()] {
			t.Fatalf("resumed scan got %v, %v, remaining %v", next, err, remaining)
		}
		delete(remaining, next[0].Name.String())
	}
	if next, err := d.ReadDir(context.Background(), 1); len(next) != 0 || err != io.EOF || len(remaining) != 0 || batch[0] != first {
		t.Fatal(next, err, remaining, batch)
	}
}

func TestLocalDirectoryCancellationWithPendingFailure(t *testing.T) {
	for _, closeEarly := range []bool{false, true} {
		fd, err := os.Open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		// Model Readdirnames returning names and a later enumeration error.
		failure := localFailure("ReadDir", gofs.Root(), "enumerate", syscall.EIO, gofs.EffectNone)
		d := localDir{file: fd, path: gofs.Root(), pending: []string{"gone", "kept"}, terminal: failure}
		ctx, cancel := context.WithCancel(context.Background())
		entries, err := d.readDir(ctx, 2, func(*os.File, string, *localIDs) (gofs.Info, error) {
			cancel()
			return gofs.Info{}, syscall.ENOENT
		})
		cancel()
		if entries != nil || !errors.Is(err, context.Canceled) {
			t.Fatal(entries, err)
		}
		if !closeEarly {
			entries, err = d.readDir(context.Background(), 1, func(*os.File, string, *localIDs) (gofs.Info, error) {
				return gofs.Info{Kind: gofs.KindFile}, nil
			})
			if err != nil || len(entries) != 1 || entries[0].Name != gofs.MustName("kept") {
				t.Fatal(entries, err)
			}
			for _, c := range []context.Context{context.Background(), ctx} {
				if batch, err := d.ReadDir(c, 1); len(batch) != 0 || err != failure {
					t.Fatal(batch, err)
				}
			}
		}
		if err := d.Close(); err != nil || d.pending != nil || d.terminal != nil {
			t.Fatal("close failed to release pending directory state", err)
		}
	}
}

// A directory may change after the kernel has delivered names. Vary both the
// batch boundary and the child at which inspection fails, sees a vacancy,
// or triggers cancellation. Resume canceled scans with a new batch limit.
func FuzzLocalDirectoryChanges(f *testing.F) {
	f.Add(uint8(3), uint8(0), uint8(3)) // Cancel after the first of four names.
	for i := range 4 {
		f.Add(uint8(2), uint8(i), uint8(i))
	}
	f.Fuzz(func(t *testing.T, batch, point, action uint8) {
		host := t.TempDir()
		for _, name := range []string{"a", "b", "c", "d"} {
			if err := os.WriteFile(host+"/"+name, []byte(name), 0600); err != nil {
				t.Fatal(err)
			}
		}
		fd, err := os.Open(host)
		if err != nil {
			t.Fatal(err)
		}
		d := localDir{file: fd, path: gofs.Root()}
		defer d.Close()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		var selected int
		stat := func(dir *os.File, name string, ids *localIDs) (gofs.Info, error) {
			if ctx.Err() != nil {
				t.Fatal("continued inspection after cancellation")
			}
			selected++
			if selected == 1+int(point%4) {
				switch action % 4 {
				case 0:
					return gofs.Info{}, syscall.ENOENT
				case 1:
					return gofs.Info{}, syscall.EACCES
				case 2:
					return gofs.Info{}, syscall.EIO
				case 3:
					cancel()
				}
			}
			return statLocalOnThread(dir, name, ids)
		}
		var entries []gofs.Entry
		limit := 1 + int(batch%5)
		for {
			b, err := d.readDir(ctx, limit, stat)
			if err != nil {
				if len(b) != 0 || err != d.terminal {
					t.Fatal(b, err)
				}
				if _, again := d.ReadDir(context.Background(), 1); again != err {
					t.Fatal(again)
				}
				switch action % 4 {
				case 0, 3:
					if err != io.EOF {
						t.Fatal(err)
					}
				case 1:
					expectLocalFailure(t, err, gofs.ErrPermission, syscall.EACCES, gofs.EffectNone)
				case 2:
					if !errors.Is(err, syscall.EIO) {
						t.Fatal(err)
					}
				}
				break
			}
			if len(b) == 0 || len(b) > limit || len(entries)+len(b) > 4 {
				t.Fatal(b)
			}
			entries = append(entries, b...)
			if ctx.Err() != nil {
				ctx = context.Background()
				limit = 1 + int(batch/5%5)
			}
		}
		count := [4]int{3, int(point % 4), int(point % 4), 4}
		if len(entries) != count[action%4] {
			t.Fatal(entries, action, point)
		}
		seen := make(map[gofs.Name]bool)
		for _, e := range entries {
			if seen[e.Name] || !e.Name.IsValid() || e.Info.Size != 1 || e.Info.Kind != gofs.KindFile {
				t.Fatal(e)
			}
			seen[e.Name] = true
		}
	})
}

// A failed cleanup changes the whole-call code, independently of the
// errno that describes the data operation. Keep both diagnostic causes.
func TestLocalWriteErrors(t *testing.T) {
	for _, n := range []uint16{0, 1, 3} {
		checkLocalWriteError(t, uint16(syscall.EROFS), n, false)
		checkLocalWriteError(t, uint16(syscall.EACCES), n, true)
		checkLocalWriteError(t, uint16(syscall.ENOSPC), n, false)
	}
}

func FuzzLocalWriteErrors(f *testing.F) {
	for _, errno := range []syscall.Errno{syscall.EPERM, syscall.EROFS, syscall.EACCES, syscall.EIO, syscall.ENOSPC} {
		for _, n := range []uint16{0, 3} {
			f.Add(uint16(errno), n, false)
			f.Add(uint16(errno), n, true)
		}
	}
	f.Fuzz(checkLocalWriteError)
}

func checkLocalWriteError(t *testing.T, number, count uint16, cleanup bool) {
	t.Helper()
	n := int(count)
	cause := syscall.Errno(number)
	err := error(&os.PathError{Op: "write", Path: "data", Err: cause})
	// Two independent write failures cannot establish one definite refusal.
	if effect := localMutationEffect(errors.Join(err, syscall.EIO), n); effect != gofs.EffectUnknown {
		t.Fatalf("joined write errors gave effect %v, want EffectUnknown", effect)
	}
	got := localMutationEffect(err, n)
	if cleanup {
		err = errors.Join(err, syscall.EBADF)
	}
	denied := cause == syscall.EACCES || cause == syscall.EPERM || cause == syscall.EROFS
	effect := gofs.EffectUnknown
	var code error
	if denied {
		effect = gofs.EffectPartial
		if n == 0 {
			effect = gofs.EffectNone
		}
		if !cleanup {
			code = gofs.ErrPermission
		}
	}
	expectLocalFailure(t, localFailure("Write", gofs.Root(), "write", err, got), code, cause, effect)
}

func TestLocalDirectoryGrowthFailure(t *testing.T) {
	checkDirectoryGrowth(t, 1, math.MaxInt)
}

func FuzzLocalDirectoryGrowth(f *testing.F) {
	f.Add(byte(1), byte(1), false)
	f.Add(byte(128), byte(127), false)
	f.Add(byte(3), byte(0), true)
	f.Fuzz(func(t *testing.T, count, extra byte, overflow bool) {
		chunk := int(extra) + 1
		if overflow {
			chunk = math.MaxInt
		}
		checkDirectoryGrowth(t, int(count)+1, chunk)
	})
}

func checkDirectoryGrowth(t *testing.T, count, chunk int) {
	t.Helper()
	path := gofs.MustPath("/dir")
	prefix := make([]gofs.Entry, count)
	for i := range prefix {
		prefix[i].Name = gofs.MustName(strconv.Itoa(i))
	}
	want := slices.Clone(prefix)
	failure := localFailure("ReadDir", path, "enumerate", syscall.EIO, gofs.EffectNone)
	for _, terminal := range []error{nil, io.EOF, failure} {
		batch, err := growLocalEntries(prefix, chunk, path, terminal)
		if chunk != math.MaxInt {
			if err != nil || len(batch) != count+chunk || !slices.Equal(batch[:count], want) {
				t.Fatalf("growing %d entries by %d returned %d, %v", count, chunk, len(batch), err)
			}
			continue
		}
		expectLocalFailure(t, err, nil, nil, gofs.EffectNone)
		if !slices.Equal(batch, want) {
			t.Fatalf("lost completed prefix on growth failure: %v", batch)
		}
		if errors.Is(err, io.EOF) || errors.Is(err, failure) != (terminal == failure) {
			t.Fatalf("wrong enumeration cause for %v: %v", terminal, err)
		}
		var op *gofs.OpError
		if !errors.As(err, &op) || op.Path != path || !strings.Contains(err.Error(), "collect") {
			t.Fatalf("lost collection failure: %v", err)
		}
	}
}

func TestLocalDirectoryReadAllLateFailure(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(dir+"/first", nil, 0600); err != nil {
		t.Fatal(err)
	}
	fd, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	failure := localFailure("ReadDir", gofs.Root(), "enumerate", syscall.EIO, gofs.EffectNone)
	d := localDir{file: fd, path: gofs.Root(), pending: []string{"first"}, terminal: failure}
	defer d.Close()
	batch, err := d.ReadDir(context.Background(), 0)
	if err != failure || len(batch) != 1 || batch[0].Name.String() != "first" {
		t.Fatal(batch, err)
	}
	if next, err := d.ReadDir(context.Background(), -1); len(next) != 0 || err != failure {
		t.Fatal(next, err)
	}
}

func TestLocalDirectoryChildLengthRefusal(t *testing.T) {
	checkLocalListingRefusal(t, strings.Repeat("x", localPathMax), gofs.ErrNameTooLong, syscall.ENAMETOOLONG)
}

// Inject a name the host might refuse to store. A bounded read delivers
// its valid prefix first. A collecting read reports both in one call.
func checkLocalListingRefusal(t *testing.T, name string, code, cause error) {
	t.Helper()
	host := t.TempDir()
	if err := os.WriteFile(host+"/first", nil, 0600); err != nil {
		t.Fatal(err)
	}
	for _, limit := range []int{0, 2} {
		fd, err := os.Open(host)
		if err != nil {
			t.Fatal(err)
		}
		d := localDir{file: fd, path: gofs.MustPath("/dir"), pending: []string{"first", name}}
		defer d.Close()
		ctx := context.Background()
		batch, err := d.ReadDir(ctx, limit)
		if len(batch) != 1 || batch[0].Name.String() != "first" {
			t.Fatalf("lost valid prefix: %v, %v", batch, err)
		}
		if limit > 0 {
			if err != nil {
				t.Fatal(err)
			}
			batch, err = d.ReadDir(ctx, limit)
			if len(batch) != 0 {
				t.Fatal(batch)
			}
		}
		expectLocalFailure(t, err, code, cause, gofs.EffectNone)
		var op *gofs.OpError
		if !errors.As(err, &op) || op.Path != d.path || op.Component != gofs.MustPath("/dir/"+name) {
			t.Fatalf("missing invalid component in %v", err)
		}
		if rest, again := d.ReadDir(ctx, 1); len(rest) != 0 || again != err {
			t.Fatalf("terminal error changed: %v, %v", rest, again)
		}
	}
}

func TestLocalDirectoryInvalidName(t *testing.T) {
	for _, name := range []string{"", "..", "a/b", "a\x00b"} {
		checkBufferedName(t, name, false)
		checkBufferedName(t, name, true)
	}
}

func FuzzLocalBufferedName(f *testing.F) {
	for _, name := range []string{"", "a/b", "missing", "a\xff", strings.Repeat("x", localPathMax)} {
		f.Add(name, true)
		f.Add(name, false)
	}
	f.Fuzz(checkBufferedName)
}

// The kernel may return a batch alongside an enumeration failure. A
// malformed or overlong child must retain both causes and the valid prefix.
func checkBufferedName(t *testing.T, name string, failed bool) {
	t.Helper()
	fd, err := os.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	terminal := io.EOF
	if failed {
		terminal = localFailure("ReadDir", gofs.Root(), "enumerate", syscall.EIO, gofs.EffectNone)
	}
	d := localDir{file: fd, path: gofs.Root(), pending: []string{"first", name}, terminal: terminal}
	defer d.Close()
	calls := 0
	stat := func(fd *os.File, raw string, ids *localIDs) (gofs.Info, error) {
		calls++
		if calls == 1 {
			return gofs.Info{Kind: gofs.KindFile}, nil
		}
		if len(raw) >= localPathMax {
			return statLocalOnThread(fd, raw, ids)
		}
		return gofs.Info{}, syscall.ENOENT // The second entry disappeared.
	}
	ctx := context.Background()
	batch, err := d.readDir(ctx, 0, stat)
	if len(batch) != 1 || batch[0].Name.String() != "first" || errors.Is(err, syscall.EIO) != failed {
		t.Fatalf("buffered %q: %v, %v", name, batch, err)
	}
	var cause error
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\x00") {
		cause = gofs.ErrInvalidName
		if calls != 1 {
			t.Fatalf("attempted stat on invalid child %q", name)
		}
	} else if len(name) >= localPathMax {
		cause = syscall.ENAMETOOLONG
	}
	if cause != nil {
		if !errors.Is(err, cause) || errors.Is(err, io.EOF) {
			t.Fatalf("lost child failure %v in %v", cause, err)
		}
	} else if failed && err != terminal || !failed && err != nil {
		t.Fatalf("vanished child %q: %v", name, err)
	}
	if rest, again := d.ReadDir(ctx, 0); len(rest) != 0 || again != err {
		t.Fatalf("terminal read = %v, %v, want %v", rest, again, err)
	}
}

func TestLocalDirectoryReadAllInterruptedAfterGrowth(t *testing.T) {
	dir := t.TempDir()
	for i := range localDirBatchLimit + 3 {
		if err := os.WriteFile(dir+"/"+strconv.Itoa(i), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, interrupt := range []error{context.Canceled, syscall.EIO} {
		fd, err := os.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		d := localDir{file: fd, path: gofs.Root()}
		defer d.Close()
		ctx, cancel := context.WithCancel(context.Background())
		var inspected []string
		batch, err := d.readDir(ctx, 0, func(_ *os.File, name string, _ *localIDs) (gofs.Info, error) {
			if len(inspected) == localDirBatchLimit && interrupt == syscall.EIO {
				return gofs.Info{}, interrupt
			}
			inspected = append(inspected, name)
			if len(inspected) == localDirBatchLimit+1 {
				cancel()
			}
			return gofs.Info{Kind: gofs.KindFile}, nil
		})
		cancel()
		if !errors.Is(err, interrupt) || len(batch) != len(inspected) || len(batch) < localDirBatchLimit {
			t.Fatalf("got %d entries, %v after inspecting %d children", len(batch), err, len(inspected))
		}
		rest, again := d.ReadDir(context.Background(), -1)
		for i, e := range batch {
			if e.Name.String() != inspected[i] {
				t.Fatalf("entry %d = %q, want %q", i, e.Name, inspected[i])
			}
		}
		if interrupt == syscall.EIO {
			if again != err || len(rest) != 0 {
				t.Fatal(rest, again)
			}
		} else if again != nil || len(rest) != 2 || rest[0].Name == rest[1].Name ||
			slices.Contains(inspected, rest[0].Name.String()) || slices.Contains(inspected, rest[1].Name.String()) {
			t.Fatal(rest, again)
		}
	}
}

// Trigger cancellation between two child inspections in a single collection.
type cancelDuringListing struct {
	context.Context
	cancel context.CancelFunc
	checks int
}

func (c *cancelDuringListing) Err() error {
	c.checks++
	if c.checks == 3 {
		c.cancel()
	}
	return c.Context.Err()
}

func TestLocalDirectoryReadAllResumes(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"first", "second"} {
		if err := os.WriteFile(dir+"/"+name, nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	fd, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	d := localDir{file: fd, path: gofs.Root()}
	defer d.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	first, err := d.ReadDir(&cancelDuringListing{Context: ctx, cancel: cancel}, 0)
	if len(first) != 1 || !errors.Is(err, context.Canceled) {
		t.Fatal(first, err)
	}
	last, err := d.ReadDir(context.Background(), -1)
	if len(last) != 1 || err != nil || last[0].Name == first[0].Name {
		t.Fatal(last, err)
	}
}

func TestLocalBorrowStatFailure(t *testing.T) {
	// Control can acquire a live Go file whose native descriptor is
	// invalid. Use an out-of-range fd so no real descriptor can be reused.
	dir := os.NewFile(math.MaxInt32, "invalid")
	defer dir.Close()
	view, err := OpenLocalFromFile(dir, LocalOptions{})
	expectLocalFailure(t, err, nil, unix.EBADF, gofs.EffectNone)
	var op *gofs.OpError
	var se *os.SyscallError
	if view != nil || !errors.As(err, &op) || op.Op != "OpenLocalFromFile" ||
		op.Path != gofs.Root() || op.Stage != "duplicate" || !errors.As(err, &se) || se.Syscall != "fstat" {
		t.Fatalf("failed descriptor stat = %v, %v", view, err)
	}
}

func FuzzLocalPermissionBits(f *testing.F) {
	for _, bits := range []gofs.Mode{0, 0751, os.ModeSetuid | os.ModeSetgid | os.ModeSticky | 0777, os.ModeSymlink} {
		f.Add(uint32(bits))
	}
	f.Fuzz(func(t *testing.T, raw uint32) {
		mode := gofs.Mode(raw)
		bits, ok := localPermissionBits(mode)
		if ok != (mode&^(os.ModeSetuid|os.ModeSetgid|os.ModeSticky|0777) == 0) {
			t.Fatalf("accepted %v for %v", ok, mode)
		}
		if ok {
			kind, roundTrip := localMode(unix.S_IFREG | bits)
			if kind != gofs.KindFile || roundTrip != mode {
				t.Fatalf("%v => %#o => %v", mode, bits, roundTrip)
			}
		}
	})
}

func FuzzLocalID(f *testing.F) {
	for _, id := range []string{"", "0", "01", "-1", "2147483648", "4294967294", "4294967295", "4294967296"} {
		f.Add(id)
	}
	f.Fuzz(func(t *testing.T, id string) {
		p := gofs.WithPrincipal(gofs.PrincipalID{Authority: "local", Scheme: "unix-uid", ID: id})
		got, ok := parseLocalID(p, "local", "unix-uid")
		// Only canonical decimal strings below the reserved all-ones ID
		// can be passed to fchownat, including on a 32-bit host.
		valid := len(id) > 0 && (len(id) == 1 || id[0] != '0') &&
			(len(id) < 10 || len(id) == 10 && id < "4294967295")
		for i := 0; i < len(id) && valid; i++ {
			valid = id[i] >= '0' && id[i] <= '9'
		}
		if valid != ok || ok && strconv.FormatUint(uint64(uint32(got)), 10) != id {
			t.Fatalf("parseLocalID(%q) = %d, %v", id, got, ok)
		}
		for _, scheme := range []string{"unix-gid", "unix-user"} {
			if _, ok := parseLocalID(p, "local", scheme); ok {
				t.Fatalf("user ID accepted under scheme %q", scheme)
			}
		}
		for _, authority := range []string{"foreign", "remote"} {
			if _, ok := parseLocalID(p, authority, "unix-uid"); ok {
				t.Fatalf("ID accepted under authority %q", authority)
			}
		}
	})
}

func TestLocalCreationModesBeforeUmask(t *testing.T) {
	for _, tc := range []struct {
		security  gofs.CreateSecurity
		file, dir gofs.Mode
	}{
		{gofs.CreateSecurity{}, 0666, 0777},
		{gofs.CreateSecurity{Access: gofs.OwnerOnly}, 0600, 0700},
		{gofs.CreateSecurity{Perm: gofs.WithMode(0)}, 0, 0},
		{gofs.CreateSecurity{Perm: gofs.WithMode(0751)}, 0751, 0751},
	} {
		file, dir := localCreateMode(tc.security), directoryMode(tc.security)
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
	f := &localFile{file: fd, path: gofs.Root()}
	if size, err := f.Size(context.Background()); size != 0 || err != gofs.ErrNotSupported {
		t.Fatalf("unknown length = %d, %v", size, err)
	}
}
