package gofs

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

func invalidName(s string) error { return fmt.Errorf("%w: %q", ErrInvalidName, s) }

func invalidPath(s string) error { return fmt.Errorf("%w: %q", ErrInvalidPath, s) }

func pathTooLong() error {
	return fmt.Errorf("%w: joined path exceeds maximum string length", ErrInvalidPath)
}

// Display quotes the exact name bytes as valid UTF-8 for diagnostics.
// Use [strconv.Unquote] to recover the original bytes.
func (n Name) Display() string { return strconv.Quote(n.component) }

// Display quotes the exact path bytes as valid UTF-8 for diagnostics.
// Use [strconv.Unquote] to recover the original bytes.
func (p Path) Display() string { return strconv.Quote(p.value) }

// ASCII returns the name as printable ASCII using URL path-segment escaping.
// Use [url.PathUnescape] to recover the original bytes, including invalid UTF-8.
// The zero name returns an empty string.
func (n Name) ASCII() string { return url.PathEscape(n.component) }

// ASCII returns the path as printable ASCII by URL-escaping each component
// and preserving slash separators. Use [url.PathUnescape] to recover the
// original bytes. The zero path returns an empty string.
func (p Path) ASCII() string {
	var out strings.Builder
	copied := 0
	for rest := p.value; rest != ""; {
		component, tail, _ := strings.Cut(rest, "/")
		escaped := url.PathEscape(component)
		if escaped != component {
			start := len(p.value) - len(rest)
			out.WriteString(p.value[copied:start])
			out.WriteString(escaped)
			copied = start + len(component)
		}
		rest = tail
	}
	if copied == 0 {
		return p.value
	}
	out.WriteString(p.value[copied:])
	return out.String()
}
