package gofs

import "math"

const maxPathLen = math.MaxInt

// appendedLen counts the separator and name. A negative length records an
// overflow so Join can finish validating its remaining names.
//
// @ requires name >= 0
// @ ensures (length == -1) == (prefix < 0 || prefix + 1 + name > maxPathLen)
// @ ensures length != -1 ==> length == prefix + 1 + name
func appendedLen(prefix, name int) (length int) {
	if prefix < 0 || prefix >= maxPathLen-name {
		return -1
	}
	return prefix + 1 + name
}
