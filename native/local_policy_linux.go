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

// linuxCreateMode is the mode supplied at insertion, before ACL or umask filtering.
//
// @ requires validSecurity(s)
// @ ensures 0 <= mode && mode <= 0xffffffff
// @ ensures s.Perm.Set ==> mode == s.Perm.Value
// @ ensures !s.Perm.Set ==> mode == (s.Access == OwnerOnly ? 0600 : 0666)
func linuxCreateMode(s gofs.CreateSecurity) (mode gofs.Mode) {
	if s.Perm.Set {
		// @ goFileModeBounds(s.Perm.Value)
		return s.Perm.Value
	}
	if s.Access == gofs.OwnerOnly {
		return 0600
	}
	return 0666
}
