package gofs

import (
	"io"
	"math"
)

const maxMemoryLen = math.MaxInt

// readMemory runs with the shared bytes locked and a caller-owned destination.
// A cursor may lie beyond EOF after truncation from another handle.
//
// @ requires isComparable(io.EOF)
// @ requires 0 <= off && off <= maxMemoryLen && len(data) <= maxMemoryLen
// @ requires buffer(p) && acc(buffer(data), 1/2)
// @ ensures buffer(p) && acc(buffer(data), 1/2)
// @ ensures 0 <= n && n <= len(p) && off + n <= maxMemoryLen
// @ ensures len(p) == 0 ==> n == 0 && err == nil
// @ ensures len(p) > 0 && off >= len(data) ==> n == 0 && err == io.EOF
// @ ensures off < len(data) ==> err == nil && n == (len(p) < len(data)-off ? len(p) : len(data)-off)
// @ ensures unfolding buffer(p) in unfolding acc(buffer(data), 1/2) in forall i int :: 0 <= i && i < n ==> p[i] == data[off+i]
func readMemory(data, p []byte, off int) (n int, err error) {
	if len(p) == 0 {
		return 0, nil
	}
	if off >= len(data) {
		return 0, io.EOF
	}
	// @ unfold buffer(p)
	// @ unfold acc(buffer(data), 1/2)
	remaining := data[off:]
	// @ assert forall i int :: { &remaining[i] } 0 <= i && i < len(remaining) ==> &remaining[i] == &data[off+i]
	// @ assert forall i int :: { &remaining[i] } 0 <= i && i < len(remaining) ==> acc(&remaining[i], 1/2)
	n = copy(p, remaining) // @ with: perm(1/2)
	// @ assert forall i int :: 0 <= i && i < n ==> p[i] == data[off+i]
	// @ fold buffer(p)
	// @ fold acc(buffer(data), 1/2)
	return n, nil
}

// @ requires start >= 0 && size >= 0
// @ ensures ok == (start + size <= maxMemoryLen)
// @ ensures ok ==> end == start + size
func memoryWriteEnd(start, size int) (end int, ok bool) {
	if size > maxMemoryLen-start {
		return 0, false
	}
	return start + size, true
}
