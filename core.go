package gofs

import (
	"context"
	"time"
)

// RenameOptions controls collisions at a different destination path.
type RenameOptions struct {
	// Replace permits replacing a non-directory with another non-directory,
	// or an empty directory with a directory. The default requires vacancy.
	Replace bool
}

// SymlinkOptions applies to the link itself. Directory requests a directory
// link on backends that distinguish link kinds. It never inspects the target.
type SymlinkOptions struct {
	Security  CreateSecurity
	Directory bool
}

// FS is a concurrently usable view rooted at a directory. Paths are absolute
// within that view. An invalid Path gives ErrInvalidPath. Traversal through
// an intermediate symlink, missing entry or non-directory gives ErrSymlink,
// ErrNotExist or ErrNotDir, respectively.
// Each successful Open, OpenDir or Sub returns an independently closable
// handle. On failure the handle is nil.
//
// A nil context, including a typed nil, gives ErrInvalidOptions. When
// cancellation causes an operation to fail, the error matches ctx.Err()
// through [errors.Is]. The returned error also preserves a cause supplied to
// [context.WithCancelCause], including a non-comparable cause. Classify reports
// the effect with a nil portable code.
// Canceling an acquisition context after success leaves the returned handle
// usable. Valid path operations on a closed view return ErrClosed.
type FS interface {
	// @ pred viewState()

	// @ requires 0 < q && q <= 1 && acc(viewState(), q)
	// @ ensures acc(viewState(), q)
	// @ ensures err == nil ==> ctx != nil && len(path.value) > 0
	// @ ensures err == nil ==> validFlags(opts) && validSecurity(opts.Security)
	// @ ensures err == nil ==> f != nil && f.fileState(opts.readable(), opts.Write)
	// @ ensures err != nil ==> f == nil

	// Open defaults to read-only access. Write alone selects write-only access.
	// Set both Read and Write to request both. Create can add only the
	// final component under an existing directory. Exclusive creation reserves
	// the name atomically and returns ErrExist for any occupied slot. Otherwise
	// a final directory gives ErrIsDir and a final symlink gives ErrSymlink.
	// Regular-file cursors start at offset zero, even in append mode.
	// Reads and writes share one cursor. After a nonempty append, the next
	// read starts just past the appended bytes and can return [io.EOF].
	// Open preserves content unless Truncate is set. With Truncate and Append,
	// truncate once at open, then place every write at the current end.
	// RegularOnly, Truncate and Coherent require a regular file. A native
	// backend may briefly open a concurrently substituted special file.
	// The open itself can have side effects, but the backend never returns,
	// reads, writes or truncates that file. If a requested guarantee is
	// unavailable, Open returns ErrNotSupported before creation or truncation.
	Open(ctx context.Context, path Path, opts OpenOptions /*@ , ghost q perm @*/) (f File, err error)

	// @ requires 0 < q && q <= 1 && acc(viewState(), q)
	// @ ensures acc(viewState(), q)
	// @ ensures err == nil ==> ctx != nil && len(path.value) > 0
	// @ ensures err != nil ==> result == Info{}
	// @ ensures err == nil ==> KindFile <= result.Kind && result.Kind <= KindOther
	// @ ensures result.Kind == KindFile && result.SizeKnown ==> result.Size >= 0

	// Lstat describes the entry, including a final link. Errors return zero Info.
	Lstat(ctx context.Context, path Path /*@ , ghost q perm @*/) (result Info, err error)

	// @ requires 0 < q && q <= 1 && acc(viewState(), q)
	// @ ensures acc(viewState(), q)
	// @ ensures err == nil ==> ctx != nil && len(path.value) > 0
	// @ ensures err == nil ==> d != nil && d.dirState(false)
	// @ ensures err != nil ==> d == nil

	// OpenDir starts a new cursor over the immediate children. For an unchanged
	// directory, a scan to EOF returns each child exactly once. Ordering and
	// snapshot behavior depend on the implementation. A final symlink gives
	// ErrSymlink. Another non-directory gives ErrNotDir.
	OpenDir(ctx context.Context, path Path /*@ , ghost q perm @*/) (d Dir, err error)

	// @ requires 0 < q && q <= 1 && acc(viewState(), q)
	// @ ensures acc(viewState(), q)
	// @ ensures err == nil ==> ctx != nil && len(path.value) > 0 && path.value != "/" && validSecurity(security)

	// Mkdir creates one directory under an existing parent. Apply security at
	// creation. Any occupied slot, including root or a link, gives ErrExist.
	Mkdir(ctx context.Context, path Path, security CreateSecurity /*@ , ghost q perm @*/) (err error)

	// @ requires 0 < q && q <= 1 && acc(viewState(), q)
	// @ ensures acc(viewState(), q)
	// @ ensures err == nil ==> ctx != nil && len(path.value) > 0 && path.value != "/"

	// Remove deletes one entry, including a link itself. A nonempty directory
	// gives ErrNotEmpty and the view root gives ErrPermission.
	Remove(ctx context.Context, path Path /*@ , ghost q perm @*/) (err error)

	// @ requires 0 < q && q <= 1 && acc(viewState(), q)
	// @ ensures acc(viewState(), q)
	// @ ensures err == nil ==> ctx != nil && len(oldPath.value) > 0 && oldPath.value != "/" && newPath.value != "/" && len(newPath.value) > 0

	// Rename moves an entry without following either final link. By default,
	// a different occupied destination gives ErrExist. Identical paths succeed
	// unchanged when the source exists and the backend authorizes the no-op.
	// Either operand at root gives ErrPermission. After the vacancy check, a
	// move below the source directory gives ErrInvalidPath.
	Rename(ctx context.Context, oldPath, newPath Path, opts RenameOptions /*@ , ghost q perm @*/) (err error)

	// @ requires 0 < q && q <= 1 && acc(viewState(), q)
	// @ ensures acc(viewState(), q)
	// @ ensures err == nil ==> ctx != nil && len(path.value) > 0
	// @ ensures err != nil ==> target == LinkTarget{}

	// Readlink returns the literal stored bytes, or ErrNotSymlink for an
	// existing non-link. On error the result is the zero LinkTarget.
	Readlink(ctx context.Context, path Path /*@ , ghost q perm @*/) (target LinkTarget, err error)

	// @ requires 0 < q && q <= 1 && acc(viewState(), q)
	// @ ensures acc(viewState(), q)
	// @ ensures err == nil ==> ctx != nil && len(path.value) > 0 && path.value != "/" && validSecurity(opts.Security)

	// CreateSymlink inserts a link without resolving or cleaning target.
	// An occupied slot gives ErrExist. Unrepresentable text gives ErrInvalidLink.
	CreateSymlink(ctx context.Context, path Path, target LinkTarget, opts SymlinkOptions /*@ , ghost q perm @*/) (err error)

	// @ requires 0 < q && q <= 1 && acc(viewState(), q)
	// @ ensures acc(viewState(), q)
	// @ ensures err == nil ==> ctx != nil && len(path.value) > 0

	// Chmod sets permissions on the selected entry. Unsupported bits give
	// ErrNotSupported. Like Chown and SetModTime, it changes a final link
	// itself or returns ErrNotSupported without touching the target.
	Chmod(ctx context.Context, path Path, mode Mode /*@ , ghost q perm @*/) (err error)

	// @ requires 0 < q && q <= 1 && acc(viewState(), q)
	// @ ensures acc(viewState(), q)
	// @ ensures err == nil ==> ctx != nil && len(path.value) > 0 && (owner.Set || group.Set) && validPrincipal(owner) && validPrincipal(group)

	// Chown applies both requested principals together, leaving omitted fields
	// unchanged. At least one valid principal is required.
	Chown(ctx context.Context, path Path, owner, group OptionalPrincipal /*@ , ghost q perm @*/) (err error)

	// @ requires 0 < q && q <= 1 && acc(viewState(), q)
	// @ ensures acc(viewState(), q)
	// @ ensures err == nil ==> ctx != nil && len(path.value) > 0

	// SetModTime sets the entry's modification time at backend precision.
	SetModTime(ctx context.Context, path Path, modTime time.Time /*@ , ghost q perm @*/) (err error)

	// @ requires 0 < q && q <= 1 && acc(viewState(), q)
	// @ ensures acc(viewState(), q)
	// @ ensures err == nil ==> ctx != nil && len(path.value) > 0
	// @ ensures err == nil ==> child != nil && child.viewState()
	// @ ensures err != nil ==> child == nil

	// Sub binds an independent view to the selected directory object. A final
	// symlink gives ErrSymlink. Another non-directory gives ErrNotDir.
	// See [Path.InSubview] and [Path.InParentView] for lexical path translation.
	Sub(ctx context.Context, path Path /*@ , ghost q perm @*/) (child FS, err error)

	// @ requires 0 < q && q <= 1 && acc(viewState(), q)
	// @ ensures acc(viewState(), q)

	// Close retires this view. Acquired files, cursors and subviews remain
	// usable. Subsequent closes return ErrClosed.
	Close( /*@ ghost q perm @*/ ) error
}

// File is a stream bound to an opened object. Callers serialize operations on
// one handle. Independent opens have independent cursors. I/O in a direction
// excluded at open returns zero and ErrPermission, even for an empty buffer.
// A denied call leaves the buffer, cursor and file contents unchanged. I/O
// after close returns zero and ErrClosed. Close once, even after a failed read
// or write, and check its result.
type File interface {
	// @ pred fileState(read, write bool)

	// @ requires fileState(read, write) && buffer(p)
	// @ ensures fileState(read, write) && buffer(p)
	// @ ensures 0 <= n && n <= len(p)
	// @ ensures !read ==> n == 0 && err != nil
	// @ ensures !read ==> (unfolding buffer(p) in forall i int :: 0 <= i && i < len(p) ==> p[i] == old(unfolding buffer(p) in p[i]))

	// Read follows [io.Reader] semantics. It returns 0 <= n <= len(p) on every
	// call and retains no reference to p. Consume p[:n] before handling the error.
	Read(p []byte /*@ , ghost read bool, ghost write bool @*/) (n int, err error)

	// @ requires fileState(read, write) && 0 < q && q <= 1
	// @ requires forall i int :: { &p[i] } 0 <= i && i < len(p) ==> acc(&p[i], q)
	// @ ensures fileState(read, write)
	// @ ensures forall i int :: { &p[i] } 0 <= i && i < len(p) ==> acc(&p[i], q)
	// @ ensures forall i int :: 0 <= i && i < len(p) ==> p[i] == old(p[i])
	// @ ensures 0 <= n && n <= len(p) && (n < len(p) ==> err != nil)
	// @ ensures !write ==> n == 0 && err != nil

	// Write follows [io.Writer] semantics. It leaves p unchanged and retains
	// no reference to it.
	Write(p []byte /*@ , ghost q perm, ghost read bool, ghost write bool @*/) (n int, err error)

	// @ requires fileState(read, write)
	// @ ensures fileState(read, write)
	// @ ensures 0 <= size && (err != nil ==> size == 0)
	// @ ensures err == nil ==> ctx != nil && (read || write)

	// Size reports the exact logical length of the opened object without
	// moving the cursor, even on a write-only handle. If the length is
	// unavailable, Size returns ErrNotSupported. Any error returns size zero.
	Size(ctx context.Context /*@ , ghost read bool, ghost write bool @*/) (size int64, err error)

	// @ requires fileState(read, write)
	// @ ensures fileState(read, write)
	// @ ensures err == nil ==> ctx != nil && size >= 0 && write

	// Truncate resizes the opened object, preserving the cursor and append
	// mode. New bytes read as zero. A negative size gives ErrInvalidOptions
	// before checking closure or write access. Read-only handles give
	// ErrPermission. A refusal leaves the contents unchanged.
	Truncate(ctx context.Context, size int64 /*@ , ghost read bool, ghost write bool @*/) (err error)

	// @ requires fileState(read, write)
	// @ ensures fileState(false, false)

	// Close releases the handle, even if it reports an error.
	Close( /*@ ghost read bool, ghost write bool @*/ ) error
}

// Go guarantees that make returns a non-nil slice even at length zero.
// Gobra's slice model does not distinguish that case from a nil slice.
//
// @ ensures entries != nil && len(entries) == 0 && cap(entries) == 0
// @ trusted
func emptyEntries() (entries []Entry) { return make([]Entry, 0) }

// Dir is an independently owned directory cursor. Serialize reads and close.
type Dir interface {
	// @ pred dirState(closed bool)

	// @ requires dirState(closed)
	// @ ensures dirState(closed) && entryBuffer(entries)
	// @ ensures maxEntries <= 0 && err == nil ==> entries != nil
	// @ ensures maxEntries > 0 && err == nil ==> 0 < len(entries) && len(entries) <= maxEntries
	// @ ensures maxEntries > 0 && err != nil ==> len(entries) == 0
	// @ ensures closed ==> err != nil && len(entries) == 0

	// ReadDir reads immediate children in cursor order. A positive maxEntries
	// returns 1 through maxEntries entries on success, or no entries and an
	// error. At the end it returns exact [io.EOF]. A short successful batch
	// can be followed by more entries, including after cancellation.
	//
	// With maxEntries <= 0, ReadDir collects all remaining entries. Reaching
	// the end succeeds with a non-nil slice, even when already exhausted. On
	// failure it returns completed entries together with the error.
	//
	// A nil context, including a typed nil, gives ErrInvalidOptions without
	// advancing. Cancellation errors match ctx.Err() through [errors.Is].
	// Resume with a fresh context after the last entry returned. Cancellation
	// is terminal only if the backend loses the next position. NewMemory and
	// OpenLocal on Linux and Windows always preserve it.
	//
	// Terminal failures repeat until close. Valid reads after close return
	// ErrClosed. The caller owns returned entries across later reads and close.
	ReadDir(ctx context.Context, maxEntries int /*@ , ghost closed bool @*/) (entries []Entry, err error)

	// @ requires dirState(closed)
	// @ ensures dirState(true)

	// Close releases the cursor and preserves previously returned batches.
	Close( /*@ ghost closed bool @*/ ) error
}
