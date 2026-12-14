package gofs

// @ requires ErrInvalidLink != nil
// @ ensures err == nil ==> len(text) == asciiSuffixLen(t.raw, 0) && len(text) <= maxPathLen
// @ ensures err != nil ==> text == ""

// ASCII escapes bytes as in [Path.ASCII], leaving every slash in place.
func (t LinkTarget) ASCII() (text string, err error) {
	text, ok := boundedASCII(t.raw, maxPathLen)
	if !ok {
		return "", ErrInvalidLink
	}
	return text, nil
}

// @ requires ErrInvalidLink != nil
// @ ensures err == nil ==> len(text) == asciiSuffixLen(t.raw, 0) && acc(text)
// @ ensures err != nil ==> text == nil

// MarshalText returns the canonical ASCII spelling, including for JSON keys.
func (t LinkTarget) MarshalText() (text []byte, err error) {
	return marshalASCII(t.raw, ErrInvalidLink)
}

// @ requires ErrInvalidLink != nil && len(text) <= maxPathLen
// @ preserves acc(text, 1/2) && (t != nil ==> acc(t))
// @ ensures err == nil ==> t != nil && len(t.raw) <= len(text)
// @ ensures err != nil && t != nil ==> *t == old(*t)

// UnmarshalText accepts only the canonical ASCII spelling. Invalid input
// gives ErrInvalidLink and leaves the receiver unchanged.
func (t *LinkTarget) UnmarshalText(text []byte) (err error) {
	return t.setDecoded(decodeASCII(text))
}

// @ requires ErrInvalidLink != nil && len(data) <= maxPathLen
// @ preserves acc(data, 1/2) && (t != nil ==> acc(t))
// @ ensures err == nil ==> t != nil && len(t.raw) <= maxPathLen
// @ ensures err != nil && t != nil ==> *t == old(*t)

// UnmarshalJSON requires a JSON string containing the canonical ASCII spelling.
func (t *LinkTarget) UnmarshalJSON(data []byte) (err error) {
	return t.setDecoded(decodeJSONText(data))
}

// @ requires ErrInvalidLink != nil
// @ preserves t != nil ==> acc(t)
// @ ensures (err == nil) == (t != nil && ok)
// @ ensures err == nil ==> t.raw == raw
// @ ensures err != nil && t != nil ==> *t == old(*t)
func (t *LinkTarget) setDecoded(raw string, ok bool) (err error) {
	if t == nil || !ok {
		return ErrInvalidLink
	}
	*t = NewLinkTarget(raw)
	return nil
}
