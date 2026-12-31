//go:build linux || (darwin && !ios)

package native

import (
	"context"
	"errors"
	"io"
	"os"
	"runtime"
	"syscall"

	"github.com/asciimoth/gofs"
	"github.com/asciimoth/gofs/internal/backend"
	"github.com/asciimoth/gofs/internal/fssupport"
)

const localDirBatchLimit = 128

type localStatFunc = func(*os.File, string, *localIDs) (gofs.Info, error)

// Readdirnames buffers unused directory records inside the independent file
// description's Go wrapper. Always inspect children relative to that open
// directory, including after a rename. Bound each chunk even for MaxInt.
//
// @ requires d.dirState(closed)
// @ ensures d.dirState(closed) && entryBuffer(entries)
// @ ensures limit <= 0 && err == nil ==> entries != nil
// @ ensures limit > 0 && err == nil ==> 0 < len(entries) && len(entries) <= limit
// @ ensures limit > 0 && err != nil ==> len(entries) == 0
// @ ensures closed ==> err != nil && len(entries) == 0
func (d *localDir) ReadDir(ctx context.Context, limit int /*@ , ghost closed bool @*/) (entries []gofs.Entry, err error) {
	return d.readDir(ctx, limit, statLocalOnThread /*@ , closed @*/)
}

// @ requires d.dirState(closed)
// @ requires stat != nil && stat implements statLocalOnThread
// @ ensures d.dirState(closed) && entryBuffer(entries)
// @ ensures limit <= 0 && err == nil ==> entries != nil
// @ ensures limit > 0 && err == nil ==> 0 < len(entries) && len(entries) <= limit
// @ ensures limit > 0 && err != nil ==> len(entries) == 0
// @ ensures closed ==> err != nil && len(entries) == 0
func (d *localDir) readDir(ctx context.Context, limit int, stat localStatFunc /*@ , ghost closed bool @*/) (entries []gofs.Entry, err error) {
	// @ unfold d.dirState(closed)
	// @ fold entryBuffer(entries)
	if fssupport.NilContext(ctx) {
		// @ fold d.dirState(closed)
		return entries, gofs.ErrInvalidOptions
	}
	if d.file == nil {
		// @ fold d.dirState(closed)
		return entries, gofs.ErrClosed
	}
	chunk := limit
	if chunk <= 0 || chunk > localDirBatchLimit {
		chunk = localDirBatchLimit
	}
	// A positive request stops at the first nonempty batch. Otherwise
	// accumulate in the same buffer until EOF or a late failure.
	// @ invariant entryBuffer(entries) && (limit > 0 ==> len(entries) == 0)
	// @ invariant acc(d) && d.file != nil && acc(d.pending) && len(d.pending) <= localDirBatchLimit
	for len(d.pending) > 0 || d.terminal == nil {
		if canceled := ctx.Err(); canceled != nil {
			err = backend.ContextError(ctx, "ReadDir", d.path, canceled)
			// @ fold d.dirState(closed)
			return entries, err
		}
		if len(d.pending) == 0 {
			names, readErr := d.file.Readdirnames(chunk)
			if len(names) > chunk {
				d.terminal = &gofs.OpError{Op: "ReadDir", Path: d.path, Stage: "oversized directory batch", Effect: gofs.EffectNone, Err: readErr}
				err = d.terminal
				// @ fold d.dirState(closed)
				return entries, err
			}
			d.pending = names
			d.terminal = readErr
			if readErr != nil && readErr != io.EOF {
				d.terminal = localFailure("ReadDir", d.path, "enumerate", readErr, gofs.EffectNone)
			}
		}
		entries, err = d.readLocalChunk(ctx, chunk, stat, entries)
		if err != nil || (limit > 0 && len(entries) > 0) {
			// @ fold d.dirState(closed)
			return entries, err
		}
	}
	err = d.terminal
	// @ fold d.dirState(closed)
	if limit <= 0 && err == io.EOF {
		if entries == nil {
			entries = backend.EmptyEntries()
			// @ fold entryBuffer(entries)
		}
		return entries, nil
	}
	return entries, err
}

// Readdirnames already advanced the directory. Keep uninspected names across
// cancellation, even when the next call asks for a smaller batch.
//
// @ requires acc(d) && d.file != nil && acc(d.pending) && len(d.pending) <= localDirBatchLimit
// @ requires ctx != nil && 0 < chunk && chunk <= localDirBatchLimit
// @ requires entryBuffer(prefix) && stat != nil && stat implements statLocalOnThread && localSentinels()
// @ ensures acc(d) && d.file == old(d.file) && d.path == old(d.path)
// @ ensures acc(d.pending) && len(d.pending) <= old(len(d.pending))
// @ ensures entryBuffer(batch) && len(prefix) <= len(batch) && len(batch) <= len(prefix) + chunk
// @ ensures err != nil ==> len(batch) == len(prefix)
func (d *localDir) readLocalChunk(ctx context.Context, chunk int, stat localStatFunc, prefix []gofs.Entry) (batch []gofs.Entry, err error) {
	names := d.pending
	if chunk > len(names) {
		chunk = len(names)
	}
	if chunk == 0 {
		return prefix, nil
	}
	entries, err := growLocalEntries(prefix, chunk, d.path, d.terminal)
	if err != nil {
		d.pending = nil
		d.terminal = err
		return entries, err
	}
	// Linux IDs belong to the calling thread's user namespace. Share
	// the procfs lookup only while inspecting this bounded batch.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	d.ids.authority = localAuthority()
	n, i := len(prefix), 0
	var canceled, failure error
	// @ invariant len(prefix) <= n && n <= len(prefix) + i && 0 <= i && i <= chunk && acc(names)
	// @ invariant acc(d) && d.file == old(d.file) && d.path == old(d.path)
	// @ invariant forall j int :: { &entries[j] } n <= j && j < len(entries) ==> acc(&entries[j])
	// @ invariant forall j int :: { &entries[j] } 0 <= j && j < n ==> ownedEntry(&entries[j])
	for i < chunk && canceled == nil && failure == nil {
		canceled = ctx.Err()
		if canceled == nil {
			// @ goStringLength(names[i])
			entry, ok, childErr := localDirectoryEntry(d.file, d.path, names[i], &d.ids, stat, d.terminal)
			failure = childErr
			if ok {
				entries[n] = entry
				// @ fold ownedEntry(&entries[n])
				n++
			}
			i++
		}
	}
	if failure != nil {
		d.terminal = failure
	}
	if failure != nil || i == len(names) {
		d.pending = nil
	} else {
		d.pending = names[i:]
		// @ assert forall j int :: { &d.pending[j] } 0 <= j && j < len(d.pending) ==> &d.pending[j] == &names[i+j]
	}
	// Only a collection spanning multiple chunks needs the spare capacity.
	if len(prefix) == 0 {
		batch = entries[:n:n]
	} else {
		batch = entries[:n]
	}
	// @ assert forall j int :: { &batch[j] } 0 <= j && j < n ==> &batch[j] == &entries[j]
	// @ fold entryBuffer(batch)
	if n == 0 {
		batch = nil
		// @ fold entryBuffer(batch)
	}
	if canceled != nil && n == len(prefix) {
		return batch, backend.ContextError(ctx, "ReadDir", d.path, canceled)
	}
	return batch, nil
}

// @ requires file != nil && len(rawName) <= maxPathLen && localSentinels()
// @ requires stat != nil && stat implements statLocalOnThread
// @ preserves acc(ids)
func localDirectoryEntry(file *os.File, path gofs.Path, rawName string, ids *localIDs, stat localStatFunc, terminal error) (gofs.Entry, bool, error) {
	name, err := gofs.ParseName(rawName)
	if err != nil {
		return gofs.Entry{}, false, localBatchFailure(path, name, "child name", err, terminal)
	}
	/*@
	  requires file != nil && stat != nil && stat implements statLocalOnThread
	  preserves acc(ids)
	  outline (
	  @*/
	info, err := stat(file, rawName, ids) /*@ as statLocalOnThread @*/
	/*@ ) @*/
	if err == syscall.ENOENT {
		return gofs.Entry{}, false, nil
	}
	if err != nil {
		return gofs.Entry{}, false, localBatchFailure(path, name, "child", err, terminal)
	}
	return gofs.Entry{Name: name, Info: info}, true, nil
}

// Enumeration can fail alongside a failure to collect or inspect the names
// it returned. Keep both causes, but never attach an orderly EOF as a failure.
//
// @ requires cause != nil && localSentinels()
func localBatchFailure(path gofs.Path, name gofs.Name, stage string, cause, terminal error) error {
	failure := localFailure("ReadDir", path, stage, cause, gofs.EffectNone)
	// A single literal child can hit a native name limit even though
	// opening its parent succeeded. No ancestor traversal happens here.
	if cause == syscall.ENAMETOOLONG {
		failure.Code = gofs.ErrNameTooLong
	}
	if name.IsValid() {
		// A diagnostic allocation failure must not replace the cause.
		// @ goStringLength(path.value)
		// @ goStringLength(name.component)
		failure.Component, _ = path.Child(name)
	}
	if terminal == nil || terminal == io.EOF {
		return failure
	}
	combined := localFailure("ReadDir", path, "enumerate", errors.Join(failure, terminal), gofs.EffectNone)
	combined.Component = failure.Component
	return combined
}
