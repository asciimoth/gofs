package gofs

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

type localStreamCase struct {
	name string
	opts OpenOptions
	want error
}

func (tc localStreamCase) fifo() bool {
	return strings.HasPrefix(tc.name, "fifo")
}

func (tc localStreamCase) special() bool {
	return tc.fifo() || tc.name == "link" || tc.name == "directory"
}

func TestLocalStreamSelection(t *testing.T) {
	truncate := OpenOptions{Write: true, Create: true, Truncate: true, Coherent: true}
	for _, route := range []string{"automatic", "kernel", "pinned", "name"} {
		t.Run(route, func(t *testing.T) {
			if route == "kernel" {
				root, err := os.Open(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				defer root.Close()
				ok, err := supportsLocalRegular(root, Root(), linuxOpenat2)
				if err != nil {
					t.Fatal(err)
				}
				if !ok {
					t.Skip("OPENAT2_REGULAR unavailable")
				}
			}
			for _, tc := range []localStreamCase{
				{"offsets", OpenOptions{}, nil},
				{"append", OpenOptions{Write: true, Append: true, RegularOnly: true}, nil},
				{"truncate", truncate, nil},
				{"denied", truncate, ErrPermission},
				{"link", truncate, ErrSymlink},
				{"directory", OpenOptions{Read: true, Coherent: true}, ErrIsDir},
				{"fifo-reader", OpenOptions{Read: true, RegularOnly: true}, ErrNotSupported},
				{"fifo-writer", OpenOptions{Write: true, Truncate: true}, ErrNotSupported},
				{"fifo-both", OpenOptions{Read: true, Write: true, Truncate: true}, ErrNotSupported},
			} {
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
	case tc.name == "offsets":
		other, _ := tc.acquire(t, host, route, replace)
		for _, reader := range []*os.File{f, other} {
			data, err := io.ReadAll(reader)
			must(err)
			must(reader.Close())
			if string(data) != "original" {
				t.Fatal(string(data))
			}
		}
	default:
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
	}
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
			if code, _ := Classify(localReopenError(MustPath("/file"), err)); code == ErrNotSupported {
				automatic = "name"
			}
		}
		if f != nil {
			held = append(held, f)
			stream = f
		}
		return f, err
	}
	f, err := openLocalStream(context.Background(), root, MustPath("/file"), tc.opts, open, reopen)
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
		expectLinuxFailure(t, err, tc.want, nil, EffectNone)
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
	if flags&unix.O_NONBLOCK != 0 || (flags&unix.O_APPEND != 0) != tc.opts.Append {
		t.Fatalf("returned flags %#x", flags)
	}

	return f, selected
}
