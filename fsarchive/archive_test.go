package fsarchive_test

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"io/fs"
	"math"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/asciimoth/gofs"
	"github.com/asciimoth/gofs/fsarchive"
)

var ctx = context.Background()

type profile struct {
	suffix string
	format fsarchive.Format
	method uint16
}

var profiles = []profile{
	{"tar", fsarchive.Tar, 0}, {"tar.gz", fsarchive.TarGzip, 0},
	{"zip-store", fsarchive.ZIP, zip.Store}, {"zip-deflate", fsarchive.ZIP, zip.Deflate},
}

type record struct {
	name, body string
	kind       byte
}

func regular(name, body string) record { return record{name, body, tar.TypeReg} }
func dir(name string) record           { return record{name, "", tar.TypeDir} }
func link(name, to string) record      { return record{name, to, tar.TypeSymlink} }
func alias(name, to string) record     { return record{name, to, tar.TypeLink} }

func check(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func want(t testing.TB, err, code error) {
	t.Helper()
	got, effect := gofs.Classify(err)
	if err == nil || got != code || effect != gofs.EffectNone || code != nil && !errors.Is(err, code) {
		t.Fatalf("got %v (%v, effect %v), want %v / EffectNone", err, got, effect, code)
	}
}

func compress(t testing.TB, data []byte) []byte {
	var out bytes.Buffer
	z := gzip.NewWriter(&out)
	_, err := z.Write(data)
	check(t, err)
	check(t, z.Close())
	return out.Bytes()
}

func image(t testing.TB, p profile, records ...record) []byte {
	t.Helper()
	var out bytes.Buffer
	if p.format == fsarchive.ZIP {
		w := zip.NewWriter(&out)
		for _, r := range records {
			h := zip.FileHeader{Name: r.name, Method: p.method, Modified: time.Unix(1700000000, 0)}
			mode := map[byte]fs.FileMode{
				tar.TypeDir: fs.ModeDir, tar.TypeSymlink: fs.ModeSymlink,
				tar.TypeFifo: fs.ModeNamedPipe, tar.TypeBlock: fs.ModeDevice,
				tar.TypeChar: fs.ModeDevice | fs.ModeCharDevice,
			}[r.kind]
			h.SetMode(mode | 0640)
			f, err := w.CreateHeader(&h)
			check(t, err)
			_, err = io.WriteString(f, r.body)
			check(t, err)
		}
		check(t, w.Close())
		return out.Bytes()
	}
	w := tar.NewWriter(&out)
	for _, r := range records {
		h := tar.Header{Name: r.name, Typeflag: r.kind, Mode: 0640, Size: int64(len(r.body)), ModTime: time.Unix(1700000000, 0)}
		if r.kind == tar.TypeSymlink || r.kind == tar.TypeLink {
			h.Size, h.Linkname = 0, r.body
		}
		check(t, w.WriteHeader(&h))
		if h.Size > 0 {
			_, err := io.WriteString(w, r.body)
			check(t, err)
		}
	}
	check(t, w.Close())
	if p.format == fsarchive.TarGzip {
		return compress(t, out.Bytes())
	}
	return out.Bytes()
}

func open(t testing.TB, format fsarchive.Format, data []byte, l fsarchive.Limits) gofs.FS {
	t.Helper()
	v, err := fsarchive.Open(ctx, bytes.NewReader(data), format, l)
	check(t, err)
	return v
}

func rejected(t testing.TB, format fsarchive.Format, data []byte, l fsarchive.Limits, code error) error {
	t.Helper()
	v, err := fsarchive.Open(ctx, bytes.NewReader(data), format, l)
	if v != nil {
		t.Fatal("published rejected image")
	}
	want(t, err, code)
	return err
}

func file(t testing.TB, v gofs.FS, name string) gofs.File {
	t.Helper()
	f, err := v.Open(ctx, gofs.MustPath(name), gofs.OpenOptions{RegularOnly: true, Coherent: true})
	check(t, err)
	return f
}

func contents(t testing.TB, f gofs.File, expected string) {
	t.Helper()
	got, err := io.ReadAll(f)
	check(t, err)
	if string(got) != expected {
		t.Fatalf("read %q, want %q", got, expected)
	}
	check(t, f.Close())
}

func TestConformance(t *testing.T) {
	for _, p := range profiles {
		t.Run(p.suffix, func(t *testing.T) {
			data := image(t, p, regular("file", "abcde"), regular("dir/inner", "inside"), dir("empty/"), link("link", "dir"), link("dangling", "missing"))
			known := p.format != fsarchive.ZIP || p.method == zip.Store
			gofs.RunConformance(t, gofs.ConformanceProfile{KnownSize: known, Size: known, Coherent: true, Symlinks: true}, func(t *testing.T) gofs.FS {
				return open(t, p.format, data, fsarchive.Limits{})
			})
		})
	}
}

func fixture(t testing.TB, stem string, format fsarchive.Format) []byte {
	t.Helper()
	suffix := map[fsarchive.Format]string{fsarchive.Tar: "tar", fsarchive.TarGzip: "tar.gz", fsarchive.ZIP: "zip"}
	data, err := os.ReadFile("testdata/" + stem + "." + suffix[format])
	check(t, err)
	return data
}

func checkLogo(t testing.TB, f gofs.File) {
	t.Helper()
	want := strings.Repeat("logo", 10000)
	size, err := f.Size(ctx)
	check(t, err)
	if size != int64(len(want)) {
		t.Fatalf("logo size %d, want %d", size, len(want))
	}
	buf := []byte("....!")
	n, err := f.(io.ReaderAt).ReadAt(buf, size-4)
	if err != io.EOF || n != 4 || string(buf) != "logo!" {
		t.Fatalf("read across logo boundary: %q, %d, %v", buf, n, err)
	}
	contents(t, f, want)
}

func TestIndependentImages(t *testing.T) {
	for _, p := range []profile{profiles[0], profiles[1], profiles[3]} {
		t.Run(p.suffix, func(t *testing.T) {
			data := fixture(t, "tree", p.format)
			acquire, cancel := context.WithCancel(ctx)
			v, err := fsarchive.Open(acquire, bytes.NewReader(data), p.format, fsarchive.Limits{})
			cancel()
			check(t, err)
			// Reuse the same storage for an independently produced empty
			// image. Existing views must still read the original tree.
			empty := fixture(t, "empty", p.format)
			data = append(data[:0], empty...)
			replacement := open(t, p.format, data, fsarchive.Limits{})
			cursor, err := replacement.OpenDir(ctx, gofs.Root())
			check(t, err)
			batch, err := cursor.ReadDir(ctx, 1)
			if err != io.EOF || len(batch) != 0 {
				t.Fatal(batch, err)
			}
			check(t, cursor.Close())
			check(t, replacement.Close())
			clear(data[:cap(data)])
			info, err := v.Lstat(ctx, gofs.MustPath("/assets"))
			check(t, err)
			if info != (gofs.Info{Kind: gofs.KindDirectory}) {
				t.Fatal(info)
			}
			d, err := v.OpenDir(ctx, gofs.Root())
			check(t, err)
			for _, name := range []string{"assets", "docs", "empty", "fifo", "link"} {
				batch, err := d.ReadDir(ctx, 1)
				check(t, err)
				i, err := v.Lstat(ctx, gofs.MustPath("/"+name))
				check(t, err)
				if len(batch) != 1 || batch[0].Name.String() != name || batch[0].Info != i {
					t.Fatal(batch, i)
				}
			}
			_, err = d.ReadDir(ctx, 1)
			if err != io.EOF {
				t.Fatal(err)
			}
			check(t, d.Close())
			_, err = v.Open(ctx, gofs.MustPath("/fifo"), gofs.OpenOptions{})
			want(t, err, gofs.ErrNotSupported)
			target, err := v.Readlink(ctx, gofs.MustPath("/link"))
			check(t, err)
			if target.String() != "/docs/readme" {
				t.Fatal(target)
			}
			d, err = v.OpenDir(ctx, gofs.MustPath("/empty"))
			check(t, err)
			_, err = d.ReadDir(ctx, 1)
			if err != io.EOF {
				t.Fatal(err)
			}
			check(t, d.Close())
			child, err := v.Sub(ctx, gofs.MustPath("/docs"))
			check(t, err)
			d, err = v.OpenDir(ctx, gofs.MustPath("/docs"))
			check(t, err)
			f := file(t, v, "/docs/readme")
			logo := file(t, v, "/assets/logo")
			check(t, v.Close())
			entries, err := d.ReadDir(ctx, 0)
			check(t, err)
			check(t, d.Close())
			info, err = child.Lstat(ctx, gofs.MustPath("/readme"))
			check(t, err)
			if len(entries) != 1 || info != entries[0].Info || !info.ModeKnown || info.Mode.Perm() != 0640 || info.SizeKnown != (p.format != fsarchive.ZIP) {
				t.Fatal(info, entries)
			}
			if p.format != fsarchive.ZIP && (!info.ModTimeKnown || info.ModTime.Nanosecond() != 250000000 || !info.Owner.Set) {
				t.Fatal(info)
			}
			peer := file(t, child, "/readme")
			check(t, child.Close())
			checkLogo(t, logo)
			contents(t, peer, strings.Repeat("abcde", 8000))
			contents(t, f, strings.Repeat("abcde", 8000))
		})
	}
}

func TestTreeOrderAndSpellings(t *testing.T) {
	for _, p := range profiles {
		r := []record{
			regular("docs/readme", "data"), dir("docs/"), regular("assets/logo", "logo"), dir("empty/"),
			regular("A", "A"), regular("a", "a"), regular("é", "é"), regular("é", "é"), regular("\xff", "byte"),
		}
		if p.format != fsarchive.ZIP {
			r = append(r, dir("./"), regular("./C:\\name", "slash"))
		}
		for range 2 {
			v := open(t, p.format, image(t, p, r...), fsarchive.Limits{})
			// The explicit directory must keep its children and acquire
			// its stored metadata in either record order. Its sibling
			// has no directory record and must remain synthetic.
			docs, err := v.Lstat(ctx, gofs.MustPath("/docs"))
			check(t, err)
			if !docs.IsDir() || !docs.ModeKnown || docs.Mode.Perm() != 0640 || !docs.ModTimeKnown || docs.ModTime.Unix() != 1700000000 {
				t.Fatalf("%s lost explicit directory metadata: %+v", p.suffix, docs)
			}
			assets, err := v.Lstat(ctx, gofs.MustPath("/assets"))
			check(t, err)
			if assets != (gofs.Info{Kind: gofs.KindDirectory}) {
				t.Fatalf("%s invented directory metadata: %+v", p.suffix, assets)
			}
			for _, m := range r {
				if m.kind == tar.TypeReg {
					contents(t, file(t, v, "/"+strings.TrimPrefix(m.name, "./")), m.body)
				}
			}
			check(t, v.Close())
			slices.Reverse(r)
		}
		v := open(t, p.format, image(t, p), fsarchive.Limits{})
		check(t, v.Close())
	}
}

func TestLiteralLinks(t *testing.T) {
	for _, p := range profiles {
		t.Run(p.suffix, func(t *testing.T) {
			targets := []string{"../file", "/file", "missing", "../../outside", "./dir//name", "raw\xff"}
			records := []record{regular("file", "original")}
			for i, target := range targets {
				records = append(records, link("sub/"+strconv.Itoa(i), target))
			}
			v := open(t, p.format, image(t, p, records...), fsarchive.Limits{})
			sub, err := v.Sub(ctx, gofs.MustPath("/sub"))
			check(t, err)
			check(t, v.Close())
			for i, target := range targets {
				path := gofs.MustPath("/" + strconv.Itoa(i))
				got, err := sub.Readlink(ctx, path)
				check(t, err)
				if got.String() != target {
					t.Errorf("%s: got %q, want %q", path, got.String(), target)
				}
				_, err = sub.Open(ctx, path, gofs.OpenOptions{})
				want(t, err, gofs.ErrSymlink)
				_, err = sub.Lstat(ctx, gofs.MustPath(path.String()+"/child"))
				want(t, err, gofs.ErrSymlink)
			}
			check(t, sub.Close())
		})
	}
}

func directoryRecords(count int) []record {
	records := make([]record, count)
	for i := range records {
		records[i] = regular("file-"+strconv.Itoa(count-i), "data")
	}
	return records
}

func BenchmarkOpenDir(b *testing.B) {
	for _, count := range []int{8, 1000, 10000} {
		b.Run(strconv.Itoa(count), func(b *testing.B) {
			data := image(b, profiles[2], directoryRecords(count)...)
			v := open(b, fsarchive.ZIP, data, fsarchive.Limits{})
			b.Cleanup(func() { check(b, v.Close()) })
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				d, err := v.OpenDir(ctx, gofs.Root())
				check(b, err)
				batch, err := d.ReadDir(ctx, 0)
				check(b, err)
				if len(batch) != count {
					b.Fatalf("got %d entries, want %d", len(batch), count)
				}
				check(b, d.Close())
			}
		})
	}
}

func TestSpecialFiles(t *testing.T) {
	for _, p := range profiles {
		t.Run(p.suffix, func(t *testing.T) {
			data := image(t, p, record{"block", "", tar.TypeBlock}, record{"char", "", tar.TypeChar}, record{"pipe", "", tar.TypeFifo})
			v := open(t, p.format, data, fsarchive.Limits{})
			for name, mode := range map[string]fs.FileMode{
				"/block": fs.ModeDevice, "/char": fs.ModeDevice | fs.ModeCharDevice, "/pipe": fs.ModeNamedPipe,
			} {
				path := gofs.MustPath(name)
				info, err := v.Lstat(ctx, path)
				check(t, err)
				if info.Kind != gofs.KindOther || !info.ModeKnown || info.Mode.Type() != mode {
					t.Fatal(name, info)
				}
				f, err := v.Open(ctx, path, gofs.OpenOptions{})
				want(t, err, gofs.ErrNotSupported)
				if f != nil {
					t.Fatal(name, f)
				}
			}
			check(t, v.Close())
		})
	}
}

func TestInterleavedMembers(t *testing.T) {
	for _, p := range profiles {
		t.Run(p.suffix, func(t *testing.T) {
			data := image(t, p, regular("a", "abcde"), regular("b", "ABC"))
			v := open(t, p.format, data, fsarchive.Limits{})
			a, b, peer := file(t, v, "/a"), file(t, v, "/b"), file(t, v, "/a")
			check(t, v.Close())
			first, other := id(t, a), id(t, b)
			if first != id(t, peer) || first.Domain != other.Domain || first.Object == other.Object {
				t.Fatal("inconsistent member identities", first, other, id(t, peer))
			}
			prefix := func(f gofs.File, want string) {
				t.Helper()
				buf := make([]byte, len(want))
				_, err := io.ReadFull(f, buf)
				check(t, err)
				if string(buf) != want {
					t.Fatalf("read %q, want %q", buf, want)
				}
			}
			prefix(a, "ab")
			prefix(b, "A")
			prefix(peer, "a")
			contents(t, b, "BC")
			contents(t, a, "cde")
			contents(t, peer, "bcde")
		})
	}
}

func TestParallelPositionedReads(t *testing.T) {
	for _, p := range profiles[:3] {
		v := open(t, p.format, image(t, p, regular("f", "abcde"), regular("g", "other")), fsarchive.Limits{})
		f := file(t, v, "/f")
		r, s := f.(io.ReaderAt), f.(io.Seeker)
		checkSeekBounds(t, s)
		_, err := s.Seek(2, io.SeekStart)
		check(t, err)
		var wg sync.WaitGroup
		for range 10 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				buf := []byte("guard")
				n, err := r.ReadAt(buf, 4)
				if err != io.EOF || n != 1 || string(buf) != "euard" {
					t.Error(n, err, buf)
				}
			}()
		}
		wg.Wait()
		if off, err := s.Seek(0, io.SeekCurrent); off != 2 || err != nil {
			t.Fatal(off, err)
		}
		_, err = s.Seek(math.MaxInt64, io.SeekCurrent)
		want(t, err, gofs.ErrInvalidOptions)
		_, err = s.Seek(-6, io.SeekEnd)
		want(t, err, gofs.ErrInvalidOptions)
		contents(t, f, "cde")
		_, err = s.Seek(0, io.SeekStart)
		want(t, err, gofs.ErrClosed)
		_, err = r.ReadAt(nil, 0)
		want(t, err, gofs.ErrClosed)
		check(t, v.Close())
	}
}

// Exercise both inclusive endpoints and verify that failed seeks preserve
// the previous offset. Leave the handle rewound.
func checkSeekBounds(t testing.TB, s io.Seeker) {
	t.Helper()
	pos, err := s.Seek(math.MaxInt64, io.SeekStart)
	check(t, err)
	if pos != math.MaxInt64 {
		t.Fatal(pos)
	}
	_, err = s.Seek(1, io.SeekCurrent)
	want(t, err, gofs.ErrInvalidOptions)
	pos, err = s.Seek(-math.MaxInt64, io.SeekCurrent)
	check(t, err)
	if pos != 0 {
		t.Fatal(pos)
	}
}
