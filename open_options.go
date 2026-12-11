package gofs

// OpenOptions specifies access, creation policy and guarantees at selection.
// Set Read or Write. Exclusive requires Create. Append and Truncate each
// require Write and are mutually exclusive. An explicit creation policy
// requires Create.
type OpenOptions struct {
	Read, Write bool // Request these stream directions.

	Create    bool // Create a regular file if the final name is vacant.
	Exclusive bool // Require a vacant name at creation.
	Truncate  bool // Empty an existing regular file on successful open.
	Append    bool // Position each write at the current end of the file.

	RegularOnly bool // Require a regular file.

	// Coherent requires a regular file with live cross-handle visibility.
	// Set it on each participating reader and writer. A read begun after a
	// write or truncation completes on another coherent handle to the same
	// file observes the updated bytes and length, subject to intervening
	// changes. A reader at the old EOF can read newly appended bytes.
	Coherent bool

	// Open validates Security before lookup. A valid policy takes effect
	// only when creating a file. Existing files keep their permissions
	// and ownership.
	Security CreateSecurity
}

// @ requires ErrInvalidOptions != nil && isComparable(ErrInvalidOptions)
// @ ensures (err == nil) == (validFlags(o) && validSecurity(o.Security))
// @ ensures err != nil ==> err == ErrInvalidOptions

// Validate returns ErrInvalidOptions for invalid flags or a malformed creation
// policy.
func (o OpenOptions) Validate() (err error) {
	switch {
	case !o.Read && !o.Write,
		o.Exclusive && !o.Create,
		(o.Truncate || o.Append) && !o.Write,
		o.Truncate && o.Append,
		!o.Create && !o.Security.Equal(CreateSecurity{}):
		return ErrInvalidOptions
	}
	return o.Security.Validate()
}
