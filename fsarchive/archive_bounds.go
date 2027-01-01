package fsarchive

import (
	"io"
	"math"
)

// Never narrow a ZIP64 offset or form an end position until the whole
// interval fits in the backing slice. Zero-length ranges may start at EOF.
//
// @ requires start >= 0 && length >= 0 && size >= 0 && size <= math.MaxInt
// @ ensures ok == (start <= uint64(size) && length <= uint64(size)-start)
// @ ensures ok ==> 0 <= end && end <= size && uint64(end) == start + length
// @ ensures !ok ==> end == 0
func extent(size int, start, length uint64) (end int, ok bool) {
	if start > uint64(size) {
		return 0, false
	}
	if length > uint64(size)-start {
		return 0, false
	}
	return int(start + length), true
}

// @ requires cost >= 0 && remaining >= 0 && remaining <= math.MaxInt64
// @ ensures ok == (cost <= uint64(remaining))
// @ ensures ok ==> 0 <= left && left == remaining - int64(cost)
// @ ensures !ok ==> left == remaining
func spend(remaining int64, cost uint64) (left int64, ok bool) {
	if cost > uint64(remaining) {
		return remaining, false
	}
	return remaining - int64(cost), true
}

// @ requires base >= 0 && base <= math.MaxInt64
// @ ensures ok == (0 <= base + delta && base + delta <= math.MaxInt64)
// @ ensures ok ==> pos == base + delta && pos >= 0
// @ ensures !ok ==> pos == 0
func position(base, delta int64) (pos int64, ok bool) {
	if delta < -base || delta > math.MaxInt64-base {
		return 0, false
	}
	return base + delta, true
}

// A section never exposes bytes from a neighboring member. The caller
// owns the destination, while concurrent readers can share the source.
//
// @ requires 0 <= off && off <= math.MaxInt64 && len(data) <= math.MaxInt && cap(data) <= math.MaxInt && len(p) <= math.MaxInt
// @ requires 0 < q && q < 1 && buffer(p) && acc(buffer(data), q)
// @ requires isComparable(io.EOF)
// @ ensures buffer(p) && acc(buffer(data), q)
// @ ensures 0 <= n && n <= len(p) && off + int64(n) <= math.MaxInt64
// @ ensures n < len(p) ==> err == io.EOF
// @ ensures n == len(p) ==> err == nil
// @ ensures off >= int64(len(data)) ==> n == 0
// @ ensures off < int64(len(data)) ==> n == (len(p) < len(data)-int(off) ? len(p) : len(data)-int(off))
// @ ensures unfolding buffer(p) in forall i int :: n <= i && i < len(p) ==> p[i] == old(unfolding buffer(p) in p[i])
// @ ensures unfolding buffer(p) in unfolding acc(buffer(data), q) in forall i int :: 0 <= i && i < n ==> p[i] == data[int(off)+i]
func readSection(data, p []byte, off int64 /*@ , ghost q perm @*/) (n int, err error) {
	if start, ok := extent(len(data), uint64(off), 0); ok {
		// @ unfold buffer(p)
		// @ unfold acc(buffer(data), q)
		// @ assert 0 <= start && start <= len(data)
		remaining := data[start:]
		// @ assert forall i int :: { &remaining[i] } 0 <= i && i < len(remaining) ==> &remaining[i] == &data[int(off)+i]
		// @ assert forall i int :: { &remaining[i] } 0 <= i && i < len(remaining) ==> acc(&remaining[i], q)
		n = copy(p, remaining) // @ with: q
		// @ assert forall i int :: 0 <= i && i < n ==> p[i] == data[int(off)+i]
		// @ fold buffer(p)
		// @ fold acc(buffer(data), q)
	}
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

const blockSize = 512

// splitTar separates the exact member, its alignment bytes and the next
// record. Cap the member at its end, including for a zero-length member.
//
// @ requires 0 <= length && len(data) <= math.MaxInt
// @ ensures ok ==> uint64(len(body)) == length && cap(body) == len(body)
// @ ensures ok ==> 0 <= len(padding) && len(padding) < blockSize
// @ ensures ok ==> len(body) + len(padding) + len(rest) == len(data)
// @ ensures ok ==> (len(body) + len(padding)) % blockSize == 0
// @ ensures ok ==> forall i int :: { &body[i] } 0 <= i && i < len(body) ==> &body[i] == &data[i]
// @ ensures ok ==> forall i int :: { &rest[i] } 0 <= i && i < len(rest) ==> &rest[i] == &data[len(body)+len(padding)+i]
// @ ensures !ok ==> body == nil && padding == nil && rest == nil
func splitTar(data []byte, length uint64) (body, padding, rest []byte, ok bool) {
	pad := (blockSize - length%blockSize) % blockSize
	end, ok := extent(len(data), length, pad)
	if !ok {
		return nil, nil, nil, false
	}
	return data[:length:length], data[length:end], data[end:], true
}

// A capture that fills the budget needs a one-byte probe to distinguish
// exact EOF from an overlong image. Avoid forming left+1 at MaxInt64.
//
// @ requires 0 <= left && left <= math.MaxInt64 && 0 < capacity && capacity <= math.MaxInt
// @ ensures 0 < request && request <= capacity
// @ ensures int64(capacity) <= left ==> request == capacity
// @ ensures int64(capacity) > left ==> int64(request) == left+1
func captureRequest(capacity int, left int64) (request int) {
	if left < int64(capacity) {
		return int(left + 1)
	}
	return capacity
}
