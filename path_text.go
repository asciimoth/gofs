package gofs

import (
	"bytes"
	"strings"

	"github.com/asciimoth/gofs/internal/fssupport"
)

// @ requires ErrInvalidName != nil
// @ ensures err != nil ==> text == nil
// @ ensures err == nil ==> n.component != "" && len(text) == asciiSuffixLen(n.component, 0) && acc(text)

// MarshalText returns the canonical [Name.ASCII] spelling in an owned slice.
// A zero name or an oversized result returns nil and ErrInvalidName.
func (n Name) MarshalText() (text []byte, err error) {
	if !n.IsValid() {
		return nil, ErrInvalidName
	}
	return marshalASCII(n.component, ErrInvalidName)
}

// @ requires ErrInvalidPath != nil && len(p.value) <= maxPathLen
// @ ensures err != nil ==> text == nil
// @ ensures err == nil ==> p.value != "" && len(text) == asciiSuffixLen(p.value, 0) && acc(text)

// MarshalText returns the canonical [Path.ASCII] spelling in an owned slice.
// A zero path or an oversized result returns nil and ErrInvalidPath.
func (p Path) MarshalText() (text []byte, err error) {
	if !p.IsValid() {
		return nil, ErrInvalidPath
	}
	return marshalASCII(p.value, ErrInvalidPath)
}

// Encode into the caller's mutable buffer directly. Use the same size
// check and byte spellings as ASCII, including literal slashes.
//
// @ requires invalid != nil
// @ ensures err != nil ==> text == nil
// @ ensures err == nil ==> len(text) == asciiSuffixLen(s, 0) && acc(text)
func marshalASCII(s string, invalid error) (text []byte, err error) {
	size, ok := asciiSize(s, maxPathLen)
	if !ok {
		return nil, invalid
	}
	text, ok = fssupport.AllocateText(size)
	if !ok {
		return nil, invalid
	}
	if size == len(s) {
		copyString(text, s)
		return text, nil
	}
	j := 0
	// @ invariant 0 <= i && i <= len(s) && acc(text)
	// @ invariant 0 <= j && j + asciiSuffixLen(s, i) == len(text)
	for i := 0; i < len(s); i++ {
		token := asciiByte(s[i])
		if len(token) == 1 {
			text[j] = s[i]
			j++
		} else {
			dst := text[j : j+3]
			// @ assert forall k int :: { &dst[k] } 0 <= k && k < len(dst) ==> &dst[k] == &text[j+k]
			copyString(dst, token[:3])
			j += 3
		}
	}
	return text, nil
}

// @ requires ErrInvalidName != nil && len(text) <= maxPathLen
// @ preserves acc(text, 1/2) && (n != nil ==> acc(n))
// @ ensures err == nil ==> n != nil && canonicalName(n.component)
// @ ensures n != nil && err != nil ==> *n == old(*n)

// UnmarshalText accepts only the spelling emitted by [Name.MarshalText].
// Invalid input returns ErrInvalidName and leaves n unchanged.
func (n *Name) UnmarshalText(text []byte) (err error) {
	raw, ok := decodeASCII(text)
	return n.setDecoded(raw, ok)
}

// @ requires ErrInvalidName != nil && len(raw) <= maxPathLen
// @ preserves n != nil ==> acc(n)
// @ ensures (err == nil) == (n != nil && ok && canonicalName(raw))
// @ ensures err == nil ==> n.component == raw
// @ ensures n != nil && err != nil ==> *n == old(*n)
func (n *Name) setDecoded(raw string, ok bool) (err error) {
	if n == nil || !ok || !fssupport.ValidName(raw) {
		return ErrInvalidName
	}
	*n = Name{raw}
	return nil
}

// @ requires ErrInvalidPath != nil && len(text) <= maxPathLen
// @ preserves acc(text, 1/2) && (p != nil ==> acc(p))
// @ ensures err == nil ==> p != nil && canonicalPath(p.value)
// @ ensures p != nil && err != nil ==> *p == old(*p)

// UnmarshalText accepts only the spelling emitted by [Path.MarshalText].
// Invalid input returns ErrInvalidPath and leaves p unchanged.
func (p *Path) UnmarshalText(text []byte) (err error) {
	raw, ok := decodeASCII(text)
	return p.setDecoded(raw, ok)
}

// @ requires ErrInvalidPath != nil && len(raw) <= maxPathLen
// @ preserves p != nil ==> acc(p)
// @ ensures (err == nil) == (p != nil && ok && canonicalPath(raw))
// @ ensures err == nil ==> p.value == raw
// @ ensures err != nil && p != nil ==> *p == old(*p)
func (p *Path) setDecoded(raw string, ok bool) (err error) {
	if p == nil || !ok || !fssupport.ValidPath(raw) {
		return ErrInvalidPath
	}
	*p = Path{raw}
	return nil
}

// @ requires ErrInvalidName != nil && len(data) <= maxPathLen
// @ preserves acc(data, 1/2) && (n != nil ==> acc(n))
// @ ensures err == nil ==> n != nil && canonicalName(n.component)
// @ ensures n != nil && err != nil ==> *n == old(*n)

// UnmarshalJSON decodes a canonical JSON string. JSON null gives
// ErrInvalidName and leaves the receiver unchanged.
func (n *Name) UnmarshalJSON(data []byte) (err error) {
	raw, ok := decodeJSONText(data)
	return n.setDecoded(raw, ok)
}

// @ requires ErrInvalidPath != nil && len(data) <= maxPathLen
// @ preserves acc(data, 1/2) && (p != nil ==> acc(p))
// @ ensures err == nil ==> p != nil && canonicalPath(p.value)
// @ ensures p != nil && err != nil ==> *p == old(*p)

// UnmarshalJSON decodes a canonical JSON string. JSON null gives
// ErrInvalidPath and leaves the receiver unchanged.
func (p *Path) UnmarshalJSON(data []byte) (err error) {
	raw, ok := decodeJSONText(data)
	return p.setDecoded(raw, ok)
}

// A canonical ASCII spelling excludes quotes, backslashes and control
// bytes. Without JSON escapes we can validate and decode the quoted bytes
// directly. Leave JSON escapes and surrounding whitespace to encoding/json.
//
// @ requires len(data) <= maxPathLen
// @ preserves acc(data, 1/2)
// @ ensures len(raw) <= maxPathLen && (!ok ==> raw == "")
func decodeJSONText(data []byte) (raw string, ok bool) {
	if len(data) >= 2 {
		if data[0] == '"' && data[len(data)-1] == '"' && bytes.IndexByte(data, '\\') < 0 {
			inner := data[1 : len(data)-1]
			// @ assert forall i int :: { &inner[i] } 0 <= i && i < len(inner) ==> &inner[i] == &data[i+1]
			return decodeASCII(inner)
		}
	}
	text, ok := unquoteJSONText(data)
	if !ok {
		return "", false
	}
	return decodeASCII(text)
}

// Require literal separators and exactly one spelling per byte sequence.
// In particular, "/a%2Fb" must never select "/a/b".
//
// @ requires len(text) <= maxPathLen
// @ preserves acc(text, 1/2)
// @ ensures len(result) <= len(text) && (!ok ==> result == "")
func decodeASCII(text []byte) (result string, ok bool) {
	// @ ghost spelling := seq(text)
	size := 0
	// @ invariant 0 <= size && size <= i && i <= len(text) && acc(text, 1/2)
	// @ invariant len(spelling) == len(text) && (forall k int :: 0 <= k && k < len(text) ==> spelling[k] == text[k])
	// @ invariant size + decodedSuffixLen(spelling, i) == decodedSuffixLen(spelling, 0)
	for i := 0; i < len(text); i++ {
		// @ assert tokenWidth(spelling, i) == (text[i] == '%' ? 3 : 1)
		if text[i] == '%' {
			if len(text)-i < 3 {
				return "", false
			}
			i += 2
		} else if len(asciiByte(text[i])) != 1 {
			return "", false
		}
		size++
	}
	if size == len(text) {
		return fssupport.CopyText(text)
	}

	var raw strings.Builder // @ addressable: raw
	if !fssupport.ReserveString(&raw, size) {
		return "", false
	}
	// @ invariant 0 <= i && i <= len(text) && acc(text, 1/2)
	// @ invariant len(spelling) == len(text) && (forall k int :: 0 <= k && k < len(text) ==> spelling[k] == text[k])
	// @ invariant acc(&raw) && raw.remaining == decodedSuffixLen(spelling, i)
	// @ invariant len(raw.text) + raw.remaining == size
	for i := 0; i < len(text); i++ {
		// @ assert tokenWidth(spelling, i) == (text[i] == '%' ? 3 : 1)
		c := text[i]
		if c == '%' {
			// @ assert i+3 <= len(text)
			hi, lo := upperHexValue(text[i+1]), upperHexValue(text[i+2])
			if hi > 15 || lo > 15 {
				return "", false
			}
			c = hi*16 + lo
			if len(asciiByte(c)) != 3 {
				return "", false
			}
			i += 2
		}
		raw.WriteByte(c)
	}
	return raw.String(), true
}

func upperHexValue(c byte) byte {
	switch {
	case '0' <= c && c <= '9':
		return c - '0'
	case 'A' <= c && c <= 'F':
		return c - 'A' + 10
	default:
		return 0xff
	}
}
