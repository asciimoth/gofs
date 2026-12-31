//go:build linux || (darwin && !ios)

package native_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"golang.org/x/sys/unix"

	"github.com/asciimoth/gofs"
	"github.com/asciimoth/gofs/internal/testfs"
	"github.com/asciimoth/gofs/native"
)

func ExampleOpenLocalFromFile() {
	dir, err := os.Open(".")
	if err != nil {
		panic(err)
	}
	view, err := native.OpenLocalFromFile(dir, native.LocalOptions{})
	if err != nil {
		panic(errors.Join(err, dir.Close()))
	}
	if err := dir.Close(); err != nil {
		panic(errors.Join(err, view.Close()))
	}
	info, err := view.Lstat(context.Background(), gofs.Root())
	if err := errors.Join(err, view.Close()); err != nil {
		panic(err)
	}
	fmt.Println(info.IsDir())
	// Output: true
}

// Exercise the full local contract after the caller's handle is gone.
// The supplied directory is reachable through a symlink, which OpenLocal
// would reject if construction tried to bind the file's name.
func TestOpenLocalFromFileConformance(t *testing.T) {
	gofs.RunConformance(t, localProfile(), func(t *testing.T) gofs.FS {
		host := t.TempDir()
		if err := os.Mkdir(host+"/tree", 0700); err != nil {
			t.Fatal(err)
		}
		seedLocalFixture(t, host+"/tree")
		if err := os.Symlink("tree", host+"/alias"); err != nil {
			t.Fatal(err)
		}
		dir, err := os.OpenFile(host+"/alias", borrowDirectoryFlags|unix.O_DIRECTORY, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer localClose(t, dir)
		v, err := native.OpenLocalFromFile(dir, native.LocalOptions{})
		if err != nil {
			t.Fatal(err)
		}
		return v
	})
}

func checkOriginalFile(t *testing.T, v gofs.FS) {
	t.Helper()
	f, err := v.Open(ctx, testfs.FilePath, gofs.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(f)
	localClose(t, f)
	if err != nil || string(data) != "original" {
		t.Fatalf("bound file = %q, %v", data, err)
	}
}

func TestOpenLocalFromFile(t *testing.T) {
	for _, flags := range borrowTestModes() {
		for _, callerFirst := range []bool{true, false} {
			t.Run(fmt.Sprintf("flags=%#x/callerFirst=%t", flags, callerFirst), func(t *testing.T) {
				host := t.TempDir()
				seed := func(path, data string) {
					if err := os.Mkdir(path, 0700); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(path+"/file", []byte(data), 0600); err != nil {
						t.Fatal(err)
					}
				}
				seed(host+"/dir", "original")
				dir, err := os.OpenFile(host+"/dir", flags|unix.O_DIRECTORY, 0)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.Rename(host+"/dir", host+"/moved"); err != nil {
					t.Fatal(err)
				}
				seed(host+"/dir", "replacement")
				// Exercise acquisition at EOF as well as at position zero.
				if flags == unix.O_RDONLY && callerFirst {
					if names, err := dir.Readdirnames(-1); err != nil || len(names) != 1 {
						t.Fatal(names, err)
					}
				}
				v, err := native.OpenLocalFromFile(dir, native.LocalOptions{})
				if err != nil {
					t.Fatal(err)
				}
				checkOriginalFile(t, v)
				if err := os.Rename(host+"/moved", host+"/away"); err != nil {
					t.Fatal(err)
				}
				seed(host+"/moved", "second replacement")
				if callerFirst {
					if flags == unix.O_RDONLY {
						if names, err := dir.Readdirnames(1); err != io.EOF || len(names) != 0 {
							t.Fatal(names, err)
						}
					}
					localClose(t, dir)
				}
				checkOriginalFile(t, v)
				// Open both before reading. Rewinding a shared directory
				// description at each OpenDir would pass sequential scans.
				var cursors [2]gofs.Dir
				for i := range cursors {
					cursors[i], err = v.OpenDir(ctx, gofs.Root())
					if err != nil {
						t.Fatal(err)
					}
				}
				for _, d := range cursors {
					entries, err := d.ReadDir(ctx, 1)
					localClose(t, d)
					if err != nil || len(entries) != 1 || entries[0].Name.String() != "file" {
						t.Fatal(entries, err)
					}
				}
				localClose(t, v)
				if !callerFirst {
					if flags == unix.O_RDONLY {
						names, err := dir.Readdirnames(-1)
						if err != nil || len(names) != 1 || names[0] != "file" {
							t.Fatal(names, err)
						}
					} else if _, err := dir.Stat(); err != nil {
						t.Fatal(err)
					}
					localClose(t, dir)
				}
			})
		}
	}
}

func TestOpenLocalFromFileInvalid(t *testing.T) {
	check := func(dir *os.File, want error) {
		t.Helper()
		v, err := native.OpenLocalFromFile(dir, native.LocalOptions{})
		if v != nil {
			t.Fatalf("unexpected view %v", v)
		}
		requireLocalError(t, err, want)
	}
	check(nil, gofs.ErrInvalidOptions)
	check(&os.File{}, gofs.ErrInvalidOptions)
	host := t.TempDir()
	dir, err := os.Open(host)
	if err != nil {
		t.Fatal(err)
	}
	localClose(t, dir)
	check(dir, gofs.ErrClosed)
	if err := os.WriteFile(host+"/file", []byte("live"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(".", host+"/link"); err != nil {
		t.Fatal(err)
	}
	for name, flags := range map[string]int{"file": unix.O_RDONLY, "link": borrowLinkFlags} {
		f, err := os.OpenFile(host+"/"+name, flags, 0)
		if err != nil {
			t.Fatal(err)
		}
		check(f, gofs.ErrNotDir)
		if _, err := f.Stat(); err != nil {
			t.Fatal(err)
		}
		if name == "file" {
			if data, err := io.ReadAll(f); err != nil || string(data) != "live" {
				t.Fatal(string(data), err)
			}
		}
		localClose(t, f)
		check(f, gofs.ErrClosed)
	}
}

func TestOpenLocalFromFileCloseRace(t *testing.T) {
	original, other := t.TempDir(), t.TempDir()
	if err := os.WriteFile(original+"/file", []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	for range 100 {
		dir, err := os.Open(original)
		if err != nil {
			t.Fatal(err)
		}
		start := make(chan struct{})
		acquired := make(chan struct{})
		done := make(chan struct{})
		go func() {
			defer close(done)
			<-start
			if err := dir.Close(); err != nil {
				t.Error(err)
			}
			replacement, err := os.Open(other)
			if err != nil {
				t.Error(err)
				return
			}
			// Keep a potentially recycled descriptor live through acquisition.
			<-acquired
			if err := replacement.Close(); err != nil {
				t.Error(err)
			}
		}()
		start <- struct{}{}
		v, err := native.OpenLocalFromFile(dir, native.LocalOptions{})
		close(acquired)
		<-done
		if err != nil {
			if v != nil {
				t.Fatal("view published on error")
			}
			requireLocalError(t, err, gofs.ErrClosed)
			continue
		}
		checkOriginalFile(t, v)
		localClose(t, v)
	}
}

func TestOpenLocalFromFileSearchPermission(t *testing.T) {
	host := t.TempDir()
	if err := os.WriteFile(host+"/file", []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	dir, err := os.Open(host)
	if err != nil {
		t.Fatal(err)
	}
	defer localClose(t, dir)
	testfs.CheckMutation(t, dir.Chmod(0400), nil)
	defer os.Chmod(host, 0700)
	if _, err := os.Lstat(host + "/file"); err == nil {
		t.Skip("current credentials can still search the directory")
	} else if !errors.Is(err, unix.EACCES) {
		t.Fatal(err)
	}
	checkDenied := func() {
		t.Helper()
		v, err := native.OpenLocalFromFile(dir, native.LocalOptions{})
		if v != nil {
			localClose(t, v)
			t.Fatal("denied binding returned a view")
		}
		requireLocalError(t, err, gofs.ErrPermission)
		var op *gofs.OpError
		if !errors.As(err, &op) || op.Op != "OpenLocalFromFile" ||
			op.Path != gofs.Root() || op.Stage != borrowSearchStage || !errors.Is(err, unix.EACCES) {
			t.Fatalf("denied binding = %v", err)
		}
	}
	checkDenied()

	// The failed probe must leave the caller's file open and at the
	// beginning of the directory.
	if names, err := dir.Readdirnames(-1); err != nil || len(names) != 1 || names[0] != "file" {
		t.Fatal(names, err)
	}

	testfs.CheckMutation(t, dir.Chmod(0100), nil)
	needsRead := borrowNeedsRead(t, dir)
	if needsRead {
		checkDenied()
		testfs.CheckMutation(t, dir.Chmod(0500), nil)
	}
	v, err := native.OpenLocalFromFile(dir, native.LocalOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer localClose(t, v)
	if needsRead {
		testfs.CheckMutation(t, dir.Chmod(0100), nil)
	}

	// With only search permission the view can look up a known name
	// but must acquire its own read access for a directory cursor.
	checkOriginalFile(t, v)
	d, err := v.OpenDir(ctx, gofs.Root())
	if d != nil {
		localClose(t, d)
		t.Fatal("view inherited the caller's read access")
	}
	requireLocalError(t, err, gofs.ErrPermission)
	testfs.CheckMutation(t, dir.Chmod(0700), nil)
	d, err = v.OpenDir(ctx, gofs.Root())
	if err != nil {
		t.Fatal(err)
	}
	defer localClose(t, d)
	if entries, err := d.ReadDir(ctx, 1); err != nil || len(entries) != 1 || entries[0].Name.String() != "file" {
		t.Fatal(entries, err)
	}
}

// Probe independently of OpenLocalFromFile. Only EINVAL permits the
// Darwin backend to retry with a readable directory descriptor.
func borrowNeedsRead(t *testing.T, dir *os.File) bool {
	t.Helper()
	if runtime.GOOS != "darwin" {
		return false
	}
	const search = 0x40000000 | unix.O_DIRECTORY // Darwin O_SEARCH
	fd, err := unix.Openat(int(dir.Fd()), ".", search|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err == unix.EINVAL {
		return true
	}
	testfs.CheckMutation(t, err, nil)
	testfs.CheckMutation(t, unix.Close(fd), nil)
	return false
}

type borrowedState struct {
	flags  int
	offset int64
}

// Fd can switch a Go-managed pipe to blocking mode. File.Seek discards
// any buffered directory entries. Inspect both through Control instead.
func inspectBorrowed(t *testing.T, f *os.File) borrowedState {
	t.Helper()
	conn, err := f.SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	var state borrowedState
	var syscallErr error
	if err := conn.Control(func(fd uintptr) {
		state.flags, syscallErr = unix.FcntlInt(fd, unix.F_GETFL, 0)
		// Linux reports O_DIRECTORY and supports seeking ordinary
		// directory descriptors. Darwin exposes the cursor via libc.
		if syscallErr != nil || runtime.GOOS != "linux" {
			return
		}
		if state.flags&(unix.O_DIRECTORY|borrowDirectoryFlags) == unix.O_DIRECTORY {
			state.offset, syscallErr = unix.Seek(int(fd), 0, io.SeekCurrent)
		}
	}); err != nil || syscallErr != nil {
		t.Fatal(err, syscallErr)
	}
	return state
}

func (before borrowedState) check(t *testing.T, f *os.File) {
	t.Helper()
	if after := inspectBorrowed(t, f); after != before {
		t.Fatalf("borrowed file changed from %+v to %+v", before, after)
	}
}

func TestOpenLocalFromFileResumesListing(t *testing.T) {
	checkBorrowedListing(t, t.TempDir(), []string{"a", "b"}, 1, false)
}

func FuzzOpenLocalFromFile(f *testing.F) {
	f.Add("file", byte(2), byte(1), false)
	f.Add("é", byte(5), byte(3), true)
	f.Add("\u05fa", byte(3), byte(1), false)
	f.Add("\xff\n", byte(3), byte(0), true)
	f.Add(strings.Repeat("x", 250), byte(40), byte(31), false)
	f.Add("", byte(0), byte(0), false)
	f.Fuzz(func(t *testing.T, suffix string, count, position byte, alternate bool) {
		// Number the entries so arbitrary suffixes cannot alias another
		// entry. Long names can span several native directory batches.
		if len(suffix) > 250 || strings.ContainsAny(suffix, "/\x00") {
			return
		}
		if !localProfile().ByteNames && !utf8.ValidString(suffix) {
			return
		}
		want := make([]string, count%41)
		for i := range want {
			want[i] = fmt.Sprintf("%02d-%s", i, suffix)
		}
		checkBorrowedListing(t, t.TempDir(), want, int(position)%(len(want)+1), alternate)
	})
}

func checkBorrowedListing(t *testing.T, host string, want []string, position int, alternate bool) {
	t.Helper()
	for i, name := range want {
		err := os.WriteFile(host+"/"+name, nil, 0600)
		// APFS can reject valid UTF-8, including U+05FA. Keep the
		// numbered entries and cursor position even without the suffix.
		if runtime.GOOS == "darwin" && errors.Is(err, unix.EILSEQ) {
			want[i] = fmt.Sprintf("%02d-", i)
			err = os.WriteFile(host+"/"+want[i], nil, 0600)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	// macOS has no O_PATH. Exercise ordinary and nonblocking
	// descriptors there, and include O_PATH on Linux.
	flags := unix.O_NONBLOCK
	if alternate {
		flags = borrowDirectoryFlags
	}
	readable := flags == unix.O_RDONLY || flags == unix.O_NONBLOCK
	dir, err := os.OpenFile(host, flags|unix.O_DIRECTORY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer localClose(t, dir)
	var first []string
	if readable && position > 0 {
		first, err = dir.Readdirnames(position)
		if err != nil || len(first) != position {
			t.Fatal(first, err)
		}
	}
	before := inspectBorrowed(t, dir)
	if runtime.GOOS == "linux" {
		flags |= unix.O_DIRECTORY
	}
	if before.flags&flags != flags {
		t.Fatalf("directory opened with flags %#x, want %#x", before.flags, flags)
	}
	v, err := native.OpenLocalFromFile(dir, native.LocalOptions{})
	if err != nil {
		t.Fatal(err)
	}
	before.check(t, dir)
	cursor, err := v.OpenDir(ctx, gofs.Root())
	localClose(t, v)
	if err != nil {
		t.Fatal(err)
	}
	entries, err := cursor.ReadDir(ctx, -1)
	localClose(t, cursor)
	if err != nil || len(entries) != len(want) {
		t.Fatal(entries, err)
	}
	before.check(t, dir)
	// Neither listing has a specified order. Both must see each name once.
	view := make([]string, len(entries))
	for i, entry := range entries {
		view[i] = entry.Name.String()
	}
	slices.Sort(view)
	if !slices.Equal(view, want) {
		t.Fatalf("view saw %q, want %q", view, want)
	}
	if readable {
		rest, err := dir.Readdirnames(-1)
		if err != nil {
			t.Fatal(err)
		}
		caller := append(first, rest...)
		slices.Sort(caller)
		if !slices.Equal(caller, want) {
			t.Fatalf("caller saw %q, want %q", caller, want)
		}
	}
}

func TestOpenLocalFromFilePreservesPipeFlags(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer localClose(t, r)
	defer localClose(t, w)
	before := inspectBorrowed(t, r)
	v, err := native.OpenLocalFromFile(r, native.LocalOptions{})
	if v != nil {
		t.Fatal("accepted a pipe")
	}
	requireLocalError(t, err, gofs.ErrNotDir)
	before.check(t, r)
}
