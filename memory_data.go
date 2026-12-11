package gofs

import (
	"errors"
	"slices"
)

func (f *memoryFile) readAt(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	f.node.mu.RLock()
	defer f.node.mu.RUnlock()
	return readMemory(f.node.data, p, f.offset)
}

func (f *memoryFile) writeAt(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	f.node.mu.Lock()
	defer f.node.mu.Unlock()
	data := f.node.data
	start := f.offset
	if f.appendMode {
		start = len(data)
	}
	end, ok := memoryWriteEnd(start, len(p))
	if !ok {
		return 0, &OpError{Op: "Write", Effect: EffectNone, Err: errors.New("file length exceeds addressable memory")}
	}
	switch {
	case end <= len(data):
		copy(data[start:end], p)
		f.offset = end
		return len(p), nil
	case start <= len(data):
		data = append(data[:start], p...)
	default:
		// Another handle truncated the file behind our cursor. Fill the gap
		// with zeros before publishing the new length.
		oldLen := len(data)
		data = slices.Grow(data, end-oldLen)[:end]
		clear(data[oldLen:start])
		copy(data[start:end], p)
	}
	f.node.data = data
	f.offset = end
	return len(p), nil
}
