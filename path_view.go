package gofs

import (
	"strings"

	"github.com/asciimoth/gofs/internal/fssupport"
)

// @ ghost
// @ decreases
// @ pure func parentSpelling(p, root string) string {
// @     return p == "/" ? root : (root == "/" ? p : root + p)
// @ }

// @ requires len(p.value) <= maxPathLen && len(subRoot.value) <= maxPathLen
// @ ensures err != nil ==> result.value == ""
// @ ensures err == nil ==> len(p.value) > 0 && len(subRoot.value) > 0
// @ ensures err == nil ==> 0 < len(result.value) && len(result.value) <= maxPathLen
// @ ensures len(p.value) > 0 && len(subRoot.value) > 0 && (p.value == "/" || subRoot.value == "/") ==> err == nil
// @ ensures err == nil ==> result.value == parentSpelling(p.value, subRoot.value)

// InParentView translates p from a subview into its parent. subRoot is the
// path passed to [FS.Sub] in the parent. The subview's root maps to subRoot.
// A zero operand or an unallocatable result gives a zero path and an error
// matching [ErrInvalidPath]. The translation is lexical. See [Path.Translate].
func (p Path) InParentView(subRoot Path) (result Path, err error) {
	if !p.IsValid() || !subRoot.IsValid() {
		return Path{}, invalidPath("")
	}
	if p.IsRoot() {
		return subRoot, nil
	}
	if subRoot.IsRoot() {
		return p, nil
	}

	// The leading slash of p separates the two paths.
	size := appendedLen(len(subRoot.value), len(p.value)-1)
	var path strings.Builder // @ addressable: path
	if size < 0 || !fssupport.ReserveString(&path, size) {
		return Path{}, fssupport.PathTooLong(ErrInvalidPath)
	}
	path.WriteString(subRoot.value)
	path.WriteString(p.value)
	return Path{path.String()}, nil
}

// @ ghost
// @ decreases
// @ pure func subviewSpelling(p, root string) string {
// @     return !componentPrefix(p, root) ? "" :
// @         (p == root ? "/" : (root == "/" ? p : p[len(root):]))
// @ }

// @ requires len(p.value) <= maxPathLen && len(subRoot.value) <= maxPathLen
// @ ensures (err != nil) == (len(p.value) == 0 || len(subRoot.value) == 0)
// @ ensures ok == componentPrefix(p.value, subRoot.value)
// @ ensures result.value == subviewSpelling(p.value, subRoot.value)
// @ ensures ok == (len(result.value) > 0)
// @ ensures len(result.value) <= len(p.value)

// InSubview expresses p as an absolute path in the subview rooted at subRoot.
// It maps subRoot to [Root]. As with [Path.RelativeTo], ok reports whether
// p is at or below subRoot. A path outside gives a zero path, false and nil.
// A zero operand gives a zero path, false and an error matching [ErrInvalidPath].
// The translation is lexical. See [Path.Translate].
func (p Path) InSubview(subRoot Path) (result Path, ok bool, err error) {
	if !p.IsValid() || !subRoot.IsValid() {
		return Path{}, false, invalidPath("")
	}
	if !p.HasPrefix(subRoot) {
		return Path{}, false, nil
	}
	if subRoot.IsRoot() {
		return p, true, nil
	}
	if p == subRoot {
		return Root(), true, nil
	}
	return Path{p.value[len(subRoot.value):]}, true, nil
}

// @ requires len(p.value) <= maxPathLen && len(fromRoot.value) <= maxPathLen && len(toRoot.value) <= maxPathLen
// @ ensures len(p.value) == 0 || len(fromRoot.value) == 0 || len(toRoot.value) == 0 ==> err != nil
// @ ensures err != nil ==> !ok
// @ ensures ok == (len(result.value) > 0)
// @ ensures len(result.value) <= maxPathLen
// @ ensures len(p.value) > 0 && len(fromRoot.value) > 0 && fromRoot == toRoot ==> ok && result == p
// @ ensures len(p.value) > 0 && componentPrefix(toRoot.value, fromRoot.value) ==>
// @     err == nil && result.value == subviewSpelling(p.value, subviewSpelling(toRoot.value, fromRoot.value))
// @ ensures !componentPrefix(toRoot.value, fromRoot.value) && componentPrefix(fromRoot.value, toRoot.value) ==>
// @     (ok == (err == nil)) &&
// @     (ok ==> result.value == parentSpelling(p.value, subviewSpelling(fromRoot.value, toRoot.value)))
// @ ensures len(p.value) > 0 && len(fromRoot.value) > 0 && len(toRoot.value) > 0 &&
// @     !componentPrefix(toRoot.value, fromRoot.value) && !componentPrefix(fromRoot.value, toRoot.value) ==> !ok && err == nil

// Translate converts p from the view rooted at fromRoot to the view rooted
// at toRoot. Both roots must be paths in the same enclosing view. For a
// child opened with parent.Sub(ctx, dir), use dir.InParentView(parentRoot)
// to compute the child's root in that view.
//
// On success, Translate returns the path in the destination, true and nil.
// A path outside the destination gives a zero path, false and nil. A zero
// operand or an unallocatable result gives a zero path, false and an error
// matching [ErrInvalidPath].
//
// Translation compares whole components byte for byte without filesystem
// lookups. It cannot detect aliases or track a bound directory after a move.
func (p Path) Translate(fromRoot, toRoot Path) (result Path, ok bool, err error) {
	if !p.IsValid() {
		return Path{}, false, invalidPath("")
	}

	// If the destination is within the source, strip its relative prefix.
	destination, ok, err := toRoot.InSubview(fromRoot)
	if err != nil {
		return Path{}, false, err
	}
	if ok {
		return p.InSubview(destination)
	}

	// Otherwise the source must be within the destination. Prepend
	// only the part below the destination to avoid building a full path.
	source, ok, err := fromRoot.InSubview(toRoot)
	if !ok {
		return Path{}, false, err
	}
	result, err = p.InParentView(source)
	return result, err == nil, err
}
