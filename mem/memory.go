package mem

import (
	"math/bits"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/asciimoth/gofs"
	"github.com/asciimoth/gofs/internal/fssupport"
)

// Reusing the backing array can expose stale bytes. When a write past
// EOF needs new storage, append zeros once and copy only the live prefix.
func growMemory(data []byte, end int) (grown []byte, ok bool) {
	if end <= cap(data) {
		return data[:end], true
	}
	return reserveMemory(data, end)
}

// Keep the recovery boundary off the common in-capacity append path.
func reserveMemory(data []byte, end int) (grown []byte, ok bool) {
	defer func() {
		if recover() != nil {
			grown, ok = data, false
		}
	}()
	return append(data, make([]byte, end-len(data))...), true
}

// writeMemory has checked start+len(p) and needs a fresh backing array.
// The old backing array remains untouched if allocation fails.
func appendMemory(data, p []byte, start int) (grown []byte, ok bool) {
	defer func() {
		if recover() != nil {
			grown, ok = data, false
		}
	}()
	// Repeated chunk writes otherwise copy the growing prefix many times.
	// Round medium appends up to a power of two, limiting spare space to
	// 512 KiB. Keep native append for small files, large files, suffix
	// replacements and payloads larger than the existing buffer.
	end := start + len(p)
	if start == len(data) && len(p) <= cap(data) && end > 4<<10 && end <= 1<<20 {
		grown = make([]byte, end, 1<<bits.Len(uint(end-1)))
		copy(grown, data)
		copy(grown[start:], p)
		return grown, true
	}
	return append(data[:start], p...), true
}

func allocateRecords(count int) ([]memoryDirEntry, bool) {
	return fssupport.AllocateSlice[memoryDirEntry](count)
}

func allocateEntries(count int) ([]gofs.Entry, bool) {
	return fssupport.AllocateSlice[gofs.Entry](count)
}

// A scan sorts after unlocking the namespace. Publishing to its own order
// object lets a concurrent insertion invalidate the cache without waiting.
type memoryNameOrder struct {
	names atomic.Pointer[[]gofs.Name]
}

func (cache *memoryNameOrder) load() []gofs.Name {
	if names := cache.names.Load(); names != nil {
		return *names
	}
	return nil
}

// Sort indexes so comparisons and swaps leave the snapshot records in place.
func snapshotOrder(snapshot []memoryDirEntry, scratch []int, cache *memoryNameOrder) []int {
	if len(snapshot) > len(scratch) {
		// The snapshot already occupies more bytes than this index array.
		scratch = make([]int, len(snapshot))
	}
	order := scratch[:len(snapshot)]
	for i := range order {
		order[i] = i
	}
	slices.SortFunc(order, func(a, b int) int {
		return strings.Compare(snapshot[a].name.String(), snapshot[b].name.String())
	})
	if cache != nil {
		names := make([]gofs.Name, len(order))
		for i, index := range order {
			names[i] = snapshot[index].name
		}
		cache.names.CompareAndSwap(nil, &names)
	}
	return order
}

// Give Gobra and context.Done a common channel type.
type memorySignal = <-chan struct{}

// Gobra has no built-in model for Go's delete.
func deleteMemoryName(children map[gofs.Name]*memoryNode, name gofs.Name) {
	delete(children, name)
}
