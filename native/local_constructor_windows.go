package native

import "github.com/asciimoth/gofs"

// @ ensures err != nil ==> view == nil
// @ ensures err == nil ==> view != nil && view.viewState()
// @ ensures err == nil ==> root == "" || root == "/" || (len(root) >= 3 && root[1] == ':' && root[2] == 92)
// @ ensures err == nil && root != "" && root != "/" ==> ('A' <= root[0] && root[0] <= 'Z') || ('a' <= root[0] && root[0] <= 'z')

// OpenLocal binds a Windows view. An empty root or "/" captures the
// visible drive table, with protected entries such as /diskC. An explicit
// root must be a canonical drive-qualified directory such as C:\work.
// One trailing backslash is allowed. No component may be a link.
//
// Lookups use literal names relative to live handles. A concurrent rename
// can carry an already selected parent outside the view. Prevent such moves
// if containment at the instant of mutation is required. The writable
// profile targets local NTFS. Other providers must honor the same sharing,
// reparse, creation and storage semantics for the operations used.
func OpenLocal(root string, opts LocalOptions) (view gofs.FS, err error) {
	if root == "" || root == "/" {
		return winVirtualRoot()
	}
	// @ establishWindowsSentinels()
	letter, suffix, err := winHostRoot(root)
	if err != nil {
		return nil, err
	}
	return winExplicitRoot(letter, suffix)
}
