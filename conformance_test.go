package gofs_test

import (
	"context"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/asciimoth/gofs"
)

var fullProfile = gofs.ConformanceProfile{
	Writable: true, Exclusive: true, Truncate: true, Append: true,
	Coherent: true, KnownSize: true, Symlinks: true, ByteNames: true,
}

func TestMemoryConformance(t *testing.T) {
	gofs.RunConformance(t, fullProfile, func(*testing.T) gofs.FS {
		return gofs.ConformanceMemory(true)
	})
}

// control runs one named case and records its diagnostics. Fatalf stops
// only that case. Unexpected panics still fail the enclosing Go test.
type control struct {
	*testing.T
	name        string
	diagnostics []string
}

func (t *control) Run(name string, check func(*control)) bool {
	if name == t.name {
		defer func() {
			if v := recover(); v != nil && v != t {
				panic(v)
			}
		}()
		check(t)
	}
	return len(t.diagnostics) == 0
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

type conformanceFault struct {
	name, test, diagnostic string
	wrap                   func(gofs.File) gofs.File
}

// Vary the first invalid count and the number of bytes delivered before
// a late read error. Each case must fail for its designated reason.
func conformanceFaults(value byte) []conformanceFault {
	var shared gofs.File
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
		{"close-error", "validation", io.ErrClosedPipe.Error(), func(f gofs.File) gofs.File {
			return failingClose{f}
		}},
		{"short-append", "concurrent-append", "block 0: append", func(f gofs.File) gofs.File {
			return shortWriter{f}
		}},
		{"positioned-read", "independent-reads", "ReadAt(3)", func(f gofs.File) gofs.File {
			return movingReader{f}
		}},
	}
}

func (fault conformanceFault) check(t *testing.T) {
	t.Helper()
	probe := &control{T: t, name: fault.test}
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
