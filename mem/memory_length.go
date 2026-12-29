package mem

import (
	"context"
	"errors"

	"github.com/asciimoth/gofs"
	"github.com/asciimoth/gofs/internal/backend"
	"github.com/asciimoth/gofs/internal/fssupport"
)

// @ requires f.fileState(read, write)
// @ ensures f.fileState(read, write)
// @ ensures (unfolding f.fileState(read, write) in f.node) == old(unfolding f.fileState(read, write) in f.node)
// @ ensures (unfolding f.fileState(read, write) in f.offset) == old(unfolding f.fileState(read, write) in f.offset)
// @ ensures (unfolding f.fileState(read, write) in f.appendMode) == old(unfolding f.fileState(read, write) in f.appendMode)
// @ ensures 0 <= size && (err != nil ==> size == 0)
// @ ensures err == nil ==> ctx != nil && (read || write)
func (f *memoryFile) Size(ctx context.Context /*@ , ghost read bool, ghost write bool @*/) (size int64, err error) {
	// @ unfold f.fileState(read, write)
	node := f.node
	// @ fold f.fileState(read, write)
	if err := backend.CheckFile(ctx, "Size", gofs.Path{}, node != nil, true); err != nil {
		return 0, err
	}
	// @ unfold f.fileState(read, write)
	/*@ r := @*/
	node.mu.RLock( /*@ fileBytes{node} @*/ )
	// @ unfold acc(fileBytes{node}(), r)
	size = int64(len(node.data))
	// @ fold acc(fileBytes{node}(), r)
	node.mu.RUnlock( /*@ fileBytes{node}, r @*/ )
	// @ fold f.fileState(read, write)
	return size, nil
}

// @ requires f.fileState(read, write)
// @ ensures f.fileState(read, write)
// @ ensures (unfolding f.fileState(read, write) in f.node) == old(unfolding f.fileState(read, write) in f.node)
// @ ensures (unfolding f.fileState(read, write) in f.offset) == old(unfolding f.fileState(read, write) in f.offset)
// @ ensures (unfolding f.fileState(read, write) in f.appendMode) == old(unfolding f.fileState(read, write) in f.appendMode)
// @ ensures err == nil ==> ctx != nil && size >= 0 && size <= int64(maxMemoryLen) && write
func (f *memoryFile) Truncate(ctx context.Context, size int64 /*@ , ghost read bool, ghost write bool @*/) (err error) {
	// @ unfold f.fileState(read, write)
	node, writable := f.node, f.writable
	// @ fold f.fileState(read, write)
	if size < 0 {
		return gofs.ErrInvalidOptions
	}
	if err := backend.CheckFile(ctx, "Truncate", gofs.Path{}, node != nil, writable); err != nil {
		return err
	}
	length, fits := memoryResizeLength(size)
	if !fits {
		return gofs.ErrNotSupported
	}
	done := ctx.Done()
	// @ unfold f.fileState(read, write)
	node.mu.Lock( /*@ fileBytes{node} @*/ )
	canceled := fssupport.DoneReady(done)
	if !canceled {
		// @ unfold fileBytes{node}()
		// @ unfold buffer(node.data)
		// @ ghost original := seq(node.data)
		data, ok := resizeMemory(node.data, length)
		node.data = data
		// @ assert ok ==> len(node.data) == length
		// @ assert !ok ==> len(node.data) == len(original)
		// @ assert forall i int :: 0 <= i && i < len(node.data) ==> node.data[i] == (i < len(original) ? original[i] : 0)
		// @ fold buffer(node.data)
		// @ fold fileBytes{node}()
		if !ok {
			err = &gofs.OpError{Op: "Truncate", Effect: gofs.EffectNone, Err: errors.New("file length exceeds addressable memory")}
		}
		// @ assert ok == (err == nil)
	}
	node.mu.Unlock( /*@ fileBytes{node} @*/ )
	// @ fold f.fileState(read, write)
	if canceled {
		return backend.ContextError(ctx, "Truncate", gofs.Path{}, ctx.Err())
	}
	return err
}

// Extending is a zero-length write past EOF. Reuse its checked allocation
// and gap clearing, including when regrowing a previously shortened slice.
//
// @ requires acc(data) && len(data) <= maxMemoryLen && 0 <= size && size <= maxMemoryLen
// @ ensures size <= len(data) ==> ok
// @ ensures acc(result) && len(result) == (ok ? size : len(data))
// @ ensures forall i int :: 0 <= i && i < len(result) && i < len(data) ==> result[i] == old(data[i])
// @ ensures forall i int :: len(data) <= i && i < len(result) ==> result[i] == 0
func resizeMemory(data []byte, size int) (result []byte, ok bool) {
	if size == 0 {
		return nil, true
	}
	if size <= len(data) {
		result = data[:size]
		// @ assert forall i int :: { &result[i] } 0 <= i && i < size ==> &result[i] == &data[i]
		return result, true
	}
	result, _, ok = writeMemory(data, nil, size /*@ , 1/2 @*/)
	return result, ok
}

// @ requires size >= 0
// @ ensures ok == (size <= int64(maxMemoryLen))
// @ ensures ok ==> length >= 0 && length <= maxMemoryLen && int64(length) == size
func memoryResizeLength(size int64) (length int, ok bool) {
	if size > int64(maxMemoryLen) {
		return 0, false
	}
	return int(size), true
}
