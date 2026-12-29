package native

import (
	"errors"
	"math"

	"github.com/asciimoth/gofs"
)

const listingTooLarge = "directory listing exceeds addressable memory"

// Native directory cursors may outgrow a Go slice when collecting all
// remaining entries. Preserve the completed prefix on a size overflow.
// The cursor has already advanced, so the caller must latch the error.
//
// @ requires entryBuffer(prefix) && spareEntries(prefix)
// @ ensures spareEntries(entries)
// @ ensures err != nil && old(prefix) != nil ==> entries != nil
// @ ensures err != nil ==> entryBuffer(entries) && len(entries) == old(len(prefix))
// @ ensures err == nil ==> 0 <= chunk && len(entries) == old(len(prefix)) + chunk
// @ ensures err == nil && chunk > 0 ==> entries != nil
// @ ensures err == nil ==> forall i int :: { &entries[i] } 0 <= i && i < old(len(prefix)) ==> ownedEntry(&entries[i])
// @ ensures err == nil ==> forall i int :: { &entries[i] } old(len(prefix)) <= i && i < len(entries) ==> acc(&entries[i])
func reserveLocalEntries(prefix []gofs.Entry, chunk int) (entries []gofs.Entry, err error) {
	if chunk < 0 || chunk > math.MaxInt-len(prefix) {
		return prefix, errors.New(listingTooLarge)
	}
	if chunk > cap(prefix)-len(prefix) {
		prefix, err = growEntryBuffer(prefix, chunk)
		if err != nil {
			return prefix, err
		}
	}
	// @ unfold entryBuffer(prefix)
	// @ unfold spareEntries(prefix)
	// @ ghost full := prefix[:cap(prefix)]
	entries = prefix[:len(prefix)+chunk]
	// @ assert forall j int :: { &entries[j] } 0 <= j && j < len(prefix) ==> &entries[j] == &prefix[j]
	// @ ghost backing := entries[:cap(entries)]
	// @ assert forall j int :: { &backing[j] } 0 <= j && j < cap(entries) ==> &backing[j] == &full[j]
	// @ assert forall j int :: { &entries[j] } 0 <= j && j < len(entries) ==> &entries[j] == &full[j]
	// @ fold spareEntries(entries)
	return entries, nil
}
