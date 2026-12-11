package gofs

import "context"

type memoryFile struct {
	node   *memoryNode
	offset int

	readable, writable, appendMode bool
}

// Open converts the acquired pointer to File only on success, so a refused
// acquisition cannot leave a typed-nil handle in the result.
//
// @ requires 0 < q && q <= 1 && acc(v.viewState(), q)
// @ ensures acc(v.viewState(), q)
// @ ensures err == nil ==> f != nil && (opts.Read || opts.Write) && f.fileState(opts.Read, opts.Write)
// @ ensures err != nil ==> f == nil
func (v *memoryFS) Open(ctx context.Context, path Path, opts OpenOptions /*@ , ghost q perm @*/) (f File, err error) {
	node, err := v.selectFile(ctx, path, opts) // @ with: q
	if err != nil {
		return nil, err
	}
	f = &memoryFile{node: node, readable: opts.Read, writable: opts.Write, appendMode: opts.Append}
	// @ fold f.fileState(opts.Read, opts.Write)
	return f, nil
}

// The caller owns offset and access flags. The shared node is accessed only
// through the synchronized byte operations in memory_data.go.
//
// @ requires f.fileState(read, write) && buffer(p)
// @ ensures f.fileState(read, write) && buffer(p)
// @ ensures 0 <= n && n <= len(p)
// @ ensures !read ==> n == 0 && err != nil
// @ ensures !read ==> (unfolding f.fileState(read, write) in f.offset) == old(unfolding f.fileState(read, write) in f.offset)
// @ ensures !read ==> (unfolding buffer(p) in forall i int :: 0 <= i && i < len(p) ==> p[i] == old(unfolding buffer(p) in p[i]))
func (f *memoryFile) Read(p []byte /*@ , ghost read bool, ghost write bool @*/) (n int, err error) {
	// @ unfold f.fileState(read, write)

	if f.node == nil {
		// @ fold f.fileState(read, write)
		return 0, ErrClosed
	}
	if !f.readable {
		// @ fold f.fileState(read, write)
		return 0, ErrPermission
	}
	n, err = f.readAt(p)
	f.offset += n
	// @ fold f.fileState(read, write)
	return n, err
}

// @ requires f.fileState(read, write) && 0 < q && q <= 1
// @ requires forall i int :: { &p[i] } 0 <= i && i < len(p) ==> acc(&p[i], q)
// @ ensures f.fileState(read, write)
// @ ensures forall i int :: { &p[i] } 0 <= i && i < len(p) ==> acc(&p[i], q)
// @ ensures forall i int :: 0 <= i && i < len(p) ==> p[i] == old(p[i])
// @ ensures 0 <= n && n <= len(p) && (n < len(p) ==> err != nil)
// @ ensures !write ==> n == 0 && err != nil
// @ ensures !write ==> (unfolding f.fileState(read, write) in f.offset) == old(unfolding f.fileState(read, write) in f.offset)
func (f *memoryFile) Write(p []byte /*@ , ghost q perm, ghost read bool, ghost write bool @*/) (n int, err error) {
	// @ unfold f.fileState(read, write)

	if f.node == nil {
		// @ fold f.fileState(read, write)
		return 0, ErrClosed
	}
	if !f.writable {
		// @ fold f.fileState(read, write)
		return 0, ErrPermission
	}
	n, err = f.writeAt(p) // @ with: q/2
	// @ fold f.fileState(read, write)
	return n, err
}

// @ requires f.fileState(read, write)
// @ ensures f.fileState(false, false)
func (f *memoryFile) Close( /*@ ghost read bool, ghost write bool @*/ ) error {
	// @ unfold f.fileState(read, write)
	if f.node == nil {
		// @ fold f.fileState(false, false)
		return ErrClosed
	}
	f.node = nil
	// @ fold f.fileState(false, false)
	return nil
}
