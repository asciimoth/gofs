package native

import (
	"errors"
	"slices"

	"github.com/asciimoth/gofs"
)

// Even a representable element count can exceed the runtime's maximum
// allocation. Keep recovery confined to the library growth operation.
func growEntryBuffer(prefix []gofs.Entry, chunk int) (entries []gofs.Entry, err error) {
	defer func() {
		if recover() != nil {
			entries = prefix
			err = errors.New(listingTooLarge)
		}
	}()
	return slices.Grow(prefix, chunk), nil
}
