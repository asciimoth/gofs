package gofs

import (
	"errors"
	"slices"
)

// Even a representable element count can exceed the runtime's maximum
// allocation. Keep recovery confined to the library growth operation.
func growEntryBuffer(prefix []Entry, chunk int) (entries []Entry, err error) {
	defer func() {
		if recover() != nil {
			entries = prefix
			err = errors.New(listingTooLarge)
		}
	}()
	return slices.Grow(prefix, chunk), nil
}
