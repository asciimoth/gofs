package fssupport

// Gobra's overflow pass checks subexpressions outside their short-circuit
// guards. A boolean helper keeps each ghost byte access at a bounded index.
// @ ghost
// @ requires 0 <= i && i < len(s)
// @ decreases
// @ pure func byteIs(s string, i integer, target byte) bool {
// @     return s[i] == target
// @ }

// @ ghost
// @ requires 0 <= n && n <= len(s)
// @ decreases n
// @ pure func nameBytes(s string, n integer) bool {
// @     return n == 0 ? true : !byteIs(s, n-1, 0) && !byteIs(s, n-1, '/') && nameBytes(s, n-1)
// @ }

// @ ghost
// @ decreases
// @ pure func canonicalName(s string) bool {
// @     return len(s) > 0 && s != "." && s != ".." && nameBytes(s, len(s))
// @ }

// @ requires len(s) <= maxPathLen
// @ ensures valid == canonicalName(s)
func ValidName(s string) (valid bool) {
	if len(s) == 0 || s == "." || s == ".." {
		return false
	}
	// @ invariant 0 <= i && i <= len(s)
	// @ invariant nameBytes(s, i) == nameBytes(s, len(s))
	for i := len(s); i > 0; i-- {
		if s[i-1] == 0 || s[i-1] == '/' {
			return false
		}
	}
	return true
}

// canonicalSuffix checks the component starting at start. At a separator,
// the completed name and the remaining components must both be valid.
// @ ghost
// @ requires 0 <= start && start <= i && i <= len(s)
// @ decreases len(s) - i
// @ pure func canonicalSuffix(s string, start integer, i integer) bool {
// @     return i == len(s) ? canonicalName(s[start:i]) :
// @         (byteIs(s, i, '/') ? canonicalName(s[start:i]) && canonicalSuffix(s, i+1, i+1) : canonicalSuffix(s, start, i+1))
// @ }

// @ ghost
// @ decreases
// @ pure func canonicalPath(s string) bool {
// @     return s == "/" || (len(s) > 0 && byteIs(s, 0, '/') && canonicalSuffix(s, 1, 1))
// @ }

// @ requires len(s) <= maxPathLen
// @ ensures valid == canonicalPath(s)
func ValidPath(s string) (valid bool) {
	if s == "/" {
		return true
	}
	if len(s) == 0 {
		return false
	}
	if s[0] != '/' {
		return false
	}
	start := 1
	// @ invariant 1 <= start && start <= i && i <= len(s)
	// @ invariant canonicalSuffix(s, start, i) == canonicalPath(s)
	for i := 1; i < len(s); i++ {
		if s[i] == '/' {
			if !ValidName(s[start:i]) {
				return false
			}
			start = i + 1
		}
	}
	return ValidName(s[start:])
}

// @ ghost
// @ requires 0 <= end && end <= len(s)
// @ ensures -1 <= res && res < end
// @ decreases end
// @ pure func lastByteIndex(s string, end integer, target byte) (res integer) {
// @     return end == 0 ? -1 : (byteIs(s, end-1, target) ? end-1 : lastByteIndex(s, end-1, target))
// @ }

// LastByte returns the last index of target or -1 if s has no such byte.
//
// @ requires len(s) <= maxPathLen
// @ ensures index == lastByteIndex(s, len(s), target)
func LastByte(s string, target byte) (index int) {
	// @ invariant 0 <= i && i <= len(s)
	// @ invariant lastByteIndex(s, i, target) == lastByteIndex(s, len(s), target)
	for i := len(s); i > 0; i-- {
		if s[i-1] == target {
			return i - 1
		}
	}
	return -1
}
