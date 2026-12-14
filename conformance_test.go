package gofs_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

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
