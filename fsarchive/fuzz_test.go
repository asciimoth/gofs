package fsarchive_test

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"io"
	"math"
	"slices"
	"strings"
	"testing"

	"github.com/asciimoth/gofs"
	"github.com/asciimoth/gofs/fsarchive"
)

// Exercise the raw parsers, including near-valid metadata mutations. Bound
// the work per input independently of the production defaults.
func FuzzOpen(f *testing.F) {
	for _, c := range slices.Concat(badNames(f), tarSamples(f), zipSamples(f)) {
		f.Add(byte(c.format), c.data)
	}
	for _, p := range profiles {
		d := image(f, p, regular("f", "payload"), link("s", "target"))
		f.Add(byte(p.format), d)
		if p.format == fsarchive.ZIP {
			for _, r := range []record{regular("x", "abc"), link("s", "x")} {
				data := image(f, p, r)
				f.Add(byte(p.format), corruptCRC(data))
				f.Add(byte(p.format), unsigned(data))
			}
		} else {
			f.Add(byte(p.format), fixture(f, "tree", p.format))
		}
	}
	for _, format := range []fsarchive.Format{fsarchive.Tar, fsarchive.TarGzip, fsarchive.ZIP} {
		f.Add(byte(format), fixture(f, "empty", format))
	}
	mixed := fixture(f, "tree", fsarchive.ZIP)
	f.Add(byte(fsarchive.ZIP), mixed)
	f.Add(byte(fsarchive.ZIP), unsigned(mixed))
	f.Add(byte(fsarchive.ZIP), wideZIP())
	f.Add(byte(fsarchive.ZIP), forcedZIP64(f, "payload"))
	f.Add(byte(fsarchive.ZIP), forcedZIP64(f, ""))
	f.Add(byte(fsarchive.ZIP), commentZIP())
	f.Add(byte(fsarchive.ZIP), corruptBlock(f))
	f.Add(byte(fsarchive.Tar), largeIDs(f))
	f.Add(byte(fsarchive.Tar), binaryControl(f))
	f.Add(byte(fsarchive.Tar), absentMetadata(f))
	f.Add(byte(fsarchive.ZIP), localTimeZIP())
	f.Add(byte(fsarchive.ZIP), ntfsZIP())
	for _, size := range []int{0, 3, 7, 6} {
		f.Add(byte(fsarchive.ZIP), wrongLength(f, size))
	}
	f.Add(byte(fsarchive.Tar), append(control(f, 'K', "target\x00"), image(f, profiles[0], link("s", "base"))...))
	f.Add(byte(fsarchive.Tar), append(control(f, 'L', "effective\x00"), image(f, profiles[0], regular("base", "abc"))...))
	f.Add(byte(fsarchive.Tar), append(control(f, 'x', pax("path=x")), image(f, profiles[0], regular("base", "abc"))...))
	f.Add(byte(fsarchive.Tar), image(f, profiles[0], alias("sub/x", "y"), alias("y", "z"), regular("z", "file")))
	f.Add(byte(0), []byte{})
	f.Fuzz(func(t *testing.T, format byte, data []byte) {
		l := fsarchive.Limits{MaxInputBytes: 1 << 20, MaxSpoolBytes: 2 << 20, MaxTotalBytes: 2 << 20, MaxNodes: 2048, MaxDepth: 32, MaxRecords: 2048, MaxNameBytes: 1 << 16}
		// A value-type reader is valid too, including for empty input.
		src := struct{ io.Reader }{bytes.NewReader(data)}
		v, err := fsarchive.Open(ctx, src, fsarchive.Format(format), l)
		if err != nil && v != nil {
			t.Fatal("published rejected image", err)
		}
		if format < byte(fsarchive.Tar) || format > byte(fsarchive.ZIP) {
			want(t, err, gofs.ErrInvalidOptions)
			return
		}
		if err != nil {
			code, effect := gofs.Classify(err)
			if effect != gofs.EffectNone || !slices.Contains([]error{fsarchive.ErrFormat, fsarchive.ErrLimit, gofs.ErrNotSupported}, code) {
				t.Fatal(err, code, effect)
			}
			return
		}
		inspect(t, v, fsarchive.Format(format))
		check(t, v.Close())
	})
}

// Walk every published node and compare observations across APIs. Malformed
// regular payloads can still fail on open or at the end of a Deflate stream.
func inspect(t *testing.T, v gofs.FS, format fsarchive.Format) {
	d, err := v.OpenDir(ctx, gofs.Root())
	check(t, err)
	list, err := d.ReadDir(ctx, 0)
	check(t, err)
	check(t, d.Close())
	for i, item := range list {
		if i > 0 && item.Name.String() <= list[i-1].Name.String() {
			t.Fatal("duplicate or unsorted entry")
		}
		p, err := gofs.Root().Child(item.Name)
		check(t, err)
		info, err := v.Lstat(ctx, p)
		check(t, err)
		if info != item.Info {
			t.Fatal(info, item)
		}
		f, err := v.Open(ctx, p, gofs.OpenOptions{})
		switch info.Kind {
		case gofs.KindDirectory:
			want(t, err, gofs.ErrIsDir)
			sub, err := v.Sub(ctx, p)
			check(t, err)
			inspect(t, sub, format)
			check(t, sub.Close())
		case gofs.KindSymlink:
			want(t, err, gofs.ErrSymlink)
			_, err = v.Readlink(ctx, p)
			check(t, err)
			_, err = v.Sub(ctx, p)
			want(t, err, gofs.ErrSymlink)
		case gofs.KindOther:
			want(t, err, gofs.ErrNotSupported)
		case gofs.KindFile:
			if format != fsarchive.ZIP && !info.SizeKnown {
				t.Fatal("missing tar size")
			}
			if format != fsarchive.ZIP || !info.SizeKnown {
				check(t, err)
			}
			if err != nil {
				want(t, err, fsarchive.ErrFormat)
				continue
			}
			size, err := f.Size(ctx)
			if info.SizeKnown {
				check(t, err)
				if size != info.Size {
					t.Fatal(size, info)
				}
			} else {
				want(t, err, gofs.ErrNotSupported)
			}
			count, err := io.Copy(io.Discard, f)
			if _, next := f.Read(make([]byte, 1)); err == nil && next != io.EOF || err != nil && next != err {
				t.Fatal("unstable terminal status", err, next)
			}
			if info.SizeKnown {
				check(t, err)
				if count != size {
					t.Fatal(size, count)
				}
			} else if err != nil {
				want(t, err, fsarchive.ErrFormat)
			}
			check(t, f.Close())
		default:
			t.Fatal(info)
		}
	}
}

// Generate structurally valid records so the fuzzer can explore reads,
// cursor boundaries, lifetime and denials without solving header checksums.
func FuzzHandles(f *testing.F) {
	for i := range profiles {
		for _, off := range []int64{-1, 0, 3, math.MaxInt64} {
			f.Add(byte(i), "data", "payload", off)
		}
		f.Add(byte(i), "é", "", int64(1))
	}
	f.Fuzz(func(t *testing.T, index byte, name, body string, off int64) {
		if len(body) > 65536 || len(name) > 80 || strings.ContainsAny(name, "\\:") {
			return
		}
		if _, err := gofs.ParseName(name); err != nil {
			return
		}
		p := profiles[int(index)%len(profiles)]
		data := image(t, p, regular("sub/"+name, body), dir("sub/"), link("s", "sub"), record{"pipe", "", tar.TypeFifo})
		v := open(t, p.format, data, fsarchive.Limits{MaxDecoders: 1})
		clear(data)
		sub, err := v.Sub(ctx, gofs.MustPath("/sub"))
		check(t, err)
		path := "/" + name
		exerciseRights(t, sub, path)
		checkRefusals(t, sub, gofs.MustPath(path))
		handle := file(t, sub, path)
		exerciseFile(t, handle, p.method == zip.Deflate)
		first := id(t, handle)
		if p.method == zip.Deflate {
			_, err = v.Open(ctx, gofs.MustPath("/sub"+path), gofs.OpenOptions{})
			want(t, err, fsarchive.ErrLimit)
		} else {
			r := handle.(io.ReaderAt)
			s := handle.(io.Seeker)
			dst := make([]byte, 19)
			n, err := r.ReadAt(dst, off)
			switch {
			case off < 0:
				want(t, err, gofs.ErrInvalidOptions)
			case off >= int64(len(body)):
				if n != 0 || err != io.EOF {
					t.Fatal(n, err)
				}
			default:
				if string(dst[:n]) != body[off:][:min(len(dst), len(body)-int(off))] || (err == io.EOF) != (n < len(dst)) {
					t.Fatal(n, err)
				}
			}
			checkSeekBounds(t, s)
		}
		got, err := io.ReadAll(handle)
		check(t, err)
		if string(got) != body {
			t.Fatalf("read %q, want %q", got, body)
		}
		// EOF releases the decoder. Compare IDs while both issuing
		// handles are still live, including across the subview boundary.
		f := file(t, v, "/sub"+path)
		if id(t, f) != first {
			t.Fatal("changed identity")
		}
		check(t, handle.Close())
		_, err = handle.(fileExtensions).Identity(ctx)
		want(t, err, gofs.ErrClosed)
		if r, ok := handle.(io.ReaderAt); ok {
			_, err := r.ReadAt(nil, 0)
			want(t, err, gofs.ErrClosed)
			_, err = handle.(io.Seeker).Seek(0, io.SeekStart)
			want(t, err, gofs.ErrClosed)
		}
		want(t, handle.Close(), gofs.ErrClosed)
		_, err = handle.Size(ctx)
		want(t, err, gofs.ErrClosed)
		_, err = handle.Read(nil)
		want(t, err, gofs.ErrClosed)
		_, err = handle.Write(nil)
		want(t, err, gofs.ErrClosed)
		check(t, v.Close())
		want(t, v.Close(), gofs.ErrClosed)
		_, err = v.Lstat(ctx, gofs.Root())
		want(t, err, gofs.ErrClosed)
		check(t, sub.Close())
		contents(t, f, body)
	})
}

// Build the valid images once per worker. Each fixed limit must reject
// its image. The last case per profile explores input size and cancellation.
func FuzzAdmission(f *testing.F) {
	type admission struct {
		format fsarchive.Format
		data   []byte
		limits fsarchive.Limits
	}
	var cases []admission
	for _, p := range profiles {
		data, limits := budgetCases(f, p)
		for _, l := range limits {
			cases = append(cases, admission{p.format, data, l})
		}
		if p.format == fsarchive.Tar {
			paxData := append(control(f, 'x', pax("path=a")), data...)
			cases = append(cases, admission{p.format, paxData, fsarchive.Limits{MaxMetadataBytes: 512}})
			data = append(image(f, p, alias("alias", "f"), regular("f", "abc")), make([]byte, 512)...)
		}
		cases = append(cases, admission{p.format, data, fsarchive.Limits{}})
	}
	for i, sample := range cases {
		f.Add(byte(i), int64(0), byte(0))
		if sample.limits == (fsarchive.Limits{}) {
			f.Add(byte(i), int64(-1), byte(0))
			f.Add(byte(i), int64(len(sample.data)/2), byte(0))
			for step := 1; step < 20; step++ {
				f.Add(byte(i), int64(0), byte(step))
			}
		}
	}
	f.Fuzz(func(t *testing.T, index byte, value int64, step byte) {
		sample := cases[int(index)%len(cases)]
		l := sample.limits
		fixed := l != (fsarchive.Limits{})
		if !fixed {
			l.MaxInputBytes = value
		}
		c, cancel := context.WithCancelCause(ctx)
		defer cancel(nil)
		r := bytes.NewReader(sample.data)
		v, err := fsarchive.Open(&countdown{c, cancel, int(step)}, r, sample.format, l)
		if err != nil && v != nil {
			t.Fatal("published rejected image", err)
		}
		switch {
		case errors.Is(err, context.Canceled):
			want(t, err, nil)
			if !errors.Is(err, gofs.ErrNotExist) {
				t.Fatal(err)
			}
		case l.MaxInputBytes < 0:
			want(t, err, gofs.ErrInvalidOptions)
		case fixed:
			want(t, err, fsarchive.ErrLimit)
		case value > 0 && value < int64(len(sample.data)):
			want(t, err, fsarchive.ErrLimit)
			if read := int64(len(sample.data) - r.Len()); read != value+1 {
				t.Fatal("unexpected probe length", read, value)
			}
		default:
			check(t, err)
			check(t, v.Close())
		}
	})
}

func checkRefusals(t *testing.T, v gofs.FS, p gofs.Path) {
	_, err := v.Lstat(nil, p)
	want(t, err, gofs.ErrInvalidOptions)
	_, err = v.Lstat(ctx, gofs.Path{})
	want(t, err, gofs.ErrInvalidPath)
	_, err = v.OpenDir(ctx, p)
	want(t, err, gofs.ErrNotDir)
	_, err = v.Readlink(ctx, p)
	want(t, err, gofs.ErrNotSymlink)
	_, err = v.Readlink(ctx, gofs.MustPath(p.String()+"-missing/nested"))
	want(t, err, gofs.ErrNotExist)
	user := gofs.WithPrincipal(gofs.PrincipalID{Authority: "image", Scheme: "uid", ID: "0"})
	want(t, v.Chown(ctx, p, user, gofs.OptionalPrincipal{}), gofs.ErrPermission)
	for step := 1; step <= 2; step++ {
		if !interrupt(t, step, func(c context.Context) error {
			_, err := v.OpenDir(c, gofs.Root())
			return err
		}) {
			t.Fatal("missed cancellation")
		}
	}
}

// A source failure must keep a nil operation code even if the source
// uses a filesystem sentinel or returns a count outside the offered buffer.
func FuzzSource(f *testing.F) {
	for _, n := range []int{-1, 0, 1, math.MaxInt} {
		f.Add(n, false)
		f.Add(n, true)
	}
	f.Fuzz(func(t *testing.T, n int, fail bool) {
		r := readerFunc(func(p []byte) (int, error) {
			if fail {
				return n, fsarchive.ErrLimit
			}
			// Reject an impossible count on the first call.
			if n > 1025 {
				return n, nil
			}
			return min(n, len(p)), nil
		})
		v, err := fsarchive.Open(ctx, r, fsarchive.Tar, fsarchive.Limits{MaxInputBytes: 1024})
		if v != nil {
			t.Fatal("unexpected capture")
		}
		if fail && !errors.Is(err, fsarchive.ErrLimit) {
			t.Fatal("lost source error", err)
		}
		if n > 0 && n <= 1025 && !fail {
			want(t, err, fsarchive.ErrLimit)
		} else {
			want(t, err, nil)
		}
	})
}
