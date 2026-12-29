package gofs_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/asciimoth/gofs"
	"github.com/asciimoth/gofs/internal/testfs"
	"github.com/asciimoth/gofs/mem"
)

func TestMemoryConformance(t *testing.T) {
	gofs.RunConformance(t, testfs.FullProfile, func(*testing.T) gofs.FS {
		return testfs.ConformanceMemory(mem.NewMemory(), true)
	})
}

func TestConformanceScenarioSelection(t *testing.T) {
	p := testfs.FullProfile
	for _, tc := range []struct {
		name     string
		enable   gofs.ConformanceScenarios
		requires []*bool
	}{
		{"scenario/git", gofs.ConformanceScenarios{Git: true}, []*bool{&p.Exclusive, &p.Mkdir, &p.Rename, &p.Remove}},
		{"scenario/database", gofs.ConformanceScenarios{Database: true}, []*bool{&p.Exclusive, &p.Size, &p.Resize, &p.Remove}},
		{"scenario/rsync", gofs.ConformanceScenarios{Rsync: true}, []*bool{&p.Exclusive, &p.Rename, &p.Remove, &p.SetModTime}},
		{"scenario/log-rotation", gofs.ConformanceScenarios{LogRotation: true}, []*bool{&p.Append, &p.Coherent, &p.Rename}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			probe := &testfs.Control{Name: tc.name}
			p.Scenarios = gofs.ConformanceScenarios{}
			gofs.RunConformance(probe, p, func(*testfs.Control) gofs.FS {
				t.Fatal("disabled scenario requested a fixture")
				return nil
			})
			p.Scenarios = tc.enable
			for _, flag := range append(tc.requires, &p.Writable) {
				*flag = false
				probe.Diagnostics = nil
				gofs.RunConformance(probe, p, func(*testfs.Control) gofs.FS {
					return testfs.ConformanceMemory(mem.NewMemory(), true)
				})
				if len(probe.Diagnostics) != 1 || !strings.Contains(probe.Diagnostics[0], "requires Writable") {
					t.Errorf("profile %+v: missing prerequisite diagnostics = %q", p, probe.Diagnostics)
				}
				*flag = true
			}
		})
	}
}

func TestConformanceOptionalCases(t *testing.T) {
	for _, tc := range []struct {
		name    string
		profile gofs.ConformanceProfile
	}{
		{"rename-race", gofs.ConformanceProfile{Writable: true, Rename: true}},
		{"exclusive-race", gofs.ConformanceProfile{Writable: true, Exclusive: true}},
		{"byte-names", gofs.ConformanceProfile{Writable: true, ByteNames: true}},
		{"coherent-cursors", gofs.ConformanceProfile{Writable: true, Coherent: true, Truncate: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			probe := &testfs.Control{Name: tc.name}
			calls := 0
			gofs.RunConformance(probe, tc.profile, func(*testfs.Control) gofs.FS {
				calls++
				return testfs.ConformanceMemory(mem.NewMemory(), false)
			})
			if calls != 1 || len(probe.Diagnostics) != 0 {
				t.Fatalf("fixtures = %d, diagnostics = %q", calls, probe.Diagnostics)
			}
		})
	}
}

// Keep independent close responsibilities even when both opens incorrectly
// read through one stream.
type faultyOpen struct {
	gofs.FS
	wrap func(gofs.File) gofs.File
}

func (v faultyOpen) Open(ctx context.Context, p gofs.Path, opts gofs.OpenOptions) (gofs.File, error) {
	f, err := v.FS.Open(ctx, p, opts)
	if err != nil {
		return nil, err
	}
	return v.wrap(f), nil
}

func (v faultyOpen) Sub(ctx context.Context, p gofs.Path) (gofs.FS, error) {
	child, err := v.FS.Sub(ctx, p)
	if err != nil {
		return nil, err
	}
	return faultyOpen{child, v.wrap}, nil
}

// Corrupt a stored byte while reporting a complete, successful write.
type corruptWrite struct {
	gofs.File
	prefix string
	index  byte
}

func (f corruptWrite) Write(p []byte) (int, error) {
	if len(p) > 0 && strings.HasPrefix(string(p), f.prefix) {
		p = append([]byte(nil), p...)
		p[int(f.index)%len(p)] ^= 1
	}
	return f.File.Write(p)
}

type faultyFile struct {
	gofs.File
	read func([]byte) (int, error)
}

func (f faultyFile) Read(p []byte) (int, error) { return f.read(p) }

// Cache exhaustion even after another handle extends the file.
func stickyEOF(f gofs.File) gofs.File {
	exhausted := false
	return faultyFile{f, func(p []byte) (int, error) {
		if exhausted {
			return 0, io.EOF
		}
		n, err := f.Read(p)
		exhausted = err == io.EOF
		return n, err
	}}
}

// EOF on a zero-byte read is legal only at exhaustion. Keep access and
// closure errors from the underlying file in both test cases.
type emptyReadEOF struct{ gofs.File }

func (f emptyReadEOF) Read(p []byte) (int, error) {
	n, err := f.File.Read(p)
	if len(p) == 0 && err == nil {
		err = io.EOF
	}
	return n, err
}

type failingClose struct{ gofs.File }

func (f failingClose) Close() error {
	if err := f.File.Close(); err != nil {
		return err
	}
	return io.ErrClosedPipe
}

type shortWriter struct{ gofs.File }

func (f shortWriter) Write(p []byte) (int, error) { return len(p) - 1, nil }

type droppedWriter struct{ gofs.File }

func (f droppedWriter) Write(p []byte) (int, error) { return len(p), nil }

type overcountWriter struct{ gofs.File }

func (f overcountWriter) Write(p []byte) (int, error) {
	n, err := f.File.Write(p)
	return n + 1, err
}

type failedWriter struct{ gofs.File }

func (f failedWriter) Write(p []byte) (int, error) { return len(p), io.ErrClosedPipe }

type positionedFile struct {
	gofs.File
	io.ReaderAt
}

type positionedWriter struct{ gofs.File }

func (f positionedWriter) WriteAt([]byte, int64) (int, error) { return 0, gofs.ErrPermission }

type mutatingWriter struct {
	gofs.File
	index byte
}

func (f mutatingWriter) Write(p []byte) (int, error) {
	n, err := f.File.Write(p)
	if len(p) != 0 {
		p[int(f.index)%len(p)] ^= 1
	}
	return n, err
}

type movingReader struct{ gofs.File }

func (f movingReader) ReadAt(p []byte, off int64) (int, error) {
	return f.Read(p) // Deliberately advances the sequential cursor.
}

type wrongLength struct {
	gofs.File
	extra     int64
	onFailure bool
}

func (f wrongLength) Size(ctx context.Context) (int64, error) {
	n, err := f.File.Size(ctx)
	if (err != nil) == f.onFailure {
		n += f.extra
	}
	return n, err
}

type uncanceledSize struct{ gofs.File }

func (f uncanceledSize) Size(ctx context.Context) (int64, error) {
	n, err := f.File.Size(ctx)
	if errors.Is(err, context.Canceled) {
		return f.File.Size(context.Background())
	}
	return n, err
}

// Hide a partial shrink behind an effect-free cancellation. A subsequent
// successful shrink to one byte would erase the evidence.
type canceledResize struct{ gofs.File }

func (f canceledResize) Truncate(ctx context.Context, n int64) error {
	err := f.File.Truncate(ctx, n)
	if errors.Is(err, context.Canceled) {
		_ = f.File.Truncate(context.Background(), 2)
	}
	return err
}

type skippedResize struct {
	gofs.File
	skip int64
}

func (f skippedResize) Truncate(ctx context.Context, n int64) error {
	if n == f.skip {
		return nil // Claim that the requested shrink succeeded.
	}
	return f.File.Truncate(ctx, n)
}

type conformanceFault struct {
	name, test, diagnostic string
	wrap                   func(gofs.File) gofs.File
}

// Vary the first invalid count and the number of bytes delivered before
// a late read error. Each case must fail for its designated reason.
func conformanceFaults(value byte) []conformanceFault {
	var shared gofs.File
	var injectedClose bool
	return []conformanceFault{
		{"shared-offset", "independent-reads", "Read byte", func(f gofs.File) gofs.File {
			if shared == nil {
				shared = f
			}
			return faultyFile{f, shared.Read}
		}},
		{"typed-nil", "independent-reads", "typed nil", func(f gofs.File) gofs.File {
			_ = f.Close()
			return (*faultyFile)(nil)
		}},
		{"missing-handle", "independent-reads", "inconsistent handle", func(f gofs.File) gofs.File {
			_ = f.Close()
			return nil
		}},
		{"negative-count", "validation", "Read returned -", func(f gofs.File) gofs.File {
			return faultyFile{f, func([]byte) (int, error) { return -1 - int(value), io.EOF }}
		}},
		{"excess-count", "validation", "Read returned", func(f gofs.File) gofs.File {
			return faultyFile{f, func(b []byte) (int, error) { return len(b) + 1 + int(value), nil }}
		}},
		{"no-progress", "validation", "no progress", func(f gofs.File) gofs.File {
			return faultyFile{f, func([]byte) (int, error) { return 0, nil }}
		}},
		{"late-read-error", "validation", "unexpected EOF", func(f gofs.File) gofs.File {
			return faultyFile{f, func(p []byte) (int, error) {
				return copy(p, "abcde"[:value%6]), io.ErrUnexpectedEOF
			}}
		}},
		{"close-error", "lifetime", io.ErrClosedPipe.Error(), func(f gofs.File) gofs.File {
			// Only the first file stays open until subtest cleanup.
			if injectedClose {
				return f
			}
			injectedClose = true
			return failingClose{f}
		}},
		{"short-append", "concurrent-append", "block 0: append", func(f gofs.File) gofs.File {
			return shortWriter{f}
		}},
		{"overcount-append", "concurrent-append", "block 0: append", func(f gofs.File) gofs.File {
			return overcountWriter{f}
		}},
		{"dropped-append", "concurrent-append", "read after append: 0 bytes", func(f gofs.File) gofs.File {
			return droppedWriter{f}
		}},
		{"short-write", "overwrite", "input after call", func(f gofs.File) gofs.File {
			return shortWriter{f}
		}},
		{"overcount-write", "overwrite", "input after call", func(f gofs.File) gofs.File {
			return overcountWriter{f}
		}},
		{"corrupt-overwrite", "overwrite", `want "aXYde"`, func(f gofs.File) gofs.File {
			return corruptWrite{f, "XY", value}
		}},
		{"corrupt-nested-write", "nested-create", `want "ab"`, func(f gofs.File) gofs.File {
			return corruptWrite{f, "b", value}
		}},
		{"stale-append-eof", "append", `read "", want "?"`, stickyEOF},
		{"stale-peer-eof", "coherent-cursors", `read "", want "\x00\x00def"`, stickyEOF},
		{"failed-write", "overwrite", io.ErrClosedPipe.Error(), func(f gofs.File) gofs.File {
			return failedWriter{f}
		}},
		{"failed-append", "concurrent-append", io.ErrClosedPipe.Error(), func(f gofs.File) gofs.File {
			return failedWriter{f}
		}},
		{"torn-append", "concurrent-append", "invalid append block", func(f gofs.File) gofs.File {
			return corruptWrite{f, "", value}
		}},
		{"read-only-writer-at", "open/00000000/file", "WriterAt", func(f gofs.File) gofs.File {
			return positionedWriter{File: f}
		}},
		{"append-writer-at", "open/00100010/file", "WriterAt", func(f gofs.File) gofs.File {
			return positionedWriter{File: f}
		}},
		{"write-input", "overwrite", "input after call", func(f gofs.File) gofs.File {
			return mutatingWriter{f, value}
		}},
		{"append-input", "concurrent-append", "append changed input", func(f gofs.File) gofs.File {
			return mutatingWriter{f, value}
		}},
		{"denied-write-input", "independent-reads", "refused I/O: count", func(f gofs.File) gofs.File {
			return mutatingWriter{f, value}
		}},
		{"denied-read-count", "nested-create", "refused I/O: count", func(f gofs.File) gofs.File {
			return faultyFile{f, func(p []byte) (int, error) {
				if len(p) == 0 {
					return 0, gofs.ErrPermission
				}
				return 1 + int(value)%len(p), gofs.ErrPermission
			}}
		}},
		{"premature-empty-eof", "open/00000000/file", "empty read", func(f gofs.File) gofs.File {
			return emptyReadEOF{f}
		}},
		{"positioned-read", "independent-reads", "ReadAt(3)", func(f gofs.File) gofs.File {
			return movingReader{f}
		}},
		{"wrong-length", "length", "want 5", func(f gofs.File) gofs.File {
			return wrongLength{File: f, extra: 1 + int64(value)}
		}},
		{"short-length", "length", "want 5", func(f gofs.File) gofs.File {
			return wrongLength{File: f, extra: -1 - int64(value%5)}
		}},
		{"ignored-size-cancellation", "length", "Size: lost cancellation cause", func(f gofs.File) gofs.File {
			return uncanceledSize{f}
		}},
		{"stale-length", "length", "failed Size returned", func(f gofs.File) gofs.File {
			return wrongLength{File: f, extra: 1 + int64(value), onFailure: true}
		}},
		{"negative-failed-length", "length", "failed Size returned", func(f gofs.File) gofs.File {
			return wrongLength{File: f, extra: -1 - int64(value), onFailure: true}
		}},
		{"skipped-resize", "length", "Size = 5, want 1", func(f gofs.File) gofs.File {
			return skippedResize{f, 1}
		}},
		{"canceled-resize", "length", `read "b", want "bcde"`, func(f gofs.File) gofs.File {
			return canceledResize{f}
		}},
		{"skipped-append-resize", "append", "Size = 5, want 4", func(f gofs.File) gofs.File {
			return skippedResize{f, 4}
		}},
		{"git-object", "scenario/git", "want \"commit ", func(f gofs.File) gofs.File {
			return corruptWrite{f, "commit ", value}
		}},
		{"database-page", "scenario/database", "unexpected pages before rollback", func(f gofs.File) gofs.File {
			return corruptWrite{f, "BBBB", value}
		}},
		{"mirror-update", "scenario/rsync", "mirror entry \"inner\" contains", func(f gofs.File) gofs.File {
			return corruptWrite{f, "inside", value}
		}},
		{"rotated-log", "scenario/log-rotation", "want \"late", func(f gofs.File) gofs.File {
			return corruptWrite{f, "late", value}
		}},
		{"replacement-log", "scenario/log-rotation", "want \"reopened", func(f gofs.File) gofs.File {
			return corruptWrite{f, "reopened", value}
		}},
		{"git-head", "scenario/git", "want \"ref:", func(f gofs.File) gofs.File {
			return corruptWrite{f, "ref:", value}
		}},
	}
}

func (fault conformanceFault) check(t *testing.T) {
	t.Helper()
	probe := &testfs.Control{Name: fault.test}
	gofs.RunConformance(probe, testfs.FullProfile, func(*testfs.Control) gofs.FS {
		return faultyOpen{testfs.ConformanceMemory(mem.NewMemory(), true), fault.wrap}
	})
	if len(probe.Diagnostics) != 1 || !strings.Contains(probe.Diagnostics[0], fault.diagnostic) {
		t.Fatalf("%s diagnostics = %q, want %q", fault.name, probe.Diagnostics, fault.diagnostic)
	}
}

func TestConformanceDetectsFaults(t *testing.T) {
	for _, fault := range conformanceFaults(5) {
		t.Run(fault.name, fault.check)
	}
}

// A transient (0, nil) is legal. The runner must give up after exactly
// 100 consecutive empty reads and restart the count after each byte.
func TestConformanceReadProgress(t *testing.T) {
	for _, stalls := range []int{1, 99, 100} {
		probe := &testfs.Control{Name: "independent-reads"}
		gofs.RunConformance(probe, testfs.FullProfile, func(*testfs.Control) gofs.FS {
			return faultyOpen{testfs.ConformanceMemory(mem.NewMemory(), true), func(f gofs.File) gofs.File {
				left := stalls
				return faultyFile{f, func(p []byte) (int, error) {
					if left > 0 {
						left--
						return 0, nil
					}
					left = stalls
					return f.Read(p[:min(1, len(p))])
				}}
			}}
		})
		if stalls == 100 {
			if len(probe.Diagnostics) != 1 || !strings.Contains(probe.Diagnostics[0], "no progress in 100 calls") {
				t.Errorf("after %d stalls: %q", stalls, probe.Diagnostics)
			}
		} else if len(probe.Diagnostics) != 0 {
			t.Errorf("after %d stalls: %q", stalls, probe.Diagnostics)
		}
	}
}

// Neither built-in backend implements ReaderAt. Exercise a valid optional
// implementation too, so rejecting every positioned read cannot pass.
func TestConformancePositionedRead(t *testing.T) {
	probe := &testfs.Control{Name: "independent-reads"}
	gofs.RunConformance(probe, testfs.FullProfile, func(*testfs.Control) gofs.FS {
		return faultyOpen{testfs.ConformanceMemory(mem.NewMemory(), true), func(f gofs.File) gofs.File {
			return positionedFile{f, strings.NewReader("abcde")}
		}}
	})
	if len(probe.Diagnostics) != 0 {
		t.Fatal(probe.Diagnostics)
	}
}

func TestConformanceEmptyReadAtEOF(t *testing.T) {
	probe := &testfs.Control{Name: "open/00000100/missing"}
	gofs.RunConformance(probe, testfs.FullProfile, func(*testfs.Control) gofs.FS {
		return faultyOpen{testfs.ConformanceMemory(mem.NewMemory(), true), func(f gofs.File) gofs.File {
			return emptyReadEOF{f}
		}}
	})
	if len(probe.Diagnostics) != 0 {
		t.Fatal(probe.Diagnostics)
	}
}

type faultyStat struct {
	gofs.FS
	alter func(gofs.Info, error) (gofs.Info, error)
}

func (v faultyStat) Lstat(ctx context.Context, p gofs.Path) (gofs.Info, error) {
	return v.alter(v.FS.Lstat(ctx, p))
}

// Returning the right error does not excuse stale metadata, including
// at the old path after a successful rename or removal.
func TestConformanceStaleMetadata(t *testing.T) {
	for _, tc := range []struct{ name, diagnostic string }{
		{"lookup", "failed Lstat"},
		{"namespace", "missing "},
		{"rename", "missing "},
		{"mutation-traversal", "missing "},
		{"core-validation", "missing "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			probe := &testfs.Control{Name: tc.name}
			gofs.RunConformance(probe, testfs.FullProfile, func(*testfs.Control) gofs.FS {
				return faultyStat{testfs.ConformanceMemory(mem.NewMemory(), true), func(info gofs.Info, err error) (gofs.Info, error) {
					if errors.Is(err, gofs.ErrNotExist) {
						info.Kind = gofs.KindFile
					}
					return info, err
				}}
			})
			if len(probe.Diagnostics) != 1 || !strings.Contains(probe.Diagnostics[0], tc.diagnostic) {
				t.Fatalf("diagnostics = %q, want %q", probe.Diagnostics, tc.diagnostic)
			}
		})
	}
}

// Even a correct final file cannot excuse observing a partial append,
// an impossible length or a missing size during coherent writes.
func TestConformanceAppendObservations(t *testing.T) {
	for _, tc := range []struct {
		size  int64
		known bool
	}{{0, false}, {-32, true}, {1, true}, {1 << 20, true}} {
		probe := &testfs.Control{Name: "concurrent-append"}
		gofs.RunConformance(probe, testfs.FullProfile, func(*testfs.Control) gofs.FS {
			return faultyStat{testfs.ConformanceMemory(mem.NewMemory(), true), func(info gofs.Info, err error) (gofs.Info, error) {
				info.SizeKnown, info.Size = tc.known, tc.size
				return info, err
			}}
		})
		if len(probe.Diagnostics) != 1 || !strings.Contains(probe.Diagnostics[0], "stat during append") {
			t.Errorf("observation %+v: diagnostics = %q", tc, probe.Diagnostics)
		}
	}
}

func TestConformanceCancellationOutcome(t *testing.T) {
	// Break one part of the cancellation contract in each case.
	for _, failure := range []*gofs.OpError{
		{Effect: gofs.EffectNone, Err: context.Canceled},
		{Effect: gofs.EffectNone, Err: gofs.ErrNotExist},
		{Effect: gofs.EffectNone, Code: gofs.ErrNotExist, Err: errors.Join(context.Canceled, gofs.ErrNotExist)},
		{Effect: gofs.EffectUnknown, Err: errors.Join(context.Canceled, gofs.ErrNotExist)},
		{Effect: gofs.EffectApplied, Err: errors.Join(context.Canceled, gofs.ErrNotExist)},
	} {
		probe := &testfs.Control{Name: "validation"}
		gofs.RunConformance(probe, testfs.FullProfile, func(*testfs.Control) gofs.FS {
			return faultyStat{testfs.ConformanceMemory(mem.NewMemory(), true), func(info gofs.Info, err error) (gofs.Info, error) {
				if errors.Is(err, context.Canceled) {
					return info, failure
				}
				return info, err
			}}
		})
		if len(probe.Diagnostics) != 1 || !strings.Contains(probe.Diagnostics[0], "Lstat /:") {
			t.Errorf("cancellation %+v: diagnostics = %q", failure, probe.Diagnostics)
		}
	}
}

// A profile may allow omitted sizes. Any size that is reported must
// still agree with the five bytes in the fixture.
func FuzzConformanceFileSize(f *testing.F) {
	for flags := range byte(4) {
		f.Add(flags, int64(5))
		f.Add(flags, int64(6))
		f.Add(flags, int64(-1))
	}
	f.Fuzz(func(t *testing.T, flags byte, size int64) {
		p := testfs.FullProfile
		p.KnownSize = flags&1 != 0
		known := flags&2 != 0
		probe := &testfs.Control{Name: "open/00000000/file"}
		gofs.RunConformance(probe, p, func(*testfs.Control) gofs.FS {
			return faultyStat{testfs.ConformanceMemory(mem.NewMemory(), true), func(info gofs.Info, err error) (gofs.Info, error) {
				info.SizeKnown, info.Size = known, size
				return info, err
			}}
		})
		if known && size != 5 || !known && p.KnownSize {
			if len(probe.Diagnostics) != 1 || !strings.Contains(probe.Diagnostics[0], "want size 5") {
				t.Fatalf("missing size diagnostic: %q", probe.Diagnostics)
			}
		} else if len(probe.Diagnostics) != 0 {
			t.Fatal(probe.Diagnostics)
		}
	})
}

func FuzzConformanceFaults(f *testing.F) {
	for i := range conformanceFaults(0) {
		f.Add(byte(i), byte(5))
	}
	f.Fuzz(func(t *testing.T, index, value byte) {
		faults := conformanceFaults(value)
		faults[int(index)%len(faults)].check(t)
	})
}

// Observe the actual Open calls. A subtest name alone cannot show that the
// requested combination reached the backend, particularly for invalid flags.
type openMatrix struct {
	*testfs.Control
	calls map[string]bool
}

func (m *openMatrix) Run(name string, check func(*openMatrix)) bool {
	if !strings.HasPrefix(name, "open/") {
		return true
	}
	m.Name = name
	return m.Control.Run(name, func(*testfs.Control) { check(m) })
}

type recordingOpens struct {
	gofs.FS
	matrix *openMatrix
}

func (v recordingOpens) Open(ctx context.Context, p gofs.Path, o gofs.OpenOptions) (gofs.File, error) {
	var bits byte
	for i, set := range []bool{o.Read, o.Write, o.Create, o.Exclusive, o.Truncate, o.Append, o.RegularOnly, o.Coherent} {
		if set {
			bits |= 1 << i
		}
	}
	// Ignore the additional ordinary opens used to check the contents.
	if name := fmt.Sprintf("open/%08b%s", bits, p); name == v.matrix.Name {
		v.matrix.calls[name] = true
	}
	return v.FS.Open(ctx, p, o)
}

func TestConformanceOpenMatrix(t *testing.T) {
	m := &openMatrix{&testfs.Control{}, make(map[string]bool)}
	gofs.RunConformance(m, testfs.FullProfile, func(*openMatrix) gofs.FS {
		return recordingOpens{testfs.ConformanceMemory(mem.NewMemory(), true), m}
	})
	if len(m.Diagnostics) > 0 {
		t.Fatal(m.Diagnostics)
	}
	for _, p := range []gofs.Path{testfs.FilePath, gofs.MustPath("/missing")} {
		for bits := range 256 {
			if name := fmt.Sprintf("open/%08b%s", bits, p); !m.calls[name] {
				t.Fatalf("missing matching Open call for %s", name)
			}
		}
	}
}

// Report a metadata change on a refused exclusive create. The suite can
// compare a field only if both observations were available.
type changingMetadata struct {
	gofs.FS
	field         byte
	before, after int16
	refused       bool
}

func (v *changingMetadata) Open(ctx context.Context, p gofs.Path, opts gofs.OpenOptions) (gofs.File, error) {
	f, err := v.FS.Open(ctx, p, opts)
	if p == testfs.FilePath && opts.Exclusive && errors.Is(err, gofs.ErrExist) {
		v.refused = true
	}
	return f, err
}

func (v *changingMetadata) Lstat(ctx context.Context, p gofs.Path) (gofs.Info, error) {
	info, err := v.FS.Lstat(ctx, p)
	if err != nil || p != testfs.FilePath {
		return info, err
	}
	value := v.before
	if v.refused {
		value = v.after
	}
	known := value >= 0
	switch v.field {
	case 0:
		info.ModeKnown, info.Mode = known, gofs.Mode(value).Perm()
	case 1:
		info.ModTimeKnown, info.ModTime = known, time.Unix(int64(value), 0)
	case 2, 3:
		id := gofs.OptionalPrincipal{Set: known, Value: gofs.PrincipalID{Authority: "test", Scheme: "number", ID: fmt.Sprint(value)}}
		if v.field == 2 {
			info.Owner = id
		} else {
			info.Group = id
		}
	}
	return info, nil
}

func FuzzConformanceRefusedOpen(f *testing.F) {
	for field := range byte(4) {
		f.Add(field, int16(0), int16(1))
		f.Add(field, int16(1), int16(0))
		f.Add(field, int16(0), int16(0))
		f.Add(field, int16(-1), int16(1))
		f.Add(field, int16(1), int16(-1))
	}
	f.Fuzz(func(t *testing.T, field byte, before, after int16) {
		fields := []string{"mode", "modification time", "owner", "group"}
		field %= byte(len(fields))
		probe := &testfs.Control{Name: "open/00001100/file"}
		v := &changingMetadata{FS: testfs.ConformanceMemory(mem.NewMemory(), true), field: field, before: before, after: after}
		gofs.RunConformance(probe, testfs.FullProfile, func(*testfs.Control) gofs.FS { return v })
		if !v.refused {
			t.Fatal("missing exclusive create refusal")
		}
		// Negative values stand for unavailable observations.
		changed := before != after
		if field == 0 {
			changed = before&0777 != after&0777
		}
		if before >= 0 && after >= 0 && changed {
			if len(probe.Diagnostics) != 1 || !strings.Contains(probe.Diagnostics[0], fields[field]+" changed") {
				t.Fatalf("missed change in %s: %q", fields[field], probe.Diagnostics)
			}
		} else if len(probe.Diagnostics) != 0 {
			t.Fatalf("unexpected change in %s: %q", fields[field], probe.Diagnostics)
		}
	})
}

// ConformanceMemory starts with unknown timestamps. Change an unrelated
// observation only after a successful SetModTime on the selected entry.
type timedMetadata struct {
	gofs.FS
	path   gofs.Path
	change func(*gofs.Info)
}

func (v timedMetadata) Lstat(ctx context.Context, p gofs.Path) (gofs.Info, error) {
	info, err := v.FS.Lstat(ctx, p)
	if err == nil && p == v.path {
		info.Owner = gofs.WithPrincipal(gofs.PrincipalID{Authority: "test", Scheme: "user", ID: "1"})
		if info.ModTimeKnown {
			v.change(&info)
		}
	}
	return info, err
}

func TestConformanceSetModTime(t *testing.T) {
	for _, tc := range []struct {
		name, diagnostic string
		change           func(*gofs.Info)
	}{
		{"unknown-mode", "", func(i *gofs.Info) { i.ModeKnown, i.Mode = false, 0 }},
		{"changed-mode", "mode changed", func(i *gofs.Info) { i.Mode ^= 0001 }},
		{"changed-owner", "owner changed", func(i *gofs.Info) { i.Owner.Value.ID = "2" }},
		{"unknown-time", "SetModTime", func(i *gofs.Info) { i.ModTimeKnown = false }},
		{"wrong-time", "SetModTime", func(i *gofs.Info) { i.ModTime = i.ModTime.Add(time.Second) }},
	} {
		for name, path := range map[string]gofs.Path{"metadata": testfs.FilePath, "links": gofs.MustPath("/link")} {
			t.Run(name+"/"+tc.name, func(t *testing.T) {
				probe := &testfs.Control{Name: name}
				gofs.RunConformance(probe, testfs.FullProfile, func(*testfs.Control) gofs.FS {
					return timedMetadata{testfs.ConformanceMemory(mem.NewMemory(), true), path, tc.change}
				})
				if tc.diagnostic == "" {
					if len(probe.Diagnostics) != 0 {
						t.Fatal(probe.Diagnostics)
					}
				} else if len(probe.Diagnostics) != 1 || !strings.Contains(probe.Diagnostics[0], tc.diagnostic) {
					t.Fatalf("diagnostics = %q, want %q", probe.Diagnostics, tc.diagnostic)
				}
			})
		}
	}
}

type directoryView struct {
	gofs.FS
	wrap func(gofs.Dir) gofs.Dir
}

func (v directoryView) OpenDir(ctx context.Context, p gofs.Path) (gofs.Dir, error) {
	d, err := v.FS.OpenDir(ctx, p)
	if err != nil || !p.IsRoot() {
		return d, err
	}
	return v.wrap(d), nil
}

// Leave the first batch intact but reuse a later batch on close.
type recyclingDir struct {
	gofs.Dir
	limit int
	batch []gofs.Entry
}

func (d *recyclingDir) ReadDir(ctx context.Context, limit int) ([]gofs.Entry, error) {
	batch, err := d.Dir.ReadDir(ctx, limit)
	if limit == d.limit && len(batch) != 0 {
		d.batch = batch
	}
	return batch, err
}

func (d *recyclingDir) Close() error {
	clear(d.batch)
	return d.Dir.Close()
}

func TestConformanceDirectoryOwnership(t *testing.T) {
	for _, limit := range []int{0, -1, 2} {
		probe := &testfs.Control{Name: "directory"}
		gofs.RunConformance(probe, testfs.FullProfile, func(*testfs.Control) gofs.FS {
			return directoryView{testfs.ConformanceMemory(mem.NewMemory(), true), func(d gofs.Dir) gofs.Dir {
				return &recyclingDir{Dir: d, limit: limit}
			}}
		})
		if len(probe.Diagnostics) != 1 || !strings.Contains(probe.Diagnostics[0], "batch changed") {
			t.Errorf("ReadDir(%d) diagnostics = %q, want changed batch", limit, probe.Diagnostics)
		}
	}
}

// Alter a single class of result while preserving the real cursor's
// position, close behavior and validation of the context.
type faultyDir struct {
	gofs.Dir
	alter func(int, []gofs.Entry, error) ([]gofs.Entry, error)
}

func (d faultyDir) ReadDir(ctx context.Context, n int) ([]gofs.Entry, error) {
	batch, err := d.Dir.ReadDir(ctx, n)
	return d.alter(n, batch, err)
}

func TestConformanceDirectoryResults(t *testing.T) {
	for _, tc := range []struct {
		name, diagnostic string
		alter            func(int, []gofs.Entry, error) ([]gofs.Entry, error)
	}{
		{"nil-at-end", "at end", func(n int, batch []gofs.Entry, err error) ([]gofs.Entry, error) {
			if n <= 0 && len(batch) == 0 && err == nil {
				return nil, nil
			}
			return batch, err
		}},
		{"entries-with-eof", "positive ReadDir returned entries with EOF", func(n int, batch []gofs.Entry, err error) ([]gofs.Entry, error) {
			if n == 2 && err == io.EOF {
				return []gofs.Entry{{}}, err
			}
			return batch, err
		}},
		{"missing", "missing children", func(n int, batch []gofs.Entry, err error) ([]gofs.Entry, error) {
			if n == 0 && len(batch) > 0 {
				batch = batch[1:]
			}
			return batch, err
		}},
		{"duplicate", "repeated child", func(n int, batch []gofs.Entry, err error) ([]gofs.Entry, error) {
			if n < 0 && len(batch) >= 2 {
				batch[1] = batch[0]
			}
			return batch, err
		}},
		{"oversized", "ReadDir(2) returned 3 entries", func(n int, batch []gofs.Entry, err error) ([]gofs.Entry, error) {
			if n == 2 && len(batch) == 2 {
				batch = append(batch, batch[0])
			}
			return batch, err
		}},
		{"failed-with-data", "returned entries with", func(n int, batch []gofs.Entry, err error) ([]gofs.Entry, error) {
			if n == 0 && errors.Is(err, context.Canceled) {
				return []gofs.Entry{{}}, err
			}
			return batch, err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			probe := &testfs.Control{Name: "directory"}
			gofs.RunConformance(probe, testfs.FullProfile, func(*testfs.Control) gofs.FS {
				return directoryView{testfs.ConformanceMemory(mem.NewMemory(), true), func(d gofs.Dir) gofs.Dir {
					return faultyDir{d, tc.alter}
				}}
			})
			if len(probe.Diagnostics) != 1 || !strings.Contains(probe.Diagnostics[0], tc.diagnostic) {
				t.Fatalf("diagnostics = %q, want %q", probe.Diagnostics, tc.diagnostic)
			}
		})
	}
}

// Each stat precedes a fresh listing, which in turn precedes the next
// stat. With append-only writers, neither transition can lose bytes.
func TestConformanceAppendListing(t *testing.T) {
	for _, tc := range []struct {
		stat, listed int64
		known        bool
		want         string
	}{
		{0, 0, false, "listing during append"},
		{32, 0, true, "listing during append"},
		{0, 1, true, "listing during append"},
		{0, 1 << 20, true, "listing during append"},
		{0, 32, true, "stat during append"},
	} {
		probe := &testfs.Control{Name: "concurrent-append"}
		gofs.RunConformance(probe, testfs.FullProfile, func(*testfs.Control) gofs.FS {
			v := faultyStat{testfs.ConformanceMemory(mem.NewMemory(), true), func(info gofs.Info, err error) (gofs.Info, error) {
				info.Size, info.SizeKnown = tc.stat, true
				return info, err
			}}
			return directoryView{v, func(d gofs.Dir) gofs.Dir {
				return faultyDir{d, func(_ int, batch []gofs.Entry, err error) ([]gofs.Entry, error) {
					for i := range batch {
						if batch[i].Name.String() == "new" {
							batch[i].Info.Size, batch[i].Info.SizeKnown = tc.listed, tc.known
						}
					}
					return batch, err
				}}
			}}
		})
		if len(probe.Diagnostics) != 1 || !strings.Contains(probe.Diagnostics[0], tc.want) {
			t.Errorf("observations %+v: diagnostics = %q", tc, probe.Diagnostics)
		}
	}
}
