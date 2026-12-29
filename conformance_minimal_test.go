package gofs_test

import (
	"context"
	"io"
	"sync/atomic"
	"testing"
	"time"

	"github.com/asciimoth/gofs"
	"github.com/asciimoth/gofs/internal/backend"
	"github.com/asciimoth/gofs/internal/fssupport"
	"github.com/asciimoth/gofs/internal/testfs"
	"github.com/asciimoth/gofs/mem"
)

// minimalFS exposes only the current core methods. The zero profile gives
// a read-only view. Fuzz tests also enable individual open guarantees.
// Use memory for storage, with independent policy checks before lookup.
type minimalFS struct {
	gofs.FS
	profile gofs.ConformanceProfile
	closed  atomic.Bool
	chunk   int
}

func (v *minimalFS) Close() error {
	v.closed.Store(true)
	return v.FS.Close()
}

func (v *minimalFS) Open(ctx context.Context, p gofs.Path, opts gofs.OpenOptions) (gofs.File, error) {
	if fssupport.NilContext(ctx) || opts.Validate() != nil {
		return nil, gofs.ErrInvalidOptions
	}
	if !p.IsValid() {
		return nil, gofs.ErrInvalidPath
	}
	if v.closed.Load() {
		return nil, gofs.ErrClosed
	}
	if !v.profile.Writable && (opts.Write || opts.Create) {
		return nil, gofs.ErrPermission
	}
	if p.IsRoot() {
		return v.FS.Open(ctx, p, opts)
	}
	if opts.Coherent && !v.profile.Coherent || opts.Exclusive && !v.profile.Exclusive ||
		opts.Truncate && !v.profile.Truncate || opts.Append && !v.profile.Append {
		return nil, gofs.ErrNotSupported
	}
	f, err := v.FS.Open(ctx, p, opts)
	if err != nil {
		return nil, err
	}
	return &minimalFile{File: f, chunk: v.chunk, profile: v.profile, write: opts.Write}, nil
}

type minimalFile struct {
	gofs.File
	chunk         int
	profile       gofs.ConformanceProfile
	write, closed bool
}

// Memory fills the request up to EOF. Report a short final prefix with
// EOF on the same call, and split longer reads into small chunks.
func (f *minimalFile) Read(p []byte) (int, error) {
	p = p[:min(len(p), f.chunk)]
	n, err := f.File.Read(p)
	if n < len(p) && err == nil {
		return n, io.EOF
	}
	return n, err
}

func (v *minimalFS) Lstat(ctx context.Context, p gofs.Path) (gofs.Info, error) {
	info, err := v.FS.Lstat(ctx, p)
	if err != nil {
		return gofs.Info{}, err
	}
	return minimalInfo(info, v.profile), nil
}

func (v *minimalFS) OpenDir(ctx context.Context, p gofs.Path) (gofs.Dir, error) {
	d, err := v.FS.OpenDir(ctx, p)
	if err != nil {
		return nil, err
	}
	return minimalDir{d, v.profile}, nil
}

type minimalDir struct {
	gofs.Dir
	profile gofs.ConformanceProfile
}

func (d minimalDir) ReadDir(ctx context.Context, limit int) ([]gofs.Entry, error) {
	entries, err := d.Dir.ReadDir(ctx, min(limit, 1))
	for i := range entries {
		entries[i].Info = minimalInfo(entries[i].Info, d.profile)
	}
	return entries, err
}

// The read-only fixture models a fixed image with a timestamp and named
// principals. Memory itself reports these fields as unknown.
func minimalInfo(info gofs.Info, profile gofs.ConformanceProfile) gofs.Info {
	if !profile.KnownSize {
		info.Size, info.SizeKnown = 0, false
	}
	if !profile.Writable {
		info.ModTimeKnown, info.ModTime = true, time.Unix(42, 0)
		info.Owner = gofs.WithPrincipal(gofs.PrincipalID{Authority: "image", Scheme: "user", ID: "author"})
		info.Group = gofs.WithPrincipal(gofs.PrincipalID{Authority: "image", Scheme: "group", ID: "readers"})
	}
	return info
}

func (v *minimalFS) Sub(ctx context.Context, p gofs.Path) (gofs.FS, error) {
	child, err := v.FS.Sub(ctx, p)
	if err != nil {
		return nil, err
	}
	return &minimalFS{FS: child, profile: v.profile, chunk: v.chunk}, nil
}

func TestLimitedConformance(t *testing.T) {
	profile := gofs.ConformanceProfile{Writable: true, Append: true, Symlinks: true, Chmod: true, SetModTime: true}
	gofs.RunConformance(t, profile, func(*testing.T) gofs.FS {
		return &minimalFS{FS: testfs.ConformanceMemory(mem.NewMemory(), true), profile: profile, chunk: 1}
	})
}

func TestResizeUnlinkedFile(t *testing.T) {
	// Resize through an append handle without Rename or handle Size.
	profile := gofs.ConformanceProfile{Writable: true, Append: true, Coherent: true, Remove: true, Resize: true}
	gofs.RunConformance(t, profile, func(*testing.T) gofs.FS {
		return &minimalFS{FS: testfs.ConformanceMemory(mem.NewMemory(), false), profile: profile, chunk: 2}
	})
}

func TestSizeWithoutResize(t *testing.T) {
	profile := gofs.ConformanceProfile{Writable: true, Size: true, Rename: true, Remove: true, Coherent: true}
	gofs.RunConformance(t, profile, func(*testing.T) gofs.FS {
		return &minimalFS{FS: testfs.ConformanceMemory(mem.NewMemory(), false), profile: profile, chunk: 2}
	})
}

func TestMinimalConformance(t *testing.T) {
	gofs.RunConformance(t, gofs.ConformanceProfile{}, func(*testing.T) gofs.FS {
		return &minimalFS{FS: testfs.ConformanceMemory(mem.NewMemory(), false), chunk: 2}
	})
}

// Cross-check profiles against the same seeded tree, including legal short
// batches and short reads with different boundaries relative to EOF.
func FuzzConformance(f *testing.F) {
	for _, flags := range []byte{0, 1, 9, 0x0d, 0x35, 0xff} {
		f.Add(flags, flags%7)
	}
	f.Add(byte(255), byte(255))
	f.Add(byte(127), byte(255))
	f.Add(byte(1), byte(10))
	f.Add(byte(1), byte(2))
	f.Add(byte(3), byte(152)) // Rsync with timestamps and without chmod.
	f.Fuzz(func(t *testing.T, flags, chunk byte) {
		profile := gofs.ConformanceProfile{
			Writable: flags&1 != 0, Exclusive: flags&2 != 0,
			Truncate: flags&4 != 0, Append: flags&8 != 0,
			Coherent: flags&16 != 0, KnownSize: flags&32 != 0,
			Symlinks: flags&64 != 0, ByteNames: flags&128 != 0,
		}
		profile.Size, profile.Resize = chunk&1 != 0, chunk&2 != 0
		profile.Mkdir, profile.Remove, profile.Rename = chunk&4 != 0, chunk&8 != 0, chunk&16 != 0
		profile.CreateSymlink, profile.Chmod, profile.SetModTime = chunk&32 != 0, chunk&64 != 0, chunk&128 != 0
		profile.LinkChmod = profile.Chmod && flags&128 != 0
		profile.LinkSetModTime = profile.SetModTime && flags&32 != 0
		profile.Scenarios = gofs.ConformanceScenarios{
			Git:         profile.Writable && profile.Exclusive && profile.Mkdir && profile.Rename && profile.Remove,
			Database:    profile.Writable && profile.Exclusive && profile.Size && profile.Resize && profile.Remove,
			Rsync:       profile.Writable && profile.Exclusive && profile.Rename && profile.Remove && profile.SetModTime,
			LogRotation: profile.Writable && profile.Append && profile.Coherent && profile.Rename,
		}
		gofs.RunConformance(t, profile, func(*testing.T) gofs.FS {
			// With all capabilities enabled, exercise validation directly
			// on memory too. The policy wrapper handles refusals itself.
			if flags == 255 && chunk == 255 {
				return testfs.ConformanceMemory(mem.NewMemory(), true)
			}
			return &minimalFS{FS: testfs.ConformanceMemory(mem.NewMemory(), profile.Symlinks), profile: profile, chunk: 1 + int(chunk)}
		})
	})
}

func (f *minimalFile) Close() error {
	f.closed = true
	return f.File.Close()
}

func (f *minimalFile) Size(ctx context.Context) (int64, error) {
	if err := backend.CheckFile(ctx, "Size", gofs.Path{}, !f.closed, true); err != nil {
		return 0, err
	}
	if !f.profile.Size {
		return 0, gofs.ErrNotSupported
	}
	return f.File.Size(ctx)
}

func (f *minimalFile) Truncate(ctx context.Context, size int64) error {
	if size < 0 {
		return gofs.ErrInvalidOptions
	}
	if err := backend.CheckFile(ctx, "Truncate", gofs.Path{}, !f.closed, f.write); err != nil {
		return err
	}
	if !f.profile.Resize {
		return gofs.ErrNotSupported
	}
	return f.File.Truncate(ctx, size)
}

// Policy denial precedes lookup, including for a missing or protected name.
func (v *minimalFS) change(ctx context.Context, p gofs.Path, supported bool, rootError error) error {
	if fssupport.NilContext(ctx) {
		return gofs.ErrInvalidOptions
	}
	if !p.IsValid() {
		return gofs.ErrInvalidPath
	}
	if v.closed.Load() {
		return gofs.ErrClosed
	}
	if !v.profile.Writable {
		return gofs.ErrPermission
	}
	if err := ctx.Err(); err != nil {
		return backend.ContextError(ctx, "change", p, err)
	}
	if rootError != nil {
		return rootError
	}
	if !supported {
		return gofs.ErrNotSupported
	}
	return nil
}

func rootRefusal(p gofs.Path, err error) error {
	if p.IsRoot() {
		return err
	}
	return nil
}

func (v *minimalFS) Mkdir(ctx context.Context, p gofs.Path, s gofs.CreateSecurity) error {
	if err := s.Validate(); err != nil {
		return err
	}
	if err := v.change(ctx, p, v.profile.Mkdir, rootRefusal(p, gofs.ErrExist)); err != nil {
		return err
	}
	return v.FS.Mkdir(ctx, p, s)
}

func (v *minimalFS) Remove(ctx context.Context, p gofs.Path) error {
	if err := v.change(ctx, p, v.profile.Remove, rootRefusal(p, gofs.ErrPermission)); err != nil {
		return err
	}
	return v.FS.Remove(ctx, p)
}

func (v *minimalFS) Rename(ctx context.Context, p, to gofs.Path, o gofs.RenameOptions) error {
	if !to.IsValid() {
		return gofs.ErrInvalidPath
	}
	var refusal error
	if p.IsRoot() || to.IsRoot() {
		refusal = gofs.ErrPermission
	}
	if err := v.change(ctx, p, v.profile.Rename, refusal); err != nil {
		return err
	}
	return v.FS.Rename(ctx, p, to, o)
}

func (v *minimalFS) CreateSymlink(ctx context.Context, p gofs.Path, t gofs.LinkTarget, o gofs.SymlinkOptions) error {
	if err := o.Security.Validate(); err != nil {
		return err
	}
	if err := v.change(ctx, p, v.profile.CreateSymlink, rootRefusal(p, gofs.ErrExist)); err != nil {
		return err
	}
	return v.FS.CreateSymlink(ctx, p, t, o)
}

func (v *minimalFS) Chmod(ctx context.Context, p gofs.Path, m gofs.Mode) error {
	if err := v.change(ctx, p, v.profile.Chmod, nil); err != nil {
		return err
	}
	if err := v.checkLinkMetadata(ctx, p, v.profile.LinkChmod); err != nil {
		return err
	}
	return v.FS.Chmod(ctx, p, m)
}

func (v *minimalFS) Chown(ctx context.Context, p gofs.Path, u, g gofs.OptionalPrincipal) error {
	if !backend.ValidOwnership(u, g) {
		return gofs.ErrInvalidOptions
	}
	return v.change(ctx, p, false, nil)
}

func (v *minimalFS) SetModTime(ctx context.Context, p gofs.Path, t time.Time) error {
	if err := v.change(ctx, p, v.profile.SetModTime, nil); err != nil {
		return err
	}
	if err := v.checkLinkMetadata(ctx, p, v.profile.LinkSetModTime); err != nil {
		return err
	}
	return v.FS.SetModTime(ctx, p, t)
}

func (v *minimalFS) checkLinkMetadata(ctx context.Context, p gofs.Path, supported bool) error {
	if supported {
		return nil
	}
	info, err := v.FS.Lstat(ctx, p)
	if err != nil {
		return err
	}
	if info.IsSymlink() {
		return gofs.ErrNotSupported
	}
	return nil
}
