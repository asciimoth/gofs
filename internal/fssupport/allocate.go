package fssupport

import "strings"

// The runtime may reject a single allocation smaller than MaxInt. Repeated
// references to the same name can reach that limit on a small input heap.
// Limit recovery to the reservation on a fresh builder with a checked size.
func ReserveString(path *strings.Builder, size int) (ok bool) {
	defer func() {
		if recover() != nil {
			ok = false
		}
	}()
	path.Grow(size)
	return true
}

// A representable element count can still require more backing bytes than
// the runtime allows in one slice. Keep recovery local to make.
func AllocateSlice[T any](count int) (items []T, ok bool) {
	defer func() {
		if recover() != nil {
			items, ok = nil, false
		}
	}()
	return make([]T, count), true
}

func AllocateText(size int) ([]byte, bool) {
	return AllocateSlice[byte](size)
}

// Make an owned string even for an unescaped input. The caller's slice
// may be larger than the runtime allows in a single heap allocation.
func CopyText(text []byte) (raw string, ok bool) {
	defer func() {
		if recover() != nil {
			raw, ok = "", false
		}
	}()
	return string(text), true
}
