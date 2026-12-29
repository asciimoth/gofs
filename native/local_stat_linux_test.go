package native

import (
	"math"
	"os"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/asciimoth/gofs"
)

func TestBootIDRetriesAfterReadFailure(t *testing.T) {
	var cache bootIDCache
	path := t.TempDir() + "/boot_id"
	if id := cache.load(path); id != "" {
		t.Fatalf("missing boot ID returned %q", id)
	}
	if err := os.WriteFile(path, []byte(" \t\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if id := cache.load(path); id != "" {
		t.Fatalf("blank boot ID returned %q", id)
	}
	if err := os.WriteFile(path, []byte("boot-id\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if id := cache.load(path); id != "boot-id" {
		t.Fatalf("boot ID after recovery = %q", id)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if id := cache.load(path); id != "boot-id" {
		t.Fatalf("cached boot ID = %q", id)
	}
}

func TestLocalNamespaceRead(t *testing.T) {
	dir := t.TempDir()
	for _, size := range []int{17, 63, 64, 65, 150} {
		path := dir + "/" + strconv.Itoa(size)
		want := strings.Repeat("a", size)
		if err := os.Symlink(want, path); err != nil {
			t.Fatal(err)
		}
		if got, err := localNamespace(path); err != nil || got != want {
			t.Fatalf("namespace of length %d returned %q, %v", size, got, err)
		}
	}
	if got, err := localNamespace(dir + "/missing"); err == nil || got != "" {
		t.Fatalf("missing namespace returned %q, %v", got, err)
	}
}

func TestLocalPrincipalReuse(t *testing.T) {
	var ids localIDs
	for _, tc := range []struct {
		authority string
		uid, gid  uint32
	}{
		{"first", 0, 1000},
		{"first", 2000, 1000},
		{"second", 2000, 1000},
		{"", 2000, 1000},
		{"second", 2000, 0},
	} {
		ids.authority = tc.authority
		st := unix.Statx_t{Mask: unix.STATX_TYPE | unix.STATX_UID | unix.STATX_GID, Uid: tc.uid, Gid: tc.gid}
		info, err := localInfo(st, &ids)
		var owner, group gofs.OptionalPrincipal
		if tc.authority != "" {
			owner = gofs.WithPrincipal(gofs.PrincipalID{Authority: tc.authority, Scheme: "unix-uid", ID: strconv.FormatUint(uint64(tc.uid), 10)})
			group = gofs.WithPrincipal(gofs.PrincipalID{Authority: tc.authority, Scheme: "unix-gid", ID: strconv.FormatUint(uint64(tc.gid), 10)})
		}
		if err != nil || info.Owner != owner || info.Group != group {
			t.Fatalf("principals for %+v = %+v, %+v, %v", tc, info.Owner, info.Group, err)
		}
	}
}

var localModeCases = []struct {
	native uint32
	kind   gofs.Kind
	mode   gofs.Mode
}{
	{unix.S_IFREG, gofs.KindFile, 0}, {unix.S_IFDIR, gofs.KindDirectory, os.ModeDir},
	{unix.S_IFLNK, gofs.KindSymlink, os.ModeSymlink}, {unix.S_IFIFO, gofs.KindOther, os.ModeNamedPipe},
	{unix.S_IFSOCK, gofs.KindOther, os.ModeSocket}, {unix.S_IFBLK, gofs.KindOther, os.ModeDevice},
	{unix.S_IFCHR, gofs.KindOther, os.ModeDevice | os.ModeCharDevice}, {0, gofs.KindOther, os.ModeIrregular},
}

func TestLocalSpecialModes(t *testing.T) {
	const special = os.ModeSticky | os.ModeSetuid | os.ModeSetgid
	for _, tc := range localModeCases {
		mode := tc.mode | special | 0751
		st := unix.Statx_t{Mask: unix.STATX_TYPE | unix.STATX_MODE, Mode: uint16(tc.native | 07751)}
		info, err := localInfo(st, &localIDs{})
		if err != nil || info.Kind != tc.kind || !info.ModeKnown || info.Mode != mode {
			t.Fatalf("native mode %#o = %+v, %v, want %v", st.Mode, info, err, mode)
		}
		if bits, ok := linuxPermissionBits(info.Mode &^ os.ModeType); !ok || bits != 07751 {
			t.Fatalf("permissions of %v = %#o, %t", info.Mode, bits, ok)
		}
		st.Mask = unix.STATX_MODE
		if got, err := localInfo(st, &localIDs{}); got != (gofs.Info{}) || err != gofs.ErrNotSupported {
			t.Fatalf("missing type returned %+v, %v", got, err)
		}
	}
}

func FuzzLocalMode(f *testing.F) {
	const all = uint32(unix.STATX_BASIC_STATS)
	for i := range localModeCases {
		f.Add(uint8(i), uint16(07777), all, uint64(0), int64(-1), uint32(999999999))
		f.Add(uint8(i), uint16(0644), all, uint64(1)<<32, int64(1)<<31, uint32(1))
	}
	for _, mask := range []uint32{0, unix.STATX_TYPE, all &^ unix.STATX_MTIME, all &^ unix.STATX_SIZE} {
		f.Add(uint8(0), uint16(0644), mask, uint64(1)<<32+1, int64(1)<<32+1, uint32(1))
	}
	maxTime := int64(math.MaxInt64) + (time.Time{}).Unix()
	for _, tc := range []struct {
		size uint64
		sec  int64
		nsec uint32
	}{
		{math.MaxInt64, maxTime, 999999999},
		{1 << 63, 0, 0},
		{math.MaxUint64, math.MinInt64, 0},
		{0, maxTime + 1, 0},
		{1, math.MaxInt64, 0},
		{1, 0, 1000000000},
		{1, 0, 1000000001},
	} {
		f.Add(uint8(0), uint16(0600), all, tc.size, tc.sec, tc.nsec)
	}
	f.Fuzz(func(t *testing.T, which uint8, permissions uint16, mask uint32, size uint64, sec int64, nsec uint32) {
		entry := localModeCases[int(which)%len(localModeCases)]
		bits := uint32(permissions) & 07777
		kind, mode := localMode(entry.native | bits)
		if kind != entry.kind || mode.Type() != entry.mode || mode.Perm() != gofs.Mode(bits&0777) {
			t.Fatal(kind, mode)
		}
		for native, flag := range map[uint32]gofs.Mode{unix.S_ISUID: os.ModeSetuid, unix.S_ISGID: os.ModeSetgid, unix.S_ISVTX: os.ModeSticky} {
			if (bits&native != 0) != (mode&flag != 0) {
				t.Fatal(bits, mode)
			}
		}
		st := unix.Statx_t{
			Mask: mask, Mode: uint16(entry.native | bits), Size: size,
			Mtime: unix.StatxTimestamp{Sec: sec, Nsec: nsec},
			Uid:   uint32(size), Gid: uint32(size >> 32),
		}
		info, err := localInfo(st, &localIDs{authority: "fixture"})
		if mask&unix.STATX_TYPE == 0 {
			if err != gofs.ErrNotSupported || info != (gofs.Info{}) {
				t.Fatal(info, err)
			}
			return
		}
		want := gofs.Info{Kind: entry.kind}
		if mask&unix.STATX_MODE != 0 {
			want.Mode, want.ModeKnown = mode, true
		}
		if mask&unix.STATX_SIZE != 0 && entry.kind == gofs.KindFile && size <= math.MaxInt64 {
			want.Size, want.SizeKnown = int64(size), true
		}
		if mask&unix.STATX_MTIME != 0 && sec <= maxTime && nsec < 1e9 {
			want.ModTime, want.ModTimeKnown = time.Unix(sec, int64(nsec)), true
		}
		if mask&unix.STATX_UID != 0 {
			want.Owner = gofs.OptionalPrincipal{Set: true, Value: gofs.PrincipalID{Authority: "fixture", Scheme: "unix-uid", ID: strconv.FormatUint(size&math.MaxUint32, 10)}}
		}
		if mask&unix.STATX_GID != 0 {
			want.Group = gofs.OptionalPrincipal{Set: true, Value: gofs.PrincipalID{Authority: "fixture", Scheme: "unix-gid", ID: strconv.FormatUint(size>>32, 10)}}
		}
		if err != nil || info != want {
			t.Fatalf("localInfo(%+v) = %+v, %v; want %+v", st, info, err, want)
		}
	})
}

// Exercise the fallback on hosts where the normal lookup always uses statx.
func TestLocalLegacyMetadata(t *testing.T) {
	checkLegacyMetadata(t, []byte("abc"), 1<<30, 123456789)
}

func FuzzLocalLegacyMetadata(f *testing.F) {
	f.Add([]byte("abc"), int32(1<<30), uint32(123456789))
	f.Add([]byte{}, int32(0), uint32(0))
	f.Add([]byte("x"), int32(-1), uint32(999999999))
	f.Fuzz(checkLegacyMetadata)
}

func checkLegacyMetadata(t *testing.T, data []byte, seconds int32, nanos uint32) {
	t.Helper()
	data = data[:min(len(data), 65536)]
	host := t.TempDir()
	f, err := os.Create(host + "/file")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.Write(data); err != nil {
		t.Fatal(err)
	}
	stamp := time.Unix(int64(seconds), int64(nanos%1e9))
	if err := os.Chtimes(f.Name(), stamp, stamp); err != nil {
		t.Fatal(err)
	}
	native, err := f.Stat()
	if err != nil {
		t.Fatal(err)
	}
	d, err := os.Open(host)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	// Check both legacy paths against the timestamp stored by the
	// filesystem, including nanoseconds that f.Stat can omit.
	var stored unix.Stat_t
	if err := unix.Fstatat(unix.AT_FDCWD, f.Name(), &stored, 0); err != nil {
		t.Fatal(err)
	}
	wantTime := time.Unix(int64(stored.Mtim.Sec), int64(stored.Mtim.Nsec))
	for _, tc := range []struct {
		fd   *os.File
		name string
	}{{f, ""}, {d, "file"}} {
		st, err := localLegacyStat(int(tc.fd.Fd()), tc.name)
		if err != nil {
			t.Fatal(err)
		}
		info, err := localInfo(st, &localIDs{})
		if err != nil || info.Kind != gofs.KindFile || !info.SizeKnown || info.Size != int64(len(data)) || !info.ModeKnown || info.Mode != native.Mode() {
			t.Fatalf("legacy stat %q = %+v, %v", tc.name, info, err)
		}
		if info.ModTimeKnown != (strconv.IntSize == 64) || (info.ModTimeKnown && !info.ModTime.Equal(wantTime)) {
			t.Fatalf("legacy time %q = %v, known %t on %d-bit, stored %v", tc.name, info.ModTime, info.ModTimeKnown, strconv.IntSize, wantTime)
		}
	}
	if err := os.Remove(f.Name()); err != nil {
		t.Fatal(err)
	}
	if _, err := localLegacyStat(int(d.Fd()), "file"); err != syscall.ENOENT {
		t.Fatalf("removed file lookup: %v", err)
	}
	if st, err := localLegacyStat(int(f.Fd()), ""); err != nil || st.Size != uint64(len(data)) {
		t.Fatalf("stat after unlink: %+v, %v", st, err)
	}
}

func TestStatLocalAtOperandLimit(t *testing.T) {
	fd, err := os.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer fd.Close()
	// An embedded NUL would give EINVAL if this operand reached x/sys.
	for _, size := range []int{syscall.PathMax, syscall.PathMax + 1} {
		info, err := statLocalAt(fd, strings.Repeat("\x00", size))
		if err != syscall.ENAMETOOLONG || info != (gofs.Info{}) {
			t.Fatalf("stat operand of length %d returned %+v, %v", size, info, err)
		}
	}
}

func TestLocalStatFallback(t *testing.T) {
	for _, err := range []error{unix.EACCES, unix.EPERM, unix.ENOSYS} {
		if !statUnavailable(err) {
			t.Errorf("no legacy fallback for %v", err)
		}
	}
	for _, err := range []error{nil, unix.ENOENT, unix.EBADF, unix.EIO} {
		if statUnavailable(err) {
			t.Errorf("unexpected legacy fallback for %v", err)
		}
	}
}
