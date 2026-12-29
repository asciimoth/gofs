package backend

import "github.com/asciimoth/gofs"

// Go guarantees that make returns a non-nil slice even at length zero.
// Gobra's slice model does not distinguish that case from a nil slice.
//
// @ ensures entries != nil && len(entries) == 0 && cap(entries) == 0
// @ trusted
func EmptyEntries() (entries []gofs.Entry) { return make([]gofs.Entry, 0) }
