package native_test

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/asciimoth/gofs"
	"github.com/asciimoth/gofs/internal/testfs"
	nativefs "github.com/asciimoth/gofs/native"
)

func windowsView(t testing.TB, dir string) gofs.FS {
	t.Helper()
	v, err := nativefs.OpenLocal(dir, nativefs.LocalOptions{})
	if err != nil {
		t.Fatalf("OpenLocal(%q): %v", dir, err)
	}
	t.Cleanup(func() {
		if err := v.Close(); err != nil && err != gofs.ErrClosed {
			t.Error(err)
		}
	})
	return v
}

func windowsResult(t testing.TB, err, want error) {
	t.Helper()
	if want == nil && err != nil || want != nil && !windowsRefused(err, want) {
		code, effect := gofs.Classify(err)
		t.Fatalf("got %v (code %v, effect %v), want %v", err, code, effect, want)
	}
}

// A nested cause can match even when cleanup failed or effects are unknown.
func windowsRefused(err error, want error) bool {
	code, effect := gofs.Classify(err)
	return code == want && effect == gofs.EffectNone && errors.Is(err, want)
}

func windowsRead(t *testing.T, v gofs.FS, name, want string) {
	t.Helper()
	f, err := v.Open(context.Background(), gofs.MustPath(name), gofs.OpenOptions{})
	windowsResult(t, err, nil)
	got, err := io.ReadAll(f)
	windowsResult(t, f.Close(), nil)
	if err != nil || string(got) != want {
		t.Fatalf("%q: %q, %v, want %q", name, got, err, want)
	}
}

func windowsOnWine() bool {
	return windows.NewLazySystemDLL("ntdll.dll").NewProc("wine_get_version").Find() == nil
}

func windowsProfile(t testing.TB) gofs.ConformanceProfile {
	ctx := context.Background()
	wine := windowsOnWine()
	profile := gofs.ConformanceProfile{
		Writable: true, Exclusive: true, Truncate: true, Append: !wine,
		KnownSize: true, Size: true, Resize: true, Mkdir: true, Remove: true, Rename: true,
		SetModTime: true, LinkSetModTime: true, NoDirectoryReplace: true, NoExplicitMode: true, RelativeLinksOnly: true,
		Scenarios: gofs.ConformanceScenarios{Git: true, Database: true, Rsync: true},
	}
	// Elevated tokens can default to a group owner. Creation privilege
	// for a reparse point also varies independently of ordinary writes.
	host := t.TempDir()
	probe := windowsView(t, host)
	profile.NoOpenRemove = nativefs.WindowsLegacyUnlinkRename(probe)
	// Modern native NTFS supports replacing a ref while its old reader is open.
	profile.NoOpenReplace = wine || profile.NoOpenRemove
	err := probe.Mkdir(ctx, gofs.MustPath("/private"), gofs.CreateSecurity{Access: gofs.OwnerOnly})
	if windowsRefused(err, gofs.ErrNotSupported) {
		profile.NoOwnerOnly = true
	} else {
		windowsResult(t, err, nil)
	}
	err = probe.CreateSymlink(ctx, gofs.MustPath("/test"), gofs.NewLinkTarget("relative"), gofs.SymlinkOptions{})
	switch {
	case err == nil:
		profile.CreateSymlink = true
	case windowsRefused(err, gofs.ErrPermission):
		profile.SymlinkPermissionDenied = true
	case windowsRefused(err, gofs.ErrNotSupported):
	default:
		t.Fatal(err)
	}
	if err := os.Symlink("missing", filepath.Join(host, "native")); err == nil {
		_, err = os.Lstat(filepath.Join(host, "native"))
		profile.Symlinks = err == nil
	}
	return profile
}

func seedWindows(t *testing.T, host string, links bool) {
	for _, d := range []string{"dir", "empty"} {
		windowsResult(t, os.Mkdir(filepath.Join(host, d), 0700), nil)
	}
	windowsResult(t, os.WriteFile(filepath.Join(host, "file"), []byte("abcde"), 0600), nil)
	windowsResult(t, os.WriteFile(filepath.Join(host, "dir", "inner"), []byte("inside"), 0600), nil)
	if links {
		// Use two native file links so replacement is between like
		// kinds. A separate case covers a native directory link.
		for name, target := range map[string]string{"link": "dir", "dangling": "missing"} {
			path, _ := windows.UTF16PtrFromString(filepath.Join(host, name))
			text, _ := windows.UTF16PtrFromString(target)
			const allowUnprivilegedCreate = 2
			err := windows.CreateSymbolicLink(path, text, allowUnprivilegedCreate)
			if err == windows.ERROR_INVALID_PARAMETER {
				// Older Windows 10 builds require the original flags.
				err = windows.CreateSymbolicLink(path, text, 0)
			}
			windowsResult(t, err, nil)
		}
	}
}

func TestLocalConformance(t *testing.T) {
	profile := windowsProfile(t)
	t.Logf("Windows profile %+v", profile)
	gofs.RunConformance(t, profile, func(t *testing.T) gofs.FS {
		host := t.TempDir()
		seedWindows(t, host, profile.Symlinks)
		v, err := nativefs.OpenLocal(host, nativefs.LocalOptions{})
		windowsResult(t, err, nil)
		return v
	})
}

func TestWindowsBinding(t *testing.T) {
	ctx := context.Background()
	host := t.TempDir()
	base := filepath.Join(host, "data")
	windowsResult(t, os.Mkdir(base, 0700), nil)
	windowsResult(t, os.WriteFile(filepath.Join(base, "marker"), []byte("old"), 0600), nil)
	v := windowsView(t, host+`\`)
	child, err := v.Sub(ctx, gofs.MustPath("/data"))
	windowsResult(t, err, nil)
	defer child.Close()
	before, err := v.Lstat(ctx, gofs.MustPath("/data"))
	windowsResult(t, err, nil)
	peer, err := v.Sub(ctx, gofs.Root())
	windowsResult(t, err, nil)
	defer peer.Close()
	windowsResult(t, v.Close(), nil)
	root, err := child.Lstat(ctx, gofs.Root())
	windowsResult(t, err, nil)
	if root.Owner != before.Owner || root.Group != before.Group {
		t.Fatalf("principals changed after Sub: %+v -> %+v", before, root)
	}
	windowsRead(t, child, "/marker", "old")
	windowsRead(t, peer, "/data/marker", "old")
	if err := os.Rename(base, filepath.Join(host, "moved")); err != nil {
		t.Logf("host refused directory move: %v", err)
		return
	}
	windowsResult(t, os.Mkdir(base, 0700), nil)
	windowsResult(t, os.WriteFile(filepath.Join(base, "marker"), []byte("new"), 0600), nil)
	windowsRead(t, child, "/marker", "old")
	windowsRead(t, peer, "/data/marker", "new")
}

func TestWindowsDirectoryRefill(t *testing.T) {
	ctx := context.Background()
	host := t.TempDir()
	// Each native record needs at least 64 header bytes and 96 name
	// bytes. No single query can hold all these entries.
	const count = 512
	names := make(map[string]bool, count)
	for i := range count {
		name := fmt.Sprintf("%048d", i)
		names[name] = true
		windowsResult(t, os.WriteFile(filepath.Join(host, name), nil, 0600), nil)
	}
	v := windowsView(t, host)
	d, err := v.OpenDir(ctx, gofs.Root())
	windowsResult(t, err, nil)
	other, err := v.OpenDir(ctx, gofs.Root())
	windowsResult(t, err, nil)
	windowsResult(t, v.Close(), nil)
	first, err := d.ReadDir(ctx, 1)
	windowsResult(t, err, nil)
	if len(first) != 1 {
		t.Fatalf("first read returned %d entries", len(first))
	}
	check := func(entries []gofs.Entry) {
		t.Helper()
		seen := make(map[string]bool, count)
		for _, e := range entries {
			name := e.Name.String()
			if !names[name] || seen[name] || !e.Info.IsRegular() {
				t.Fatalf("unexpected or repeated entry: %+v", e)
			}
			seen[name] = true
		}
		if len(seen) != count {
			t.Fatalf("got %d distinct entries, want %d", len(seen), count)
		}
	}
	all, err := other.ReadDir(ctx, 0)
	windowsResult(t, err, nil)
	windowsResult(t, other.Close(), nil)
	check(all)
	var rest []gofs.Entry
	for {
		batch, err := d.ReadDir(ctx, math.MaxInt)
		if err == io.EOF && len(batch) == 0 {
			break
		}
		if err != nil || len(batch) == 0 || len(batch) >= count-len(rest) {
			t.Fatalf("after %d entries, got %d, %v", len(rest)+1, len(batch), err)
		}
		rest = append(rest, batch...)
	}
	windowsResult(t, d.Close(), nil)
	check(append(rest, first...))
}

func TestWindowsNamesAndPolicy(t *testing.T) {
	ctx := context.Background()
	host := t.TempDir()
	v := windowsView(t, host)
	for _, name := range []string{"x:y", "a\\b", "x.", "x ", "NUL.txt", "COM¹.log", "\xff"} {
		f, err := v.Open(ctx, gofs.MustPath("/"+name), gofs.OpenOptions{Create: true})
		if f != nil {
			t.Fatal("invalid create succeeded")
		}
		windowsResult(t, err, gofs.ErrInvalidName)
	}
	d, err := v.OpenDir(ctx, gofs.Root())
	windowsResult(t, err, nil)
	entries, err := d.ReadDir(ctx, 0)
	windowsResult(t, err, nil)
	windowsResult(t, d.Close(), nil)
	if len(entries) != 0 {
		t.Fatal(entries)
	}
	name := gofs.MustPath("/😀�")
	opts := gofs.OpenOptions{Create: true, Security: gofs.CreateSecurity{Perm: gofs.WithMode(0)}}
	_, err = v.Open(ctx, name, opts)
	windowsResult(t, err, gofs.ErrNotSupported)
	_, err = v.Lstat(ctx, name)
	windowsResult(t, err, gofs.ErrNotExist)
	windowsResult(t, os.WriteFile(filepath.Join(host, "😀�"), []byte("data"), 0600), nil)
	f, err := v.Open(ctx, name, opts)
	windowsResult(t, err, nil)
	windowsResult(t, f.Close(), nil)
	windowsRead(t, v, name.String(), "data")
	_, err = v.Lstat(ctx, gofs.MustPath("/"+strings.Repeat("a", 256)))
	windowsResult(t, err, gofs.ErrNameTooLong)
}

func TestWindowsOccupiedCreationPolicy(t *testing.T) {
	ctx := context.Background()
	host := t.TempDir()
	v := windowsView(t, host)
	windowsResult(t, os.WriteFile(filepath.Join(host, "file"), []byte("keep"), 0600), nil)
	windowsResult(t, os.Mkdir(filepath.Join(host, "dir"), 0700), nil)
	id := gofs.WithPrincipal(gofs.PrincipalID{Authority: "foreign", Scheme: "user", ID: "1"})
	for _, policy := range []gofs.CreateSecurity{{Owner: id}, {Group: id}, {Perm: gofs.WithMode(0)}} {
		for _, name := range []string{"/file", "/dir"} {
			p := gofs.MustPath(name)
			f, err := v.Open(ctx, p, gofs.OpenOptions{Create: true, Exclusive: true, Security: policy})
			if f != nil {
				f.Close()
				t.Fatalf("exclusive create returned a handle for %v", p)
			}
			windowsResult(t, err, gofs.ErrExist)
			windowsResult(t, v.Mkdir(ctx, p, policy), gofs.ErrExist)
		}
	}
	windowsRead(t, v, "/file", "keep")
	entries, err := os.ReadDir(filepath.Join(host, "dir"))
	if err != nil || len(entries) != 0 {
		t.Fatalf("directory changed: %v, %v", entries, err)
	}
}

func TestWindowsVirtualRoot(t *testing.T) {
	host := absoluteTempDir(t)
	ctx := context.Background()
	windowsResult(t, os.WriteFile(filepath.Join(host, "marker"), []byte("root"), 0600), nil)
	drive := "/disk" + strings.ToUpper(host[:1])
	inside := filepath.ToSlash(host[2:]) + "/marker"
	marker, err := nativefs.FromHostPath(host + `\missing\..\marker`)
	windowsResult(t, err, nil)
	if marker.String() != drive+inside {
		t.Fatalf("marker = %q, want %q", marker, drive+inside)
	}
	// Check the reverse conversion against the actual file on this drive.
	native, err := nativefs.ToHostPath(marker)
	windowsResult(t, err, nil)
	if got, err := os.ReadFile(native); err != nil || string(got) != "root" {
		t.Fatalf("reading %q after round trip = %q, %v", native, got, err)
	}
	explicit := windowsView(t, host[:3])
	info, err := explicit.Lstat(ctx, gofs.Root())
	windowsResult(t, err, nil)
	if !info.IsDir() || !info.MountProtected {
		t.Fatalf("explicit drive root: %+v", info)
	}
	windowsRead(t, explicit, inside, "root")
	for _, name := range []string{"", "/"} {
		v := windowsView(t, name)
		info, err := v.Lstat(ctx, gofs.Root())
		windowsResult(t, err, nil)
		if info != (gofs.Info{Kind: gofs.KindDirectory}) {
			t.Fatal(info)
		}
		windowsRead(t, v, marker.String(), "root")
		sub, err := v.Sub(ctx, gofs.MustPath(drive))
		windowsResult(t, err, nil)
		nested, err := v.Sub(ctx, marker.Parent())
		windowsResult(t, err, nil)
		windowsResult(t, v.Close(), nil)
		windowsRead(t, sub, inside, "root")
		windowsResult(t, sub.Close(), nil)
		info, err = nested.Lstat(ctx, gofs.Root())
		windowsResult(t, err, nil)
		if !info.IsDir() || info.MountProtected {
			t.Fatalf("ordinary directory inherited drive protection: %+v", info)
		}
		windowsRead(t, nested, "/marker", "root")
		windowsResult(t, nested.Close(), nil)
	}
	for name, want := range map[string]error{
		`\\host\share`:                 gofs.ErrNotSupported,
		`C:work`:                       gofs.ErrInvalidPath,
		`\\?\C:\`:                      gofs.ErrInvalidPath,
		filepath.Join(host, "marker"):  gofs.ErrNotDir,
		filepath.Join(host, "missing"): gofs.ErrNotExist,
	} {
		v, err := nativefs.OpenLocal(name, nativefs.LocalOptions{})
		if v != nil {
			t.Fatalf("bound %q", name)
		}
		windowsResult(t, err, want)
	}
}

func TestWindowsShortAlias(t *testing.T) {
	ctx := context.Background()
	host := t.TempDir()
	const long = "quarterly report.txt"
	file := filepath.Join(host, long)
	windowsResult(t, os.WriteFile(file, []byte("keep"), 0600), nil)
	path, err := windows.UTF16PtrFromString(file)
	windowsResult(t, err, nil)
	buf := make([]uint16, 32768)
	n, err := windows.GetShortPathName(path, &buf[0], uint32(len(buf)))
	windowsResult(t, err, nil)
	if n == 0 || n >= uint32(len(buf)) {
		t.Fatalf("unexpected short path length %d", n)
	}
	short := filepath.Base(windows.UTF16ToString(buf[:n]))
	if strings.EqualFold(short, long) {
		t.Skip("no short name assigned by this volume")
	}
	v := windowsView(t, host)
	from, alias := gofs.MustPath("/"+long), gofs.MustPath("/"+short)
	windowsRead(t, v, alias.String(), "keep")
	windowsResult(t, v.Rename(ctx, from, alias, gofs.RenameOptions{}), gofs.ErrExist)
	windowsResult(t, v.Rename(ctx, from, alias, gofs.RenameOptions{Replace: true}), nil)
	windowsRead(t, v, from.String(), "keep")
	d, err := v.OpenDir(ctx, gofs.Root())
	windowsResult(t, err, nil)
	entries, err := d.ReadDir(ctx, 0)
	windowsResult(t, d.Close(), nil)
	if err != nil || len(entries) != 1 || entries[0].Name.String() != long {
		t.Fatalf("short alias changed listing: %v, %v", entries, err)
	}
}

func TestWindowsExclusiveCaseAliases(t *testing.T) {
	t.Run("sequential", func(t *testing.T) { checkWindowsCaseAliases(t, false) })
	t.Run("concurrent", func(t *testing.T) {
		if windowsOnWine() {
			t.Skip("Wine permits simultaneous exclusive creates under two case spellings")
		}
		checkWindowsCaseAliases(t, true)
	})
}

func checkWindowsCaseAliases(t *testing.T, concurrent bool) {
	ctx := context.Background()
	host := t.TempDir()
	v := windowsView(t, host)
	// Determine the directory's case policy independently of the adapter.
	windowsResult(t, os.WriteFile(filepath.Join(host, "probe"), nil, 0600), nil)
	_, err := os.Stat(filepath.Join(host, "PROBE"))
	want := 1
	if os.IsNotExist(err) {
		want = 2
	} else {
		windowsResult(t, err, nil)
	}
	windowsResult(t, os.Remove(filepath.Join(host, "probe")), nil)

	names := [...]string{"Report", "REPORT"}
	var results [len(names)]struct {
		f   gofs.File
		err error
	}
	create := func(i int) {
		p := gofs.MustPath("/" + names[i])
		results[i].f, results[i].err = v.Open(ctx, p, gofs.OpenOptions{Create: true, Exclusive: true})
	}
	if concurrent {
		start, done := make(chan struct{}), make(chan struct{})
		go func() {
			<-start
			create(0)
			close(done)
		}()
		close(start)
		create(1)
		<-done
	} else {
		create(0)
		create(1)
	}
	created := make(map[string]bool)
	for i, r := range results {
		if r.f == nil {
			windowsResult(t, r.err, gofs.ErrExist)
			continue
		}
		windowsResult(t, r.f.Close(), nil)
		windowsResult(t, r.err, nil)
		created[names[i]] = true
	}
	entries, err := os.ReadDir(host)
	windowsResult(t, err, nil)
	if len(created) != want || len(entries) != want {
		t.Fatalf("want %d winners, got %v, entries %v", want, created, entries)
	}
	for _, entry := range entries {
		if !created[entry.Name()] {
			t.Fatalf("stored %q, winners %v", entry.Name(), created)
		}
	}
}

func windowsRemoveWhileOpen(t *testing.T, v gofs.FS, p gofs.Path) {
	t.Helper()
	err := v.Remove(context.Background(), p)
	if nativefs.WindowsLegacyUnlinkRename(v) {
		if code, effect := gofs.Classify(err); code != nil || effect != gofs.EffectNone || !errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
			t.Fatalf("remove with open file: %v (%v, %v)", err, code, effect)
		}
		return
	}
	windowsResult(t, err, nil)
}

func TestWindowsAliasedSourceAndSharing(t *testing.T) {
	ctx := context.Background()
	host := t.TempDir()
	v := windowsView(t, host)
	file := filepath.Join(host, "name")
	windowsResult(t, os.WriteFile(file, []byte("old"), 0600), nil)
	windowsResult(t, os.Link(file, filepath.Join(host, "other")), nil)
	name := gofs.MustPath("/name")
	for _, alias := range []string{"/other", "/NAME"} {
		_, err := os.Stat(filepath.Join(host, alias[1:]))
		if alias == "/NAME" && os.IsNotExist(err) {
			continue // case-sensitive directory
		}
		windowsResult(t, err, nil)
		p := gofs.MustPath(alias)
		windowsResult(t, v.Rename(ctx, name, p, gofs.RenameOptions{}), gofs.ErrExist)
		windowsResult(t, v.Rename(ctx, name, p, gofs.RenameOptions{Replace: true}), nil)
		windowsRead(t, v, alias, "old")
	}
	// An alias lookup alone cannot detect a case-only rename.
	entries, err := os.ReadDir(host)
	windowsResult(t, err, nil)
	if len(entries) != 2 || entries[0].Name() != "name" || entries[1].Name() != "other" {
		t.Fatalf("alias rename changed the original spellings: %v", entries)
	}
	native, _ := windows.UTF16PtrFromString(file)
	h, err := windows.CreateFile(native, windows.GENERIC_READ, windows.FILE_SHARE_READ, nil, windows.OPEN_EXISTING, 0, 0)
	windowsResult(t, err, nil)
	_, openErr := v.Open(ctx, name, gofs.OpenOptions{Write: true, Truncate: true})
	removeErr := v.Remove(ctx, name)
	renameErr := v.Rename(ctx, name, gofs.MustPath("/new"), gofs.RenameOptions{})
	windowsResult(t, windows.CloseHandle(h), nil)
	for _, err := range []error{openErr, removeErr, renameErr} {
		if code, effect := gofs.Classify(err); code != nil || effect != gofs.EffectNone || !errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
			t.Fatalf("sharing refusal: %v (%v, %v)", err, code, effect)
		}
	}
	reader, err := v.Open(ctx, name, gofs.OpenOptions{})
	windowsResult(t, err, nil)
	windowsRemoveWhileOpen(t, v, name)
	if nativefs.WindowsLegacyUnlinkRename(v) {
		windowsResult(t, reader.Close(), nil)
		windowsRead(t, v, "/name", "old")
		windowsResult(t, v.Remove(ctx, name), nil)
		return
	}
	defer reader.Close()
	windowsResult(t, os.WriteFile(file, []byte("new"), 0600), nil)
	windowsRead(t, v, "/other", "old")
	windowsRead(t, v, "/name", "new")
	b, err := io.ReadAll(reader)
	if err != nil || string(b) != "old" {
		t.Fatalf("old handle: %q %v", b, err)
	}
}

func TestWindowsDirectoryLink(t *testing.T) {
	ctx := context.Background()
	host := t.TempDir()
	v := windowsView(t, host)
	target := gofs.NewLinkTarget("./outside/../missing/")
	path := gofs.MustPath("/directory-link")
	err := v.CreateSymlink(ctx, path, target, gofs.SymlinkOptions{Directory: true})
	if windowsRefused(err, gofs.ErrPermission) || windowsRefused(err, gofs.ErrNotSupported) {
		entries, readErr := os.ReadDir(host)
		if readErr != nil || len(entries) != 0 {
			t.Fatalf("leaked staging: %v, %v", entries, readErr)
		}
		t.Logf("native creation refused: %v", err)
		return
	}
	windowsResult(t, err, nil)
	link := filepath.Join(host, "directory-link")
	native, _ := windows.UTF16PtrFromString(link)
	attrs, err := windows.GetFileAttributes(native)
	windowsResult(t, err, nil)
	if attrs&windows.FILE_ATTRIBUTE_DIRECTORY == 0 || attrs&windows.FILE_ATTRIBUTE_REPARSE_POINT == 0 {
		t.Fatalf("directory symlink attributes: %#x", attrs)
	}
	got, err := v.Readlink(ctx, path)
	if got != target || err != nil {
		t.Fatalf("target %q %v", got, err)
	}
	_, err = v.OpenDir(ctx, path)
	windowsResult(t, err, gofs.ErrSymlink)
	_, err = v.Open(ctx, path, gofs.OpenOptions{Create: true, Exclusive: true})
	windowsResult(t, err, gofs.ErrExist)
	windowsResult(t, v.Mkdir(ctx, path, gofs.CreateSecurity{}), gofs.ErrExist)
	for _, p := range []string{link, filepath.Join(link, "child")} {
		_, err := nativefs.OpenLocal(p, nativefs.LocalOptions{})
		windowsResult(t, err, gofs.ErrSymlink)
	}
	_, err = v.Open(ctx, gofs.MustPath("/directory-link/new"), gofs.OpenOptions{Create: true})
	windowsResult(t, err, gofs.ErrSymlink)
	windowsResult(t, v.Remove(ctx, path), nil)
}

func TestWindowsCreationACL(t *testing.T) {
	host := t.TempDir()
	ctx := context.Background()
	v := windowsView(t, host)
	// Make the disposable parent grant inheritable read access to Everyone.
	sd, err := windows.SecurityDescriptorFromString("D:(A;OICI;GR;;;WD)(A;OICI;FA;;;OW)")
	windowsResult(t, err, nil)
	acl, _, err := sd.DACL()
	windowsResult(t, err, nil)
	windowsResult(t, windows.SetNamedSecurityInfo(host, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION, nil, nil, acl, nil), nil)
	policy := gofs.CreateSecurity{Access: gofs.OwnerOnly}
	for _, name := range []string{"private", "file"} {
		p := gofs.MustPath("/" + name)
		if name == "private" {
			err = v.Mkdir(ctx, p, policy)
		} else {
			var file gofs.File
			file, err = v.Open(ctx, p, gofs.OpenOptions{Create: true, Exclusive: true, Security: policy})
			if err == nil {
				windowsResult(t, file.Close(), nil)
			}
		}
		if windowsRefused(err, gofs.ErrNotSupported) {
			_, err = v.Lstat(ctx, p)
			windowsResult(t, err, gofs.ErrNotExist)
			t.Logf("private %s declined before insertion", name)
			continue
		}
		windowsResult(t, err, nil)
		info, err := v.Lstat(ctx, p)
		windowsResult(t, err, nil)
		if info.ModeKnown || !info.Owner.Set || info.Owner.Value.Scheme != "windows-sid" {
			t.Fatal(info)
		}
		actual, err := windows.GetNamedSecurityInfo(filepath.Join(host, name), windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.OWNER_SECURITY_INFORMATION)
		windowsResult(t, err, nil)
		control, _, err := actual.Control()
		windowsResult(t, err, nil)
		dacl, _, err := actual.DACL()
		windowsResult(t, err, nil)
		if control&windows.SE_DACL_PROTECTED == 0 || dacl == nil || dacl.AceCount != 1 {
			t.Fatal(actual.String())
		}
		var ace *windows.ACCESS_ALLOWED_ACE
		windowsResult(t, windows.GetAce(dacl, 0, &ace), nil)
		if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE || (*windows.SID)(unsafe.Pointer(&ace.SidStart)).String() != info.Owner.Value.ID {
			t.Fatal(actual.String())
		}
	}
}

// The helper has no inherited gofs handles. Exit 42 distinguishes a real
// host refusal from a process that failed to start or crashed.
func TestWindowsMoveActor(t *testing.T) {
	if len(os.Args) != 5 || os.Args[2] != "--" {
		return
	}
	if err := os.Rename(os.Args[3], os.Args[4]); err != nil {
		if errors.Is(err, windows.ERROR_SHARING_VIOLATION) || errors.Is(err, windows.ERROR_ACCESS_DENIED) {
			os.Exit(42)
		}
		t.Fatal(err)
	}
}

func windowsMove(t *testing.T, from, to string) bool {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestWindowsMoveActor$", "--", from, to)
	out, err := cmd.CombinedOutput()
	if exit, ok := err.(*exec.ExitError); ok && exit.ExitCode() == 42 {
		return false
	}
	if err != nil {
		t.Fatalf("move actor: %v: %s", err, out)
	}
	if _, err := os.Lstat(to); err != nil {
		t.Fatalf("move did not run: %v", err)
	}
	return true
}

// Pause at a cancellation checkpoint while native handles are still held.
type windowsBarrier struct {
	context.Context
	countdown int
	action    func()
}

func (b *windowsBarrier) Err() error {
	b.countdown--
	if b.countdown == 0 {
		b.action()
	}
	return b.Context.Err()
}

func TestWindowsContextClosesView(t *testing.T) {
	host := t.TempDir()
	windowsResult(t, os.WriteFile(filepath.Join(host, "marker"), []byte("retained"), 0600), nil)
	v, err := nativefs.OpenLocal(host, nativefs.LocalOptions{})
	windowsResult(t, err, nil)
	type result struct {
		file        gofs.File
		open, close error
	}
	done := make(chan result, 1)
	path := gofs.MustPath("/marker")
	go func() {
		var r result
		b := &windowsBarrier{Context: context.Background(), countdown: 2, action: func() {
			r.close = v.Close()
		}}
		r.file, r.open = v.Open(b, path, gofs.OpenOptions{})
		done <- r
	}()
	select {
	case r := <-done:
		windowsResult(t, r.open, nil)
		windowsResult(t, r.close, nil)
		data, err := io.ReadAll(r.file)
		windowsResult(t, r.file.Close(), nil)
		if err != nil || string(data) != "retained" {
			t.Fatalf("retained file: %q, %v", data, err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("context callback blocked closing the view")
	}
	_, err = v.Lstat(context.Background(), path)
	windowsResult(t, err, gofs.ErrClosed)
	windowsResult(t, v.Close(), gofs.ErrClosed)
}

func TestWindowsMoveDuringSelection(t *testing.T) {
	for _, op := range []string{"Open", "Remove", "Rename"} {
		t.Run(op, func(t *testing.T) {
			outer := t.TempDir()
			host := filepath.Join(outer, "root")
			windowsResult(t, os.Mkdir(host, 0700), nil)
			v := windowsView(t, host)
			selected := filepath.Join(host, "selected")
			moved := filepath.Join(outer, "moved")
			path := gofs.MustPath("/selected")
			marker := selected
			step := 2 // root check, then submission with a guarded source
			if op == "Open" {
				step = 3 // root check, parent selection, then stream selection
				windowsResult(t, os.Mkdir(selected, 0700), nil)
				path = gofs.MustPath("/selected/marker")
				marker = filepath.Join(selected, "marker")
			}
			windowsResult(t, os.WriteFile(marker, []byte("old"), 0600), nil)
			reused := false
			b := &windowsBarrier{Context: context.Background(), countdown: step, action: func() {
				reused = windowsMove(t, selected, moved)
				if reused {
					if op == "Open" {
						windowsResult(t, os.Mkdir(selected, 0700), nil)
					}
					windowsResult(t, os.WriteFile(marker, []byte("new"), 0600), nil)
				}
			}}
			switch op {
			case "Open":
				f, err := v.Open(b, path, gofs.OpenOptions{})
				windowsResult(t, err, nil)
				data, err := io.ReadAll(f)
				windowsResult(t, f.Close(), nil)
				if err != nil || string(data) != "old" {
					t.Fatalf("selected %q, %v", data, err)
				}
			case "Remove":
				windowsResult(t, v.Remove(b, path), nil)
			case "Rename":
				windowsResult(t, v.Rename(b, path, gofs.MustPath("/result"), gofs.RenameOptions{}), nil)
				windowsRead(t, v, "/result", "old")
			}
			if b.countdown > 0 {
				t.Fatal("did not reach submission")
			}
			if reused {
				windowsRead(t, v, path.String(), "new")
			} else if op == "Open" {
				windowsRead(t, v, path.String(), "old")
			} else {
				_, err := v.Lstat(context.Background(), path)
				windowsResult(t, err, gofs.ErrNotExist)
			}
		})
	}
}

func FuzzWindowsStreams(f *testing.F) {
	f.Add("empty", []byte{}, uint16(0))
	for _, name := range []string{"a", "😀�", "NUL.txt", "x:y", "a.", "\xff", "日", "a\\b"} {
		f.Add(name, []byte("hello"), uint16(3))
	}
	f.Fuzz(func(t *testing.T, name string, data []byte, size uint16) {
		n, err := gofs.ParseName(name)
		if err != nil || len(name) > 120 || len(data) > 65536 {
			return
		}
		ctx := context.Background()
		v := windowsView(t, t.TempDir())
		base := gofs.MustPath("/nested")
		windowsResult(t, v.Mkdir(ctx, base, gofs.CreateSecurity{}), nil)
		p, err := base.Child(n)
		windowsResult(t, err, nil)
		opts := gofs.OpenOptions{Write: true, Read: true, Create: true, Exclusive: true}
		h, err := v.Open(ctx, p, opts)
		if windowsRefused(err, gofs.ErrInvalidName) {
			d, err := v.OpenDir(ctx, base)
			windowsResult(t, err, nil)
			entries, err := d.ReadDir(ctx, 0)
			windowsResult(t, d.Close(), nil)
			if err != nil || len(entries) != 0 {
				t.Fatal(entries, err)
			}
			return
		}
		windowsResult(t, err, nil)
		defer h.Close()
		if count, err := h.Read(nil); count != 0 || err != nil {
			t.Fatalf("empty read: %d, %v", count, err)
		}
		_, err = v.Open(ctx, p, opts)
		windowsResult(t, err, gofs.ErrExist)
		if count, err := h.Write(data); err != nil || count != len(data) {
			t.Fatal(count, err)
		}
		moved := gofs.MustPath("/moved")
		windowsResult(t, v.Rename(ctx, p, moved, gofs.RenameOptions{}), nil)
		windowsResult(t, h.Truncate(ctx, int64(size)), nil)
		want := make([]byte, int(size))
		copy(want, data)
		windowsRead(t, v, "/moved", string(want))
		windowsRemoveWhileOpen(t, v, moved)
		got, err := h.Size(ctx)
		if err != nil || got != int64(size) {
			t.Fatal(got, err)
		}
	})
}

func FuzzWindowsCancellation(f *testing.F) {
	for i := byte(0); i < 11; i++ {
		f.Add(i, "stop")
	}
	f.Fuzz(func(t *testing.T, index byte, message string) {
		host := t.TempDir()
		v := windowsView(t, host)
		windowsResult(t, os.WriteFile(filepath.Join(host, "original"), []byte("keep"), 0600), nil)
		p, q := gofs.MustPath("/original"), gofs.MustPath("/new")
		ctx, cancel := context.WithCancelCause(context.Background())
		defer cancel(nil)
		cause := errors.New(message)
		b := &windowsBarrier{Context: ctx, countdown: 2, action: func() { cancel(cause) }}
		var err error
		switch index % 11 {
		case 0:
			err = v.Remove(b, p)
		case 1:
			err = v.Rename(b, p, q, gofs.RenameOptions{})
		case 2:
			err = v.Mkdir(b, q, gofs.CreateSecurity{})
		case 3:
			err = v.CreateSymlink(b, q, gofs.NewLinkTarget("original"), gofs.SymlinkOptions{})
		case 4:
			err = v.SetModTime(b, p, time.Unix(1234, 0))
		case 5:
			b.countdown = 3 // after selecting the writable handle
			_, err = v.Open(b, p, gofs.OpenOptions{Write: true, Truncate: true})
		case 6:
			b.countdown = 3 // after the initial missing lookup
			_, err = v.Open(b, q, gofs.OpenOptions{Create: true})
		case 7:
			_, err = v.Open(b, q, gofs.OpenOptions{Create: true, Exclusive: true})
		case 8:
			_, err = v.Lstat(b, gofs.MustPath("/absent/child"))
		case 9, 10:
			// After preparing the link and after the final vacancy check.
			b.countdown = 3 + int(index%11-9)
			err = v.CreateSymlink(b, q, gofs.NewLinkTarget("original"), gofs.SymlinkOptions{})
			entries, readErr := os.ReadDir(host)
			if readErr != nil || len(entries) != 1 || entries[0].Name() != "original" {
				t.Fatalf("staging cleanup: %v, %v", entries, readErr)
			}
			if b.countdown > 0 && (windowsRefused(err, gofs.ErrPermission) || windowsRefused(err, gofs.ErrNotSupported)) {
				return // This host refused creation before reaching the checkpoint.
			}
		}
		if code, effect := gofs.Classify(err); code != nil || effect != gofs.EffectNone || !errors.Is(err, context.Canceled) || !errors.Is(err, cause) {
			t.Fatalf("cancellation: %v (%v, %v)", err, code, effect)
		}
		windowsRead(t, v, p.String(), "keep")
		_, err = v.Lstat(context.Background(), q)
		windowsResult(t, err, gofs.ErrNotExist)
	})
}

func FuzzWindowsDirectoryResume(f *testing.F) {
	for i := byte(1); i <= 10; i++ {
		f.Add(i, int8(-1))
		f.Add(i, int8(0))
		f.Add(i, int8(8))
	}
	f.Fuzz(func(t *testing.T, step byte, limit int8) {
		host := t.TempDir()
		want := map[string]bool{"a": true, "b": true, "😀": true, "�": true}
		for name := range want {
			windowsResult(t, os.WriteFile(filepath.Join(host, name), nil, 0600), nil)
		}
		v := windowsView(t, host)
		d, err := v.OpenDir(context.Background(), gofs.Root())
		windowsResult(t, err, nil)
		windowsResult(t, v.Close(), nil)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		b := &windowsBarrier{Context: ctx, countdown: int(step), action: cancel}
		batch, err := d.ReadDir(b, int(limit))
		if limit <= 0 && (batch == nil || errors.Is(err, context.Canceled) != (ctx.Err() != nil)) {
			t.Fatalf("ReadDir(%d) returned %v, %v after cancellation state %v", limit, batch, err, ctx.Err())
		}
		if err != nil && !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		if limit > 0 && (len(batch) > int(limit) || (err == nil) != (len(batch) > 0)) {
			t.Fatalf("ReadDir(%d) returned %d entries and %v", limit, len(batch), err)
		}
		rest, err := d.ReadDir(context.Background(), 0)
		windowsResult(t, err, nil)
		windowsResult(t, d.Close(), nil)
		for _, entry := range append(batch, rest...) {
			name := entry.Name.String()
			if !want[name] || !entry.Info.IsRegular() {
				t.Fatalf("unexpected entry after resumption: %+v", entry)
			}
			delete(want, name)
		}
		if len(want) != 0 {
			t.Fatalf("lost entries after resumption: %v", want)
		}
	})
}

func TestWindowsStagedLinkCollision(t *testing.T) {
	t.Run("during-staging", func(t *testing.T) { checkWindowsStagedLinkCollision(t, 3) })
	t.Run("after-vacancy-check", func(t *testing.T) {
		if windowsOnWine() {
			t.Skip("Wine can store a reparse point and a regular file under the same name")
		}
		// Only the native no-replace rename can protect this claim.
		checkWindowsStagedLinkCollision(t, 4)
	})
}

func checkWindowsStagedLinkCollision(t *testing.T, checkpoint int) {
	host := t.TempDir()
	v := windowsView(t, host)
	b := &windowsBarrier{Context: context.Background(), countdown: checkpoint, action: func() {
		// Claim the requested name between preparation and publication.
		file, err := os.OpenFile(filepath.Join(host, "claimed"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		windowsResult(t, err, nil)
		_, err = file.WriteString("winner")
		windowsResult(t, err, nil)
		windowsResult(t, file.Close(), nil)
	}}
	err := v.CreateSymlink(b, gofs.MustPath("/claimed"), gofs.NewLinkTarget("missing"), gofs.SymlinkOptions{})
	if b.countdown > 0 && (windowsRefused(err, gofs.ErrPermission) || windowsRefused(err, gofs.ErrNotSupported)) {
		t.Skipf("link creation unavailable: %v", err)
	}
	windowsResult(t, err, gofs.ErrExist)
	windowsRead(t, v, "/claimed", "winner")
	dir, err := v.OpenDir(context.Background(), gofs.Root())
	windowsResult(t, err, nil)
	entries, err := dir.ReadDir(context.Background(), 0)
	windowsResult(t, dir.Close(), nil)
	if err != nil || len(entries) != 1 || entries[0].Name.String() != "claimed" {
		t.Fatalf("leaked stage: %v %v", entries, err)
	}
}

func TestWindowsLateRenameCollision(t *testing.T) {
	host := t.TempDir()
	v := windowsView(t, host)
	windowsResult(t, os.WriteFile(filepath.Join(host, "source"), []byte("original"), 0600), nil)
	// Claim the name after the destination lookup, immediately before
	// submission. Only the native vacancy check can protect this winner.
	b := &windowsBarrier{Context: context.Background(), countdown: 2, action: func() {
		windowsResult(t, os.WriteFile(filepath.Join(host, "dest"), []byte("winner"), 0600), nil)
	}}
	from, to := gofs.MustPath("/source"), gofs.MustPath("/dest")
	err := v.Rename(b, from, to, gofs.RenameOptions{})
	windowsResult(t, err, gofs.ErrExist)
	var failure *gofs.OpError
	if !errors.As(err, &failure) || failure.Op != "Rename" || failure.Path != from || failure.NewPath != to {
		t.Fatalf("lost rename operands: %v", err)
	}
	windowsRead(t, v, "/source", "original")
	windowsRead(t, v, "/dest", "winner")
}

func TestWindowsJunction(t *testing.T) {
	ctx := context.Background()
	host, target := t.TempDir(), t.TempDir()
	junction := filepath.Join(host, "junction")
	v := windowsView(t, host)
	// A fresh walk must recheck an ancestor that used to be a directory.
	windowsResult(t, os.Mkdir(junction, 0700), nil)
	windowsResult(t, os.WriteFile(filepath.Join(junction, "marker"), []byte("original"), 0600), nil)
	windowsRead(t, v, "/junction/marker", "original")
	if !windowsMove(t, junction, filepath.Join(host, "moved")) {
		t.Fatal("could not move the directory after closing the reader")
	}
	windowsResult(t, os.WriteFile(filepath.Join(target, "marker"), []byte("keep"), 0600), nil)
	if out, err := exec.Command("cmd.exe", "/d", "/c", "mklink", "/j", junction, target).CombinedOutput(); err != nil {
		if os.Getenv("GOFS_REQUIRE_NTFS") == "true" {
			t.Fatalf("cannot install junction: %v %s", err, out)
		}
		t.Skipf("cannot install junction: %v %s", err, out)
	}
	p := gofs.MustPath("/junction")
	info, err := v.Lstat(ctx, p)
	if err != nil || !info.IsSymlink() {
		t.Fatalf("junction: %+v, %v", info, err)
	}
	_, err = v.Readlink(ctx, p)
	windowsResult(t, err, gofs.ErrNotSupported)
	_, err = v.Sub(ctx, p)
	windowsResult(t, err, gofs.ErrSymlink)
	marker, original := gofs.MustPath("/junction/marker"), gofs.MustPath("/moved/marker")
	_, err = v.Open(ctx, marker, gofs.OpenOptions{Write: true, Truncate: true})
	windowsResult(t, err, gofs.ErrSymlink)
	windowsResult(t, v.Remove(ctx, marker), gofs.ErrSymlink)
	for _, pair := range [][2]gofs.Path{{marker, original}, {original, marker}} {
		err := v.Rename(ctx, pair[0], pair[1], gofs.RenameOptions{Replace: true})
		windowsResult(t, err, gofs.ErrSymlink)
		var failure *gofs.OpError
		if !errors.As(err, &failure) || failure.Path != pair[0] || failure.NewPath != pair[1] || failure.Component != p {
			t.Fatalf("lost junction prefix or rename operands: %v", err)
		}
	}
	for _, root := range []string{junction, filepath.Join(junction, "marker")} {
		_, err = nativefs.OpenLocal(root, nativefs.LocalOptions{})
		windowsResult(t, err, gofs.ErrSymlink)
	}
	windowsResult(t, v.Remove(ctx, p), nil)
	windowsRead(t, v, original.String(), "original")
	windowsRead(t, windowsView(t, target), "/marker", "keep")
}

// Run the same public contract through a subview after its parent closes.
// When the host allows the move, every operation must ignore name reuse.
func FuzzWindowsMovedSubview(f *testing.F) {
	profile := windowsProfile(f)
	cases := []string{"validation", "lookup", "lifetime", "directory", "independent-reads",
		"core-validation", "mutation-traversal", "namespace", "rename", "links", "metadata", "length",
		"overwrite", "nested-create", "rename-race", "exclusive-race", "scenario/database", "scenario/rsync"}
	if profile.Scenarios.Git {
		cases = append(cases, "scenario/git")
	}
	if profile.Append {
		cases = append(cases, "append", "concurrent-append")
	}
	for i, name := range cases {
		f.Add(byte(i), []byte(name))
	}
	f.Fuzz(func(t *testing.T, index byte, suffix []byte) {
		host := t.TempDir()
		name := "view-" + hex.EncodeToString(suffix[:min(16, len(suffix))])
		base := filepath.Join(host, name)
		windowsResult(t, os.Mkdir(base, 0700), nil)
		seedWindows(t, base, profile.Symlinks)
		parent := windowsView(t, host)
		child, err := parent.Sub(context.Background(), gofs.MustPath("/"+name))
		windowsResult(t, err, nil)
		windowsResult(t, parent.Close(), nil)
		err = os.Rename(base, filepath.Join(host, "moved"))
		moved := err == nil
		if moved {
			windowsResult(t, os.Mkdir(base, 0700), nil)
		} else if !errors.Is(err, windows.ERROR_SHARING_VIOLATION) && !errors.Is(err, windows.ERROR_ACCESS_DENIED) {
			t.Fatal(err)
		}
		probe := &testfs.Control{Name: cases[int(index)%len(cases)]}
		gofs.RunConformance(probe, profile, func(*testfs.Control) gofs.FS { return child })
		if len(probe.Diagnostics) > 0 {
			t.Fatalf("%s: %v", probe.Name, probe.Diagnostics)
		}
		if moved {
			if entries, err := os.ReadDir(base); err != nil || len(entries) != 0 {
				t.Fatalf("replacement changed: %v %v", entries, err)
			}
		}
	})
}
