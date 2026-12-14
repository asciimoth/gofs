package gofs

import (
	"context"
	"reflect"
	"slices"
	"strings"
)

// nilContext handles typed nils before invoking caller-supplied methods.
func nilContext(ctx context.Context) bool {
	switch v := reflect.ValueOf(ctx); v.Kind() {
	case reflect.Invalid:
		return true
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
		return v.IsNil()
	default:
		return false
	}
}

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

// When the payload extends beyond capacity, append can allocate and copy
// directly without first zeroing the bytes that the write will replace.
// The old backing array remains untouched if allocation fails.
func appendMemory(data, p []byte, start int) (grown []byte, ok bool) {
	defer func() {
		if recover() != nil {
			grown, ok = data, false
		}
	}()
	return append(data[:start], p...), true
}

func allocateRecords(count int) ([]memoryDirEntry, bool) {
	return allocateSlice[memoryDirEntry](count)
}

func allocateEntries(count int) ([]Entry, bool) {
	return allocateSlice[Entry](count)
}

// Sort indexes so comparisons and swaps leave the snapshot records in place.
func snapshotOrder(snapshot []memoryDirEntry, scratch []int) []int {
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
	return order
}

// doneReady polls a context's Done channel without calling user code under the view lock.
func doneReady(done <-chan struct{}) bool {
	select {
	case <-done:
		return true
	default:
		return false
	}
}

// Give Gobra and context.Done a common channel type.
type memorySignal = <-chan struct{}
