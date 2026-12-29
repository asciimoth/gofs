package gofs

import (
	"fmt"
	"strings"

	"github.com/asciimoth/gofs/internal/fssupport"
)

func allocateNames(count int) ([]Name, error) {
	names, ok := fssupport.AllocateSlice[Name](count)
	if !ok {
		return nil, fmt.Errorf("%w: component slice exceeds maximum allocation size", ErrInvalidPath)
	}
	return names, nil
}

func countSeparators(s string) int { return strings.Count(s, "/") }

func firstSeparator(s string) int { return strings.IndexByte(s, '/') }
