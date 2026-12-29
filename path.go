package gofs

import (
	"strings"

	"github.com/asciimoth/gofs/internal/fssupport"
)

// Name is one nonempty virtual path component. It is comparable by its exact
// bytes and may contain invalid UTF-8. Its zero value is invalid.
type Name struct{ component string }

// Path is a canonical absolute virtual path. It is comparable by its exact
// bytes and may contain invalid UTF-8. Its zero value is invalid.
type Path struct{ value string }

// @ requires len(s) <= maxPathLen
// @ ensures (err == nil) == canonicalName(s)
// @ ensures err == nil ==> n.component == s
// @ ensures err != nil ==> n.component == ""

// ParseName accepts any byte string except the empty string, ".", "..", and
// strings containing '/' or NUL. On failure it returns a zero Name and an
// error wrapping ErrInvalidName.
func ParseName(s string) (n Name, err error) {
	if !fssupport.ValidName(s) {
		return Name{}, invalidName(s)
	}
	return Name{s}, nil
}

// @ requires len(s) <= maxPathLen
// @ requires canonicalName(s)
// @ ensures n.component == s

// MustName returns the parsed name. It panics if s is not a valid component.
func MustName(s string) (n Name) {
	n, err := ParseName(s)
	if err != nil {
		panic(err)
	}
	return n
}

// @ requires len(s) <= maxPathLen
// @ ensures (err == nil) == canonicalPath(s)
// @ ensures err == nil ==> p.value == s
// @ ensures err != nil ==> p.value == ""

// ParsePath accepts "/" or slash-prefixed names separated by single slashes.
// It preserves the exact input bytes. On failure it returns a zero Path and
// an error wrapping ErrInvalidPath.
func ParsePath(s string) (p Path, err error) {
	if !fssupport.ValidPath(s) {
		return Path{}, invalidPath(s)
	}
	return Path{s}, nil
}

// @ requires len(s) <= maxPathLen
// @ requires canonicalPath(s)
// @ ensures p.value == s

// MustPath returns the parsed path. It panics if s is not canonical.
func MustPath(s string) (p Path) {
	p, err := ParsePath(s)
	if err != nil {
		panic(err)
	}
	return p
}

// @ ensures p.value == "/"

// Root returns the virtual root.
func Root() (p Path) { return Path{"/"} }

// @ ensures s == n.component

// String returns the original bytes.
func (n Name) String() (s string) { return n.component }

// @ ensures s == p.value

// String returns the original bytes.
func (p Path) String() (s string) { return p.value }

// @ ensures valid == (n.component != "")

// IsValid reports whether n contains a parsed or constructed name.
func (n Name) IsValid() (valid bool) { return n.component != "" }

// @ requires len(p.value) <= maxPathLen
// @ ensures valid == (len(p.value) != 0)

// IsValid reports whether p contains a canonical path, including root.
func (p Path) IsValid() (valid bool) { return len(p.value) != 0 }

// @ ensures root == (p.value == "/")

// IsRoot reports whether p denotes the virtual root.
func (p Path) IsRoot() (root bool) { return p.value == "/" }

// @ requires len(p.value) <= maxPathLen
// @ ensures ok == (p.value != "" && p.value != "/")
// @ ensures !ok ==> n.component == ""
// @ ensures ok ==> n.component == p.value[lastByteIndex(p.value, len(p.value), '/')+1:]

// Base returns the final name. Root and the zero path have no base.
func (p Path) Base() (n Name, ok bool) {
	if p.value == "" || p.IsRoot() {
		return Name{}, false
	}
	i := fssupport.LastByte(p.value, '/')
	return Name{p.value[i+1:]}, true
}

// @ requires len(p.value) <= maxPathLen
// @ ensures p.value == "/" ==> parent == p
// @ ensures p.value != "/" && lastByteIndex(p.value, len(p.value), '/') < 0 ==> parent.value == ""
// @ ensures p.value != "/" && lastByteIndex(p.value, len(p.value), '/') == 0 ==> parent.value == "/"
// @ ensures p.value != "/" && lastByteIndex(p.value, len(p.value), '/') > 0 ==> parent.value == p.value[:lastByteIndex(p.value, len(p.value), '/')]

// Parent drops the last component. Root and the zero path are fixed points.
func (p Path) Parent() (parent Path) {
	if p.IsRoot() {
		return p
	}
	i := fssupport.LastByte(p.value, '/')
	if i < 0 {
		return Path{}
	}
	if i == 0 {
		return Root()
	}
	return Path{p.value[:i]}
}

// @ ensures prefix == (p.value == "/" ? "" : p.value)
func (p Path) joinPrefix() (prefix string) {
	if p.IsRoot() {
		return ""
	}
	return p.value
}

// @ requires len(p.value) <= maxPathLen && len(name.component) <= maxPathLen
// @ ensures err == nil ==> (len(p.value) != 0 && name.component != "" &&
// @     (p.value == "/" ? 0 : len(p.value)) + 1 + len(name.component) <= maxPathLen)
// @ ensures err != nil ==> child.value == ""
// @ ensures len(child.value) <= maxPathLen
// @ ensures err == nil && p.value == "/" ==> child.value == "/" + name.component
// @ ensures err == nil && p.value != "/" ==> child.value == p.value + "/" + name.component

// Child appends one name, preserving its exact bytes. It returns a zero path
// and an error matching ErrInvalidPath for a zero receiver or an unallocatable
// result, or ErrInvalidName for a zero name on a valid receiver.
func (p Path) Child(name Name) (child Path, err error) {
	if !p.IsValid() {
		return Path{}, invalidPath(p.value)
	}
	if !name.IsValid() {
		return Path{}, invalidName(name.component)
	}
	prefix := p.joinPrefix()
	size := appendedLen(len(prefix), len(name.component))
	if size < 0 {
		return Path{}, fssupport.PathTooLong(ErrInvalidPath)
	}
	var path strings.Builder // @ addressable: path
	if !fssupport.ReserveString(&path, size) {
		return Path{}, fssupport.PathTooLong(ErrInvalidPath)
	}
	path.WriteString(prefix)
	path.WriteByte('/')
	path.WriteString(name.component)
	return Path{path.String()}, nil
}

// @ ghost
// @ decreases
// @ pure func componentPrefix(s string, prefix string) bool {
// @     return len(s) != 0 && len(prefix) != 0 && (s == prefix || prefix == "/" ||
// @         (len(prefix) < len(s) && s[:len(prefix)] == prefix && byteIs(s, len(prefix), '/')))
// @ }

// @ requires len(p.value) <= maxPathLen && len(prefix.value) <= maxPathLen
// @ ensures found == componentPrefix(p.value, prefix.value)

// HasPrefix reports whether prefix is p itself or a lexical ancestor.
// Components are compared byte for byte. A zero operand gives false.
func (p Path) HasPrefix(prefix Path) (found bool) {
	if !p.IsValid() || !prefix.IsValid() {
		return false
	}
	if p == prefix || prefix.IsRoot() {
		return true
	}
	n := len(prefix.value)
	if n >= len(p.value) {
		return false
	}
	return p.value[n] == '/' && p.value[:n] == prefix.value
}

// @ requires len(p.value) <= maxPathLen
// @ ensures err != nil ==> names == nil && p.value != "/"
// @ ensures len(p.value) == 0 ==> err != nil
// @ ensures err == nil ==> (names == nil) == (p.value == "/")
// @ ensures names != nil ==> len(names) == separatorCount(p.value[1:], 0) + 1
// @ ensures forall i int :: { &names[i] } 0 <= i && i < len(names) ==> acc(&names[i])
// @ ensures names != nil ==> forall i int :: { &names[i] } 0 <= i && i < len(names) ==>
// @     names[i].component == componentSpellings(p.value[1:])[i]

// Components returns the names in p from root toward the leaf. Each call
// returns an independent slice. Root returns nil, nil. A zero path or an
// unallocatable slice gives a nil slice and an error matching ErrInvalidPath.
func (p Path) Components() (names []Name, err error) {
	if !p.IsValid() {
		return nil, invalidPath(p.value)
	}
	if p.IsRoot() {
		return names, err
	}
	return splitNames(p.value[1:])
}

// splitNames splits a slash-separated list without an initial slash.
//
// @ requires len(s) < maxPathLen
// @ ensures (err != nil) == (names == nil)
// @ ensures err == nil ==> len(names) == separatorCount(s, 0) + 1
// @ ensures forall i int :: { &names[i] } 0 <= i && i < len(names) ==> acc(&names[i])
// @ ensures forall i int :: { &names[i] } 0 <= i && i < len(names) ==> names[i].component == componentSpellings(s)[i]
func splitNames(s string) (names []Name, err error) {
	count := countSeparators(s)
	names, err = allocateNames(count + 1)
	if err != nil {
		return nil, err
	}
	rest := s
	// @ ghost parsed := seq[string]{}
	// @ invariant 0 <= i && i <= count && len(names) == count+1
	// @ invariant len(rest) <= len(s)
	// @ invariant separatorCount(rest, 0) == count-i
	// @ invariant len(parsed) == i && componentSpellings(s) == parsed ++ componentSpellings(rest)
	// @ invariant forall j int :: { &names[j] } 0 <= j && j < len(names) ==> acc(&names[j])
	// @ invariant forall j int :: { &names[j] } 0 <= j && j < i ==> names[j].component == parsed[j]
	for i := 0; i < count; i++ {
		end := firstSeparator(rest)
		names[i] = Name{rest[:end]}
		// @ ghost parsed = parsed ++ seq[string]{rest[:end]}
		rest = rest[end+1:]
	}
	names[count] = Name{rest}
	return names, nil
}

// @ requires len(p.value) <= maxPathLen && len(base.value) <= maxPathLen
// @ ensures ok == componentPrefix(p.value, base.value)
// @ ensures (names == nil) == (!ok || p == base || err != nil)
// @ ensures len(p.value) == 0 || len(base.value) == 0 ==> err != nil
// @ ensures err != nil && len(p.value) != 0 && len(base.value) != 0 ==> ok && p != base
// @ ensures names != nil && base.value == "/" ==> len(names) == separatorCount(p.value[1:], 0) + 1
// @ ensures names != nil && base.value != "/" ==> len(names) == separatorCount(p.value[len(base.value)+1:], 0) + 1
// @ ensures forall i int :: { &names[i] } 0 <= i && i < len(names) ==> acc(&names[i])
// @ ensures names != nil && base.value == "/" ==> forall i int :: { &names[i] } 0 <= i && i < len(names) ==>
// @     names[i].component == componentSpellings(p.value[1:])[i]
// @ ensures names != nil && base.value != "/" ==> forall i int :: { &names[i] } 0 <= i && i < len(names) ==>
// @     names[i].component == componentSpellings(p.value[len(base.value)+1:])[i]

// RelativeTo returns an independent slice of names to append to base to
// obtain p. Equal valid paths yield nil, true, nil. A zero operand yields
// nil, false and an error matching ErrInvalidPath. A prefix mismatch between
// valid paths yields nil, false, nil. If the matched suffix exceeds
// the runtime slice allocation limit, it returns nil, true and an error
// matching ErrInvalidPath.
func (p Path) RelativeTo(base Path) (names []Name, ok bool, err error) {
	if !p.IsValid() || !base.IsValid() {
		return nil, false, invalidPath("")
	}
	if !p.HasPrefix(base) {
		return names, false, err
	}
	if p == base {
		return names, true, err
	}
	if base.IsRoot() {
		names, err = p.Components()
	} else {
		names, err = splitNames(p.value[len(base.value)+1:])
	}
	return names, true, err
}

// @ requires len(n.component) <= maxPathLen
// @ ensures lastByteIndex(n.component, len(n.component), '.') <= 0 ==> stem == n.component && ext == ""
// @ ensures lastByteIndex(n.component, len(n.component), '.') > 0 ==> stem == n.component[:lastByteIndex(n.component, len(n.component), '.')] && ext == n.component[lastByteIndex(n.component, len(n.component), '.'):]

// SplitExt splits the name at its last dot, keeping the dot in ext. A leading
// dot alone does not start an extension, so ".env" has none and ".env.local"
// has ".local". A trailing dot is the extension ".". The zero name returns
// two empty strings. Both results preserve the original bytes.
func (n Name) SplitExt() (stem, ext string) {
	i := fssupport.LastByte(n.component, '.')
	if i <= 0 {
		return n.component, ""
	}
	return n.component[:i], n.component[i:]
}

// @ requires len(n.component) <= maxPathLen
// @ ensures lastByteIndex(n.component, len(n.component), '.') <= 0 ==> ext == ""
// @ ensures lastByteIndex(n.component, len(n.component), '.') > 0 ==> ext == n.component[lastByteIndex(n.component, len(n.component), '.'):]

// Ext returns the extension, including its leading dot. See [Name.SplitExt].
func (n Name) Ext() (ext string) {
	_, ext = n.SplitExt()
	return ext
}

// These strings also initialize the parser sentinels wrapped by fmt.Errorf.
const invalidNameText = "invalid name"
const invalidPathText = "invalid path"

// @ ensures err != nil
func invalidName(s string) (err error) {
	return fssupport.WrapInvalidOperand(ErrInvalidName, fssupport.QuoteDiagnostic(s, len(invalidNameText)+len(fssupport.DiagnosticSeparator)))
}

// @ ensures err != nil
func invalidPath(s string) (err error) {
	return fssupport.WrapInvalidOperand(ErrInvalidPath, fssupport.QuoteDiagnostic(s, len(invalidPathText)+len(fssupport.DiagnosticSeparator)))
}

// @ requires ErrNameTooLong != nil
// @ ensures err == nil ==> result == name
// @ ensures err != nil ==> result == Name{}
// Clone returns an independent copy of the name bytes.
// It returns ErrNameTooLong if allocation fails.
func (name Name) Clone() (result Name, err error) {
	var leaf strings.Builder // @ addressable: leaf
	if !fssupport.ReserveString(&leaf, len(name.component)) {
		return Name{}, ErrNameTooLong
	}
	leaf.WriteString(name.component)
	return Name{component: leaf.String()}, nil
}
