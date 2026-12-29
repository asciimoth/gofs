package fssupport

// SameError compares error identities without invoking caller-defined methods.
// A struct error may contain an interface holding an uncomparable value.
// @ decreases
func SameError(a, b error) bool {
	// A cancellation cause can nest arbitrary values in interface fields.
	// Comparing it to a different sentinel type needs no recursive inspection.
	if !SameErrorType(a, b) {
		return false
	}
	return ComparableError(a) && ComparableError(b) && a == b
}
