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
)

var fullProfile = gofs.ConformanceProfile{
	Writable: true, Exclusive: true, Truncate: true, Append: true,
	Coherent: true, KnownSize: true, Symlinks: true, ByteNames: true,
	Size: true, Resize: true, Mkdir: true, Remove: true, Rename: true, CreateSymlink: true,
	Chmod: true, LinkChmod: true, SetModTime: true, LinkSetModTime: true,
	Scenarios: gofs.ConformanceScenarios{Git: true, Database: true, Rsync: true, LogRotation: true},
}

func TestMemoryConformance(t *testing.T) {
	gofs.RunConformance(t, fullProfile, func(*testing.T) gofs.FS {
		return gofs.ConformanceMemory(true)
	})
}

func TestConformanceScenarioSelection(t *testing.T) {
	for _, tc := range []struct {
		name   string
		enable gofs.ConformanceScenarios
	}{
		{"scenario/git", gofs.ConformanceScenarios{Git: true}},
		{"scenario/database", gofs.ConformanceScenarios{Database: true}},
		{"scenario/rsync", gofs.ConformanceScenarios{Rsync: true}},
		{"scenario/log-rotation", gofs.ConformanceScenarios{LogRotation: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			probe := &control{name: tc.name}
			p := fullProfile
			p.Scenarios = gofs.ConformanceScenarios{}
			gofs.RunConformance(probe, p, func(*control) gofs.FS {
				t.Fatal("disabled scenario requested a fixture")
				return nil
			})
			p.Scenarios = tc.enable
			p.Writable = false
			gofs.RunConformance(probe, p, func(*control) gofs.FS {
				return gofs.ConformanceMemory(true)
			})
			if len(probe.diagnostics) != 1 || !strings.Contains(probe.diagnostics[0], "requires Writable") {
				t.Fatalf("missing prerequisite diagnostics = %q", probe.diagnostics)
			}
		})
	}
}

// control runs one named case and records its diagnostics. Fatalf stops
// only that case. Unexpected panics still fail the enclosing Go test.
type control struct {
	name        string
	diagnostics []string
	cleanups    []func()
}

func (t *control) Run(name string, check func(*control)) bool {
	if name == t.name {
		defer func() {
			// Finish the subtest before the caller inspects its diagnostics.
			for len(t.cleanups) > 0 {
				last := len(t.cleanups) - 1
				cleanup := t.cleanups[last]
				t.cleanups = t.cleanups[:last]
				cleanup()
			}
			if v := recover(); v != nil && v != t {
				panic(v)
			}
		}()
		check(t)
	}
	return len(t.diagnostics) == 0
}

func (t *control) Cleanup(fn func()) {
	t.cleanups = append(t.cleanups, fn)
}

func (t *control) Errorf(format string, args ...any) {
	t.diagnostics = append(t.diagnostics, fmt.Sprintf(format, args...))
}

func (t *control) Fatalf(format string, args ...any) {
	t.Errorf(format, args...)
	panic(t)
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
	if strings.HasPrefix(string(p), f.prefix) {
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

type failingClose struct{ gofs.File }

func (f failingClose) Close() error {
	if err := f.File.Close(); err != nil {
		return err
	}
	return io.ErrClosedPipe
}

type shortWriter struct{ gofs.File }

func (f shortWriter) Write(p []byte) (int, error) { return len(p) - 1, nil }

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
			return faultyFile{f, func(p []byte) (int, error) {
				if len(p) == 0 {
					return 0, io.EOF
				}
				return f.Read(p)
			}}
		}},
		{"positioned-read", "independent-reads", "ReadAt(3)", func(f gofs.File) gofs.File {
			return movingReader{f}
		}},
		{"wrong-length", "length", "want 5", func(f gofs.File) gofs.File {
			return wrongLength{File: f, extra: 1 + int64(value)}
		}},
		{"stale-length", "length", "failed Size returned", func(f gofs.File) gofs.File {
			return wrongLength{File: f, extra: 1 + int64(value), onFailure: true}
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
	}
}

func (fault conformanceFault) check(t *testing.T) {
	t.Helper()
	probe := &control{name: fault.test}
	gofs.RunConformance(probe, fullProfile, func(*control) gofs.FS {
		return faultyOpen{gofs.ConformanceMemory(true), fault.wrap}
	})
	if len(probe.diagnostics) != 1 || !strings.Contains(probe.diagnostics[0], fault.diagnostic) {
		t.Fatalf("%s diagnostics = %q, want %q", fault.name, probe.diagnostics, fault.diagnostic)
	}
}

func TestConformanceDetectsFaults(t *testing.T) {
	for _, fault := range conformanceFaults(5) {
		t.Run(fault.name, fault.check)
	}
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
	*control
	calls map[gofs.Path]map[gofs.OpenOptions]bool
}

func (m *openMatrix) Run(name string, check func(*openMatrix)) bool {
	if !strings.HasPrefix(name, "open/") {
		return true
	}
	m.name = name
	return m.control.Run(name, func(*control) { check(m) })
}

type recordingOpens struct {
	gofs.FS
	matrix *openMatrix
}

func (v recordingOpens) Open(ctx context.Context, p gofs.Path, o gofs.OpenOptions) (gofs.File, error) {
	if v.matrix.calls[p] == nil {
		v.matrix.calls[p] = make(map[gofs.OpenOptions]bool)
	}
	v.matrix.calls[p][o] = true
	return v.FS.Open(ctx, p, o)
}

func TestConformanceOpenMatrix(t *testing.T) {
	m := &openMatrix{&control{}, make(map[gofs.Path]map[gofs.OpenOptions]bool)}
	gofs.RunConformance(m, fullProfile, func(*openMatrix) gofs.FS {
		return recordingOpens{gofs.ConformanceMemory(true), m}
	})
	if len(m.diagnostics) > 0 {
		t.Fatal(m.diagnostics)
	}
	for _, p := range []gofs.Path{filePath, gofs.MustPath("/missing")} {
		if len(m.calls[p]) != 256 {
			t.Errorf("Open(%v) exercised %d distinct flag combinations, want 256", p, len(m.calls[p]))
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
	if p == filePath && opts.Exclusive && errors.Is(err, gofs.ErrExist) {
		v.refused = true
	}
	return f, err
}

func (v *changingMetadata) Lstat(ctx context.Context, p gofs.Path) (gofs.Info, error) {
	info, err := v.FS.Lstat(ctx, p)
	if err != nil || p != filePath {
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
		probe := &control{name: "open/00001100/file"}
		v := &changingMetadata{FS: gofs.ConformanceMemory(true), field: field, before: before, after: after}
		gofs.RunConformance(probe, fullProfile, func(*control) gofs.FS { return v })
		if !v.refused {
			t.Fatal("missing exclusive create refusal")
		}
		// Negative values stand for unavailable observations.
		changed := before != after
		if field == 0 {
			changed = before&0777 != after&0777
		}
		if before >= 0 && after >= 0 && changed {
			if len(probe.diagnostics) != 1 || !strings.Contains(probe.diagnostics[0], fields[field]+" changed") {
				t.Fatalf("missed change in %s: %q", fields[field], probe.diagnostics)
			}
		} else if len(probe.diagnostics) != 0 {
			t.Fatalf("unexpected change in %s: %q", fields[field], probe.diagnostics)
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
		for name, path := range map[string]gofs.Path{"metadata": filePath, "links": gofs.MustPath("/link")} {
			t.Run(name+"/"+tc.name, func(t *testing.T) {
				probe := &control{name: name}
				gofs.RunConformance(probe, fullProfile, func(*control) gofs.FS {
					return timedMetadata{gofs.ConformanceMemory(true), path, tc.change}
				})
				if tc.diagnostic == "" {
					if len(probe.diagnostics) != 0 {
						t.Fatal(probe.diagnostics)
					}
				} else if len(probe.diagnostics) != 1 || !strings.Contains(probe.diagnostics[0], tc.diagnostic) {
					t.Fatalf("diagnostics = %q, want %q", probe.diagnostics, tc.diagnostic)
				}
			})
		}
	}
}

// Leave the first batch intact but reuse a later batch on close.
type recyclingView struct {
	gofs.FS
	limit int
}

func (v recyclingView) OpenDir(ctx context.Context, p gofs.Path) (gofs.Dir, error) {
	d, err := v.FS.OpenDir(ctx, p)
	if err != nil || !p.IsRoot() {
		return d, err
	}
	return &recyclingDir{Dir: d, limit: v.limit}, nil
}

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
		probe := &control{name: "directory"}
		gofs.RunConformance(probe, fullProfile, func(*control) gofs.FS {
			return recyclingView{gofs.ConformanceMemory(true), limit}
		})
		if len(probe.diagnostics) != 1 || !strings.Contains(probe.diagnostics[0], "batch changed") {
			t.Errorf("ReadDir(%d) diagnostics = %q, want changed batch", limit, probe.diagnostics)
		}
	}
}
