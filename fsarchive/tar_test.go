package fsarchive_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/asciimoth/gofs"
	"github.com/asciimoth/gofs/fsarchive"
)

// Keep the same structural counterexamples in the regression and fuzz suites.
type sample struct {
	format fsarchive.Format
	data   []byte
	code   error
}

func badNames(t testing.TB) []sample {
	var cases []sample
	for _, p := range profiles {
		for _, name := range []string{"", "/", "/x", "a//b", "a/./b", "a/../b", "..", "../x", "dir//", "././x"} {
			cases = append(cases, sample{p.format, image(t, p, dir(name)), fsarchive.ErrFormat})
		}
		for _, pair := range [][]record{
			{regular("x", "1"), regular("x", "2")}, {dir("d/"), dir("d/")},
			{regular("a", ""), regular("a/b", "")}, {link("a", "b"), regular("a/b", "")},
		} {
			for range 2 {
				cases = append(cases, sample{p.format, image(t, p, pair...), fsarchive.ErrFormat})
				slices.Reverse(pair)
			}
		}
		if p.format == fsarchive.ZIP {
			for _, name := range []string{"./x", "d:x", "A:/x", "a\\b", "valid\x00suffix"} {
				cases = append(cases, sample{p.format, image(t, p, regular(name, "")), fsarchive.ErrFormat})
			}
		} else {
			for _, r := range [][]record{
				{dir("."), dir("./")}, {regular("./x", "1"), regular("x", "2")},
				{alias("a", "missing")}, {alias("a", "b"), alias("b", "a")},
				{alias("a", "../x")}, {alias("a", "d"), dir("d/")}, {link("s", "file"), alias("a", "s")},
			} {
				cases = append(cases, sample{p.format, image(t, p, r...), fsarchive.ErrFormat})
			}
		}
	}
	return cases
}

func fixTar(h []byte) {
	copy(h[148:156], "        ")
	var sum int
	for _, b := range h[:512] {
		sum += int(b)
	}
	copy(h[148:156], fmt.Sprintf("%06o\x00 ", sum))
}

func patch(data []byte, at int, text string) []byte {
	out := bytes.Clone(data)
	copy(out[at:], text)
	return out
}

func tarChange(data []byte, at int, text string) []byte {
	out := patch(data, at, text)
	fixTar(out)
	return out
}

func pax(s string) string {
	for size := len(s) + 3; ; size++ {
		record := fmt.Sprintf("%d %s\n", size, s)
		if len(record) == size {
			return record
		}
	}
}

func control(t testing.TB, kind byte, body string) []byte {
	d := image(t, profiles[0], regular("control", body))
	return tarChange(d[:len(d)-1024], 156, string(kind))
}

func tarSamples(t testing.TB) []sample {
	base := image(t, profiles[0], regular("x", "data"))
	var cases []sample
	for _, d := range [][]byte{
		nil, base[:512], base[:1024], base[:1536], patch(base, 1, "bad"), patch(base, 516, "!"),
		patch(base, 1536, "!"), append(bytes.Clone(base), '!'), patch(base, 156, "S"),
		tarChange(base, 156, "1"), tarChange(base, 0, "x/"),
		tarChange(base, 156, "5"), control(t, 'x', "path=x")[:514],
		control(t, 'x', pax("path=only-control")),
		patch(control(t, 'x', pax("path=a")), 1, "!"),
		tarChange(control(t, 'L', "x"), 124, "\xff"),
		tarChange(control(t, 'x', "bad"), 124, "!"),
	} {
		cases = append(cases, sample{fsarchive.Tar, d, fsarchive.ErrFormat})
	}
	for _, body := range []string{
		"malformed", "+11 path=a\n", pax("path="), pax("path=a") + pax("path=b"),
		pax("path=valid\x00suffix"), pax("path\x00suffix=valid"),
		pax("uid=bad"), pax("gid=bad"), pax("size=-1"), pax("size=+4"),
	} {
		cases = append(cases, sample{fsarchive.Tar, append(control(t, 'x', body), base...), fsarchive.ErrFormat})
	}
	c := control(t, 'x', pax("path=a"))
	for _, d := range [][]byte{
		append(c, append(c, base...)...), append(c, append(control(t, 'L', "long"), base...)...),
		append(control(t, 'L', "x\x00y"), base...),
		// A link target extension conflicts with a regular member.
		append(control(t, 'K', "target\x00"), base...),
		append(control(t, 'x', pax("linkpath=target")), base...),
		append(c, image(t, profiles[0], regular("x", ""), regular("a", ""))...),
	} {
		cases = append(cases, sample{fsarchive.Tar, d, fsarchive.ErrFormat})
	}
	for _, d := range [][]byte{
		tarChange(base, 156, "S"), tarChange(base, 156, "g"), tarChange(base, 156, "?"),
		append(control(t, 'x', pax("hdrcharset=unsupported")), base...),
		append(bytes.Clone(base), base...), append(control(t, 'x', pax("GNU.sparse.size=4")), base...),
	} {
		cases = append(cases, sample{fsarchive.Tar, d, gofs.ErrNotSupported})
	}
	cases = append(cases, sample{fsarchive.Tar, tarChange(c, 124, "00010000000"), fsarchive.ErrLimit})
	// A valid gzip envelope must preserve the admission decision for
	// every malformed or unsupported tar record.
	for _, tc := range cases {
		cases = append(cases, sample{fsarchive.TarGzip, compress(t, tc.data), tc.code})
	}
	z := compress(t, base)
	for _, d := range [][]byte{nil, []byte("bad gzip header"), z[:len(z)-1], append(bytes.Clone(z), '!')} {
		cases = append(cases, sample{fsarchive.TarGzip, d, fsarchive.ErrFormat})
	}
	return append(cases, sample{fsarchive.TarGzip, append(bytes.Clone(z), z...), gofs.ErrNotSupported})
}

func TestPAXDiagnostic(t *testing.T) {
	const key = "vendor.\nkey"
	data := append(control(t, 'x', pax(key+"=value")), image(t, profiles[0], regular("x", ""))...)
	err := rejected(t, fsarchive.Tar, data, fsarchive.Limits{}, gofs.ErrNotSupported)
	if strings.Contains(err.Error(), "\n") || !strings.Contains(err.Error(), `"vendor.\nkey"`) {
		t.Fatal(err)
	}
}

func TestTarEffectiveNameOnFailure(t *testing.T) {
	base := image(t, profiles[0], regular("placeholder", ""))
	// Even a rejected ustar header can identify the intended member
	// when the same basename occurs in several directories.
	prefixed := tarChange(base, 345, "sub")
	bad := tarChange(prefixed, 100, "invalid")
	if err := rejected(t, fsarchive.Tar, bad, fsarchive.Limits{}, fsarchive.ErrFormat); !strings.Contains(err.Error(), `member "sub/placeholder"`) {
		t.Fatal(err)
	}
	for _, headers := range [][]byte{
		control(t, 'x', pax("path=actual")+pax("linkpath=invalid")),
		control(t, 'x', pax("path=actual")+pax("uid=invalid")),
		append(control(t, 'L', "actual\x00"), control(t, 'K', "invalid\x00")...),
	} {
		data := append(headers, prefixed...)
		err := rejected(t, fsarchive.Tar, data, fsarchive.Limits{}, fsarchive.ErrFormat)
		if !errors.Is(err, tar.ErrHeader) || !strings.Contains(err.Error(), `member "actual"`) {
			t.Fatal(err)
		}
	}
	// End blocks cannot stand in for the member after a control record.
	data := append(control(t, 'x', pax("path=actual")), make([]byte, 1024)...)
	err := rejected(t, fsarchive.Tar, data, fsarchive.Limits{MaxRecords: 1}, fsarchive.ErrFormat)
	if !errors.Is(err, io.ErrUnexpectedEOF) || !strings.Contains(err.Error(), `member "actual"`) {
		t.Fatal(err)
	}
}

func TestRejectedImages(t *testing.T) {
	for _, group := range []struct {
		name  string
		cases []sample
	}{
		{"names", badNames(t)},
		{"tar", tarSamples(t)},
		{"zip", zipSamples(t)},
	} {
		for i, c := range group.cases {
			t.Run(fmt.Sprintf("%s/%d", group.name, i), func(t *testing.T) {
				rejected(t, c.format, c.data, fsarchive.Limits{}, c.code)
			})
		}
	}
}

func TestTarFraming(t *testing.T) {
	base := image(t, profiles[0], regular("file", "data"))
	// The four-byte payload still fits if a permissive parser stops at
	// the first NUL. Recompute the checksum to isolate field validation.
	for _, off := range []int{100, 108, 116, 124, 136, 329, 337} {
		bad := tarChange(base, off, "4\x007")
		for _, format := range []fsarchive.Format{fsarchive.Tar, fsarchive.TarGzip} {
			data := bad
			if format == fsarchive.TarGzip {
				data = compress(t, bad)
			}
			err := rejected(t, format, data, fsarchive.Limits{}, fsarchive.ErrFormat)
			if !errors.Is(err, tar.ErrHeader) {
				t.Fatal(off, err)
			}
		}
	}
	// A V7 header ends before the extended device fields. Unused bytes
	// there can affect the checksum but have no numeric interpretation.
	v7 := tarChange(base, 257, "\x00\x00\x00\x00\x00\x00")
	v := open(t, fsarchive.Tar, tarChange(v7, 329, "4\x007"), fsarchive.Limits{})
	contents(t, file(t, v, "/file"), "data")
	check(t, v.Close())
	for _, reserved := range []byte{0x20, 0x40, 0x80} {
		data := compress(t, base)
		data[3] |= reserved
		err := rejected(t, fsarchive.TarGzip, data, fsarchive.Limits{}, fsarchive.ErrFormat)
		if !errors.Is(err, gzip.ErrHeader) {
			t.Fatal(err)
		}
	}
}

func TestGzipSuffix(t *testing.T) {
	first := compress(t, image(t, profiles[0], regular("file", "data")))
	// A gzip image must contain at least one complete member.
	err := rejected(t, fsarchive.TarGzip, nil, fsarchive.Limits{}, fsarchive.ErrFormat)
	if !errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) {
		t.Fatal(err)
	}
	join := func(suffix []byte) []byte { return slices.Concat(first, suffix) }
	// A magic number alone does not identify another member. Check the
	// complete header, including optional fields, before refusing it.
	for _, tc := range []struct {
		suffix []byte
		cause  error
	}{
		{[]byte("garbage"), gzip.ErrHeader},
		{[]byte{0x00}, gzip.ErrHeader},
		{[]byte{0x1f, 0x00}, gzip.ErrHeader},
		{first[:1], io.ErrUnexpectedEOF},
		{first[:2], io.ErrUnexpectedEOF},
		{patch(first, 2, "\x00"), gzip.ErrHeader},
		{patch(first[:10], 3, "\x20"), gzip.ErrHeader},
		{patch(first[:10], 3, "\x08"), io.ErrUnexpectedEOF}, // Missing filename.
	} {
		err := rejected(t, fsarchive.TarGzip, join(tc.suffix), fsarchive.Limits{}, fsarchive.ErrFormat)
		var op *gofs.OpError
		if !errors.Is(err, tc.cause) || !errors.As(err, &op) || op.Stage != "gzip suffix" {
			t.Errorf("got %v, want cause %v", err, tc.cause)
		}
	}
	rejected(t, fsarchive.TarGzip, join(first), fsarchive.Limits{}, gofs.ErrNotSupported)
}

func TestTarTextFields(t *testing.T) {
	base := image(t, profiles[0], regular("file", "data"))
	sym := image(t, profiles[0], link("sym", "file"))
	hard := image(t, profiles[0], alias("alias", "file"), regular("file", "data"))
	// Recompute checksums so the only defect is text hidden behind
	// the terminator. A truncated hard link would bind to a real file.
	for _, data := range [][]byte{
		tarChange(base, 0, "file\x00suffix"),
		tarChange(base, 345, "sub\x00suffix"),
		tarChange(base, 157, "file\x00suffix"),
		tarChange(sym, 157, "file\x00suffix"),
		tarChange(hard, 157, "file\x00suffix"),
		// Control records are hidden from the tree, but their own
		// fixed-width fields still have to be well formed.
		append(tarChange(control(t, 'x', pax("path=actual")), 0, "control\x00suffix"), base...),
		append(tarChange(control(t, 'L', "actual\x00"), 345, "sub\x00suffix"), base...),
		append(tarChange(control(t, 'K', "file\x00"), 0, "control\x00suffix"), sym...),
		append(tarChange(control(t, 'K', "file\x00"), 157, "file\x00suffix"), sym...),
		// An override can replace a placeholder, but cannot repair
		// malformed padding in the physical header.
		append(control(t, 'x', pax("path=actual")), tarChange(base, 0, "file\x00suffix")...),
		append(control(t, 'L', "actual\x00"), tarChange(base, 345, "sub\x00suffix")...),
		append(control(t, 'x', pax("linkpath=actual")), tarChange(sym, 157, "file\x00suffix")...),
		append(control(t, 'K', "file\x00"), tarChange(hard, 157, "file\x00suffix")...),
	} {
		for _, format := range []fsarchive.Format{fsarchive.Tar, fsarchive.TarGzip} {
			if format == fsarchive.TarGzip {
				data = compress(t, data)
			}
			err := rejected(t, format, data, fsarchive.Limits{}, fsarchive.ErrFormat)
			if !errors.Is(err, tar.ErrHeader) {
				t.Fatal(err)
			}
		}
	}
	// Full-width fields have no terminator. A final space belongs to
	// the name, even when it is followed by NUL padding.
	name := strings.Repeat("a", 99) + " "
	v := open(t, fsarchive.Tar, image(t, profiles[0], regular(name, "full"), regular("a ", "short")), fsarchive.Limits{})
	contents(t, file(t, v, "/"+name), "full")
	contents(t, file(t, v, "/a "), "short")
	check(t, v.Close())
}

func TestTarMissingChecksum(t *testing.T) {
	// A V7 header with an old-style signed checksum of zero. The name
	// contributes 120, the checksum spaces 256 and the last bytes -376.
	// An explicitly encoded zero is valid. A blank checksum is absent.
	data := make([]byte, 3*512)
	data[0] = 'x'
	copy(data[509:], "\x80\x80\x88")
	v := open(t, fsarchive.Tar, patch(data, 148, "000000\x00 "), fsarchive.Limits{})
	contents(t, file(t, v, "/x"), "")
	check(t, v.Close())
	rejected(t, fsarchive.Tar, data, fsarchive.Limits{}, fsarchive.ErrFormat)
}

func TestTarExtendedTimes(t *testing.T) {
	base := image(t, profiles[0], regular("file", "data"))
	gnu := tarChange(base, 257, "ustar  \x00")
	star := tarChange(base, 508, "tar\x00")
	// GNU access and change times occupy the start of the ustar prefix.
	// A malformed timestamp must never become part of the member name.
	for _, tc := range []struct {
		data []byte
		at   int
	}{{gnu, 345}, {gnu, 357}, {star, 476}, {star, 488}} {
		for _, stamp := range []string{"prefix", "1\x002", "\x80\x01", "\xff\xfe"} {
			bad := tarChange(tc.data, tc.at, stamp)
			err := rejected(t, fsarchive.Tar, bad, fsarchive.Limits{}, fsarchive.ErrFormat)
			if !errors.Is(err, tar.ErrHeader) || !strings.Contains(err.Error(), `member "file"`) {
				t.Fatal(tc.at, err)
			}
		}
		for _, stamp := range []string{"00000000001\x00", "\x80", strings.Repeat("\xff", 12)} {
			v := open(t, fsarchive.Tar, tarChange(tc.data, tc.at, stamp), fsarchive.Limits{})
			contents(t, file(t, v, "/file"), "data")
			check(t, v.Close())
		}
	}
}

func TestTarExtensions(t *testing.T) {
	for _, format := range []tar.Format{tar.FormatUSTAR, tar.FormatGNU, tar.FormatPAX} {
		name := strings.Repeat("p", 110) + "/file"
		var out bytes.Buffer
		w := tar.NewWriter(&out)
		check(t, w.WriteHeader(&tar.Header{Name: name, Size: 1, Format: format}))
		_, err := w.Write([]byte("x"))
		check(t, err)
		if format != tar.FormatUSTAR {
			check(t, w.WriteHeader(&tar.Header{Name: "alias", Typeflag: tar.TypeLink, Linkname: name, Format: format}))
		}
		check(t, w.Close())
		v := open(t, fsarchive.Tar, out.Bytes(), fsarchive.Limits{})
		contents(t, file(t, v, "/"+name), "x")
		if format != tar.FormatUSTAR {
			contents(t, file(t, v, "/alias"), "x")
		}
		check(t, v.Close())
	}
	mixed := append(control(t, 'L', "long-name\x00"), control(t, 'x', pax("linkpath=effective"))...)
	mixed = append(mixed, image(t, profiles[0], link("name", "target"))...)
	view := open(t, fsarchive.Tar, mixed, fsarchive.Limits{})
	target, err := view.Readlink(ctx, gofs.MustPath("/long-name"))
	check(t, err)
	if target.String() != "effective" {
		t.Fatal(target)
	}
	check(t, view.Close())
	// PAX size selects four bytes even though the base header says zero.
	base := tarChange(image(t, profiles[0], regular("x", "data")), 124, "00000000000")
	data := append(control(t, 'x', pax("hdrcharset=BINARY")+pax("path=effective")+pax("size=4")+pax("uid=99")), base...)
	v := open(t, fsarchive.Tar, data, fsarchive.Limits{})
	contents(t, file(t, v, "/effective"), "data")
	_, err = v.Lstat(ctx, gofs.MustPath("/x"))
	want(t, err, gofs.ErrNotExist)
	check(t, v.Close())
	rejected(t, fsarchive.Tar, data, fsarchive.Limits{MaxRecords: 1}, fsarchive.ErrLimit)
	rejected(t, fsarchive.Tar, data, fsarchive.Limits{MaxMetadataBytes: 512}, fsarchive.ErrLimit)
	err = rejected(t, fsarchive.Tar, data[:1537], fsarchive.Limits{}, fsarchive.ErrFormat)
	var op *gofs.OpError
	if !errors.Is(err, io.ErrUnexpectedEOF) || !errors.As(err, &op) || op.Stage != "tar extent" {
		t.Fatal(err)
	}
	z := compress(t, data)
	z[len(z)-8] ^= 1
	err = rejected(t, fsarchive.TarGzip, z, fsarchive.Limits{}, fsarchive.ErrFormat)
	if !errors.Is(err, gzip.ErrChecksum) {
		t.Fatal(err)
	}
}

func TestTarExtensionLimits(t *testing.T) {
	name := strings.Repeat("n", 150)
	target := strings.Repeat("t", 200)
	base := image(t, profiles[0], link("base", "short"))
	for _, headers := range [][]byte{
		control(t, 'x', pax("path="+name)+pax("linkpath="+target)),
		append(control(t, 'L', name+"\x00"), control(t, 'K', target+"\x00")...),
	} {
		data := append(headers, base...)
		for _, format := range []fsarchive.Format{fsarchive.Tar, fsarchive.TarGzip} {
			if format == fsarchive.TarGzip {
				data = compress(t, data)
			}
			exact := fsarchive.Limits{MaxNameBytes: int64(len(name)), MaxLinkBytes: int64(len(target))}
			v := open(t, format, data, exact)
			got, err := v.Readlink(ctx, gofs.MustPath("/"+name))
			check(t, err)
			check(t, v.Close())
			if got.String() != target {
				t.Fatal(got)
			}
			for stage, limits := range map[string]fsarchive.Limits{
				"names":      {MaxNameBytes: exact.MaxNameBytes - 1},
				"link bytes": {MaxLinkBytes: exact.MaxLinkBytes - 1},
			} {
				err := rejected(t, format, data, limits, fsarchive.ErrLimit)
				var op *gofs.OpError
				if !errors.As(err, &op) || op.Stage != stage || !strings.Contains(err.Error(), name) {
					t.Fatalf("lost %s diagnostic for %q: %v", stage, name, err)
				}
			}
		}
	}
}
