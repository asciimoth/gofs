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
	if p.IsRoot() {
		return v.FS.Open(ctx, p, opts)
	}
	if opts.Coherent && !v.profile.Coherent || opts.Exclusive && !v.profile.Exclusive ||
		opts.Truncate && !v.profile.Truncate || opts.Append && !v.profile.Append {
		return nil, ErrNotSupported
	}
	f, err := v.FS.Open(ctx, p, opts)
	if err != nil {
		return nil, err
	}
	return &minimalFile{File: f, chunk: v.chunk, profile: v.profile, write: opts.Write}, nil
}

type minimalFile struct {
	File
	chunk         int
	profile       ConformanceProfile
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
	profile := ConformanceProfile{Writable: true, Append: true, Symlinks: true, Chmod: true, SetModTime: true}
	RunConformance(t, profile, func(*testing.T) FS {
		return &minimalFS{FS: ConformanceMemory(true), profile: profile, chunk: 1}
	})
}

func TestResizeUnlinkedFile(t *testing.T) {
	// Resize through an append handle without Rename or handle Size.
	profile := ConformanceProfile{Writable: true, Append: true, Coherent: true, Remove: true, Resize: true}
	RunConformance(t, profile, func(*testing.T) FS {
		return &minimalFS{FS: ConformanceMemory(false), profile: profile, chunk: 2}
	})
}

func TestSizeWithoutResize(t *testing.T) {
	profile := ConformanceProfile{Writable: true, Size: true, Rename: true, Remove: true, Coherent: true}
	RunConformance(t, profile, func(*testing.T) FS {
		return &minimalFS{FS: ConformanceMemory(false), profile: profile, chunk: 2}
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
	f.Add(byte(255), byte(255))
	f.Add(byte(127), byte(255))
	f.Add(byte(1), byte(10))
	f.Add(byte(1), byte(2))
	f.Add(byte(3), byte(152)) // Rsync with timestamps and without chmod.
	f.Fuzz(func(t *testing.T, flags, chunk byte) {
		profile := ConformanceProfile{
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
		profile.Scenarios = ConformanceScenarios{
			Git:         profile.Writable && profile.Exclusive && profile.Mkdir && profile.Rename && profile.Remove,
			Database:    profile.Writable && profile.Exclusive && profile.Size && profile.Resize && profile.Remove,
			Rsync:       profile.Writable && profile.Exclusive && profile.Rename && profile.Remove && profile.SetModTime,
			LogRotation: profile.Writable && profile.Append && profile.Coherent && profile.Rename,
		}
		RunConformance(t, profile, func(*testing.T) FS {
			// With all capabilities enabled, exercise validation directly
			// on memory too. The policy wrapper handles refusals itself.
			if flags == 255 && chunk == 255 {
				return ConformanceMemory(true)
			}
			return &minimalFS{FS: ConformanceMemory(profile.Symlinks), profile: profile, chunk: 1 + int(chunk)}
		})
	})
}

func (f *minimalFile) Close() error {
	f.closed = true
	return f.File.Close()
}

func (f *minimalFile) Size(ctx context.Context) (int64, error) {
	if err := checkFile(ctx, "Size", Path{}, !f.closed, true); err != nil {
		return 0, err
	}
	if !f.profile.Size {
		return 0, ErrNotSupported
	}
	return f.File.Size(ctx)
}

func (f *minimalFile) Truncate(ctx context.Context, size int64) error {
	if size < 0 {
		return ErrInvalidOptions
	}
	if err := checkFile(ctx, "Truncate", Path{}, !f.closed, f.write); err != nil {
		return err
	}
	if !f.profile.Resize {
		return ErrNotSupported
	}
	return f.File.Truncate(ctx, size)
}

// Policy denial precedes lookup, including for a missing or protected name.
func (v *minimalFS) change(ctx context.Context, p Path, supported bool, rootError error) error {
	if nilContext(ctx) {
		return ErrInvalidOptions
	}
	if !p.IsValid() {
		return ErrInvalidPath
	}
	if v.closed.Load() {
		return ErrClosed
	}
	if !v.profile.Writable {
		return ErrPermission
	}
	if err := ctx.Err(); err != nil {
		return contextError(ctx, "change", p, err)
	}
	if rootError != nil {
		return rootError
	}
	if !supported {
		return ErrNotSupported
	}
	return nil
}

func rootRefusal(p Path, err error) error {
	if p.IsRoot() {
		return err
	}
	return nil
}

func (v *minimalFS) Mkdir(ctx context.Context, p Path, s CreateSecurity) error {
	if err := s.Validate(); err != nil {
		return err
	}
	if err := v.change(ctx, p, v.profile.Mkdir, rootRefusal(p, ErrExist)); err != nil {
		return err
	}
	return v.FS.Mkdir(ctx, p, s)
}

func (v *minimalFS) Remove(ctx context.Context, p Path) error {
	if err := v.change(ctx, p, v.profile.Remove, rootRefusal(p, ErrPermission)); err != nil {
		return err
	}
	return v.FS.Remove(ctx, p)
}

func (v *minimalFS) Rename(ctx context.Context, p, to Path, o RenameOptions) error {
	if !to.IsValid() {
		return ErrInvalidPath
	}
	var refusal error
	if p.IsRoot() || to.IsRoot() {
		refusal = ErrPermission
	}
	if err := v.change(ctx, p, v.profile.Rename, refusal); err != nil {
		return err
	}
	return v.FS.Rename(ctx, p, to, o)
}

func (v *minimalFS) CreateSymlink(ctx context.Context, p Path, t LinkTarget, o SymlinkOptions) error {
	if err := o.Security.Validate(); err != nil {
		return err
	}
	if err := v.change(ctx, p, v.profile.CreateSymlink, rootRefusal(p, ErrExist)); err != nil {
		return err
	}
	return v.FS.CreateSymlink(ctx, p, t, o)
}

func (v *minimalFS) Chmod(ctx context.Context, p Path, m Mode) error {
	if err := v.change(ctx, p, v.profile.Chmod, nil); err != nil {
		return err
	}
	if err := v.checkLinkMetadata(ctx, p, v.profile.LinkChmod); err != nil {
		return err
	}
	return v.FS.Chmod(ctx, p, m)
}

func (v *minimalFS) Chown(ctx context.Context, p Path, u, g OptionalPrincipal) error {
	if !validOwnership(u, g) {
		return ErrInvalidOptions
	}
	return v.change(ctx, p, false, nil)
}

func (v *minimalFS) SetModTime(ctx context.Context, p Path, t time.Time) error {
	if err := v.change(ctx, p, v.profile.SetModTime, nil); err != nil {
		return err
	}
	if err := v.checkLinkMetadata(ctx, p, v.profile.LinkSetModTime); err != nil {
		return err
	}
	return v.FS.SetModTime(ctx, p, t)
}

func (v *minimalFS) checkLinkMetadata(ctx context.Context, p Path, supported bool) error {
	if supported {
		return nil
	}
	info, err := v.FS.Lstat(ctx, p)
	if err != nil {
		return err
	}
	if info.IsSymlink() {
		return ErrNotSupported
	}
	return nil
}
