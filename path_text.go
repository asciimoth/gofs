package gofs

import (
	"bytes"
	"encoding/json"
	"strings"
)

// MarshalText returns the canonical [Name.ASCII] spelling for text codecs
// such as encoding/json. A zero name returns ErrInvalidName.
func (n Name) MarshalText() ([]byte, error) {
	if !n.IsValid() {
		return nil, ErrInvalidName
	}
	return marshalASCII(n.component, ErrInvalidName)
}

// MarshalText returns the canonical [Path.ASCII] spelling for text codecs
// such as encoding/json. A zero path returns ErrInvalidPath.
func (p Path) MarshalText() ([]byte, error) {
	if !p.IsValid() {
		return nil, ErrInvalidPath
	}
	return marshalASCII(p.value, ErrInvalidPath)
}

// Encode into the caller's mutable buffer directly. Use the same size
// check and byte spellings as ASCII, including literal slashes.
func marshalASCII(s string, invalid error) ([]byte, error) {
	size, ok := asciiSize(s, maxPathLen)
	if !ok {
		return nil, invalid
	}
	if size == len(s) {
		return []byte(s), nil
	}
	text, ok := allocateSlice[byte](size)
	if !ok {
		return nil, invalid
	}
	j := 0
	for i := 0; i < len(s); i++ {
		token := asciiByte(s[i])
		if len(token) == 1 {
			text[j] = s[i]
			j++
		} else {
			// Every escape is exactly three bytes. A fixed-size copy
			// lets the compiler inline the stores for each escape.
			copy(text[j:j+3], token[:3])
			j += 3
		}
	}
	return text, nil
}

// UnmarshalText accepts only the spelling emitted by [Name.MarshalText].
// Invalid input returns ErrInvalidName and leaves n unchanged.
func (n *Name) UnmarshalText(text []byte) error {
	return n.setDecoded(decodeASCII(text))
}

func (n *Name) setDecoded(raw string, ok bool) error {
	if n == nil || !ok || !validName(raw) {
		return ErrInvalidName
	}
	*n = Name{raw}
	return nil
}

// UnmarshalText accepts only the spelling emitted by [Path.MarshalText].
// Invalid input returns ErrInvalidPath and leaves p unchanged.
func (p *Path) UnmarshalText(text []byte) error {
	return p.setDecoded(decodeASCII(text))
}

func (p *Path) setDecoded(raw string, ok bool) error {
	if p == nil || !ok || !validPath(raw) {
		return ErrInvalidPath
	}
	*p = Path{raw}
	return nil
}

// UnmarshalJSON decodes a canonical JSON string. JSON null gives
// ErrInvalidName and leaves the receiver unchanged.
func (n *Name) UnmarshalJSON(data []byte) error {
	return n.setDecoded(decodeJSONText(data))
}

// UnmarshalJSON decodes a canonical JSON string. JSON null gives
// ErrInvalidPath and leaves the receiver unchanged.
func (p *Path) UnmarshalJSON(data []byte) error {
	return p.setDecoded(decodeJSONText(data))
}

// A canonical ASCII spelling excludes quotes, backslashes and control
// bytes. Without JSON escapes we can validate and decode the quoted bytes
// directly. Leave JSON escapes and surrounding whitespace to encoding/json.
func decodeJSONText(data []byte) (string, bool) {
	if len(data) >= 2 && data[0] == '"' && data[len(data)-1] == '"' && bytes.IndexByte(data, '\\') < 0 {
		return decodeASCII(data[1 : len(data)-1])
	}
	// A pointer distinguishes JSON null from an empty string.
	var s *string
	if err := json.Unmarshal(data, &s); err != nil || s == nil {
		return "", false
	}
	return decodeASCII(*s)
}

// Require literal separators and exactly one spelling per byte sequence.
// In particular, "/a%2Fb" must never select "/a/b".
func decodeASCII[T string | []byte](text T) (string, bool) {
	// Count complete escapes before reserving the decoded string. Plain
	// JSON strings can be reused, while byte slices need an owned copy.
	size := len(text)
	for i := 0; i < len(text); i++ {
		if text[i] == '%' {
			if len(text)-i < 3 {
				return "", false
			}
			size -= 2
			i += 2
		} else if len(asciiByte(text[i])) != 1 {
			return "", false
		}
	}
	if size == len(text) {
		return string(text), true
	}

	var raw strings.Builder
	if !reserveString(&raw, size) {
		return "", false
	}
	for i := 0; i < len(text); i++ {
		c := text[i]
		if c == '%' {
			hi, lo := upperHexValue(text[i+1]), upperHexValue(text[i+2])
			c = hi<<4 | lo
			if hi > 15 || lo > 15 || len(asciiByte(c)) != 3 {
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
