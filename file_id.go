package gofs

// FileID identifies an object while the issuing handle remains open.
// Both fields are opaque, nonempty strings. For two live handles in the
// same domain, equal IDs mean the same object and unequal IDs mean distinct
// objects. IDs from different domains are incomparable. The zero value
// carries no identity.
type FileID struct {
	Domain, Object string
}
