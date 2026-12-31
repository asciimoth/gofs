package native

import "github.com/asciimoth/gofs"

// linuxRelative converts a validated path to the operand of a scoped lookup.
// The internal dot denotes the bound directory and never comes from a component.
//
// A zero Path yields an empty operand, which linuxOpenat2 rejects with ErrInvalidPath.
//
// @ ensures len(p.value) == 0 ==> name == ""
// @ ensures p.value == "/" ==> name == "."
// @ ensures len(p.value) > 0 && p.value != "/" ==> name == p.value[1:]
func linuxRelative(p gofs.Path) (name string) {
	if len(p.String()) == 0 {
		return ""
	}
	if p.IsRoot() {
		return "."
	}
	return p.String()[1:]
}
