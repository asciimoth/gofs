package native

import "unicode/utf16"

// Each UTF-8 sequence contributes at most as many UTF-16 units as bytes.
func winLinkUnits(s string) []uint16 { return utf16.Encode([]rune(s)) }
