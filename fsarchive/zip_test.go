package fsarchive_test

import (
	"archive/zip"
	"bytes"
	"compress/flate"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"io"
	"math"
	"strings"
	"testing"

	"github.com/asciimoth/gofs"
	"github.com/asciimoth/gofs/fsarchive"
)

var le = binary.LittleEndian

// Assemble a single member without a descriptor to vary local and central
// declarations independently. No library reader repairs malformed fixtures.
func stored(name string, body, extra []byte) []byte {
	local := make([]byte, 30)
	c := make([]byte, 46)
	crc := crc32.ChecksumIEEE(body)
	for _, header := range [][]byte{local, c} {
		off := 14
		if len(header) == 46 {
			off = 16
		}
		le.PutUint32(header[off:], crc)
		le.PutUint32(header[off+4:], uint32(len(body)))
		le.PutUint32(header[off+8:], uint32(len(body)))
		le.PutUint16(header[off+12:], uint16(len(name)))
	}
	le.PutUint32(local, 0x04034b50)
	le.PutUint32(c, 0x02014b50)
	le.PutUint16(c[30:], uint16(len(extra)))
	local = append(append(local, name...), body...)
	c = append(append(c, name...), extra...)
	end := make([]byte, 22)
	le.PutUint32(end, 0x06054b50)
	le.PutUint16(end[8:], 1)
	le.PutUint16(end[10:], 1)
	le.PutUint32(end[12:], uint32(len(c)))
	le.PutUint32(end[16:], uint32(len(local)))
	return append(append(local, c...), end...)
}

func central(data []byte) int { return int(le.Uint32(data[len(data)-6:])) }

// Insert a local extra field into a single-member image from stored.
func withLocalExtra(d, extra []byte) []byte {
	start := 30 + int(le.Uint16(d[26:]))
	le.PutUint16(d[28:], uint16(len(extra)))
	le.PutUint32(d[len(d)-6:], uint32(central(d)+len(extra)))
	out := append(d[:start:start], extra...)
	return append(out, d[start:]...)
}

func TestZIPEndInComment(t *testing.T) {
	for _, data := range [][]byte{stored("f", []byte("data"), nil), wideZIP()} {
		// A binary comment may contain an end signature and even a
		// matching comment length. Its offsets must make sense too.
		comment := make([]byte, 22)
		le.PutUint32(comment, 0x06054b50)
		le.PutUint16(data[len(data)-2:], uint16(len(comment)))
		d := append(data, comment...)
		v := open(t, fsarchive.ZIP, d, fsarchive.Limits{})
		contents(t, file(t, v, "/f"), "data")
		check(t, v.Close())

		// The extent fits, but the candidate points at a local header.
		// Neither zero nor one record can describe those bytes.
		end := d[len(data):]
		le.PutUint32(end[12:], uint32(len(data)))
		for _, count := range []uint16{0, 1} {
			le.PutUint16(end[8:], count)
			le.PutUint16(end[10:], count)
			v = open(t, fsarchive.ZIP, d, fsarchive.Limits{})
			contents(t, file(t, v, "/f"), "data")
			check(t, v.Close())
		}

		// Two plausible directories would expose different trees.
		clear(end[8:16])
		le.PutUint32(end[16:], uint32(len(data)))
		rejected(t, fsarchive.ZIP, d, fsarchive.Limits{}, fsarchive.ErrFormat)
	}
}

func TestZIPTrailingPadding(t *testing.T) {
	// Some writers pad piped output to a block boundary. In a ZIP these
	// bytes belong to the image only if declared as the archive comment.
	for _, data := range [][]byte{stored("f", []byte("data"), nil), wideZIP()} {
		padded := append(data, make([]byte, 10240-len(data))...)
		err := rejected(t, fsarchive.ZIP, padded, fsarchive.Limits{}, fsarchive.ErrFormat)
		if !errors.Is(err, zip.ErrFormat) || errors.Is(err, io.ErrUnexpectedEOF) {
			t.Errorf("undeclared padding reported as %v", err)
		}
		le.PutUint16(padded[len(data)-2:], uint16(len(padded)-len(data)))
		err = rejected(t, fsarchive.ZIP, padded[:len(padded)-1], fsarchive.Limits{}, fsarchive.ErrFormat)
		if !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Errorf("truncated comment reported as %v", err)
		}
		v := open(t, fsarchive.ZIP, padded, fsarchive.Limits{})
		contents(t, file(t, v, "/f"), "data")
		check(t, v.Close())
	}
}

func wideZIP() []byte {
	extra := make([]byte, 32)
	le.PutUint16(extra, 1)
	le.PutUint16(extra[2:], 28)
	le.PutUint64(extra[4:], 4)
	le.PutUint64(extra[12:], 4)
	data := stored("f", []byte("data"), extra)
	c := central(data)
	for _, at := range []int{20, 24, 42} {
		le.PutUint32(data[c+at:], math.MaxUint32)
	}
	le.PutUint16(data[c+34:], math.MaxUint16)
	return withZIP64End(data, true)
}

func withZIP64End(data []byte, sentinels bool) []byte {
	c := central(data)
	record := make([]byte, 76)
	le.PutUint32(record, 0x06064b50)
	le.PutUint64(record[4:], 44)
	le.PutUint16(record[12:], 45)
	le.PutUint16(record[14:], 45)
	le.PutUint64(record[24:], 1)
	le.PutUint64(record[32:], 1)
	le.PutUint64(record[40:], uint64(len(data)-22-c))
	le.PutUint64(record[48:], uint64(c))
	le.PutUint32(record[56:], 0x07064b50)
	le.PutUint64(record[64:], uint64(len(data)-22))
	le.PutUint32(record[72:], 1)
	end := bytes.Clone(data[len(data)-22:])
	if sentinels {
		for i := 8; i < 20; i++ {
			end[i] = 0xff
		}
	}
	return append(append(data[:len(data)-22], record...), end...)
}

func TestZIP64DiskFields(t *testing.T) {
	// Each legacy field can independently contain the real value or
	// a sentinel. Only the ZIP64 record supplies the missing values.
	for mask := range 16 {
		d := wideZIP()
		end := d[len(d)-22:]
		for i, value := range []uint16{0, 0, 1, 1} {
			if mask&(1<<i) != 0 {
				value = math.MaxUint16
			}
			le.PutUint16(end[4+2*i:], value)
		}
		v := open(t, fsarchive.ZIP, d, fsarchive.Limits{})
		contents(t, file(t, v, "/f"), "data")
		check(t, v.Close())
	}
	// Sentinels must not hide a real second disk or inconsistent counts.
	d := wideZIP()
	end := len(d) - 22
	le.PutUint32(d[end+4:], math.MaxUint32)
	for _, at := range []int{end + 4, end + 6, end - 76 + 16, end - 76 + 20, end - 20 + 4} {
		rejected(t, fsarchive.ZIP, patch(d, at, "\x01\x00"), fsarchive.Limits{}, gofs.ErrNotSupported)
	}
	for _, at := range []int{end + 8, end + 10} {
		rejected(t, fsarchive.ZIP, patch(d, at, "\x02\x00"), fsarchive.Limits{}, fsarchive.ErrFormat)
	}
	legacy := stored("f", []byte("data"), nil)
	end = len(legacy) - 22
	rejected(t, fsarchive.ZIP, patch(legacy, end+4, "\xff\xff"), fsarchive.Limits{}, gofs.ErrNotSupported)
	rejected(t, fsarchive.ZIP, patch(legacy, end+8, "\xff\xff"), fsarchive.Limits{}, fsarchive.ErrFormat)
}

func TestZIP64SizeFields(t *testing.T) {
	// Local ZIP64 sizes are a pair. The central directory replaces
	// each size independently, including for the same member.
	extra := make([]byte, 20)
	le.PutUint16(extra, 1)
	le.PutUint16(extra[2:], 16)
	le.PutUint64(extra[4:], 4)
	le.PutUint64(extra[12:], 4)
	single := bytes.Clone(extra[:12])
	le.PutUint16(single[2:], 8)
	// Even with both placeholders, a truncated pair cannot supply
	// the local sizes.
	short := withLocalExtra(stored("f", []byte("data"), nil), single)
	le.PutUint64(short[18:], math.MaxUint64)
	rejected(t, fsarchive.ZIP, short, fsarchive.Limits{}, fsarchive.ErrFormat)
	for _, off := range []int{18, 22} {
		bad := withLocalExtra(stored("f", []byte("data"), nil), single)
		le.PutUint32(bad[off:], math.MaxUint32)
		rejected(t, fsarchive.ZIP, bad, fsarchive.Limits{}, fsarchive.ErrFormat)

		d := withLocalExtra(stored("f", []byte("data"), single), extra)
		le.PutUint32(d[18:], math.MaxUint32)
		le.PutUint32(d[22:], math.MaxUint32)
		le.PutUint32(d[central(d)+off+2:], math.MaxUint32)
		v := open(t, fsarchive.ZIP, d, fsarchive.Limits{})
		contents(t, file(t, v, "/f"), "data")
		check(t, v.Close())
	}
}

// bsdtar --options zip:zip64 uses version 4.5 and zero local sizes
// even for small files. Only the descriptor and directory end are wide.
func forcedZIP64(t testing.TB, body string) []byte {
	d := image(t, profiles[3], regular("f", body))
	c := central(d)
	le.PutUint16(d[4:], 45)
	le.PutUint16(d[c+6:], 45)
	le.PutUint32(d[len(d)-6:], uint32(c+8))
	var sizes [16]byte
	le.PutUint64(sizes[:], uint64(le.Uint32(d[c-8:])))
	le.PutUint64(sizes[8:], uint64(le.Uint32(d[c-4:])))
	out := append(d[:c-8:c-8], sizes[:]...)
	return withZIP64End(append(out, d[c:]...), false)
}

func TestForcedZIP64Descriptors(t *testing.T) {
	// Neither a ZIP64 end nor a 4.5 version alone changes the width of
	// a small entry's descriptor.
	narrow := image(t, profiles[3], regular("f", "data"))
	version45 := bytes.Clone(narrow)
	le.PutUint16(version45[4:], 45)
	le.PutUint16(version45[central(version45)+6:], 45)
	for _, data := range [][]byte{version45, withZIP64End(narrow, false)} {
		v := open(t, fsarchive.ZIP, data, fsarchive.Limits{})
		contents(t, file(t, v, "/f"), "data")
		check(t, v.Close())
	}

	for _, body := range []string{"data", ""} {
		data := forcedZIP64(t, body)
		v := open(t, fsarchive.ZIP, data, fsarchive.Limits{})
		contents(t, file(t, v, "/f"), body)
		check(t, v.Close())

		// A narrow parse misses the last eight bytes for empty files.
		data[central(data)-1] ^= 1
		rejected(t, fsarchive.ZIP, data, fsarchive.Limits{}, fsarchive.ErrFormat)
	}
}

func unsigned(data []byte) []byte {
	// Removing the final signature leaves every local offset unchanged.
	at := bytes.LastIndex(data[:central(data)], []byte("PK\x07\x08"))
	c := central(data)
	out := append(bytes.Clone(data[:at]), data[at+4:]...)
	le.PutUint32(out[len(out)-6:], uint32(c-4))
	return out
}

func zipSamples(t testing.TB) []sample {
	var cases []sample
	add := func(d []byte, code error) { cases = append(cases, sample{fsarchive.ZIP, d, code}) }
	base := stored("x", []byte("data"), nil)
	add(overlappingZIP(), fsarchive.ErrFormat)
	c, end := central(base), len(base)-22
	for _, i := range []int{0, 6, 8, 14, 18, 22, 26, 30, c, c + 20, c + 28, c + 30, c + 42, end, end + 8, end + 12, end + 16} {
		add(patch(base, i, "\x7f"), fsarchive.ErrFormat)
	}
	add(patch(base, end+8, "\x00\x00\x00\x00"), fsarchive.ErrFormat)
	// A valid first record cannot hide a damaged or uncounted second one.
	pair := image(t, profiles[2], regular("a", "first"), regular("b", "second"))
	first := central(pair)
	second := first + 46 + len("a") + int(le.Uint16(pair[first+30:]))
	add(patch(pair, second, "!"), fsarchive.ErrFormat)
	add(patch(pair, len(pair)-22+8, "\x01\x00\x01\x00"), fsarchive.ErrFormat)
	for _, i := range []int{end + 4, c + 8, c + 10, c + 34} {
		add(patch(base, i, "\x01"), gofs.ErrNotSupported)
	}
	add(patch(patch(base, c+9, "\x08"), c+46, "\xff"), fsarchive.ErrFormat)
	add(patch(base, c+42, "\xff\xff\xff\xff"), fsarchive.ErrFormat)
	add(patch(base, c+38, "\x10"), fsarchive.ErrFormat)
	unix := patch(base, c+5, "\x03")
	add(patch(unix, c+41, "\x40"), fsarchive.ErrFormat)
	add(patch(unix, c+41, "\x10"), fsarchive.ErrFormat)
	add(patch(unix, c+41, "\xc0"), gofs.ErrNotSupported)
	for _, extra := range []string{"x", "\x01\x00\x05\x00", "\x01\x00\x01\x00x", "\x01\x00\x00\x00\x01\x00\x00\x00"} {
		add(stored("x", nil, []byte(extra)), fsarchive.ErrFormat)
	}
	missing := stored("x", nil, []byte{1, 0, 0, 0})
	add(patch(missing, central(missing)+34, "\xff\xff"), fsarchive.ErrFormat)
	add(patch(missing, central(missing)+24, "\xff\xff\xff\xff"), fsarchive.ErrFormat)
	wide := wideZIP()
	at := len(wide) - 98
	for _, i := range []int{at, at + 4, at + 24, at + 40, at + 48, at + 64, at + 84} {
		add(patch(wide, i, "\xaa"), fsarchive.ErrFormat)
	}
	for _, i := range []int{at + 16, at + 60, at + 72} {
		add(patch(wide, i, "\x02"), gofs.ErrNotSupported)
	}
	add(patch(wide, at+64, "\xff\xff\xff\xff\xff\xff\xff\xff"), fsarchive.ErrFormat)
	for _, p := range profiles[2:] {
		d := image(t, p, regular("f", "data"))
		for _, i := range []int{14, central(d) - 1, central(d) - 16} {
			add(patch(d, i, "\x55"), fsarchive.ErrFormat)
		}
		add(patch(d, central(d)+20, "\xff\xff\xff\x7f"), fsarchive.ErrFormat)
		d = image(t, p, regular("x", "data"), regular("x", "data"))
		first := central(d)
		second := first + 46 + 1 + int(le.Uint16(d[first+30:]))
		add(patch(d, second+42, "\x00\x00\x00\x00"), fsarchive.ErrFormat)
	}
	add(patch(image(t, profiles[2], regular("x", "data")), 18, strings.Repeat("\xff", 8)), fsarchive.ErrFormat)
	add(patch(image(t, profiles[2], dir("d/")), 14, "\x01"), fsarchive.ErrFormat)
	return cases
}

func TestZIPVariants(t *testing.T) {
	for _, data := range [][]byte{
		wideZIP(), ntfsZIP(),
		unsigned(image(t, profiles[2], regular("f", "data"))),
		unsigned(image(t, profiles[3], regular("f", "data"))),
	} {
		v := open(t, fsarchive.ZIP, data, fsarchive.Limits{})
		contents(t, file(t, v, "/f"), "data")
		check(t, v.Close())
	}
}

func TestZIPDescriptorSignatureAsCRC(t *testing.T) {
	// Use the signature value as the declared CRC in both records.
	// Matching framing must pass capture, even when the descriptor
	// starts with the CRC itself. The payload check still has to fail.
	for _, p := range profiles[2:] {
		base := image(t, p, regular("f", "data"))
		for _, data := range [][]byte{base, unsigned(base)} {
			c := central(data)
			le.PutUint32(data[c-12:], 0x08074b50)
			le.PutUint32(data[c+16:], 0x08074b50)
			checkBadFileCRC(t, p, data, "data")
		}
	}
}

func corruptCRC(data []byte) []byte {
	out := bytes.Clone(data)
	c := central(data)
	out[c+16] ^= 1
	out[c-12] ^= 1
	return out
}

func checkBadFileCRC(t *testing.T, p profile, d []byte, body string) {
	t.Helper()
	v := open(t, p.format, d, fsarchive.Limits{MaxDecoders: 1})
	for range 2 {
		f, err := v.Open(ctx, gofs.MustPath("/f"), gofs.OpenOptions{})
		if p.method == zip.Deflate {
			check(t, err)
			data, readErr := io.ReadAll(f)
			if string(data) != body {
				t.Fatal(data)
			}
			_, err = f.Read(make([]byte, 1))
			if err != readErr {
				t.Fatal("terminal failure changed", readErr, err)
			}
			check(t, f.Close())
		} else if f != nil {
			t.Fatal("returned unverified section")
		}
		want(t, err, fsarchive.ErrFormat)
		opName, stage := "Open", "stored CRC"
		if p.method == zip.Deflate {
			opName, stage = "Read", "deflate"
		}
		var op *gofs.OpError
		if !errors.Is(err, zip.ErrChecksum) || !errors.As(err, &op) || op.Path.String() != "/f" || op.Op != opName || op.Stage != stage {
			t.Fatal(err)
		}
	}
	check(t, v.Close())
}

func TestIntegrityTiming(t *testing.T) {
	for _, p := range profiles[2:] {
		for _, body := range []string{"", "payload"} {
			d := corruptCRC(image(t, p, link("sym", body)))
			err := rejected(t, fsarchive.ZIP, d, fsarchive.Limits{}, fsarchive.ErrFormat)
			if !errors.Is(err, zip.ErrChecksum) {
				t.Fatal(err)
			}
			d = corruptCRC(image(t, p, regular("f", body)))
			checkBadFileCRC(t, p, d, body)
		}
	}
	// Lie consistently in the descriptor and central directory. Decoding
	// must still detect extra output, early EOF and unused compressed bytes.
	for _, size := range []int{0, 3, 7, 6} {
		d := wrongLength(t, size)
		v := open(t, fsarchive.ZIP, d, fsarchive.Limits{})
		f := file(t, v, "/f")
		got, err := io.ReadAll(f)
		want(t, err, fsarchive.ErrFormat)
		if string(got) != "abcdef"[:min(6, size)] {
			t.Fatal(got)
		}
		check(t, f.Close())
		check(t, v.Close())
	}
}

func ntfsZIP() []byte {
	ntfs := make([]byte, 36)
	ntfs[0], ntfs[2], ntfs[8], ntfs[10] = 10, 32, 1, 24
	le.PutUint64(ntfs[12:], 116444736000000000)
	return stored("f", []byte("data"), ntfs)
}

func wrongLength(t testing.TB, size int) []byte {
	d := image(t, profiles[3], regular("f", "abcdef"))
	c := central(d)
	d[c+24], d[c-4] = byte(size), byte(size)
	if size == 6 {
		d[c+20]++
		d[c-8]++
		d = append(append(bytes.Clone(d[:c-16]), 0), d[c-16:]...)
		le.PutUint32(d[len(d)-6:], uint32(c+1))
	}
	return d
}

// The inner local record is also the outer member's payload. Both entries
// have valid names, matching local headers and correct CRCs in isolation.
func overlappingZIP() []byte {
	inner := stored("inner", []byte("content"), nil)
	outer := stored("outer", inner[:central(inner)], nil)
	c := central(outer)
	innerRecord := inner[central(inner) : len(inner)-22]
	le.PutUint32(innerRecord[42:], uint32(c-central(inner)))
	end := outer[len(outer)-22:]
	le.PutUint16(end[8:], 2)
	le.PutUint16(end[10:], 2)
	le.PutUint32(end[12:], le.Uint32(end[12:])+uint32(len(innerRecord)))
	out := append(outer[:len(outer)-22:len(outer)-22], innerRecord...)
	return append(out, end...)
}

func TestZIPAdmissionOrder(t *testing.T) {
	for _, p := range profiles[2:] {
		// A link beyond the depth budget should never be decoded.
		data := corruptCRC(image(t, p, link("d/l", "target")))
		rejected(t, p.format, data, fsarchive.Limits{MaxDepth: 1}, fsarchive.ErrLimit)
		err := rejected(t, p.format, data, fsarchive.Limits{}, fsarchive.ErrFormat)
		var op *gofs.OpError
		if !errors.As(err, &op) || op.Op != "fsarchive.Open" || op.Stage != "ZIP metadata" || !errors.Is(err, zip.ErrChecksum) {
			t.Fatalf("unexpected admission diagnostic %v", err)
		}
		if errors.As(op.Err, &op) || !strings.Contains(err.Error(), `member "d/l"`) {
			t.Fatalf("expected one capture operation identifying the link, got %v", err)
		}
	}
}

func TestZIPMetadataReuse(t *testing.T) {
	// Exercise a multi-chunk link, an empty stream and a fresh CRC after
	// each reset. Capture must leave the single slot free for file opens.
	first := strings.Repeat("../", 15000)
	data := image(t, profiles[3], link("first", first), link("empty", ""),
		regular("file", "payload"), link("last", "file"))
	limits := fsarchive.Limits{MaxDecoders: 1}
	v := open(t, fsarchive.ZIP, data, limits)
	for name, text := range map[string]string{"/first": first, "/empty": "", "/last": "file"} {
		got, err := v.Readlink(ctx, gofs.MustPath(name))
		check(t, err)
		if got.String() != text {
			t.Fatalf("wrong target for %s", name)
		}
	}
	contents(t, file(t, v, "/file"), "payload")
	check(t, v.Close())

	// Change the last CRC in both the directory and the descriptor.
	c := central(data)
	last := bytes.LastIndex(data[c:], []byte("PK\x01\x02")) + c
	data[last+16] ^= 1
	data[c-12] ^= 1
	err := rejected(t, fsarchive.ZIP, data, limits, fsarchive.ErrFormat)
	if !errors.Is(err, zip.ErrChecksum) || !strings.Contains(err.Error(), `member "last"`) {
		t.Fatal(err)
	}
}

func TestCorruptDeflateLifetime(t *testing.T) {
	// Leave enough unread output that the first byte cannot certify EOF.
	body := string(bytes.Repeat([]byte("block"), 16000))
	d := corruptCRC(image(t, profiles[3], regular("file", body)))
	v := open(t, fsarchive.ZIP, d, fsarchive.Limits{MaxDecoders: 1})
	early := file(t, v, "/file")
	var buf [1]byte
	n, err := early.Read(buf[:])
	check(t, err)
	if n != 1 || buf[0] != body[0] {
		t.Fatal(n, buf)
	}
	check(t, early.Close())

	failed := file(t, v, "/file")
	count, err := io.Copy(io.Discard, failed)
	want(t, err, fsarchive.ErrFormat)
	if !errors.Is(err, zip.ErrChecksum) || count != int64(len(body)) {
		t.Fatal(count, err)
	}

	// Terminal failure itself releases the slot. The original file remains
	// closable and must keep returning the same error without consuming it.
	next := file(t, v, "/file")
	n, again := failed.Read(buf[:])
	if n != 0 || again != err {
		t.Fatal(n, again)
	}
	check(t, failed.Close())
	_, err = v.Open(ctx, gofs.MustPath("/file"), gofs.OpenOptions{})
	want(t, err, fsarchive.ErrLimit)
	var op *gofs.OpError
	if !errors.As(err, &op) || op.Op != "Open" || op.Stage != "decoders" || op.Path.String() != "/file" {
		t.Fatal(err)
	}
	check(t, next.Close())
	check(t, v.Close())
}

func TestUnsignedZIP64Descriptor(t *testing.T) {
	data := unsigned(fixture(t, "tree", fsarchive.ZIP))
	v := open(t, fsarchive.ZIP, data, fsarchive.Limits{})
	checkLogo(t, file(t, v, "/assets/logo"))
	check(t, v.Close())
}

func corruptBlock(t testing.TB) []byte {
	data := image(t, profiles[3], regular("f", "payload"))
	start := 30 + int(le.Uint16(data[26:])) + int(le.Uint16(data[28:]))
	data[start] |= 6 // Reserved Deflate block type.
	return data
}

func TestDeflateCause(t *testing.T) {
	v := open(t, fsarchive.ZIP, corruptBlock(t), fsarchive.Limits{})
	f := file(t, v, "/f")
	data, err := io.ReadAll(f)
	want(t, err, fsarchive.ErrFormat)
	var cause flate.CorruptInputError
	if len(data) != 0 || !errors.As(err, &cause) {
		t.Fatal(data, err)
	}
	check(t, f.Close())
	check(t, v.Close())
}
