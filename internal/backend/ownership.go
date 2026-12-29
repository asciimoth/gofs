package backend

import "github.com/asciimoth/gofs"

// @ decreases
// @ ensures valid == ((owner.Set || group.Set) && validPrincipal(owner) && validPrincipal(group))
// @ pure
func ValidOwnership(owner, group gofs.OptionalPrincipal) (valid bool) {
	return (owner.Set || group.Set) && owner.IsValid() && group.IsValid()
}
