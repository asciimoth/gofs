package gofs

// LinkTarget holds the exact bytes stored in a symbolic link. It is
// comparable and its zero value represents empty text. A backend can
// reject a target it cannot store. Following a link requires separate
// validation of the target as a path expression.
type LinkTarget struct{ raw string }

// NewLinkTarget preserves raw bytes without validating or cleaning them.
func NewLinkTarget(raw string) LinkTarget { return LinkTarget{raw: raw} }

// String returns the original bytes.
func (t LinkTarget) String() string { return t.raw }

// ASCII escapes bytes as in [Path.ASCII], leaving every slash in place.
func (t LinkTarget) ASCII() (string, error) {
	text, ok := boundedASCII(t.raw, maxPathLen)
	if !ok {
		return "", ErrInvalidLink
	}
	return text, nil
}

// MarshalText returns the canonical ASCII spelling, including for JSON keys.
func (t LinkTarget) MarshalText() ([]byte, error) {
	return marshalASCII(t.raw, ErrInvalidLink)
}

// UnmarshalText accepts only the canonical ASCII spelling. Invalid input
// gives ErrInvalidLink and leaves the receiver unchanged.
func (t *LinkTarget) UnmarshalText(text []byte) error {
	return t.setDecoded(decodeASCII(text))
}

// UnmarshalJSON requires a JSON string containing the canonical ASCII spelling.
func (t *LinkTarget) UnmarshalJSON(data []byte) error {
	return t.setDecoded(decodeJSONText(data))
}

func (t *LinkTarget) setDecoded(raw string, ok bool) error {
	if t == nil || !ok {
		return ErrInvalidLink
	}
	*t = NewLinkTarget(raw)
	return nil
}
