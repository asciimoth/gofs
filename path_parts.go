package gofs

import (
	"fmt"
	"strings"
)

// The runtime may reject a single allocation smaller than MaxInt. Repeated
// references to the same name can reach that limit on a small input heap.
// Limit recovery to the reservation on a fresh builder with a checked size.
func reserveString(path *strings.Builder, size int) (ok bool) {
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
func allocateSlice[T any](count int) (items []T, ok bool) {
	defer func() {
		if recover() != nil {
			items, ok = nil, false
		}
	}()
	return make([]T, count), true
}

func allocateNames(count int) ([]Name, error) {
	names, ok := allocateSlice[Name](count)
	if !ok {
		return nil, fmt.Errorf("%w: component slice exceeds maximum allocation size", ErrInvalidPath)
	}
	return names, nil
}

func countSeparators(s string) int { return strings.Count(s, "/") }

func firstSeparator(s string) int { return strings.IndexByte(s, '/') }
