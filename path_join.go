package gofs

import (
	"strings"

	"github.com/asciimoth/gofs/internal/fssupport"
)

// @ requires len(names) <= maxPathLen
// @ requires len(p.value) <= maxPathLen && (forall j int :: { &names[j] } 0 <= j && j < len(names) ==> acc(&names[j], 1/2))
// @ requires forall i int :: 0 <= i && i < len(names) ==> len(names[i].component) <= maxPathLen
// @ ensures (forall j int :: { &names[j] } 0 <= j && j < len(names) ==> acc(&names[j], 1/2))
// @ ensures err != nil ==> result.value == ""
// @ ensures err == nil ==> p.value != "" && result.value == joinSpelling(p.value, names, len(names))
// @ ensures err == nil ==> forall j int :: 0 <= j && j < len(names) ==> names[j].component != ""
// @ ensures len(p.value) > 0 && len(names) == 0 ==> err == nil

// Join appends names in order and preserves their exact bytes. It validates
// the receiver first. With a valid receiver and no names it returns p.
// On failure it returns a zero path and an error matching ErrInvalidPath for
// a zero receiver or an unallocatable result, or ErrInvalidName
// for a zero name on a valid receiver.
func (p Path) Join(names ...Name) (result Path, err error) {
	return p.joinNames(names)
}

// @ requires len(names) <= maxPathLen && len(p.value) <= maxPathLen && acc(names, 1/2)
// @ requires forall i int :: 0 <= i && i < len(names) ==> len(names[i].component) <= maxPathLen
// @ ensures acc(names, 1/2)
// @ ensures err != nil ==> result.value == ""
// @ ensures err == nil ==> p.value != "" && result.value == joinSpelling(p.value, names, len(names))
// @ ensures err == nil ==> forall j int :: 0 <= j && j < len(names) ==> names[j].component != ""
// @ ensures len(p.value) > 0 && len(names) == 0 ==> err == nil
func (p Path) joinNames(names []Name) (result Path, err error) {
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
	// @ invariant 0 <= i && i <= len(names) && acc(names, 1/2)
	// @ invariant (forall j int :: 0 <= j && j < len(names) ==> len(names[j].component) <= maxPathLen)
	// @ invariant forall j int :: i <= j && j < len(names) ==> names[j].component != ""
	// @ invariant size == -1 || size == len(prefix) + joinTailBytes(names, i)
	for i := len(names); i > 0; i-- {
		name := names[i-1]
		if !name.IsValid() {
			return Path{}, invalidName(name.component)
		}
		size = appendedLen(size, len(name.component))
	}
	if size < 0 {
		return Path{}, fssupport.PathTooLong(ErrInvalidPath)
	}

	var path strings.Builder // @ addressable: path
	if !fssupport.ReserveString(&path, size) {
		return Path{}, fssupport.PathTooLong(ErrInvalidPath)
	}
	path.WriteString(prefix)
	// @ invariant 0 <= i && i <= len(names) && acc(names, 1/2)
	// @ invariant forall j int :: 0 <= j && j < len(names) ==> names[j].component != ""
	// @ invariant acc(&path) && path.remaining == joinTailBytes(names, i)
	// @ invariant path.text == (i == 0 ? prefix : joinSpelling(p.value, names, i))
	for i := 0; i < len(names); i++ {
		name := names[i]
		// @ assert path.remaining >= len(name.component) + 1
		path.WriteByte('/')
		path.WriteString(name.component)
	}
	return Path{path.String()}, nil
}
