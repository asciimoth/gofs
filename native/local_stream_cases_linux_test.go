package native

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/asciimoth/gofs"
)

type localStreamCase struct {
	name  string
	opts  gofs.OpenOptions
	flags int
	want  error
}

// Keep the access expectations independent of streamFlags. The pinned
// reopen fuzzer uses the same modes after unlinking the selected file.
var localStreamModes = []localStreamCase{
	{"read-only", gofs.OpenOptions{Read: true}, unix.O_RDONLY, nil},
	{"write-append", gofs.OpenOptions{Write: true, Append: true}, unix.O_WRONLY | unix.O_APPEND, nil},
	{"read-write", gofs.OpenOptions{Read: true, Write: true}, unix.O_RDWR, nil},
	{"write-only", gofs.OpenOptions{Write: true}, unix.O_WRONLY, nil},
	{"read-write-append", gofs.OpenOptions{Read: true, Write: true, Append: true}, unix.O_RDWR | unix.O_APPEND, nil},
}

func (tc localStreamCase) fifo() bool {
	return strings.HasPrefix(tc.name, "fifo")
}

func (tc localStreamCase) special() bool {
	return tc.fifo() || tc.name == "link" || tc.name == "directory"
}

func TestLocalStreamSelection(t *testing.T) {
	truncate := gofs.OpenOptions{Write: true, Create: true, Truncate: true, Coherent: true}
	for _, route := range []string{"automatic", "kernel", "pinned", "name"} {
		t.Run(route, func(t *testing.T) {
			if route == "pinned" {
				if _, err := os.Stat("/proc/thread-self/fd"); errors.Is(err, os.ErrNotExist) {
					t.Skipf("pinned reopen unavailable: %v", err)
				}
			}
			if route == "kernel" {
				root, err := os.Open(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				defer root.Close()
				ok, err := supportsLocalRegular(root, gofs.Root(), linuxOpenat2)
				if err != nil {
					t.Fatal(err)
				}
				if !ok {
					t.Skip("OPENAT2_REGULAR unavailable")
				}
			}
			cases := []localStreamCase{
				{"offsets", gofs.OpenOptions{}, unix.O_RDONLY, nil},
				{"append", gofs.OpenOptions{Write: true, Append: true, RegularOnly: true}, unix.O_WRONLY | unix.O_APPEND, nil},
				{"truncate", truncate, unix.O_WRONLY, nil},
				{"denied", truncate, 0, gofs.ErrPermission},
				{"link", truncate, 0, gofs.ErrSymlink},
				{"directory", gofs.OpenOptions{Read: true, Coherent: true}, 0, gofs.ErrIsDir},
				{"fifo-reader", gofs.OpenOptions{Read: true, RegularOnly: true}, 0, gofs.ErrNotSupported},
				{"fifo-writer", gofs.OpenOptions{Write: true, Truncate: true}, 0, gofs.ErrNotSupported},
				{"fifo-both", gofs.OpenOptions{Read: true, Write: true, Truncate: true}, 0, gofs.ErrNotSupported},
			}
			for _, tc := range append(cases, localStreamModes...) {
				t.Run(tc.name, func(t *testing.T) {
					tc.check(t, route)
				})
			}
		})
	}
}

func (tc localStreamCase) check(t *testing.T, route string) {
	host := t.TempDir()
	path, old := host+"/file", host+"/old"
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	check := func(name, want string) {
		t.Helper()
		if data, err := os.ReadFile(name); err != nil || string(data) != want {
			t.Fatalf("%s = %q, %v, want %q", name, data, err, want)
		}
	}
	must(os.WriteFile(path, []byte("original"), 0600))
	peer := -1
	replace := func() {
		must(os.Rename(path, old))
		switch {
		case tc.fifo():
			must(unix.Mkfifo(path, 0600))
			// Leave the single-direction cases without peers to detect a
			// blocking open. For duplex, detect any consumed or added bytes.
			if tc.name == "fifo-both" {
				fd, err := unix.Open(path, unix.O_RDWR|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
				must(err)
				peer = fd
				t.Cleanup(func() { must(unix.Close(fd)) })
				_, err = unix.Write(peer, []byte("queued"))
				must(err)
			}
		case tc.name == "link":
			must(os.Symlink("old", path))
		case tc.name == "directory":
			must(os.Mkdir(path, 0700))
		default:
			must(os.WriteFile(path, []byte("replacement"), 0600))
		}
	}
	// A rejected pin must stop before reopening. For checked opens by
	// name, substitute the special file *after* checking a regular pin.
	if tc.special() && route != "name" {
		replace()
	}
	if tc.name == "denied" {
		must(os.Chmod(path, 0400))
		if f, err := os.OpenFile(path, os.O_WRONLY, 0); err == nil {
			f.Close()
			t.Skip("credentials bypass write denial")
		} else if !errors.Is(err, os.ErrPermission) {
			t.Fatal(err)
		}
	}
	if tc.fifo() {
		// Unblock a broken blocking open so even a failure can clean up.
		done := make(chan struct{})
		timer := time.AfterFunc(5*time.Second, func() {
			defer close(done)
			t.Error("FIFO acquisition exceeded deadline")
			if peer, err := os.OpenFile(path, unix.O_RDWR|unix.O_NONBLOCK, 0); err == nil {
				peer.Close()
			}
		})
		defer func() {
			if !timer.Stop() {
				<-done
			}
		}()
	}

	f, selected := tc.acquire(t, host, route, replace)
	switch {
	case tc.special():
		check(old, "original")
		if peer >= 0 {
			var buf [32]byte
			n, err := unix.Read(peer, buf[:])
			must(err)
			if string(buf[:n]) != "queued" {
				t.Fatalf("rejected FIFO data changed to %q", buf[:n])
			}
		}
		st, err := os.Lstat(path)
		must(err)
		if tc.fifo() && st.Mode()&os.ModeNamedPipe == 0 || tc.name == "directory" && !st.IsDir() {
			t.Fatal(st)
		}
		if tc.name == "link" {
			if text, err := os.Readlink(path); err != nil || text != "old" {
				t.Fatal(text, err)
			}
		}
	case tc.name == "denied":
		check(path, "original")
	case tc.name == "append" || tc.name == "truncate":
		_, err := f.WriteString("!")
		must(err)
		must(f.Close())
		chosen, untouched := path, old
		unchanged, prefix := "original", "replacement"
		if selected == "pinned" {
			chosen, untouched = old, path
			unchanged, prefix = prefix, unchanged
		}
		check(untouched, unchanged)
		if tc.opts.Truncate {
			prefix = ""
		}
		check(chosen, prefix+"!")
	default:
		other, _ := tc.acquire(t, host, route, replace)
		// Closing the first must leave the second at offset zero.
		want := tc.checkAccess(t, f, "original", "!")
		check(path, want)
		check(path, tc.checkAccess(t, other, want, "?"))
	}
}

// Check the offset explicitly because append ignores it on write.
func (tc localStreamCase) checkAccess(t *testing.T, f *os.File, data, payload string) string {
	t.Helper()
	if off, err := unix.Seek(int(f.Fd()), 0, io.SeekCurrent); err != nil || off != 0 {
		t.Fatalf("initial offset = %d, %v", off, err)
	}
	access := tc.flags & unix.O_ACCMODE
	switch access {
	case unix.O_RDONLY:
		if got, err := io.ReadAll(f); err != nil || string(got) != data {
			t.Fatalf("read = %q, %v, want %q", got, err, data)
		}
	case unix.O_WRONLY:
		if n, err := f.Read(make([]byte, 1)); n != 0 || !errors.Is(err, unix.EBADF) {
			t.Fatalf("write-only read = %d, %v", n, err)
		}
	case unix.O_RDWR:
		var b [1]byte
		if n, err := f.Read(b[:]); n != 1 || err != nil || b[0] != data[0] {
			t.Fatalf("read = %q, %d, %v, want %q", b, n, err, data[0])
		}
	}

	n, err := f.WriteString(payload)
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	switch {
	case access == unix.O_RDONLY:
		if n != 0 || !errors.Is(err, unix.EBADF) {
			t.Fatalf("read-only write = %d, %v", n, err)
		}
		return data
	case n != len(payload) || err != nil:
		t.Fatalf("write = %d, %v", n, err)
	case tc.opts.Append:
		return data + payload
	case access == unix.O_RDWR:
		return data[:1] + payload + data[1+n:]
	}
	return payload + data[n:]
}

// Observe every native acquisition, including pins and failed handoffs.
// The returned route identifies the descriptor used for subsequent I/O.
func (tc localStreamCase) acquire(t *testing.T, host, route string, replace func()) (*os.File, string) {
	t.Helper()
	var selected string
	root, err := os.Open(host)
	if err != nil {
		t.Fatal(err)
	}
	held := []*os.File{root}
	var stream *os.File
	var probes, pins, reopens, byName int
	automatic := "pinned"
	swap := tc.name == "append" || tc.name == "truncate"
	open := func(dir *os.File, name string, flags uint64, mode uint32) (*os.File, error) {
		switch {
		case name == "." && flags == linuxProbeFlags:
			probes++
			if route == "pinned" || route == "name" {
				return nil, unix.EINVAL
			}
		case flags == linuxLstatFlags:
			pins++
		default:
			byName++
			selected = "kernel"
			if flags&linuxRegular == 0 {
				selected = "name"
				const required = unix.O_NOFOLLOW | unix.O_NONBLOCK | unix.O_NOCTTY
				if flags&required != required {
					t.Fatalf("unsafe fallback flags %#x", flags)
				}
			}
			if flags&(unix.O_CREAT|unix.O_EXCL|unix.O_TRUNC) != 0 {
				t.Fatalf("unsafe stream flags %#x", flags)
			}
			if swap && selected == "kernel" {
				replace()
			}
		}
		f, err := linuxOpenat2(dir, name, flags, mode)
		if flags == linuxProbeFlags && name == "." && err == linuxWrongType() {
			automatic = "kernel"
		}
		if f != nil {
			held = append(held, f)
			if flags&linuxPath == 0 && name != "." {
				stream = f
			}
		}
		return f, err
	}
	reopen := func(pin *os.File, flags int) (*os.File, error) {
		reopens++
		if flags&(unix.O_CREAT|unix.O_EXCL|unix.O_TRUNC) != 0 {
			t.Fatalf("unsafe reopen flags %#x", flags)
		}
		if swap || tc.special() && route == "name" {
			replace()
		}
		if route == "name" {
			return nil, &os.PathError{Op: "open", Path: "/proc", Err: unix.ENOENT}
		}
		selected = "pinned"
		f, err := linuxReopen(pin, flags)
		if err != nil && automatic == "pinned" {
			if code, _ := gofs.Classify(localReopenError(gofs.MustPath("/file"), err)); code == gofs.ErrNotSupported {
				automatic = "name"
			}
		}
		if f != nil {
			held = append(held, f)
			stream = f
		}
		return f, err
	}
	f, err := openLocalStream(context.Background(), root, gofs.MustPath("/file"), tc.opts, open, reopen)
	if f != nil {
		t.Cleanup(func() {
			if f.Fd() != ^uintptr(0) {
				f.Close()
				t.Error("stream was not released")
			}
		})
	}
	if selected == "" && pins == 1 {
		selected = "pin refusal"
	}
	t.Logf("selection=%s probes=%d pins=%d reopens=%d byName=%d", selected, probes, pins, reopens, byName)
	expected := route
	if route == "automatic" {
		expected = automatic
	}
	ok := probes == 1
	switch expected {
	case "kernel":
		ok = ok && selected == expected && reopens == 0 && byName == 1
	case "pinned":
		ok = ok && pins == 1 && byName == 0
		if tc.special() {
			ok = ok && selected == "pin refusal" && reopens == 0
		} else {
			ok = ok && selected == expected && reopens == 1
		}
	case "name":
		ok = ok && selected == expected && pins >= 1 && reopens == 1 && byName == 1
	default:
		t.Fatalf("unknown route %q", route)
	}
	if !ok {
		t.Fatalf("expected %s selection for %s", expected, route)
	}
	for _, fd := range held {
		if fd != f && fd.Fd() != ^uintptr(0) {
			t.Fatalf("descriptor still open: %v", fd)
		}
	}
	if tc.want != nil {
		expectLinuxFailure(t, err, tc.want, nil, gofs.EffectNone)
		if f != nil {
			t.Fatal("rejected stream returned a handle")
		}
		return nil, selected
	}
	if err != nil {
		t.Fatal(err)
	}
	if f == nil || f != stream {
		t.Fatal("wrong stream handed off")
	}
	if flags, err := unix.FcntlInt(f.Fd(), unix.F_GETFD, 0); err != nil || flags&unix.FD_CLOEXEC == 0 {
		t.Fatalf("returned descriptor flags %#x, %v", flags, err)
	}
	flags, err := unix.FcntlInt(f.Fd(), unix.F_GETFL, 0)
	if err != nil {
		t.Fatal(err)
	}
	const accessFlags = unix.O_ACCMODE | unix.O_APPEND | unix.O_NONBLOCK
	if flags&accessFlags != tc.flags {
		t.Fatalf("returned flags %#x, want access flags %#x", flags, tc.flags)
	}

	return f, selected
}
