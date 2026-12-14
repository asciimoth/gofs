package gofs

import (
	"context"
	"io"
	"sync/atomic"
	"testing"
	"time"
)

// minimalFS exposes only the current core methods. The zero profile gives
// a read-only view. Fuzz tests also enable individual open guarantees.
// Use memory for storage, with independent policy checks before lookup.
type minimalFS struct {
	FS
	profile ConformanceProfile
	closed  atomic.Bool
	chunk   int
}

func (v *minimalFS) Close() error {
	v.closed.Store(true)
	return v.FS.Close()
}

func (v *minimalFS) Open(ctx context.Context, p Path, opts OpenOptions) (File, error) {
	if nilContext(ctx) || opts.Validate() != nil {
		return nil, ErrInvalidOptions
	}
	if !p.IsValid() {
		return nil, ErrInvalidPath
	}
	if v.closed.Load() {
		return nil, ErrClosed
	}
	if !v.profile.Writable && (opts.Write || opts.Create) {
		return nil, ErrPermission
	}
	if opts.Coherent && !v.profile.Coherent || opts.Exclusive && !v.profile.Exclusive ||
		opts.Truncate && !v.profile.Truncate || opts.Append && !v.profile.Append {
		return nil, ErrNotSupported
	}
	f, err := v.FS.Open(ctx, p, opts)
	if err != nil {
		return nil, err
	}
	return minimalFile{f, v.chunk}, nil
}

type minimalFile struct {
	File
	chunk int
}

// Memory fills the request up to EOF. Report a short final prefix with
// EOF on the same call, and split longer reads into small chunks.
func (f minimalFile) Read(p []byte) (int, error) {
	p = p[:min(len(p), f.chunk)]
	n, err := f.File.Read(p)
	if n < len(p) && err == nil {
		return n, io.EOF
	}
	return n, err
}

func (v *minimalFS) Lstat(ctx context.Context, p Path) (Info, error) {
	info, err := v.FS.Lstat(ctx, p)
	if err != nil {
		return Info{}, err
	}
	return minimalInfo(info, v.profile), nil
}

func (v *minimalFS) OpenDir(ctx context.Context, p Path) (Dir, error) {
	d, err := v.FS.OpenDir(ctx, p)
	if err != nil {
		return nil, err
	}
	return minimalDir{d, v.profile}, nil
}

type minimalDir struct {
	Dir
	profile ConformanceProfile
}

func (d minimalDir) ReadDir(ctx context.Context, limit int) ([]Entry, error) {
	entries, err := d.Dir.ReadDir(ctx, min(limit, 1))
	for i := range entries {
		entries[i].Info = minimalInfo(entries[i].Info, d.profile)
	}
	return entries, err
}

// The read-only fixture models a fixed image with a timestamp and named
// principals. Memory itself reports these fields as unknown.
func minimalInfo(info Info, profile ConformanceProfile) Info {
	if !profile.KnownSize {
		info.Size, info.SizeKnown = 0, false
	}
	if !profile.Writable {
		info.ModTimeKnown, info.ModTime = true, time.Unix(42, 0)
		info.Owner = WithPrincipal(PrincipalID{Authority: "image", Scheme: "user", ID: "author"})
		info.Group = WithPrincipal(PrincipalID{Authority: "image", Scheme: "group", ID: "readers"})
	}
	return info
}

func (v *minimalFS) Sub(ctx context.Context, p Path) (FS, error) {
	child, err := v.FS.Sub(ctx, p)
	if err != nil {
		return nil, err
	}
	return &minimalFS{FS: child, profile: v.profile, chunk: v.chunk}, nil
}

func TestLimitedConformance(t *testing.T) {
	profile := ConformanceProfile{Writable: true, Append: true}
	RunConformance(t, profile, func(*testing.T) FS {
		return &minimalFS{FS: ConformanceMemory(false), profile: profile, chunk: 1}
	})
}

func TestMinimalConformance(t *testing.T) {
	RunConformance(t, ConformanceProfile{}, func(*testing.T) FS {
		return &minimalFS{FS: ConformanceMemory(false), chunk: 2}
	})
}

// Cross-check profiles against the same seeded tree, including legal short
// batches and short reads with different boundaries relative to EOF.
func FuzzConformance(f *testing.F) {
	for _, flags := range []byte{0, 1, 9, 0x0d, 0x35, 0xff} {
		f.Add(flags, flags%7)
	}
	f.Fuzz(func(t *testing.T, flags, chunk byte) {
		profile := ConformanceProfile{
			Writable: flags&1 != 0, Exclusive: flags&2 != 0,
			Truncate: flags&4 != 0, Append: flags&8 != 0,
			Coherent: flags&16 != 0, KnownSize: flags&32 != 0,
			Symlinks: flags&64 != 0, ByteNames: flags&128 != 0,
		}
		RunConformance(t, profile, func(*testing.T) FS {
			return &minimalFS{FS: ConformanceMemory(profile.Symlinks), profile: profile, chunk: 1 + int(chunk)}
		})
	})
}
