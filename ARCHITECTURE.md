# Package overview

The root package implements the values and errors milestone of the
[filesystem design](docs/filesystem-abstraction-design.md#implementation-sequence).

- `Name` and `Path` store their bytes in private string fields with distinct
  names so Go rejects direct conversions between the two types. The parsers
  check bytes directly. The zero values are invalid and only `"/"` denotes root.
  Diagnostics use Go string quoting so even invalid UTF-8 round-trips.
  `ASCII()` percent-escapes components for printable ASCII and preserves path
  separators. Typed components support joining and lexical prefix matching.
  Name extension helpers preserve the bytes of the stem and extension.
- `Entry` and `Info` carry metadata by value. Presence flags distinguish an
  unknown field from an observed zero. `CreateSecurity.Validate` checks
  requested access, mode bits and principal syntax. `CreateSecurity.Equal`
  ignores payloads of absent fields.
- `Classify` follows single-cause wrappers and one-child joins to the first
  `OpError` or a bare core code. An enclosing operation owns its reported
  effect, including when its cause joins several failures. Use `errors.Is`
  and `errors.As` to inspect those causes.

## Verification

Gobra checks the byte scanners, the success and zero-on-failure contracts of
both parsers, and the bodies of `MustName`, `MustPath`, `Root`, `String`,
`IsValid`, `IsRoot`, `Base`, `Parent`, `Child`, `HasPrefix`, `Components`,
`RelativeTo`, `SplitExt` and `Ext`, including the shared component splitter.
Proof clients use successful parses to call the corresponding `Must`
constructor, navigate from root and zero paths, and append a parsed name to
root. Other clients recover component spellings relative to root and a
non-root base and edit one component slice while retaining another.

As a negative control, the recipe weakens the name scanner's loop guard in a
temporary copy. It requires exactly one verification failure at the byte access.

The path proofs use Gobra's string model and mathematical integer arithmetic
(`--nooverflow`). With overflow checking enabled, Gobra cannot establish that
string lengths fit in `int`. In Go, `len` returns an `int`. The scanner loops
advance only below that length or decrement a positive index, and the relative
suffix starts at most one byte past a proper prefix. The component splitter
receives a suffix with at least the leading slash removed, so its separator
count plus one fits in `int`. The adapters in
`verification/diagnostics.gobra` assume error construction returns a non-nil
error. The specifications in `verification/components.gobra` model how
`strings.Count` and `strings.IndexByte` count and locate separators. Gobra
checks the splitter's allocation length, string and slice bounds, the order
and bytes of the components, and ownership of its fresh slice. Go tests also
exercise multi-component splits and check the diagnostic sentinel and input.

Gobra checks the byte-length calculation shared by `Child` and `Join` with
machine-integer overflow checking and a model of `math.MaxInt` for each target
width. Both reject an unrepresentable length before constructing the string.
Linux CI also runs the Go tests with `GOARCH=386`. The overflow test reuses
one name enough times to exceed the maximum string length through `Join`.

Gobra checks `CreateSecurity.Validate` against the presence, mode-mask and
principal rules, and `CreateSecurity.Equal` against policies with absent
payloads cleared. These proofs enable machine-integer overflow checking. The
model uses the underlying `uint32` representation of `fs.FileMode` and assumes
the package sentinel remains non-nil and comparable. A proof client checks
that changing absent payloads preserves equality and validity.

Go tests and fuzz targets check the public byte grammar against an independent
component-splitting oracle and exercise creation policies. They also check
byte preservation and validation in `Join`, round trips through `Display` and
`ASCII`, segment escaping against `url.PathEscape`, and classification and
cause matching in `Classify` and `OpError`.
