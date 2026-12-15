package gofs

import (
	"context"
	"errors"
	"fmt"
	"io"
	"reflect"
	"sync"
)

// ConformanceProfile describes the workload supplied to [RunConformance].
// The zero profile is read-only. All profiles support ordinary reads,
// RegularOnly, directory scans and independent subviews. Writable requires
// creation, overwrite and read/write access. Root rules take precedence over
// open guarantees. Elsewhere on a writable view an unclaimed guarantee must
// give ErrNotSupported without changing the file or slot.
// On a read-only view, Write and Create must give ErrPermission first.
type ConformanceProfile struct {
	Writable  bool
	Exclusive bool
	Truncate  bool
	Append    bool
	Coherent  bool // Applies to read opens too.
	KnownSize bool // Require sizes for regular files in Lstat and ReadDir.
	Symlinks  bool // Include both links described in RunConformance.
	ByteNames bool // Exercise arbitrary byte names on a writable view.

	// Size requires exact handle lengths independently of KnownSize.
	// Resize covers File.Truncate, independently of open-time Truncate.
	Size, Resize bool
	// Unclaimed mutations on a writable view must give ErrNotSupported.
	// By default Mkdir includes OwnerOnly and explicit permission bits. Rename
	// includes both vacancy and replacement policies.
	Mkdir, Remove, Rename, CreateSymlink bool
	Chmod, SetModTime                    bool
	LinkChmod                            bool // Chmod also changes a link's own permissions.
	LinkSetModTime                       bool // SetModTime also changes a link's own timestamp.
	Chown                                bool // Allow reapplying reported owner and group together or separately.

	// These limitations require specific refusals with unchanged state.
	NoOwnerOnly, NoExplicitMode bool // Creation cannot enforce the policy.
	NoOpenRemove                bool // An open writer blocks removal until close.
	NoDirectoryReplace          bool // Cannot replace an existing empty directory.
	RelativeLinksOnly           bool // Absolute creation targets give ErrInvalidLink.
	SymlinkPermissionDenied     bool // The fixture lacks native creation privilege.

	// NoOpenReplace requires the Git scenario's open reader to block
	// replacement without changing either name. Closing it permits retry.
	NoOpenReplace bool

	// Scenarios adds application workloads to the core cases.
	Scenarios ConformanceScenarios
}

// RunConformance checks the current [FS], [File] and [Dir] contracts in
// named subtests. Pass a *testing.T and a factory taking a *testing.T.
// The type parameter keeps testing out of applications importing gofs.
//
// Each call to fresh must return a new, independently closable view with
// exactly the following tree. Populate it outside the API being tested.
//
//	/file       regular file containing "abcde"
//	/dir/inner  regular file containing "inside"
//	/empty      empty directory
//	/link       symlink to "dir" (only with Symlinks)
//	/dangling   symlink to "missing" (only with Symlinks)
//
// The suite owns the view and all acquired handles. Use the supplied
// subtest's Cleanup for any additional fixture resources. Fail setup with
// Fatalf if the declared workload cannot be provided. Writable cases modify
// the tree. Never return a view of live data.
func RunConformance[T interface {
	Run(string, func(T)) bool
	Cleanup(func())
	Fatalf(string, ...any)
	Errorf(string, ...any)
}](t T, profile ConformanceProfile, fresh func(T) FS) {
	run := func(name string, check func(*conformance)) {
		t.Run(name, func(t T) {
			c := &conformance{t: t, profile: profile, ctx: context.Background(), root: fresh(t)}
			c.closeRoot = c.acquire("fresh", c.root, nil, nil)
			check(c)
		})
	}
	run("validation", (*conformance).validation)
	run("lookup", (*conformance).lookup)
	run("lifetime", (*conformance).lifetime)
	run("directory", (*conformance).directory)
	run("independent-reads", (*conformance).independentReads)
	run("core-validation", (*conformance).coreValidation)
	run("mutation-traversal", (*conformance).traversalChanges)
	run("namespace", (*conformance).namespace)
	run("rename", (*conformance).renameCases)
	run("links", (*conformance).links)
	run("metadata", (*conformance).metadataChanges)
	run("length", (*conformance).length)
	scenarios := profile.Scenarios
	if scenarios.Git {
		run("scenario/git", (*conformance).git)
	}
	if scenarios.Database {
		run("scenario/database", (*conformance).database)
	}
	if scenarios.Rsync {
		run("scenario/rsync", (*conformance).rsync)
	}
	if scenarios.LogRotation {
		run("scenario/log-rotation", (*conformance).logRotation)
	}
	if profile.Writable && profile.Rename {
		run("rename-race", (*conformance).renameRace)
	}
	if profile.Writable {
		run("overwrite", (*conformance).overwrite)
		run("nested-create", (*conformance).nestedCreate)
		if profile.ByteNames {
			run("byte-names", (*conformance).byteNames)
		}
		if profile.Exclusive {
			run("exclusive-race", (*conformance).exclusiveRace)
		}
		if profile.Append {
			run("append", (*conformance).appendStream)
			run("concurrent-append", (*conformance).concurrentAppend)
		}
		if profile.Coherent && profile.Truncate {
			run("coherent-cursors", (*conformance).coherentCursors)
		}
	}
	// Each flag combination gets its own tree, including the failures.
	for bits := range 256 {
		opts := OpenOptions{
			Read: bits&1 != 0, Write: bits&2 != 0,
			Create: bits&4 != 0, Exclusive: bits&8 != 0,
			Truncate: bits&16 != 0, Append: bits&32 != 0,
			RegularOnly: bits&64 != 0, Coherent: bits&128 != 0,
		}
		for _, path := range []string{"/file", "/missing"} {
			run(fmt.Sprintf("open/%08b%s", bits, path), func(c *conformance) {
				c.openFlags(MustPath(path), opts)
			})
		}
	}
}

// A case owns one root. Keep assertions on the subtest goroutine, even
// when the workload uses concurrent opens or writes.
type conformance struct {
	t interface {
		Cleanup(func())
		Fatalf(string, ...any)
		Errorf(string, ...any)
	}
	profile   ConformanceProfile
	ctx       context.Context
	root      FS
	closeRoot func()
}

func (c *conformance) require(ok bool, format string, args ...any) {
	if !ok {
		c.t.Fatalf(format, args...)
	}
}

// A matching diagnostic alone cannot establish the operation's outcome.
func (c *conformance) result(op string, err, want error) {
	switch want {
	case nil, io.EOF:
		c.require(err == want, "%s: got %v, want %v", op, err, want)
	default:
		code, effect := Classify(err)
		wantCode := want
		if want == context.Canceled {
			wantCode = nil
			c.require(errors.Is(err, ErrNotExist), "%s: lost cancellation cause: %v", op, err)
		}
		c.require(errors.Is(err, want) && code == wantCode && effect == EffectNone,
			"%s: got %v (%v, effect %v), want %v (code %v, EffectNone)", op, err, code, effect, want, wantCode)
	}
}

// Register cleanup before checking expectations so even an unexpected
// successful acquisition gets released. Never dispatch on a typed nil.
func (c *conformance) own(op string, h io.Closer) func() {
	if h == nil {
		return nil
	}
	v := reflect.ValueOf(h)
	switch v.Kind() {
	case reflect.Pointer, reflect.Map, reflect.Slice, reflect.Func, reflect.Chan:
		if v.IsNil() {
			return nil
		}
	}
	release := sync.OnceFunc(func() {
		if err := h.Close(); err != nil {
			c.t.Errorf("%s: close %T: %v", op, h, err)
		}
	})
	c.t.Cleanup(release)
	return release
}

func (c *conformance) acquire(op string, h io.Closer, err, want error) func() {
	release := c.own(op, h)
	c.require(h == nil || release != nil, "%s: typed nil %T", op, h)
	c.require((h == nil) == (err != nil), "%s: inconsistent handle %T and error %v", op, h, err)
	c.result(op, err, want)
	return release
}

func (c *conformance) open(v FS, p Path, opts OpenOptions) (File, func()) {
	f, err := v.Open(c.ctx, p, opts)
	return f, c.acquire(fmt.Sprintf("Open(%q, %+v)", p, opts), f, err, nil)
}

func (c *conformance) stat(v FS, p Path, kind Kind, size int64) Info {
	info, err := v.Lstat(c.ctx, p)
	c.result("Lstat "+p.String(), err, nil)
	c.metadata(p.String(), info, kind, size)
	return info
}

func (c *conformance) metadata(name string, info Info, kind Kind, size int64) {
	c.require(info.Kind == kind, "%q: got kind %v, want %v", name, info.Kind, kind)
	if kind == KindFile && (c.profile.KnownSize || info.SizeKnown) {
		c.require(info.SizeKnown && info.Size == size, "%q: got %+v, want size %d", name, info, size)
	}
}

func (c *conformance) missing(v FS, p Path) {
	info, err := v.Lstat(c.ctx, p)
	c.result("Lstat "+p.String(), err, ErrNotExist)
	c.require(info == (Info{}), "missing %q returned %+v", p, info)
}

func (c *conformance) canceled() context.Context {
	ctx, cancel := context.WithCancelCause(c.ctx)
	cancel(ErrNotExist)
	return ctx
}
