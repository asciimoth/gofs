package gofs

import "encoding/json"

func allocateText(size int) ([]byte, bool) {
	return allocateSlice[byte](size)
}

// Make an owned string even for an unescaped input. The caller's slice
// may be larger than the runtime allows in a single heap allocation.
func copyText(text []byte) (raw string, ok bool) {
	defer func() {
		if recover() != nil {
			raw, ok = "", false
		}
	}()
	return string(text), true
}

// The JSON decoder can grow its scratch space beyond the allocation limit
// when unquoting or replacing invalid UTF-8. Keep recovery local to the
// library call and its result conversion.
func unquoteJSONText(data []byte) (text []byte, ok bool) {
	defer func() {
		if recover() != nil {
			text, ok = nil, false
		}
	}()
	// A pointer distinguishes JSON null from an empty string.
	var s *string
	if err := json.Unmarshal(data, &s); err != nil || s == nil {
		return nil, false
	}
	return []byte(*s), true
}

// Gobra's built-in copy accepts only slice sources.
func copyString(text []byte, s string) { copy(text, s) }
