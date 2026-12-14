package gofs

// LinkTarget holds the exact bytes stored in a symbolic link. It is
// comparable and its zero value represents empty text. A backend can
// reject a target it cannot store. Following a link requires separate
// validation of the target as a path expression.
type LinkTarget struct{ raw string }

// @ ensures target.raw == raw

// NewLinkTarget preserves raw bytes without validating or cleaning them.
func NewLinkTarget(raw string) (target LinkTarget) { return LinkTarget{raw: raw} }

// @ ensures raw == t.raw

// String returns the original bytes.
func (t LinkTarget) String() (raw string) { return t.raw }
