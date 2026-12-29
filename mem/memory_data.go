package mem

import (
	"errors"

	"github.com/asciimoth/gofs"
)

/*@ import "io" @*/

// @ requires acc(f) && f.node != nil && f.readable && 0 <= f.offset && f.offset <= maxMemoryLen && buffer(p)
// @ requires acc(f.node.mu.LockP(fileBytes{f.node}), _) && isComparable(io.EOF)
// @ ensures acc(f) && buffer(p) && *f == old(*f) && acc(f.node.mu.LockP(fileBytes{f.node}), _)
// @ ensures 0 <= n && n <= len(p) && f.offset + n <= maxMemoryLen
// @ ensures unfolding buffer(p) in forall i int :: n <= i && i < len(p) ==> p[i] == old(unfolding buffer(p) in p[i])
func (f *memoryFile) readAt(p []byte) (n int, err error) {
	if len(p) == 0 {
		return 0, nil
	}
	node := f.node
	/*@ readPerm := @*/ node.mu.RLock( /*@ fileBytes{node} @*/ )
	defer node.mu.RUnlock( /*@ fileBytes{node}, readPerm @*/ )
	// @ unfold acc(fileBytes{node}(), readPerm)
	n, err = readMemory(node.data, p, f.offset /*@ , readPerm @*/)
	// @ fold acc(fileBytes{node}(), readPerm)
	return n, err
}

// @ requires acc(f) && f.node != nil && f.writable && 0 <= f.offset && f.offset <= maxMemoryLen
// @ requires acc(f.node.mu.LockP(fileBytes{f.node}), _) && 0 < q && q < 1 && acc(p, q)
// @ ensures acc(f) && acc(p, q) && f.node == old(f.node) && acc(f.node.mu.LockP(fileBytes{f.node}), _)
// @ ensures f.readable == old(f.readable) && f.writable == old(f.writable) && f.appendMode == old(f.appendMode)
// @ ensures 0 <= f.offset && f.offset <= maxMemoryLen && 0 <= n && n <= len(p) && (n < len(p) ==> err != nil)
// @ ensures !old(f.appendMode) && old(f.offset) + len(p) > maxMemoryLen ==> err != nil
// @ ensures err != nil ==> n == 0 && f.offset == old(f.offset)
// @ ensures err == nil && (!old(f.appendMode) || n == 0) ==> f.offset == old(f.offset) + n
func (f *memoryFile) writeAt(p []byte /*@ , ghost q perm @*/) (n int, err error) {
	if len(p) == 0 {
		return 0, nil
	}
	node := f.node
	node.mu.Lock( /*@ fileBytes{node} @*/ )
	defer node.mu.Unlock( /*@ fileBytes{node} @*/ )
	// @ unfold fileBytes{node}()
	data := node.data
	// @ ghost previousLen := len(data)
	// @ unfold buffer(data)
	start := f.offset
	if f.appendMode {
		start = len(data)
	}
	// @ assert f.appendMode ==> start == len(node.data)
	data, end, ok := writeMemory(data, p, start /*@ , q @*/)
	if !ok {
		// @ assert len(node.data) == previousLen
		// @ fold buffer(node.data)
		// @ fold fileBytes{node}()
		return 0, &gofs.OpError{Op: "Write", Effect: gofs.EffectNone, Err: errors.New("file length exceeds addressable memory")}
	}
	node.data = data
	// Check the shared slice while the lock still protects this write.
	// @ assert len(node.data) == (end > previousLen ? end : previousLen)
	// @ assert forall i int :: 0 <= i && i < len(p) ==> node.data[start+i] == p[i]
	f.offset = end
	// @ assert f.appendMode ==> f.offset == len(node.data)
	// @ fold buffer(node.data)
	// @ fold fileBytes{node}()
	return len(p), nil
}
