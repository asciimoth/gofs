package fsarchive_test

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"encoding/binary"
	"math"
	"strconv"
	"testing"
	"time"

	"github.com/asciimoth/gofs"
	"github.com/asciimoth/gofs/fsarchive"
)

// A producer can use the full unsigned 32-bit UID range on any host.
// archive/tar exposes both principals as Go ints, including on 386.
func largeIDs(t testing.TB) []byte {
	base := image(t, profiles[0], regular("file", "data"))
	binary.BigEndian.PutUint64(base[108:], 1<<63|math.MaxUint32)
	fixTar(base)
	return append(control(t, tar.TypeXHeader, pax("gid=3000000000")), base...)
}

func TestTarMetadata(t *testing.T) {
	v := open(t, fsarchive.Tar, largeIDs(t), fsarchive.Limits{})
	info, err := v.Lstat(ctx, gofs.MustPath("/file"))
	check(t, err)
	if !info.Owner.Set || info.Owner.Value.ID != "4294967295" || !info.Group.Set || info.Group.Value.ID != "3000000000" {
		t.Fatal(info)
	}
	check(t, v.Close())

	// The type flag defines the member kind. Some producers also put
	// file type bits in the mode field.
	base := image(t, profiles[0], regular("file", "data"))
	data := tarChange(base, 100, "0040644\x00")
	v = open(t, fsarchive.Tar, data, fsarchive.Limits{})
	info, err = v.Lstat(ctx, gofs.MustPath("/file"))
	check(t, err)
	if !info.IsRegular() || !info.ModeKnown || info.Mode != 0644 {
		t.Fatal(info)
	}
	check(t, v.Close())
}

func zipMemberComment(comment []byte) []byte {
	d := stored("file", []byte("data"), nil)
	end := len(d) - 22
	c := central(d)
	le.PutUint16(d[c+32:], uint16(len(comment)))
	le.PutUint32(d[end+12:], uint32(end-c+len(comment)))
	out := append(d[:end:end], comment...)
	return append(out, d[end:]...)
}

func commentZIP() []byte {
	// The final 20 bytes of an ordinary central directory can look like
	// a ZIP64 locator. Here they are just the member's binary comment.
	comment := make([]byte, 20)
	copy(comment, "PK\x06\x07")
	return zipMemberComment(comment)
}

func TestZIPCommentEncoding(t *testing.T) {
	flagged := func(comment string) []byte {
		data := zipMemberComment([]byte(comment))
		le.PutUint16(data[6:], 1<<11)
		le.PutUint16(data[central(data)+8:], 1<<11)
		return data
	}
	for _, data := range [][]byte{zipMemberComment([]byte{0xff}), flagged("café")} {
		v := open(t, fsarchive.ZIP, data, fsarchive.Limits{})
		contents(t, file(t, v, "/file"), "data")
		check(t, v.Close())
	}
	rejected(t, fsarchive.ZIP, flagged("\xff"), fsarchive.Limits{}, fsarchive.ErrFormat)
}

func TestZIPMetadata(t *testing.T) {
	v := open(t, fsarchive.ZIP, commentZIP(), fsarchive.Limits{})
	contents(t, file(t, v, "/file"), "data")
	check(t, v.Close())

	for _, name := range []string{"file", "dir/"} {
		d := stored(name, nil, nil)
		c := central(d)
		d[c+5] = 3
		le.PutUint16(d[c+40:], 0600)
		v := open(t, fsarchive.ZIP, d, fsarchive.Limits{})
		path := "/file"
		if name == "dir/" {
			path = "/dir"
		}
		info, err := v.Lstat(ctx, gofs.MustPath(path))
		check(t, err)
		if info.IsDir() != (path == "/dir") || info.ModeKnown {
			t.Fatal(info)
		}
		check(t, v.Close())
	}
}

func binaryControl(t testing.TB) []byte {
	const longName = "long name\x00"
	c := control(t, tar.TypeGNULongName, longName)
	clear(c[124:136])
	c[124] = 0x80
	binary.BigEndian.PutUint64(c[128:], uint64(len(longName)))
	fixTar(c)
	return append(c, image(t, profiles[0], regular("base", "payload"))...)
}

func absentMetadata(t testing.TB) []byte {
	data := image(t, profiles[0], regular("file", "payload"))
	clear(data[100:124])
	clear(data[136:148])
	fixTar(data)
	return data
}

func TestTarNumericFields(t *testing.T) {
	t.Run("empty", func(t *testing.T) {
		v := open(t, fsarchive.Tar, absentMetadata(t), fsarchive.Limits{})
		info, err := v.Lstat(ctx, gofs.MustPath("/file"))
		check(t, err)
		if info.ModeKnown || info.ModTimeKnown || info.Owner.Set || info.Group.Set {
			t.Fatal(info)
		}
		check(t, v.Close())
	})
	t.Run("binary-control", func(t *testing.T) {
		v := open(t, fsarchive.Tar, binaryControl(t), fsarchive.Limits{})
		contents(t, file(t, v, "/long name"), "payload")
		check(t, v.Close())
	})
}

func TestTarModTimeRange(t *testing.T) {
	base := image(t, profiles[0], regular("file", "data"))
	first := time.Date(math.MinInt32, 1, 1, 0, 0, 0, 0, time.UTC).Unix()
	last := time.Date(math.MaxInt32, 12, 31, 23, 59, 59, 0, time.UTC).Unix()
	for _, sec := range []int64{math.MinInt64, first - 1, first, time.Time{}.Unix(), -1, 0, last, last + 1, math.MaxInt64} {
		gnu := tarChange(base, 257, "ustar  \x00")
		prefix := uint32(1 << 31)
		if sec < 0 {
			prefix = math.MaxUint32
		}
		binary.BigEndian.PutUint32(gnu[136:], prefix)
		binary.BigEndian.PutUint64(gnu[140:], uint64(sec))
		fixTar(gnu)
		extended := append(control(t, tar.TypeXHeader, pax("mtime="+strconv.FormatInt(sec, 10))), base...)
		for _, data := range [][]byte{gnu, extended} {
			for _, format := range []fsarchive.Format{fsarchive.Tar, fsarchive.TarGzip} {
				if format == fsarchive.TarGzip {
					data = compress(t, data)
				}
				v := open(t, format, data, fsarchive.Limits{})
				info, err := v.Lstat(ctx, gofs.MustPath("/file"))
				check(t, err)
				check(t, v.Close())
				known := first <= sec && sec <= last
				var want time.Time
				if known {
					want = time.Unix(sec, 0).UTC()
				}
				if info.ModTimeKnown != known || info.ModTime != want {
					t.Errorf("format %d, seconds %d: got %v (known %t), want %v (known %t)", format, sec, info.ModTime, info.ModTimeKnown, want, known)
				}
			}
		}
	}
}

// Store an extended timestamp in the local header only. DOS date/time
// lacks a UTC offset and cannot supply the same information.
func localTimeZIP() []byte {
	extra := []byte{0x55, 0x54, 5, 0, 1, 0, 0, 0, 0}
	le.PutUint32(extra[5:], 1700000000)
	return withLocalExtra(stored("file", []byte("data"), nil), extra)
}

func TestZIPRecordedTimes(t *testing.T) {
	unix := []byte{0x0d, 0, 12, 0, 1, 0, 0, 0, 2, 0, 0, 0, 3, 0, 4, 0}
	infoZip := []byte{0x55, 0x58, 8, 0, 1, 0, 0, 0, 3, 0, 0, 0}
	// The timestamp attribute follows an unrelated NTFS attribute.
	// A lower precision field occurs last and must not override it.
	ntfs := make([]byte, 42)
	ntfs[0], ntfs[2] = 10, 38
	ntfs[8], ntfs[10] = 2, 2
	ntfs[14], ntfs[16] = 1, 24
	le.PutUint64(ntfs[18:], 116444736000000001)
	for _, tc := range []struct {
		data []byte
		want time.Time
	}{
		{stored("file", nil, nil), time.Time{}},
		{stored("file", nil, []byte{10, 0, 0, 0}), time.Time{}},
		{stored("file", nil, []byte{10, 0, 8, 0, 0, 0, 0, 0, 1, 0, 24, 0}), time.Time{}},
		{localTimeZIP(), time.Unix(1700000000, 0)},
		{stored("file", nil, []byte{0x55, 0x54, 5, 0, 1, 0xff, 0xff, 0xff, 0xff}), time.Unix(-1, 0)},
		{ntfsZIP(), time.Unix(0, 0)},
		{stored("file", nil, unix), time.Unix(2, 0)},
		{stored("file", nil, infoZip), time.Unix(3, 0)},
		// The more precise NTFS timestamp wins in either header.
		// At equal precision the central directory breaks the tie.
		{withLocalExtra(stored("file", nil, unix), ntfs), time.Unix(0, 100)},
		{withLocalExtra(stored("file", nil, ntfs), unix), time.Unix(0, 100)},
		{withLocalExtra(stored("file", nil, unix), infoZip), time.Unix(2, 0)},
		{stored("file", nil, append(ntfs, infoZip...)), time.Unix(0, 100)},
	} {
		v := open(t, fsarchive.ZIP, tc.data, fsarchive.Limits{})
		d, err := v.OpenDir(ctx, gofs.Root())
		check(t, err)
		batch, err := d.ReadDir(ctx, 1)
		check(t, err)
		check(t, d.Close())
		check(t, v.Close())
		info := batch[0].Info
		known := !tc.want.IsZero()
		if info.ModTimeKnown != known || !info.ModTime.Equal(tc.want) {
			t.Errorf("got %v (known %t), want %v", info.ModTime, info.ModTimeKnown, tc.want.UTC())
		}
	}
}

func TestZIPExtendedTimeRange(t *testing.T) {
	// archive/zip writes a uint32 Unix time and a local DOS date. A
	// high bit can mean either a pre-epoch time or a date after 2038.
	for _, stamp := range []time.Time{
		time.Unix(-1, 0).UTC(),
		time.Unix(math.MaxInt32, 0).UTC(),
		time.Unix(math.MaxInt32+1, 0).UTC(),
		time.Date(2040, 1, 1, 0, 0, 1, 0, time.FixedZone("east", 9*3600)),
		time.Date(2039, 12, 31, 23, 59, 59, 0, time.FixedZone("west", -8*3600)),
		time.Unix(math.MaxUint32, 0).UTC(),
	} {
		var buf bytes.Buffer
		w := zip.NewWriter(&buf)
		_, err := w.CreateHeader(&zip.FileHeader{Name: "file", Modified: stamp})
		check(t, err)
		check(t, w.Close())
		v := open(t, fsarchive.ZIP, buf.Bytes(), fsarchive.Limits{})
		got, err := v.Lstat(ctx, gofs.MustPath("/file"))
		check(t, err)
		check(t, v.Close())
		if !got.ModTimeKnown || !got.ModTime.Equal(stamp) {
			t.Errorf("got %v, want %v", got.ModTime, stamp.UTC())
		}
	}
}
