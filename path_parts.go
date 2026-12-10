package gofs

import "strings"

// Join appends names in order and preserves their exact bytes. It validates
// the receiver first. With a valid receiver and no names it returns p.
// On failure it returns a zero path and an error matching ErrInvalidPath for
// a zero receiver or a result too long for a Go string, or ErrInvalidName
// for a zero name on a valid receiver.
func (p Path) Join(names ...Name) (Path, error) {
	if len(names) == 1 {
		return p.Child(names[0])
	}
	if !p.IsValid() {
		return Path{}, invalidPath(p.value)
	}
	if len(names) == 0 {
		return p, nil
	}
	prefix := p.joinPrefix()
	size := len(prefix)
	for _, name := range names {
		if !name.IsValid() {
			return Path{}, invalidName(name.component)
		}
		size = appendedLen(size, len(name.component))
	}
	if size < 0 {
		return Path{}, pathTooLong()
	}

	var path strings.Builder
	path.Grow(size)
	path.WriteString(prefix)
	for _, name := range names {
		path.WriteByte('/')
		path.WriteString(name.component)
	}
	return Path{path.String()}, nil
}

func countSeparators(s string) int { return strings.Count(s, "/") }

func firstSeparator(s string) int { return strings.IndexByte(s, '/') }
