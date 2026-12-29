package native

import (
	"math"
	"testing"

	"github.com/asciimoth/gofs"
)

func FuzzReserveLocalEntries(f *testing.F) {
	for _, chunk := range []int{math.MinInt, -1, 0, 1, 2, 3, math.MaxInt} {
		f.Add(byte(2), byte(2), chunk)
	}
	f.Add(byte(0), byte(0), math.MaxInt)
	f.Fuzz(func(t *testing.T, used, spare byte, chunk int) {
		if chunk > 0 && chunk != math.MaxInt {
			chunk %= 256
		}
		n := int(used)
		prefix := make([]gofs.Entry, n, n+int(spare))
		for i := range prefix {
			prefix[i].Info.Size = int64(i + 1)
		}
		entries, err := reserveLocalEntries(prefix, chunk)
		if chunk < 0 || chunk == math.MaxInt {
			if err == nil || err.Error() == "" || len(entries) != n || entries == nil {
				t.Fatalf("reserve %d after %d returned %d entries, %v", chunk, n, len(entries), err)
			}
		} else if err != nil || len(entries) != n+chunk {
			t.Fatalf("reserve %d after %d: got %d entries, %v", chunk, n, len(entries), err)
		}
		for i := range prefix {
			if entries[i].Info.Size != int64(i+1) {
				t.Fatalf("lost prefix entry %d", i)
			}
		}
	})
}
