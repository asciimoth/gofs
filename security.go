package gofs

// PrincipalID identifies an owner or group within an authority and scheme.
// All three strings must be nonempty for a present principal.
type PrincipalID struct {
	Authority string
	Scheme    string
	ID        string
}

// OptionalPrincipal carries a principal when Set is true.
type OptionalPrincipal struct {
	Set   bool
	Value PrincipalID
}

// OptionalMode carries permission bits when Set is true, including mode 0000.
type OptionalMode struct {
	Set   bool
	Value Mode
}

// @ ensures m.Set && m.Value == mode

// WithMode marks mode as present, including mode 0000.
// To copy permission bits when info.ModeKnown is true, use
// WithMode(info.Mode.Perm()). Creation policies reject type and special bits.
// [CreateSecurity.Validate] checks which bits the policy permits.
func WithMode(mode Mode) (m OptionalMode) {
	return OptionalMode{Set: true, Value: mode}
}

// @ ensures p.Set && p.Value == id

// WithPrincipal marks id as a present owner or group.
// [CreateSecurity.Validate] checks that all three fields are nonempty.
func WithPrincipal(id PrincipalID) (p OptionalPrincipal) {
	return OptionalPrincipal{Set: true, Value: id}
}

// CreateAccess selects the access policy at initial publication of an entry.
type CreateAccess uint8

const (
	// BackendDefault requests the backend's normal creation policy.
	BackendDefault CreateAccess = iota
	// OwnerOnly restricts initial access to the owner.
	OwnerOnly
)

// CreateSecurity requests permissions and ownership at creation. The zero
// value requests backend defaults. Unset fields have no effect. Perm accepts
// only 0777 bits, restricted to 0700 for OwnerOnly.
type CreateSecurity struct {
	Access       CreateAccess
	Perm         OptionalMode
	Owner, Group OptionalPrincipal
}

// @ requires ErrInvalidOptions != nil && isComparable(ErrInvalidOptions)
// @ ensures (err == nil) == validSecurity(s)
// @ ensures err != nil ==> err == ErrInvalidOptions

// Validate reports ErrInvalidOptions for an unknown access policy or a
// malformed present mode or principal.
// A backend checks its ability to apply a valid policy separately.
func (s CreateSecurity) Validate() (err error) {
	if s.Access != BackendDefault && s.Access != OwnerOnly {
		return ErrInvalidOptions
	}
	if s.Perm.Set {
		allowed := Mode(0777)
		if s.Access == OwnerOnly {
			allowed = 0700
		}
		if s.Perm.Value&^allowed != 0 {
			return ErrInvalidOptions
		}
	}
	if !s.Owner.valid() || !s.Group.valid() {
		return ErrInvalidOptions
	}
	return nil
}

// @ decreases
// @ ensures valid == validPrincipal(p)
// @ pure
func (p OptionalPrincipal) valid() (valid bool) {
	return !p.Set || (p.Value.Authority != "" && p.Value.Scheme != "" && p.Value.ID != "")
}

// @ decreases
// @ ensures equal == samePolicy(s, other)
// @ pure

// Equal compares creation policies, ignoring the payload of each absent field.
func (s CreateSecurity) Equal(other CreateSecurity) (equal bool) {
	return s.Access == other.Access &&
		s.Perm.Set == other.Perm.Set && (!s.Perm.Set || s.Perm.Value == other.Perm.Value) &&
		samePrincipal(s.Owner, other.Owner) && samePrincipal(s.Group, other.Group)
}

// @ decreases
// @ pure
func samePrincipal(a, b OptionalPrincipal) bool {
	return a.Set == b.Set && (!a.Set || a.Value == b.Value)
}

// @ decreases
// @ ensures valid == ((owner.Set || group.Set) && validPrincipal(owner) && validPrincipal(group))
// @ pure
func validOwnership(owner, group OptionalPrincipal) (valid bool) {
	return (owner.Set || group.Set) && owner.valid() && group.valid()
}
