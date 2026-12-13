package gofs

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"unicode/utf16"
	"unicode/utf8"
)

// MarshalJSON keeps the standard Authority, Scheme and ID string fields.
// It returns an error wrapping [ErrInvalidOptions] if any field contains
// invalid UTF-8. Replacing those bytes could identify another principal.
func (p PrincipalID) MarshalJSON() ([]byte, error) {
	if !utf8.ValidString(p.Authority) || !utf8.ValidString(p.Scheme) || !utf8.ValidString(p.ID) {
		return nil, fmt.Errorf("%w: principal JSON requires UTF-8", ErrInvalidOptions)
	}
	type plain PrincipalID
	return json.Marshal(plain(p))
}

// UnmarshalJSON rejects malformed Unicode with [ErrInvalidOptions]. Omitted
// fields keep their previous values. On failure the whole ID is unchanged.
func (p *PrincipalID) UnmarshalJSON(data []byte) error {
	if p == nil {
		return ErrInvalidOptions
	}
	type plain PrincipalID
	next := plain(*p)
	if err := json.Unmarshal(data, &next); err != nil {
		return err
	}
	if !validPrincipalUnicode(data) {
		return fmt.Errorf("%w: malformed Unicode in principal JSON", ErrInvalidOptions)
	}
	*p = PrincipalID(next)
	return nil
}

// encoding/json has checked the syntax, so each escape is complete. Inspect
// the original bytes because decoding replaces both invalid UTF-8 and lone
// surrogates with U+FFFD, which itself is a valid part of a principal ID.
func validPrincipalUnicode(data []byte) bool {
	if !utf8.Valid(data) {
		return false
	}
	for len(data) > 0 {
		i := bytes.IndexByte(data, '\\')
		if i < 0 {
			break
		}
		data = data[i:]
		if data[1] != 'u' {
			data = data[2:] // Includes an escaped backslash.
			continue
		}
		first, _ := strconv.ParseUint(string(data[2:6]), 16, 16)
		data = data[6:]
		if !utf16.IsSurrogate(rune(first)) {
			continue
		}
		if len(data) < 6 || data[0] != '\\' || data[1] != 'u' {
			return false
		}
		second, _ := strconv.ParseUint(string(data[2:6]), 16, 16)
		if utf16.DecodeRune(rune(first), rune(second)) == utf8.RuneError {
			return false
		}
		data = data[6:]
	}
	return true
}

// MarshalJSON emits a zero mode when the field is absent.
func (m OptionalMode) MarshalJSON() ([]byte, error) {
	if !m.Set {
		m.Value = 0
	}
	type plain OptionalMode
	return json.Marshal(plain(m))
}

// UnmarshalJSON updates Set and Value together only after successful decoding.
// Use [CreateSecurity.Validate] to check the decoded permission bits.
func (m *OptionalMode) UnmarshalJSON(data []byte) error {
	type plain OptionalMode
	return decodeOptional(data, (*plain)(m))
}

// MarshalJSON emits a zero principal when the field is absent.
func (p OptionalPrincipal) MarshalJSON() ([]byte, error) {
	if !p.Set {
		p.Value = PrincipalID{}
	}
	type plain OptionalPrincipal
	return json.Marshal(plain(p))
}

// UnmarshalJSON updates Set and Value together only after successful decoding.
func (p *OptionalPrincipal) UnmarshalJSON(data []byte) error {
	type plain OptionalPrincipal
	return decodeOptional(data, (*plain)(p))
}

// Decode into a copy so a bad field cannot activate a stale payload or
// overwrite a good one. Omitted fields keep their previous values.
func decodeOptional[T any](data []byte, dst *T) error {
	if dst == nil {
		return ErrInvalidOptions
	}
	next := *dst
	if err := json.Unmarshal(data, &next); err != nil {
		return err
	}
	*dst = next
	return nil
}
