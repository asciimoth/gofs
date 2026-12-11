package gofs

import "context"

// FS is a concurrently usable view rooted at a directory. Paths are absolute
// within that view. An invalid Path gives ErrInvalidPath. Traversal through
// an intermediate symlink, missing entry or non-directory gives ErrSymlink,
// ErrNotExist or ErrNotDir, respectively.
// Each successful Open, OpenDir or Sub returns an independently closable
// handle. On failure the handle is nil.
//
// A nil context, including a typed nil, gives ErrInvalidOptions. When
// cancellation causes an operation to fail, the error matches ctx.Err()
// through [errors.Is]. Classify reports the effect with a nil portable code.
// Canceling an acquisition context after success leaves the returned handle
// usable. Valid path operations on a closed view return ErrClosed.
type FS interface {
	// @ pred viewState()

	// @ requires 0 < q && q <= 1 && acc(viewState(), q)
	// @ ensures acc(viewState(), q)
	// @ ensures err == nil ==> f != nil && (opts.Read || opts.Write) && f.fileState(opts.Read, opts.Write)
	// @ ensures err != nil ==> f == nil

	// Open selects a file with the requested access. Create can add only the
	// final component under an existing directory. Exclusive creation reserves
	// the name atomically and returns ErrExist for any occupied slot. Otherwise
	// a final directory gives ErrIsDir and a final symlink gives ErrSymlink.
	// Non-append opens of regular files start at offset zero. Existing content
	// is preserved at open unless Truncate is set.
	// RegularOnly and Coherent require a regular file. If the backend cannot
	// provide a requested guarantee, it returns ErrNotSupported before mutation.
	Open(ctx context.Context, path Path, opts OpenOptions /*@ , ghost q perm @*/) (f File, err error)

	// @ requires 0 < q && q <= 1 && acc(viewState(), q)
	// @ ensures acc(viewState(), q)

	// Lstat describes the named entry, including a final symlink.
	Lstat(ctx context.Context, path Path /*@ , ghost q perm @*/) (Info, error)

	// @ requires 0 < q && q <= 1 && acc(viewState(), q)
	// @ ensures acc(viewState(), q)
	// @ ensures err == nil ==> d != nil && d.dirState(false)
	// @ ensures err != nil ==> d == nil

	// OpenDir starts a new cursor over the immediate children. For an unchanged
	// directory, a scan to EOF returns each child exactly once. Ordering and
	// snapshot behavior depend on the implementation. A final symlink gives
	// ErrSymlink. Another non-directory gives ErrNotDir.
	OpenDir(ctx context.Context, path Path /*@ , ghost q perm @*/) (d Dir, err error)

	// @ requires 0 < q && q <= 1 && acc(viewState(), q)
	// @ ensures acc(viewState(), q)
	// @ ensures err == nil ==> child != nil && child.viewState()
	// @ ensures err != nil ==> child == nil

	// Sub binds an independent view to the selected directory object. A final
	// symlink gives ErrSymlink. Another non-directory gives ErrNotDir.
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
	// @ ensures fileState(false, false)

	// Close releases the handle, even if it reports an error.
	Close( /*@ ghost read bool, ghost write bool @*/ ) error
}

// Dir is an independently owned directory cursor. Serialize reads and close.
type Dir interface {
	// @ pred dirState(closed bool)

	// @ requires dirState(closed)
	// @ ensures dirState(closed) && entryBuffer(entries)
	// @ ensures err == nil ==> 0 < len(entries) && len(entries) <= maxEntries
	// @ ensures err != nil ==> len(entries) == 0
	// @ ensures closed ==> err != nil

	// ReadDir returns 1 through maxEntries immediate children on success and
	// exact [io.EOF] at the end of the directory. A nonpositive limit or a nil
	// context, including a typed nil, gives ErrInvalidOptions and leaves the
	// cursor in place.
	// EOF, cancellation and other operational failures return no entries and
	// repeat on subsequent valid reads until close. A cancellation error matches
	// ctx.Err() through [errors.Is]. Valid reads after close return ErrClosed.
	// The caller owns each returned batch and may keep it after later reads
	// and close.
	ReadDir(ctx context.Context, maxEntries int /*@ , ghost closed bool @*/) (entries []Entry, err error)

	// @ requires dirState(closed)
	// @ ensures dirState(true)

	// Close releases the cursor and preserves previously returned batches.
	Close( /*@ ghost closed bool @*/ ) error
}
