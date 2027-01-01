package fsarchive_test

import (
	"archive/zip"
	"bytes"
	"errors"
	"io"
	"math"
	"strconv"
	"strings"
	"testing"

	"github.com/asciimoth/gofs"
	"github.com/asciimoth/gofs/fsarchive"
)

func BenchmarkCapture(b *testing.B) {
	// One MiB including the tar header and both end blocks.
	member := regular("file", strings.Repeat("x", 1<<20-3*512))
	for _, p := range profiles {
		b.Run(p.suffix, func(b *testing.B) {
			data := image(b, p, member)
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				v := open(b, p.format, data, fsarchive.Limits{})
				check(b, v.Close())
			}
		})
	}
}

func BenchmarkZIPLinkCapture(b *testing.B) {
	links := make([]record, 1000)
	for i := range links {
		links[i] = link(strconv.Itoa(i), "target")
	}
	data := image(b, profiles[3], links...)
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		v := open(b, fsarchive.ZIP, data, fsarchive.Limits{MaxDecoders: 1})
		check(b, v.Close())
	}
}

func TestFragmentedSource(t *testing.T) {
	for _, p := range profiles {
		body := strings.Repeat("abcdef", 16000)
		data := image(t, p, regular("file", body))
		for _, limit := range []int64{int64(len(data)), math.MaxInt64} {
			// Grow past the first tiny reads, then return EOF with data.
			rest := data
			sizes := []int{1, 3, 21, 4093, 32768}
			src := readerFunc(func(buf []byte) (int, error) {
				n := copy(buf[:min(len(buf), sizes[0])], rest)
				if len(sizes) > 1 {
					sizes = sizes[1:]
				}
				rest = rest[n:]
				if len(rest) == 0 {
					return n, io.EOF
				}
				return n, nil
			})
			v, err := fsarchive.Open(ctx, src, p.format, fsarchive.Limits{MaxInputBytes: limit})
			check(t, err)
			contents(t, file(t, v, "/file"), body)
			check(t, v.Close())
		}
	}
}

func TestBufferedSource(t *testing.T) {
	// Start at a nonzero offset and finish with a partial chunk. The
	// capture owns only the remaining bytes, even after the caller reuses
	// the entire input buffer.
	const prefix = "skip"
	body := strings.Repeat("payload", 10000)
	for _, p := range profiles {
		data := image(t, p, regular("file", body))
		for _, makeReader := range []func([]byte) io.Reader{
			func(b []byte) io.Reader { return bytes.NewReader(b) },
			func(b []byte) io.Reader { return bytes.NewBuffer(b) },
			func(b []byte) io.Reader { return strings.NewReader(string(b)) },
		} {
			raw := append([]byte(prefix), data...)
			src := makeReader(raw)
			_, err := io.CopyN(io.Discard, src, int64(len(prefix)))
			check(t, err)
			v, err := fsarchive.Open(ctx, src, p.format, fsarchive.Limits{MaxInputBytes: int64(len(data))})
			check(t, err)
			clear(raw)
			contents(t, file(t, v, "/file"), body)
			check(t, v.Close())
		}
	}
}

func budgetCases(t testing.TB, p profile) ([]byte, []fsarchive.Limits) {
	data := image(t, p, regular("dir/f", "abcd"), regular("g", "xyz"), link("s", "dir/f"))
	limits := []fsarchive.Limits{
		{MaxInputBytes: int64(len(data) - 1)}, {MaxSpoolBytes: 1}, {MaxRecords: 2},
		{MaxNodes: 1}, {MaxNodes: 4}, {MaxNameBytes: 6}, {MaxMetadataBytes: 1}, {MaxDepth: 1},
		{MaxLinkBytes: 4}, {MaxMemberBytes: 3}, {MaxTotalBytes: 6},
	}
	if p.format == fsarchive.ZIP {
		headers := int64(len(data) - central(data))
		limits = append(limits, fsarchive.Limits{MaxMetadataBytes: headers}, fsarchive.Limits{MaxMetadataBytes: headers + 44})
	}
	return data, limits
}

func TestLimits(t *testing.T) {
	for _, p := range profiles {
		data, limits := budgetCases(t, p)
		for _, l := range limits {
			rejected(t, p.format, data, l, fsarchive.ErrLimit)
		}
		l := fsarchive.Limits{MaxInputBytes: int64(len(data)), MaxNodes: 5, MaxNameBytes: 7, MaxRecords: 3, MaxDepth: 2, MaxMemberBytes: 5, MaxTotalBytes: 7, MaxLinkBytes: 5}
		if p.format == fsarchive.ZIP {
			l.MaxTotalBytes += 5
		}
		v := open(t, p.format, data, l)
		check(t, v.Close())
	}
	// The declared length must be checked without allocating the member.
	d := image(t, profiles[3], regular("x", "data"))
	le.PutUint32(d[central(d)+24:], 1<<31)
	rejected(t, fsarchive.ZIP, d, fsarchive.Limits{}, fsarchive.ErrLimit)
}

func TestMetadataBoundary(t *testing.T) {
	// Tar charges both headers and the exact PAX body. The payload,
	// alignment bytes and end blocks do not consume metadata.
	body := pax("path=file")
	data := append(control(t, 'x', body), image(t, profiles[0], regular("f", "data"))...)
	checkBudget := func(format fsarchive.Format, raw []byte, size int) {
		t.Helper()
		l := fsarchive.Limits{MaxMetadataBytes: int64(size)}
		v := open(t, format, raw, l)
		contents(t, file(t, v, "/file"), "data")
		check(t, v.Close())
		l.MaxMetadataBytes--
		err := rejected(t, format, raw, l, fsarchive.ErrLimit)
		var op *gofs.OpError
		if !errors.As(err, &op) || op.Stage != "metadata" {
			t.Fatal(err)
		}
	}
	checkBudget(fsarchive.Tar, data, 2*512+len(body))
	checkBudget(fsarchive.TarGzip, compress(t, data), 2*512+len(body))

	// Each ZIP has exactly four payload bytes. Count both headers,
	// extras, comments and the actual descriptor width, if present.
	stream := image(t, profiles[2], regular("file", "data"))
	for _, data := range [][]byte{commentZIP(), localTimeZIP(), stream, unsigned(stream)} {
		checkBudget(fsarchive.ZIP, data, len(data)-4)
	}
}

func TestSpoolBoundary(t *testing.T) {
	// The last tar end block counts toward the inflated spool, even when
	// the compressed input is far below the limit.
	for _, p := range profiles {
		t.Run(p.suffix, func(t *testing.T) {
			r := regular("file", strings.Repeat("a", 65536))
			data := image(t, p, r)
			spool := len(data)
			if p.format == fsarchive.TarGzip {
				spool = len(image(t, profiles[0], r))
			}
			limits := fsarchive.Limits{MaxInputBytes: int64(len(data)), MaxSpoolBytes: int64(spool)}
			v := open(t, p.format, data, limits)
			contents(t, file(t, v, "/file"), r.body)
			check(t, v.Close())
			limits.MaxSpoolBytes--
			err := rejected(t, p.format, data, limits, fsarchive.ErrLimit)
			var op *gofs.OpError
			if !errors.As(err, &op) || op.Stage != "spool" {
				t.Fatal(err)
			}
		})
	}
}

func TestZIPLinkBytes(t *testing.T) {
	for _, p := range profiles[2:] {
		const text = "/a\x00../\xff"
		v := open(t, p.format, image(t, p, link("sym", text)), fsarchive.Limits{})
		got, err := v.Readlink(ctx, gofs.MustPath("/sym"))
		check(t, err)
		if got.String() != text {
			t.Fatal(got)
		}
		check(t, v.Close())
	}
}

func TestZIPLinkLengthConversion(t *testing.T) {
	// Both declarations agree, but the claimed length cannot fit a
	// string on 32-bit hosts. On 64-bit hosts the decoder must detect
	// short output without reserving the declared length.
	const size = 1 << 31
	d := image(t, profiles[3], link("s", "target"))
	c := central(d)
	le.PutUint32(d[c+24:], size)
	le.PutUint32(d[c-4:], size)
	limits := fsarchive.Limits{MaxLinkBytes: size, MaxMemberBytes: size, MaxTotalBytes: size}
	if strconv.IntSize == 32 {
		rejected(t, fsarchive.ZIP, d, limits, fsarchive.ErrLimit)
	} else {
		err := rejected(t, fsarchive.ZIP, d, limits, fsarchive.ErrFormat)
		if !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatal(err)
		}
	}
}

func TestDeflatedDirectory(t *testing.T) {
	data := fixture(t, "tree", fsarchive.ZIP)
	// A valid zero-length deflated directory still has a stream and a CRC.
	z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	check(t, err)
	offset, err := z.File[1].DataOffset()
	check(t, err)
	data[offset] = 0xff
	rejected(t, fsarchive.ZIP, data, fsarchive.Limits{}, fsarchive.ErrFormat)
}

func TestInputProbe(t *testing.T) {
	// At the limit, only one more byte may be borrowed to distinguish
	// exact EOF from an overlong stream, including across read boundaries.
	type source interface {
		io.Reader
		Len() int
	}
	for _, limit := range []int{1024, 32767, 32768, 32769, 80000} {
		data := make([]byte, limit+10)
		for _, n := range []int{limit, len(data)} {
			for _, r := range []source{bytes.NewReader(data[:n]), bytes.NewBuffer(data[:n]), strings.NewReader(string(data[:n]))} {
				v, err := fsarchive.Open(ctx, r, fsarchive.Tar, fsarchive.Limits{MaxInputBytes: int64(limit)})
				if n == limit {
					check(t, err)
					check(t, v.Close())
				} else {
					want(t, err, fsarchive.ErrLimit)
					var op *gofs.OpError
					if v != nil || !errors.As(err, &op) || op.Stage != "input" {
						t.Fatalf("oversized image returned %v, %v", v, err)
					}
				}
				if consumed := n - r.Len(); consumed != min(n, limit+1) {
					t.Fatalf("%T limit %d, length %d, consumed %d", r, limit, n, consumed)
				}
			}
		}
	}
}
