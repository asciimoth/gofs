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
// @ requires 0 < readPerm && readPerm < 1
// @ requires buffer(p) && acc(buffer(data), readPerm)
// @ ensures buffer(p) && acc(buffer(data), readPerm)
// @ ensures 0 <= n && n <= len(p) && off + n <= maxMemoryLen
// @ ensures len(p) == 0 ==> n == 0 && err == nil
// @ ensures len(p) > 0 && off >= len(data) ==> n == 0 && err == io.EOF
// @ ensures off < len(data) ==> err == nil && n == (len(p) < len(data)-off ? len(p) : len(data)-off)
// @ ensures unfolding buffer(p) in forall i int :: n <= i && i < len(p) ==> p[i] == old(unfolding buffer(p) in p[i])
// @ ensures unfolding buffer(p) in unfolding acc(buffer(data), readPerm) in forall i int :: 0 <= i && i < n ==> p[i] == data[off+i]
func readMemory(data, p []byte, off int /*@ , ghost readPerm perm @*/) (n int, err error) {
	if len(p) == 0 {
		return 0, nil
	}
	if off >= len(data) {
		return 0, io.EOF
	}
	// @ unfold buffer(p)
	// @ unfold acc(buffer(data), readPerm)
	remaining := data[off:]
	// @ assert forall i int :: { &remaining[i] } 0 <= i && i < len(remaining) ==> &remaining[i] == &data[off+i]
	// @ assert forall i int :: { &remaining[i] } 0 <= i && i < len(remaining) ==> acc(&remaining[i], readPerm)
	n = copy(p, remaining) // @ with: readPerm
	// @ assert forall i int :: 0 <= i && i < n ==> p[i] == data[off+i]
	// @ fold buffer(p)
	// @ fold acc(buffer(data), readPerm)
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

// writeMemory runs under the file lock. A refused extension leaves the
// original slice and the caller's cursor available for another write.
//
// @ requires 0 <= start && start <= maxMemoryLen && len(data) <= maxMemoryLen
// @ requires acc(data) && 0 < q && q < 1 && acc(p, q)
// @ ensures acc(updated) && acc(p, q)
// @ ensures forall i int :: 0 <= i && i < len(p) ==> p[i] == old(p[i])
// @ ensures ok ==> end == start + len(p) && len(updated) == (end > old(len(data)) ? end : old(len(data)))
// @ ensures ok ==> forall i int :: 0 <= i && i < len(p) ==> updated[start+i] == old(p[i])
// @ ensures ok ==> forall i int :: 0 <= i && i < old(len(data)) && (i < start || end <= i) ==> updated[i] == old(data[i])
// @ ensures ok ==> forall i int :: old(len(data)) <= i && i < start ==> updated[i] == 0
// @ ensures len(updated) <= maxMemoryLen
// @ ensures !ok ==> forall i int :: { &updated[i] } 0 <= i && i < len(data) ==> &updated[i] == &data[i]
// @ ensures !ok ==> end == start && len(updated) == len(data)
// @ ensures !ok ==> forall i int :: 0 <= i && i < len(updated) ==> updated[i] == old(data[i])
func writeMemory(data, p []byte, start int /*@ , ghost q perm @*/) (updated []byte, end int, ok bool) {
	end, ok = memoryWriteEnd(start, len(p))
	if !ok {
		return data, start, false
	}
	if end > cap(data) && start <= len(data) {
		grown, reserved := appendMemory(data, p, start /*@ , q/2 @*/)
		if !reserved {
			return grown, start, false
		}
		return grown, end, true
	}
	if end > len(data) {
		oldLen := len(data)
		clearGap := oldLen < start && end <= cap(data)
		grown, reserved := growMemory(data, end)
		if !reserved {
			return grown, start, false
		}
		data = grown
		// Another handle may have truncated the file behind this cursor.
		if clearGap {
			// Ranging over the gap lets Go clear it in bulk.
			gap := data[oldLen:start]
			// @ assert forall i int :: { &gap[i] } 0 <= i && i < len(gap) ==> &gap[i] == &data[oldLen+i]
			// @ invariant acc(gap)
			// @ invariant forall j int :: 0 <= j && j < cleared ==> gap[j] == 0
			for i := range gap /*@ with cleared @*/ {
				gap[i] = 0
			}
			// @ assert forall j int :: 0 <= j && j < len(gap) ==> gap[j] == 0
			// @ assert forall j int :: { &data[j] } oldLen <= j && j < start ==> &data[j] == &gap[j-oldLen]
			// @ assert forall j int :: oldLen <= j && j < start ==> data[j] == 0
		}
	}
	dest := data[start:end]
	// @ assert forall i int :: { &dest[i] } 0 <= i && i < len(dest) ==> &dest[i] == &data[start+i]
	// @ assert forall i int :: { &dest[i] } 0 <= i && i < len(dest) ==> acc(&dest[i])
	copy(dest, p) // @ with: q/2
	// @ assert forall i int :: 0 <= i && i < len(p) ==> dest[i] == p[i]
	// @ assert forall i int :: 0 <= i && i < len(p) ==> data[start+i] == p[i]
	return data, end, true
}
