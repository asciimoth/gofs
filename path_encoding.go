package gofs

import (
	"strings"

	"github.com/asciimoth/gofs/internal/fssupport"
)

/*@ import "strconv" @*/

// @ requires ErrInvalidName != nil
// @ ensures len(n.component) == 0 ==> err != nil
// @ ensures err == nil ==> len(text) == strconv.ContentLen(n.component)+2 && len(text) <= maxPathLen
// @ ensures err != nil ==> text == ""

// Display quotes the exact name bytes as valid UTF-8 for diagnostics.
// Use strconv.Unquote to recover the bytes. For a zero value or oversized result,
// Display returns an empty string and ErrInvalidName.
func (n Name) Display() (text string, err error) {
	if len(n.component) == 0 {
		return "", ErrInvalidName
	}
	text, ok := fssupport.BoundedQuote(n.component, maxPathLen)
	if !ok {
		return "", ErrInvalidName
	}
	return text, nil
}

// @ requires ErrInvalidPath != nil
// @ ensures len(p.value) == 0 ==> err != nil
// @ ensures err == nil ==> len(text) == strconv.ContentLen(p.value)+2 && len(text) <= maxPathLen
// @ ensures err != nil ==> text == ""

// Display quotes the exact path bytes as valid UTF-8 for diagnostics.
// Use strconv.Unquote to recover the bytes. For a zero value or oversized result,
// Display returns an empty string and ErrInvalidPath.
func (p Path) Display() (text string, err error) {
	if len(p.value) == 0 {
		return "", ErrInvalidPath
	}
	text, ok := fssupport.BoundedQuote(p.value, maxPathLen)
	if !ok {
		return "", ErrInvalidPath
	}
	return text, nil
}

// @ requires ErrInvalidName != nil
// @ ensures len(n.component) == 0 ==> err != nil
// @ ensures err == nil ==> len(text) == asciiSuffixLen(n.component, 0) && len(text) <= maxPathLen
// @ ensures err != nil ==> text == ""

// ASCII escapes name bytes as printable ASCII using URL path-segment escaping.
// Use url.PathUnescape to recover the bytes. For a zero value or oversized result,
// ASCII returns an empty string and ErrInvalidName.
func (n Name) ASCII() (text string, err error) {
	if len(n.component) == 0 {
		return "", ErrInvalidName
	}
	text, ok := boundedASCII(n.component, maxPathLen)
	if !ok {
		return "", ErrInvalidName
	}
	return text, nil
}

// @ requires ErrInvalidPath != nil
// @ ensures len(p.value) == 0 ==> err != nil
// @ ensures err == nil ==> len(text) == asciiSuffixLen(p.value, 0) && len(text) <= maxPathLen
// @ ensures err != nil ==> text == ""

// ASCII URL-escapes each path component and preserves slash separators.
// Use url.PathUnescape to recover the bytes. For a zero value or oversized result,
// ASCII returns an empty string and ErrInvalidPath.
func (p Path) ASCII() (text string, err error) {
	if len(p.value) == 0 {
		return "", ErrInvalidPath
	}
	text, ok := boundedASCII(p.value, maxPathLen)
	if !ok {
		return "", ErrInvalidPath
	}
	return text, nil
}

// @ ghost
// @ requires 0 <= i && i < len(s)
// @ ensures width == 1 || width == 3
// @ decreases
// @ pure func asciiWidth(s string, i integer) (width integer) {
// @     return len(asciiByte(s[i]))
// @ }

// @ ghost
// @ requires 0 <= i && i <= len(s)
// @ ensures n >= len(s)-i && (i == len(s) ==> n == 0)
// @ decreases len(s)-i
// @ pure func asciiSuffixLen(s string, i integer) (n integer) {
// @     return i == len(s) ? 0 : asciiWidth(s, i) + asciiSuffixLen(s, i+1)
// @ }

// If the suffix alone exceeds the budget, the complete spelling cannot fit.
// @ ghost
// @ requires 0 <= i && i <= len(s)
// @ ensures asciiSuffixLen(s, i) <= asciiSuffixLen(s, 0)
// @ decreases i
// @ func asciiSuffixBound(s string, i integer) {
// @     if i > 0 { asciiSuffixBound(s, i-1) }
// @ }

// @ requires 0 <= limit && limit <= maxPathLen
// @ ensures ok == (asciiSuffixLen(s, 0) <= limit)
// @ ensures !ok ==> size == 0
// @ ensures ok ==> size == asciiSuffixLen(s, 0) && 0 <= size && size <= limit
func asciiSize(s string, limit int) (size int, ok bool) {
	if len(s) > limit {
		return 0, false
	}
	// @ invariant 0 <= i && i <= len(s) && size == asciiSuffixLen(s, i) && size <= limit
	for i := len(s); i > 0; i-- {
		width := len(asciiByte(s[i-1]))
		if width > limit-size {
			// @ asciiSuffixBound(s, i-1)
			return 0, false
		}
		size += width
	}
	return size, true
}

// @ requires 0 <= limit && limit <= maxPathLen
// @ ensures ok ==> len(text) == asciiSuffixLen(s, 0) && len(text) <= limit
// @ ensures !ok ==> text == ""
func boundedASCII(s string, limit int) (text string, ok bool) {
	size, ok := asciiSize(s, limit)
	if !ok {
		return "", false
	}
	if size == len(s) {
		return s, true
	}
	var encoded strings.Builder // @ addressable: encoded
	if !fssupport.ReserveString(&encoded, size) {
		return "", false
	}
	// Copy runs of unchanged bytes directly from the input.
	start := 0
	// @ invariant 0 <= start && start <= i && i <= len(s) && acc(&encoded)
	// @ invariant encoded.remaining == i - start + asciiSuffixLen(s, i)
	// @ invariant len(encoded.text) + encoded.remaining == size
	for i := 0; i < len(s); i++ {
		token := asciiByte(s[i])
		if len(token) == 3 {
			encoded.WriteString(s[start:i])
			encoded.WriteString(token)
			start = i + 1
		}
	}
	encoded.WriteString(s[start:])
	return encoded.String(), true
}
