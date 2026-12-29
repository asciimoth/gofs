package gofs

// OpenOptions specifies access, creation policy and guarantees at selection.
// The zero value opens for reading. Exclusive and an explicit creation policy
// each require Create. Append and Truncate each require Write. Together they
// truncate once at open and append each subsequent write.
type OpenOptions struct {
	Read  bool // Request read access. Implied when Write is false.
	Write bool // Request write access. Set both flags for read/write.

	Create    bool // Create a regular file if the final name is vacant.
	Exclusive bool // Require a vacant name at creation.
	Truncate  bool // Empty an existing regular file on successful open.
	Append    bool // Position each write at the current end of the file.

	// RegularOnly requires a regular file for all stream I/O. When false,
	// backends may still refuse special files. See [FS.Open]
	// for the race when another process substitutes a special file.
	RegularOnly bool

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

// @ decreases
// @ pure
// Readable reports whether the options request read access.
func (o OpenOptions) Readable() bool {
	return o.Read || !o.Write
}

// @ requires ErrInvalidOptions != nil && isComparable(ErrInvalidOptions)
// @ ensures (err == nil) == (validFlags(o) && validSecurity(o.Security))
// @ ensures err != nil ==> err == ErrInvalidOptions

// Validate returns ErrInvalidOptions for invalid flags or a malformed creation
// policy.
func (o OpenOptions) Validate() (err error) {
	if (o.Truncate || o.Append) && !o.Write {
		return ErrInvalidOptions
	}
	if o.Create {
		return o.Security.Validate()
	}
	// Absent fields can have arbitrary payloads. Only their presence
	// and the access policy matter when creation is disabled.
	if o.Exclusive || o.Security.Access != BackendDefault || o.Security.Perm.Set ||
		o.Security.Owner.Set || o.Security.Group.Set {
		return ErrInvalidOptions
	}
	return nil
}
