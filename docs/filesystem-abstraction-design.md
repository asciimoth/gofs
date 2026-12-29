# Filesystem abstraction for Go

<!-- markdownlint-configure-file
{
  "MD013": { "code_blocks": false, "tables": false },
  "MD024": { "siblings_only": true },
  "MD033": { "allowed_elements": ["details", "summary"] }
}
-->

**Status** — Proposed contract for implementation review. Go declarations
describe the intended API. The [public proof contracts](#public-proof-contracts)
define caller and implementer obligations. The
[implementation plan](#implementation-sequence) gives the delivery order and
acceptance criteria. The [verification plan](#verification-plan) identifies the
first proofs and their assumptions. Each platform support claim requires
evidence for the operation and configuration named. The
[package overview](../ARCHITECTURE.md) describes the current API, the
memory, Linux and Windows backends, and the checks that cover them.

## 1. Design in brief

An `FS` grants access to a directory tree with its own root, `/`. A view opened
at the host directory `/srv/app` sees `/srv/app/config.json` as `/config.json`.
Native, memory, archive and remote backends use the same virtual path syntax.

A **path** names an entry each time a caller looks it up. A **handle** stays
bound to the object selected by a successful open. A **slot** is a name in a
particular directory and can be vacant or occupied. These distinctions determine
what happens if another process renames a directory or replaces a file.

| A caller needs to… | API and guarantee |
| --- | --- |
| Read a particular file or keep working in a particular directory | Pass a canonical absolute `Path` to `FS.Open` or `FS.Sub`. Each returned handle has its own lifetime. Each new path call starts from the receiving root. See the [host assumptions](#scope-of-confinement) and [concurrent rename limits](#subview-lifetime-and-confinement). |
| Use a relative path or follow a link | Pass the helper an explicit working directory and traversal policy. Core lookup and the default helper reject traversal through links. If `/current` points at `/releases/v2`, following `/current/app` requires `FollowSymlinks`. Removing `/current` removes the link itself. |
| Publish a complete file or make a change durable | Request the guarantee on the view or open file that owns it. Strict atomic publication can refuse. A durable manifest also requires a file barrier and a directory barrier. [Publication and durability](#syncing-file-contents-and-directory-entries) |

For example, a service can bind the directory named `/data` with `Sub`, then
open `/manifest` on the child view. If a deployment replaces `/data`, that child
still reads from the original directory. A service that wants the current
deployment makes a fresh lookup of `/data` on the parent.

A failed mutation reports a reason and an effect. Either can be unknown. If a
server confirms a name was occupied, an exclusive creator can try another name
under its collision policy. If the reply goes missing after submission, the name
may already be reserved. The creator has to reconcile that request before trying
again. [Error classification and effects](#classifying-a-returned-error)

**V1 scope.** The proposal includes the memory backend, Linux, macOS and Windows
native profiles, restricted views, fixed mounts and helpers. Each archive format
and remote deployment qualifies separately. The first proposed remote workload
reads an immutable WebDAV export. Release owners can designate a named service
as a v1 requirement. POSIX compatibility, uniform filename comparison,
multi-call transactions and host sandboxing remain outside the core contract.
[Release scope and evidence](#10-v1-release-scope)

| If you are… | Read first | Then check |
| --- | --- | --- |
| Writing a caller | [Paths and names](#paths-and-names) and [helper resolution](#4-helper-resolution) | [Which file-writing helper to use](#choosing-a-file-writing-helper) and [what to do after an error](#handling-a-failed-call) |
| Implementing an FS | [Core interfaces](#core-interfaces), [subview confinement](#subview-lifetime-and-confinement) and [optional dispatch](#dispatch-and-error-precedence) | [Backend profiles](#5-backend-implementations), [mount routing](#6-mounts-and-composite-namespaces) and [conformance](#8-conformance-and-failure-cases) |
| Selecting a guarantee | [Visibility and durability](#7-visibility-durability-and-remote-failures) | [Fallbacks by feature](#fallback-coverage-by-feature) and [partial failures](#interpreting-failure) |
| Planning a release | [V1 release scope](#10-v1-release-scope) and [implementation milestones](#implementation-sequence) | [Public helper index](#public-helper-index) for v1 signatures and separately proposed additions |

### Project structure

| Location relative to the module root | Contents |
| --- | --- |
| `.` (package `gofs`) | Filesystem and handle interfaces (`FS`, `File`, `Dir`), related types such as `Name`, `Path` and `OpError`, optional-operation dispatch, and high-level helpers. The root also contains the in-memory and native implementations and the reusable conformance tools for testing an `FS` implementation. |
| One subpackage per supported network filesystem | Each direct adapter imports `gofs` and exposes its own constructor and protocol options. Proposed directories include `webdav/`, `sftp/` and `p9/` as those adapters qualify for release. |
| `fsarchive/` | The optional read-only archive adapter implements `gofs.FS` for the admitted tar and ZIP profiles. |
| Optional debug and test subpackages | Tracing wrappers, fault injection and protocol-specific test fixtures can use the root interfaces and conformance tools. |

Applications import `gofs` for the public contracts and conformance suite.
The `mem` package provides the in-memory tree, and the `native` package
provides host directory views. Both depend on `gofs`. Build constraints in
`native` select the platform implementation.

### Acquiring the first view

An application creates a memory tree, binds a native directory, restricts an
existing view or composes several views. These signatures give each operation an
entry point in the v1 proposal.

```go
// Package mem
func NewMemory() gofs.FS

// Package native
func OpenLocal(root string, opts LocalOptions) (gofs.FS, error)
func OpenLocalFromFile(dir *os.File, opts LocalOptions) (gofs.FS, error)

// Package gofs
func ReadOnly(ctx context.Context, base FS) (FS, error)

type Mount struct {
    At   Path
    Root FS
}

func NewMountFS(ctx context.Context, base FS, mounts []Mount) (FS, error)
```

| Entry point | What the caller owns on success |
| --- | --- |
| `mem.NewMemory()` | An empty, writable, volatile tree. Each call has its own root and storage. |
| `native.OpenLocal(hostDir, native.LocalOptions{})` | A view of the selected host directory. Pass `""` or `"/"` for the filesystem root, including the [virtual drive tree on Windows](#windows-virtual-root). See [native construction](#native-construction-and-traversal). |
| `native.OpenLocalFromFile(dir, native.LocalOptions{})` | An independent view of the supplied native directory on supporting platforms. The caller retains `dir`. See [binding an open directory](#binding-an-open-directory). |
| `ReadOnly(ctx, base)` | A read-only view of the same directory. Acquire an independent root reference with `base.Sub(ctx, Root())` and apply the [wrapper policy](#wrapping-optional-operations) to every view and handle issued. |
| `NewMountFS(ctx, base, mounts)` | A composite that owns its base and child references. It copies the table at construction. The caller can reuse the input slice and close its original views. See [mount construction](#6-mounts-and-composite-namespaces). |

The two wrapper constructors borrow their inputs and return a nil view on
failure. A nil input view gives `ErrInvalidOptions`. Closing an input after
construction leaves the wrapper usable. Closing the wrapper leaves every
independently owned input usable. For an archive image,
[`fsarchive.Open`](#binding-the-image) also specifies the lifetime of the source
reader.

### Rule for future design changes

Start with a caller and the result it needs. Put traversal, sorting, streaming,
cleanup and retry policy in the helper. If the helper cannot deliver a
guarantee, identify the step that requires backend authority. Exclusive
creation, for example, needs the backend to test and claim a vacant name in one
operation. Put ordinary operations on the view or handle that owns them.
A backend can decline a valid request it cannot perform. Reserve extensions
for specialized guarantees and Go interfaces whose presence guides callers
before they try an operation. Document the use case, refusal behavior and
conformance tests for each new method.

For each new optional feature, add a row to the
[fallback coverage table](#fallback-coverage-by-feature). Name the public
helper, its minimum successful guarantee and the observation that permits a
weaker attempt. If only the backend can enforce the requirement, record why.
Cover both an eligible refusal and a failure that must stop.

## 2. The backend contract

A successful call to `FS`, a returned handle, or an optional operation must
satisfy every guarantee of the operation and its requested options. When the
backend cannot provide a requested guarantee for a valid, authorized operation,
its own refusal is `ErrNotSupported` under the
[error contract](#classifying-a-returned-error). For a mutation, this refusal
leaves the target unchanged by the call. Wrappers and canonical-path dispatch in
`gofs` follow the same contract. Permission denial, invalid input, and
operational failures retain their own errors.

These contracts assume that the underlying system honors the operations
it accepts. A backend validates its own requests, selects primitives with
the required semantics and reports failures. It does not audit the
filesystem for incorrect behavior. See [scope of confinement](#scope-of-confinement).

### Paths and names

```go
type Path struct{ value string }
type Name struct{ component string }
type LinkTarget struct{ raw string }

func ParsePath(s string) (Path, error)
func MustPath(s string) Path // Caller must establish canonical spelling.
func Root() Path

func (p Path) IsValid() bool
func (p Path) String() string  // exact bytes
func (p Path) Display() (string, error) // quoted UTF-8 for diagnostics
func (p Path) ASCII() (string, error)   // printable ASCII with slash separators
func (p Path) IsRoot() bool
func (p Path) Base() (Name, bool)
func (p Path) Parent() Path
func (p Path) Child(name Name) (Path, error)
func (p Path) Join(names ...Name) (Path, error)
func (p Path) Components() ([]Name, error)
func (p Path) HasPrefix(prefix Path) bool
func (p Path) RelativeTo(base Path) ([]Name, bool, error)
func (p Path) InParentView(subRoot Path) (Path, error)
func (p Path) InSubview(subRoot Path) (Path, bool, error)
func (p Path) Translate(fromRoot, toRoot Path) (Path, bool, error)

func ParseName(s string) (Name, error)
func MustName(s string) Name // Caller must establish a valid component.
func (n Name) IsValid() bool
func (n Name) String() string  // exact bytes
func (n Name) Display() (string, error) // quoted UTF-8 for diagnostics
func (n Name) ASCII() (string, error)   // printable ASCII
func (n Name) SplitExt() (stem, ext string)
func (n Name) Ext() string

func (p Path) MarshalText() ([]byte, error)
func (p *Path) UnmarshalText(text []byte) error
func (n Name) MarshalText() ([]byte, error)
func (n *Name) UnmarshalText(text []byte) error
func (p *Path) UnmarshalJSON(data []byte) error
func (n *Name) UnmarshalJSON(data []byte) error

func NewLinkTarget(raw string) LinkTarget
func (t LinkTarget) String() string
func (t LinkTarget) ASCII() (string, error)
func (t LinkTarget) MarshalText() ([]byte, error)
func (t *LinkTarget) UnmarshalText(text []byte) error
func (t *LinkTarget) UnmarshalJSON(data []byte) error
```

A `Name` is one nonempty component. It may contain neither slash nor NUL and
cannot equal `.` or `..`. A `Path` is `/` or one or more valid names separated
by single slashes after an initial slash. Parsing validates the spelling without
cleaning it or consulting a filesystem. On invalid input, `ParsePath` and
`ParseName` return the zero value and an error wrapping `ErrInvalidPath` or
`ErrInvalidName`, respectively. `MustPath` and `MustName` panic with that error.
Each `Must` function requires input accepted by its parser. A caller can
establish this precondition for a canonical literal at its call site. Use the
total parser for external input. For the root, `Base` returns a zero name and
false, and `Parent` returns the root. The zero values of `Path` and `Name` are
invalid. Backends reject a zero `Path` with `ErrInvalidPath`. On a zero `Path`,
`IsRoot()` is false, `Base()` returns a zero name and false, and `Parent()`
returns a zero path. Repeated navigation from an invalid value must never turn
it into a usable root. Use `Root()` explicitly.

| Input to `ParsePath` | Result |
| --- | --- |
| `/`, `/data/report.json` | Valid virtual paths |
| `data/report.json`, `/a//b`, `/a/`, `/a/../b` | `ErrInvalidPath` |
| `C:\work`, `//server/share`, `https://example.org/a` | `ErrInvalidPath` under the same grammar |
| `/a\b`, `/C:/work` | Valid virtual paths. A native backend may reject an unrepresentable component with `ErrInvalidName`. |

Names and paths are byte strings and can contain invalid UTF-8. A slash
separates components, and a colon or backslash has no host-path meaning. Parsing
and Go value equality use the original bytes. Two distinct path values can still
name the same entry on a backend with case-insensitive lookup. Preserve invalid
UTF-8 and distinct Unicode spellings exactly. An adapter that cannot represent a
name losslessly returns `ErrInvalidName`, including during enumeration.
A confirmed backend length limit on a path or component gives
`ErrNameTooLong`. The virtual parser imposes no native length limit.
Substituting a replacement character can turn two different names into one.
[Go strings and bytes](https://go.dev/blog/strings)

`String()` returns the original bytes for lookup, equality, and round trips
through the matching parser. For a log, diagnostic, or text label, use
`Display()`. On success it returns `strconv.Quote(value)`, including the
surrounding quotes. The result is valid UTF-8. It preserves printable Unicode
and escapes invalid bytes, control characters, and backslashes. A name
containing byte `FF` displays as `"\xff"`. The four literal characters
backslash, x, f, f display as
`"\\xff"`. To recover the bytes from display text use `strconv.Unquote` before
parsing. [Go string quoting](https://pkg.go.dev/strconv#Quote)

`ASCII()` encodes each component the same way as `url.PathEscape` and keeps the
path's slash separators. It returns printable ASCII, including when the input
contains control characters or invalid UTF-8. Use `url.PathUnescape` to
recover the original bytes before parsing.

`MarshalText` emits the same bytes as `ASCII` in a caller-owned slice.
[Go JSON](https://pkg.go.dev/encoding/json#Marshal) uses the text methods
for values and map keys. Byte FF encodes as `%FF` and the literal name
`%FF` encodes as `%25FF`. `UnmarshalText` decodes once and checks the
grammar and canonical spelling. Only literal slashes delimit components.
Reject `/a%2Fb`, malformed escapes, unescaped non-ASCII bytes, lowercase
escapes and unnecessary escapes. On failure leave the receiver unchanged
and report `ErrInvalidName` or `ErrInvalidPath` as appropriate. For raw
filesystem bytes use the parsers directly.

On a zero value, `Display` and `ASCII` return an empty string and
`MarshalText` returns nil, each with the corresponding invalid-value error.
If the exact encoding exceeds the target string or allocation limit,
`Display` and `ASCII` return an empty string and `ErrInvalidPath` or `ErrInvalidName`
according to the receiver. `MarshalText` propagates the error with a nil
slice. Each invalid UTF-8 byte expands to four bytes
inside the quotes in `Display()`. Parser errors still return the appropriate
wrapped sentinel when its message and the quoted operand would exceed the
maximum string length. In that case the diagnostic uses a short marker.

A `LinkTarget` holds opaque bytes. `NewLinkTarget` accepts any string,
including empty text (the zero value), without parsing or cleaning.
`String` returns the exact bytes. Storage and traversal impose separate
requirements when [creating](#creating-links-for-use-in-subviews) and
[following](#resolution-order) links. The text codec applies the same
canonical ASCII escaping as `Path` but preserves every slash and dot
component. For example, `.././%FF/` with a literal percent sign encodes
as `.././%25FF/`. Invalid encodings and oversized renderings give
`ErrInvalidLink`. Using a comparable struct allows [Go JSON map
keys](https://pkg.go.dev/encoding/json#Marshal) to use the text codec
even for targets containing invalid UTF-8.

All three values require a JSON string. Decode the JSON string first, then
apply the corresponding canonical text rules. In particular, decoding
`null` into a value returns `ErrInvalidName`, `ErrInvalidPath` or
`ErrInvalidLink` and preserves the previous value. Use a pointer field for
an optional value. [Go JSON decoding](https://pkg.go.dev/encoding/json#Unmarshal)
sets that field to nil on `null`.

The two `IsValid` methods distinguish zero values from successfully parsed or
constructed values.

`SplitExt` and `Ext` inspect the last dot of a name. A leading dot alone
stays in the stem, and an extension includes its dot. For example,
`archive.tar.gz` splits into `archive.tar` and `.gz`, while `.env` has an
empty extension. A trailing dot is the extension `.`. A zero name yields
an empty stem and extension. The stem is a string because it can be `.` or
`..`.

`Child` appends a single name. `Join` appends zero or more names in order.
Both preserve the original bytes. They return a zero path and an error
wrapping `ErrInvalidPath` for a zero receiver or `ErrInvalidName` for a zero
name on a valid receiver. If all operands are valid but the result exceeds
the maximum Go string length or the runtime rejects its reservation, both
return a zero path and an error wrapping `ErrInvalidPath`.

`Components` returns an independent slice in root-to-leaf order. Root returns
`nil, nil`. A zero path returns a nil slice and an error matching
`ErrInvalidPath`. `HasPrefix` checks
lexical ancestry, including equality, using whole components. `RelativeTo`
returns an independent slice of names to pass to `base.Join` to reconstruct
the path. Equal valid paths yield `nil, true, nil`. A zero operand yields
`nil, false` and an error matching `ErrInvalidPath`. A valid prefix
mismatch yields `nil, false, nil`. If the component count requires
more backing storage than the runtime allows in one slice, both methods return
a nil slice and an error matching `ErrInvalidPath`. The match result from
`RelativeTo` is still true in that case. These operations compare byte
spellings without filesystem I/O.

`InSubview` expresses the matched suffix as an absolute path in the
subview. Equality maps to `Root()`. Its inverse, `InParentView`, maps
`Root()` to the path passed to `Sub`. Given two roots in a common view,
`p.Translate(fromRoot, toRoot)` maps the source path into the destination
view. It has the same spelling as applying `InParentView(fromRoot)` and
then `InSubview(toRoot)`, without requiring the intermediate string.
An out-of-view path returns a zero path, false and nil. Zero operands
and unallocatable results give a zero path, false where applicable and an
error matching `ErrInvalidPath`. These lexical conversions cannot track
[moves of bound directories](#subview-lifetime-and-confinement).

### Public proof contracts

A caller should be able to prove that an open followed by a read can neither
dispatch on nil nor slice outside its buffer. Two results make that possible. A
successful open transfers a usable file, and a read returns a bounded byte count
on **every** return, including an error. A caller that gets bytes and EOF
together can safely consume the bytes first.

**Public validation.** A package function or method accepting a required
context, view, file, reader, visitor or replay source as an argument returns
`ErrInvalidOptions` on a nil interface or a nil dynamic value. Apply the same
rule to a mount’s `Root`. Check during argument validation, before calling a
method on that argument or acquiring resources. A genuinely nil
`WalkOptions.OnSkip` selects strict traversal. A typed-nil reporter is invalid.
A nil byte slice has length zero and is a valid I/O buffer. A nil mounts slice
means no child mounts. Direct invocation through an interface receiver requires
the caller to have a usable receiver value. A previously closed, real handle is
a valid receiver for operations that specify `ErrClosed`.
[Go FAQ on typed nil](https://go.dev/doc/faq#nil_error)

Keep dynamic-nil inspection at the Go boundary. One implementation checks
interface nil first and uses reflection only on a kind for which `IsNil` is
defined. Test pointer-backed and value-backed implementations there. Inside the
verified code, the success branch has a predicate for a usable dynamic value. A
caller supplying executable behavior also owes the method contract for that
behavior. Nil checks cannot establish that an external reader, context, visitor
or error implementation behaves correctly.
[Go reflection](https://pkg.go.dev/reflect#Value.IsNil)

| Operation | What the caller provides | What the implementation owes |
| --- | --- | --- |
| `ParsePath`, `ParseName`, `MustPath`, `MustName`, `Base`, `Parent` | The parsers accept every Go byte string. `MustPath` and `MustName` require input accepted by the corresponding parser. Navigation accepts the zero value. | Success preserves the exact bytes, including invalid UTF-8. Invalid input returns the parser’s documented error. Root and zero navigation have the distinct results specified above. |
| `InParentView`, `InSubview`, `Translate` | Supply roots in a common enclosing view for a meaningful translation. Zero operands are permitted inputs. | Preserve component bytes. Reject zero operands and unallocatable results with `ErrInvalidPath`. Distinguish a path outside the destination from a match at its root. |
| `MarshalText`, `UnmarshalText`, `UnmarshalJSON` | Unmarshaling borrows the text and requires exclusive access to the destination. | Return independent bytes on successful encoding. Decode exactly the canonical spelling and retain no input slice. Failure preserves the destination. |
| `Open`, `Sub`, `OpenDir`, constructors | Borrow the input view or source under its method contract. Invalid path values and flag combinations are inputs the implementation must handle. | Success transfers one usable, independently closable object of the promised kind and rights. Failure transfers none and returns a genuine nil interface. Account for earlier effects and cleanup. `mem.NewMemory` always supplies a live, fresh root. |
| `File.Read(p)`, `ReadAt(file,p,off)` | Exclusive access to the elements of `p` during the call. Nil and empty slices qualify. Honor the handle’s concurrency rules. | Give back access to every element, even on error. Always return `0 <= n && n <= len(p)`. Only `p[:n]` is payload. A stream reader may use the rest of the buffer as scratch. Never retain the slice. |
| `File.Write(p)`, `WriteAt(file,p,off)` | Read access to every element of `p` for the call. An alias may read those bytes concurrently if the handle’s own concurrency rules allow the operations. | Give back the borrow, preserve all input bytes and retain no slice. Return a bounded count on every exit and a non-nil error on a short write. Buffered implementations copy any data needed later. |
| `Dir.ReadDir(ctx,n)` | Serial use of the cursor. Any integer is admissible. | For positive limits, success transfers 1 through `n` entries and errors return none. Otherwise collect the remainder, return a non-nil slice on success and return any completed prefix on failure. Preserve the next position across cancellation whenever possible. Returned entries survive later reads and close. |
| `Walk`, `WriteAtomic`, `WriteStreamPreferAtomic` | A visitor or source satisfying its method contract. For replay, successful opens of this source agree on the byte sequence. | Restore the caller’s permission to use its visitor/source on each exit. Release internal locks before external calls. Strict atomic write borrows its reader. The replay helper owns and closes each stream it acquires, including on early refusal. |
| `ReadOnly`, `NewMountFS`, `NewView` | Read access to the input values and mount-table elements during construction. An input view can occur more than once. | Owning constructors acquire independent references and unwind partial acquisition. `NewView` stores a borrowed view and never takes its close responsibility. A successful mount constructor retains a private table. |
| Single-writer and private-cursor helpers | Actual authority over the names, aliases and bytes, or exclusive use of the cursor, for the interval each helper specifies. | Use the authority only for that interval. A path check cannot manufacture it. A proof for the memory backend can model this authority explicitly. An application sharing a native tree must establish it externally. |

`File` spells out the three standard method signatures so permission contracts
can attach to each declaration. It still satisfies `io.Reader`, `io.Writer` and
`io.Closer`. The byte-count and return-of-permissions clauses apply
independently of success. In particular, a reader may return both data and an
error. [Go reader and writer contracts](https://pkg.go.dev/io#Reader)

The implementation checks these Gobra contracts on `ParsePath` and
`MustPath`. The ghost predicate `canonicalPath(s)` expresses the byte grammar
in [Paths and names](#paths-and-names) independently of the parser.
`ParseName` and `MustName` use the corresponding predicate for a single
component. Go tests check the wrapped sentinel and quoted input on the error
and panic branches.

```gobra
ensures (err == nil) == canonicalPath(s)
ensures err == nil ==> p.value == s
ensures err != nil ==> p.value == ""
func ParsePath(s string) (p Path, err error)

requires canonicalPath(s)
ensures p.value == s
func MustPath(s string) (p Path)
```

For a Gobra implementation, give each interface an abstract predicate for the
state a call borrows. A ghost predicate exists only during verification. Here is
the write portion of the file interface in Gobra notation, showing a read-only
borrow of the buffer and a serial use of the handle. The real interface also
needs handle state, rights and the applicable error/effect postconditions. This
fragment is a specification sketch.

```gobra
type fileWriter interface {
    pred state()
    requires state() && q > 0 && q <= 1
    requires forall i int :: 0 <= i && i < len(p) ==> acc(&p[i], q)
    ensures  state()
    ensures  forall i int :: 0 <= i && i < len(p) ==> acc(&p[i], q)
    ensures  forall i int :: 0 <= i && i < len(p) ==> p[i] == old(p[i])
    ensures  0 <= n && n <= len(p)
    ensures  n < len(p) ==> err != nil
    Write(p []byte, ghost q perm) (n int, err error)
}
```

The caller chooses a positive permission fraction `q`. A writer can run with
less than full permission. A read into the buffer requires full permission. For
`FS.Open`, the corresponding success postcondition gives the caller a fresh
file-close obligation and a usable receiver predicate. The failure postcondition
gives neither. Keep a closed-handle state so the proof can exercise calls after
close. Use a shareable invariant and short-lived operation references for
concurrent `FS` methods. Giving one caller exclusive ownership of the entire
tree would exclude concurrent calls promised by this API. For a visitor that
also implements the skip reporter, use the same receiver state sequentially at
both dispatch sites.
[Gobra interface implementation proofs and quantified permissions](https://github.com/viperproject/gobra/blob/master/docs/tutorial.md)

### Core interfaces

```go
type FS interface {
    Open(ctx context.Context, path Path, opts OpenOptions) (File, error)
    Lstat(ctx context.Context, path Path) (Info, error)
    OpenDir(ctx context.Context, path Path) (Dir, error)
    Mkdir(ctx context.Context, path Path, security CreateSecurity) error
    Remove(ctx context.Context, path Path) error
    Rename(ctx context.Context, oldPath, newPath Path, opts RenameOptions) error
    Readlink(ctx context.Context, path Path) (LinkTarget, error)
    CreateSymlink(ctx context.Context, path Path, target LinkTarget, opts SymlinkOptions) error
    Chmod(ctx context.Context, path Path, mode Mode) error
    Chown(ctx context.Context, path Path, owner, group OptionalPrincipal) error
    SetModTime(ctx context.Context, path Path, modTime time.Time) error
    Sub(ctx context.Context, path Path) (FS, error)
    Close() error
}

type Dir interface {
    ReadDir(ctx context.Context, maxEntries int) ([]Entry, error)
    Close() error
}

type File interface {
    Read(p []byte) (n int, err error)
    Write(p []byte) (n int, err error)
    Size(ctx context.Context) (int64, error)
    Truncate(ctx context.Context, size int64) error
    Close() error
}

type OpenOptions struct {
    Read, Write, Create, Exclusive, Truncate, Append bool
    RegularOnly bool        // Require a regular file on this open.
    Coherent    bool        // Require live cross-handle visibility on a regular file.
    Security CreateSecurity // An explicit creation policy requires Create.
}

type SymlinkOptions struct {
    Security  CreateSecurity
    Directory bool // Request a directory link on backends that distinguish link kinds.
}

type RenameOptions struct {
    Replace bool // Require vacancy for a different path unless set.
}

type Entry struct {
    Name Name
    Info Info
}

type Info struct {
    Kind         Kind
    Size         int64
    SizeKnown    bool
    ModTime      time.Time
    ModTimeKnown bool
    Mode         Mode // When known, includes type bits and reported permission bits.
    ModeKnown    bool
    Owner, Group OptionalPrincipal // Each field has its own presence bit.
    MountProtected bool // Configured mount point or protected ancestor.
}

type Kind uint8

const (
    KindUnknown Kind = iota
    KindFile
    KindDirectory
    KindSymlink
    KindOther
)

func (i Info) IsRegular() bool { return i.Kind == KindFile }
func (i Info) IsDir() bool     { return i.Kind == KindDirectory }
func (i Info) IsSymlink() bool { return i.Kind == KindSymlink }
```

`Info{}.Kind` is `KindUnknown`. A failed `Lstat` returns zero metadata.
Successful lookups and directory entries always identify a concrete kind.
Use `KindOther` for a known entry outside the three named types, such as a
FIFO. Check the error or presence result before interpreting metadata.
The three type checks use only `Kind`. They all return false for zero
metadata and for `KindOther`. A zero `Mode` passes `Mode.IsRegular()`
even when `ModeKnown` is false.

`SizeKnown` records whether the backend supplied a size. A generated
file such as Linux `/proc/version` can report zero and still produce data.
Even a regular file with an accurate size can change after observation.
Read through EOF for complete contents. Never use `Info.Size` alone to
skip a read, decide that copying is complete or enforce a byte limit.
`File.Size` has a separate exact length contract.

**Acquisition and ownership.** `Open`, `OpenDir`, `Sub` and constructors that
return an error transfer a usable, independently owned object on success. On
error they return a nil interface, release their local references and report any
failure to clean up acquired resources. A typed nil in a Go interface is an
invalid result. A caller receiving an error has nothing to close. If an open
created a file before handle setup failed, the error must account for the
creation. See [failure effects](#choosing-a-code-and-effect).

Every backend implements all the methods above. Call them directly, even
when support depends on the backend, path or open mode. For example,
`view.Mkdir(ctx, path, security)` can succeed on a Windows view whose
`Remove` returns `ErrNotSupported`. A read-only view denies both mutations
with `ErrPermission`. Valid calls on a closed receiver give `ErrClosed`.
The [error precedence rules](#dispatch-and-error-precedence) apply to
each method. Callers need no type assertion or package dispatcher for
ordinary operations.

Quoted paths in backend examples stand for parsed `Path` values. Every core path
operand uses the no-follow rule, including both operands of a rename. In the
parent path, a symlink gives `ErrSymlink`, a missing component gives
`ErrNotExist`, and any other non-directory gives `ErrNotDir`.

At the final component, behavior depends on the operation. A **slot** is a name
in an existing directory, whether vacant or occupied.

| Backend call | Existing final symlink | Missing final entry under a valid parent |
| --- | --- | --- |
| `Open` for an existing file | `ErrSymlink` | `ErrNotExist` |
| `Open` with `Create` | `ErrSymlink`, or `ErrExist` with `Exclusive` | Create the file |
| `Lstat` | Return `KindSymlink` | `ErrNotExist` |
| `OpenDir`, `Sub` | `ErrSymlink` | `ErrNotExist` |
| `Mkdir` | `ErrExist` | Create one directory |
| `Remove` | Remove the link entry | `ErrNotExist` |
| `Readlink` | Return the stored target bytes | `ErrNotExist` |
| `CreateSymlink` | `ErrExist` | Create the link |
| `Chmod`, `Chown`, `SetModTime` | Update the link itself or give `ErrNotSupported` | `ErrNotExist` |
| `Rename` | Move a source link as an entry. At the destination apply `Replace`. | Missing source gives `ErrNotExist`. A missing destination is a valid slot. |

`Remove` removes one entry and returns `ErrNotEmpty` for a nonempty directory.
The root is an occupied directory with no parent slot. For valid, authorized
requests on a live view, apply these root rules.

| Operand at the bound root | Result |
| --- | --- |
| `Lstat`, `OpenDir`, `Sub` | Describe the bound directory, open an independent cursor, or acquire an independently closable view of the same directory, subject to the access the operation requires. |
| Stream `Open` | `ErrExist` for exclusive create. All other valid, authorized stream opens give `ErrIsDir`. |
| `Mkdir`, `CreateSymlink` | `ErrExist`. The root is already occupied. |
| `Readlink`, `WriteAtomic` | `ErrNotSymlink` for reading link text. `ErrIsDir` for publishing file contents. The atomic writer consumes no input for this root refusal. |
| `Remove`, either operand of `Rename` or `RenameAtomic` | `ErrPermission`. The root has no movable or removable parent slot. |

Core methods enforce these rules directly. For an absent `WriteAtomic` or
`RenameAtomic` extension, the dispatcher applies the root refusal after a
successful root probe.

### Creation permissions and ownership

The credentials and restrictions of the receiving view authorize each operation.
A requested owner identifies who should own a new entry. Only a caller with
sufficient authority can assign it. A file handle retains the access granted at
open, subject to the view’s documented policy on revocation.

```go
type Mode = iofs.FileMode // iofs is the standard library package io/fs.

type PrincipalID struct {
    Authority string // Identity domain shared by backends that recognize the same IDs.
    Scheme    string // Examples include "unix-uid", "unix-gid", and "windows-sid".
    ID        string // Decimal UID/GID, SID string, or service-defined identifier.
}

type CreateAccess uint8

const (
    BackendDefault CreateAccess = iota
    OwnerOnly
)

type OptionalMode struct {
    Set   bool
    Value Mode
}

type OptionalPrincipal struct {
    Set   bool
    Value PrincipalID
}

type CreateSecurity struct {
    Access       CreateAccess
    Perm         OptionalMode
    Owner, Group OptionalPrincipal
}

func WithMode(mode Mode) OptionalMode
func WithPrincipal(id PrincipalID) OptionalPrincipal
func (p PrincipalID) MarshalJSON() ([]byte, error)
func (p *PrincipalID) UnmarshalJSON(data []byte) error
func (m OptionalMode) MarshalJSON() ([]byte, error)
func (m *OptionalMode) UnmarshalJSON(data []byte) error
func (p OptionalPrincipal) MarshalJSON() ([]byte, error)
func (p *OptionalPrincipal) UnmarshalJSON(data []byte) error
func (s CreateSecurity) Validate() error
func (s CreateSecurity) Equal(other CreateSecurity) bool
```

The zero value requests the destination backend’s normal creation policy.
Throughout the API, `Set == false` means absent and the payload is ignored,
including during validation and semantic equality. Producers return a zero
payload for absent fields. An explicit policy means a non-default access setting
or any present field. `OptionalMode{Set: true, Value: 0}` requests mode `0000`.
Copying a policy or a returned principal copies the values used by the
operation. A supplied `Perm` accepts the low nine permission bits, including an
explicit `0000`. Bits outside `0777`, an unknown `Access`, or a principal ID
with an empty authority, scheme, or ID give `ErrInvalidOptions`. Compare the
full principal triple. IDs from another authority require an explicit mapping by
the caller.

A `PrincipalID` can contain arbitrary bytes in memory. Its JSON object
keeps the standard `Authority`, `Scheme` and `ID` string fields. Marshaling
fails with an error wrapping `ErrInvalidOptions` if any field contains
invalid UTF-8, including when nested in metadata or a policy. Replacement
characters could change the principal. This encoding check leaves the
creation policy's validation rules unchanged.

The decoder rejects invalid UTF-8 and unpaired Unicode surrogates
in principal strings with an error matching `ErrInvalidOptions`. A valid
surrogate pair and an explicitly encoded U+FFFD are accepted. Decode into a
temporary value and update the destination only on success. Keep the existing
JSON field names and Go's update rules for omitted fields. Decoding an
`OptionalMode` or `OptionalPrincipal` updates `Set` and `Value` together
only on success. Mode bit validation remains part of `CreateSecurity.Validate`.

The serializers for `OptionalMode` and `OptionalPrincipal` retain
the `Set` and `Value` fields. With `Set: false`, emit the zero value of the
payload type, ignoring the stored payload even if it contains invalid
UTF-8. A present mode `0000` still emits `Set: true`. A present principal
uses the principal codec and its UTF-8 checks.

Use `CreateSecurity{Perm: WithMode(0400)}` to request owner read access.
`WithMode(0)` explicitly sets mode `0000`. `WithPrincipal(id)` marks an owner
or group as present. These constructors set `Set: true` and copy the
supplied value. A literal `OptionalMode{Value: 0400}` leaves `Set` false
and requests no mode. The same rule applies to principal literals.

To copy the ordinary permission bits, first check `info.ModeKnown`, then
use `WithMode(info.Mode.Perm())`. The full mode of a directory includes
type bits. Passing it directly fails validation. An unknown mode must
remain absent unless the caller chooses an explicit policy.

`CreateSecurity.Validate` checks the syntax of the request, including the
`OwnerOnly` permission mask. `CreateSecurity.Equal` compares access and present
fields, skipping an absent field's payload. Backends separately check whether
they can apply a valid request.

`OwnerOnly` takes effect when the new entry first becomes accessible. For a
file, only its owner may read, write, or execute its contents under ordinary
access checks. For a directory, only its owner may list entries or add files and
subdirectories. The directory grants other principals no right to remove or
rename its children. Native privileges and rights granted independently on a
child or on an entry’s parent still apply.

A lookup by a known child name is subject to the backend’s traversal rules and
the child’s own access policy. Request `OwnerOnly` for each file or subdirectory
that needs protection when creating it. For example, to keep `/keys/session`
private, pass `OwnerOnly` both to `Mkdir("/keys", …)` and to the exclusive
create of `session`.

With `OwnerOnly`, a supplied `Perm` may request only owner bits. Group or other
bits give `ErrInvalidOptions`. Without an explicit mode, use owner read/write
for files and owner read/write/traverse for directories, subject to tighter
backend policy.

| Operation | Security contract |
| --- | --- |
| `Open(Create)`, `Mkdir`, `CreateSymlink` | Apply creation settings before exposing the new entry. On a symlink the settings concern the link itself. An existing file opened without exclusive creation keeps its security metadata. To require a new private file, combine `OwnerOnly`, `Create`, and `Exclusive`. An explicit `OpenOptions.Security` policy without `Create` gives `ErrInvalidOptions`. |
| `Lstat`, `OpenDir` / `ReadDir` | Report mode, owner, and group independently when available to the caller. A known mode of zero differs from an unknown mode. Returned principal values are caller-owned snapshots. `Mode.Perm()` reports permission bits. Use the actual operation to determine whether the view can access the entry. |
| `Open` existing, handle I/O, `Sub`, `Remove`, `Rename` | Use the authority of the view or opened handle. For namespace changes the backend checks applicable parent and entry rights on each operand. A rename moves the source entry with its security metadata. |
| `WriteAtomic` | At a vacant slot apply creation settings. At an occupied file preserve the destination’s ownership and access restrictions at publication. See [atomic replacement](#publishing-an-atomic-write). |

A caller that holds the keys directory can reserve an empty session file
directly in it. Once exclusive open succeeds, the reservation has taken effect.
A close error must carry that fact back to the caller.

```go
func reserveSession(ctx context.Context, keys gofs.FS) error {
    path := gofs.MustPath("/session")
    f, err := keys.Open(ctx, path, gofs.OpenOptions{
        Write: true, Create: true, Exclusive: true,
        Security: gofs.CreateSecurity{Access: gofs.OwnerOnly},
    })
    if err != nil {
        return err
    }
    if err := f.Close(); err != nil {
        return &gofs.OpError{
            Op: "reserveSession", Path: path, Stage: "close after reservation",
            Effect: gofs.EffectApplied, Err: err,
        }
    }
    return nil
}
```

Validate creation options before opening or mutating the entry. On a
nonexclusive open of an existing file, valid creation settings have no effect.
All explicit creation settings apply together when creating an entry. Helpers,
dispatch functions and backends share the `gofs` validation rules for option
combinations, mode bits and principal syntax. Each backend checks its ability
and authority to apply the validated settings at creation. For each newly
created entry, a backend that cannot represent the principal, implement the
requested mode semantics, or enforce the policy at creation returns
`ErrNotSupported` before creating the entry. A supported operation denied by the
view’s policy or credentials gives `ErrPermission`. Helpers that create multiple
entries apply these rules to each one.

### Directory enumeration

Use `FS.OpenDir` when a caller wants to scan entries, stop after a match, or
process a large directory. It opens an existing directory under the core
no-follow rule and returns `ErrNotDir` for a regular file. The caller owns the
resulting `Dir` and closes it on every exit, including early termination. Each
open has its own position and lifetime. Closing the originating view leaves an
already-open directory handle usable under its original rights.

| Call or condition | Contract |
| --- | --- |
| `dir.ReadDir(ctx, n)`, with `n > 0` | Return 1 through `n` immediate children with nil error, or zero entries with an error. A short batch can be followed by more entries. Returned entries remain valid after the next call and after close. |
| End of directory | With a positive limit return zero entries and exact `io.EOF`. With a nonpositive limit return a non-nil empty slice and nil error. This applies to empty directories and repeated reads after exhaustion. |
| `dir.ReadDir(ctx, n)`, with `n <= 0` | Collect every remaining child in cursor order. Clean exhaustion returns nil error. A failure returns the completed prefix and the error together. Like [Go’s directory cursor](https://pkg.go.dev/io/fs#ReadDirFile), this can use memory proportional to the remaining listing. |
| Cancellation or deadline expiry | Before progress return the context error without advancing. With progress, return the completed entries. For a positive limit this is a short success. When collecting the remainder report the cancellation alongside the entries. Resume with a fresh context at the next undelivered entry whenever possible. |
| Backend failure or lost position | Report a terminal error alongside the collected prefix, or on the next read after a successful positive-size batch. With no completed entries return the error immediately. Further valid reads repeat the error until close. |
| Early exit or close | The caller closes once to release descriptors, response bodies, or buffered pages. Report close errors. Valid reads after close return `ErrClosed`, including after prior EOF or a latched failure. A caller serializes reads and close on the same handle. |

Cancellation applies to one read. Keep unprocessed names, records or a
recoverable page position on the same cursor. A successful short batch
consumes only the entries it delivers. A cancellation error matches
`ctx.Err()` and preserves any custom cause. Both memory and Linux allow
resumption after cancellation, including with a different batch limit.

Cancellation is terminal only if the backend cannot safely recover the next
position. For example, a server might advance a directory cursor and lose the
reply. Document such cases. Repeat the error on the next valid read even with
a fresh context. Never silently skip a batch or restart the listing by path.
EOF and previously reported terminal errors take precedence over a new
cancellation.

Core enumeration has **no ordering guarantee**. For an unchanged directory, a
scan to EOF returns each immediate child exactly once and omits `.` and `..`.
Each entry describes the child itself, including a final symlink. A false
`SizeKnown` or `ModTimeKnown` means that value is unavailable. During concurrent
changes a scan may miss, repeat, or observe newly created entries. It provides
no cross-batch snapshot.

A shared cursor can buffer unused native or remote entries, enforce batch
limits, remember terminal errors and release the backing cursor on close. For a
reproducible listing, `gofs.ReadDir` drains and closes the handle, then sorts by
original name bytes in ascending Go string order. On cancellation or read
failure return the collected entries in sorted order with the error. A close
failure alone returns the full sorted listing with the cleanup error. Preserve
both causes if both steps fail. An acquisition failure returns a nil slice.
Both this helper and a nonpositive cursor read return a non-nil slice
on empty success. It encodes as `[]` in JSON.
Treat results with an error as incomplete for decisions such as recursive
deletion. Raw scans from the in-memory implementation also guarantee this
order. [Directory API precedents](#directory-api-precedents)

### Opening, writing, and closing

Callers that can accept an alternative opening or writing procedure can use the
[portable helpers](#copying-opening-and-overwriting-regular-files) or the
[single-writer operations](#operations-with-a-single-writer).

- Default to reading when `Write` is false. `OpenOptions{}` reads an existing
  file. `Create` alone can create a file and returns a read-only handle.
  `Write` alone grants write-only access. Set both flags for read/write.
  `Exclusive` requires `Create`.
  `Truncate` and `Append` each require `Write`. Together they empty an existing
  file once at open and place each later write at the then-current end,
  including after writes through other handles. This gives no exclusivity
  between opening and writing. A backend unable to combine these guarantees
  returns `ErrNotSupported` before creation or truncation. Later
  `File.Truncate` calls have their own support check.
  Invalid combinations return `ErrInvalidOptions`.
- `Create` can create only the final file. With `Exclusive`, the check and
  creation are indivisible and reserve the slot before `Open` returns, even when
  subsequent writes are buffered until close. Any occupied slot, including a
  dangling link, gives `ErrExist`. A backend that cannot reserve the name
  atomically returns `ErrNotSupported`.
- Opening a directory as a stream gives `ErrIsDir`, except that exclusive
  creation reports the occupied slot as `ErrExist`. Truncation applies to
  regular files. In append mode each write appends at the end. All handle
  methods must preserve that mode. A read-only view rejects `Write` or `Create`
  at open time with `ErrPermission`, including `Read + Create`.
- Clearing `RegularOnly` permits a backend to offer special-file streams.
  Memory and Linux accept only regular files. With `RegularOnly`, check
  the kind of the object actually selected by the open. A directory gives
  `ErrIsDir` and a special file gives `ErrNotSupported`,
  subject to the occupied-slot rule for exclusive creation. A prior `Lstat` can
  see a different object and cannot implement this flag alone. The same
  kind check applies to `Truncate` and `Coherent`. A backend unable to verify
  the selected object returns `ErrNotSupported` before creation or truncation.
  A [native open](#native-regular-file-opens) can briefly acquire a special
  file substituted by another actor. The backend must never return it or use
  it for reads, writes or truncation.
- Each regular-file open starts its own cursor at byte zero. With
  `Read + Write + Append`, an immediate read starts at the beginning, and
  each write goes to the current end regardless of earlier reads or seeks.
  Sequential reads and writes share one cursor. After a successful nonempty
  append it points just past the appended bytes. On an unchanged file the
  next read with a nonempty buffer gives `io.EOF`. If another coherent
  handle then appends, a coherent reader can read the new bytes from
  that position. Use a second open to keep an independent read position.
  Opening for writing without truncation and closing without writing or
  resizing preserves the existing contents.
- Truncating a file changes its length and preserves the offsets of
  other handles. On memory and Linux, if a non-append writer has advanced
  to offset three when another handle truncates the file to zero, the
  first writer's next write still starts at offset three. The gap reads
  as three zero bytes. An append write starts at the current end.
- With `Coherent`, require a regular file and the
  [cross-handle visibility contract](#cross-handle-visibility) for the handle's
  lifetime. Combine it with any valid access direction, including append. Apply
  the regular-file checks and error precedence of `RegularOnly`. If the backend
  cannot grant coherence, refuse the open with `ErrNotSupported` before creating
  or truncating anything.
- Check the error from `File.Close`, even after every `Write` succeeds. A remote
  writer may commit on close. A lost acknowledgement can leave the caller
  uncertain whether the write committed.

A successful `Open` grants every requested access direction on the same `File`
interface. A write request against a read-only target or view fails at open with
`ErrPermission`.

| Granted mode | `Read` while open | `Write` while open | Positioned I/O interfaces |
| --- | --- | --- | --- |
| Read only | Normal `io.Reader` semantics | `(0, ErrPermission)` | `ReadAt` if supported, omit `io.WriterAt` |
| Write only | `(0, ErrPermission)` | Normal `io.Writer` semantics | omit `io.ReaderAt`, `WriteAt` if supported and append is off |
| Read and write | Normal `io.Reader` semantics | Normal `io.Writer` semantics | Advertise each supported direction. Omit `WriteAt` in append mode. |

A denied call transfers zero bytes and leaves contents, file offset, and the
caller's buffer untouched, even for a zero-length request or a read at EOF. It
classifies as `ErrPermission / EffectNone` and matches the sentinel through
`errors.Is`. After close, `ErrClosed` takes precedence over the mode check. A
read-only handle can still seek when supported and can close normally. Every
method must respect its access mode and the view's policy.

### Rename

`Rename` moves one namespace entry. It never falls back to copy and delete. The
proposed [`Move` helper](#moving-an-entry-across-mounts) offers that policy to
callers who explicitly accept it. **No-replace is the default on every
backend.** A rename with byte-identical paths succeeds as a no-op when the
source exists and the backend authorizes the no-op. Preserve root, mount,
closure, traversal and policy errors. For different paths with
`RenameOptions{}`, the backend can claim the destination only
while it is vacant. If another writer claims it first, or if it already holds an
entry (including a dangling link), the rename returns `ErrExist` and leaves both
entries untouched by this call. Only `Replace: true` permits replacing an entry.

Enforce this condition in the rename operation itself. A prior `Lstat` followed
by an overwriting rename leaves a race. If the OS or destination filesystem
cannot enforce the condition, return `ErrNotSupported` before changing either
entry. Preserve permission errors and uncertain remote outcomes as such.
`ErrExist` means a confirmed collision.

For a valid, authorized rename within a mount, apply these rules at the
operation. The source must exist. Mount-boundary and root protections still
apply.

| Destination or move | `Replace: false` (default) | `Replace: true` |
| --- | --- | --- |
| Vacant destination under a valid parent | Move | Move |
| Byte-identical paths to an existing entry | Succeed without mutation | Succeed without mutation |
| Different spelling of the same slot or a hard link to the same object | `ErrExist` | Succeed as a no-op. Both names retain their bindings. |
| Distinct, occupied non-directory | `ErrExist` | A non-directory replaces it. A directory source gives `ErrNotDir`. |
| Distinct, occupied directory | `ErrExist` | A non-directory source gives `ErrIsDir`. A directory replaces an empty directory or gets `ErrNotEmpty`. |

On Windows, an alias created during the call can change how native
rename treats the spelling of a name. See the [Windows alias race](#windows-removal-rename-and-publication).
A distinct competing destination remains protected under no-replace.

Moving a directory into its own subtree gives `ErrInvalidPath` after the
vacancy check. With replacement disabled, an occupied descendant gives
`ErrExist`. An ordinary rename across mount instances gives `ErrCrossDevice`.
A successful move carries the source object's metadata. For atomic visibility
at the destination, use [atomic rename](#7-visibility-durability-and-remote-failures).

### Subview lifetime and confinement

`Sub` binds an independently closable view to the selected directory. Its rights
can equal or narrow the parent’s rights. Closing the parent leaves the child
usable. Subsequent valid path operations on the closed child return `ErrClosed`.
Sibling views and previously opened file and directory handles retain their own
lifetimes and access rights.

For example, a caller opens `Sub("/projects/a")`. Another actor moves that
directory to `/archive/a` and creates a different directory at `/projects/a`. A
subsequent lookup of `/report` in the child still starts at the original
directory, now at `/archive/a`. The move grants no access to `/archive` or its
other children. A backend may also prevent the directory from being moved while
the subview is open. The same binding rule applies to the initial root acquired
at construction.

The receiving view’s root is the directory object it acquired. The first
matching row gives the rule for concurrent renames. See the documented
limits for [Linux name changes](#linux-namespace-mutations) and
[nested macOS and Windows calls](#nested-paths-on-macos-and-windows).

| What the caller requested | Confinement during a call |
| --- | --- |
| Routing through a composite mount | Validate the visible route just before dispatch and guard it where possible. A concurrent ancestor change may hide the route while the operation finishes on the configured child. The child enforces its own confinement rules. See [mount routing](#6-mounts-and-composite-namespaces). |
| Windows removal or rename, including a direct child | Prefer preventing source moves. A native handle operation can follow a concurrently moved source. Either parent can also move. See [Windows removal and rename](#windows-removal-rename-and-publication). |
| Nested macOS or Windows operation, including `Sub` and either rename operand | Start each call at the bound root. Prefer a scoped lookup or protected directory chain. A move during a component walk can carry a later lookup or change outside the tree. |
| Nested operation through a direct remote adapter | Start from the bound root and mitigate concurrent moves. A selected ancestor can move during the call, carrying a later lookup or mutation outside the tree. See [remote adapters](#remote-adapters). |
| Select an existing file, directory, link, or a new `Sub` | At selection, the object must be the bound root or reachable beneath it through components allowed by this call. The call may finish on that exact object after a later rename. |
| Create a regular file with Linux `Open` | Resolve the full path from the bound root in the create syscall. A concurrent rename during that syscall can move the parent outside the view before insertion. See [Linux namespace mutations](#linux-namespace-mutations). |
| Other Linux name changes, including both rename operands, staging and cleanup | Resolve each parent from the view root for this call. A moved parent can carry the change outside the tree. Use guards where available. |
| Other creation, removal, or publication | The parent of the affected slot must be the bound root or its descendant when the entry changes. This applies to temporary names and cleanup as well as the public result. |
| Other renames | Both parents must satisfy the slot rule at the same namespace change, including when only one ancestor moves. |
| Use a previously granted `File`, `Dir`, or child `FS` | The handle retains its original rights on the selected object. A `Dir` can enumerate that directory’s immediate entries. A new path call on a child `FS` starts at its own bound root. |

For example, if a nested directory leaves the tree **before** a fresh call on
the old view starts, a lookup by its former name can see a replacement there or
fail. A fresh call cannot reuse an intermediate handle from the earlier call
to reach children in the moved directory. A temporary directory handle used
during a walk expires with that operation.

Wrappers and recursive helpers preserve the boundary of the original request. A
helper resolving a path keeps its component stack in virtual names. Each new
lookup, on either operand of a copy or rename, goes through the view supplied
for that operand. Only an explicit caller request for a child view changes which
directory supplies the root.

A backend must preserve the selected directory’s identity throughout each
operation. If it cannot do so, `Sub` returns `ErrNotSupported`. This applies to
remote adapters that have only a reusable pathname or collection URL. Checking
an identifier in one request and then acting on an unguarded pathname in another
leaves a race.

### Errors, concurrency, and lifetime

After an exclusive create, an application can choose another name if the backend
confirms that the requested name was occupied. If the server reserved the name
and its reply was lost, choosing another name could create two files. Three
questions determine how to handle a return.

| Question | Where to look |
| --- | --- |
| Did the call succeed or finish reading normally? | Check the returned value or byte count, `err == nil`, and the operation's exact `io.EOF` convention. |
| Why did this public call fail, and what did it change? | `gofs.Classify(err)` returns a **code** and an **effect**. The code describes one established reason at this operation's boundary. The effect describes what this call did to the public target. Either can be known independently. |
| Which lower-level failures explain the result? | Use `errors.Is` and `errors.As` on the original error. The cause can identify an errno, protocol status, context cancellation, callback or cleanup failure. |

The operation tables assume valid input, an open receiver, sufficient authority
and support unless a row says otherwise.

#### Portable error values

These are the V1 core codes, grouped by the condition the implementation
established. A validity error can come from stored data, such as a name read
during enumeration. The category names organize the table. Callers compare the
individual sentinel returned by `Classify` and check the effect before taking
the action in the last column. With the standard `io/fs` package imported as
`iofs`, `gofs.ErrNotExist`, `gofs.ErrExist`, `gofs.ErrPermission` and
`gofs.ErrClosed` equal their corresponding `iofs` sentinels.
`gofs.ErrNotSupported` is `errors.ErrUnsupported`. The remaining core codes are
distinct package sentinels.
[Standard filesystem errors](https://pkg.go.dev/io/fs#pkg-variables) ·
[Unsupported operations](https://pkg.go.dev/errors#ErrUnsupported)

| Category and value | When the implementation returns it | How the caller handles it |
| --- | --- | --- |
| Validity · `ErrInvalidPath` | A path violates the grammar for this API, a slot operation ends in a dot component, or a directory move would place it below itself. | Correct the operand. Retain the original bytes and quote them for display. |
| Validity · `ErrInvalidName` | A single name is invalid, or a supplied or enumerated component cannot be represented losslessly under the backend's naming rules. | Change the supplied name or report the failed listing. Substituting characters could select another entry. |
| Validity · `ErrNameTooLong` | A backend length limit prevents use of this path or one of its components. | Shorten the operand. The cause can identify a native limit. |
| Validity · `ErrInvalidLink` | The creator cannot store these target bytes, or the resolver encounters invalid target syntax or an absolute target forbidden by policy. | Correct the target or choose an explicit resolution policy. A dangling, representable target is valid at creation. |
| Validity · `ErrInvalidOptions` | A flag combination, enum value, security setting or numeric argument violates the operation's declared domain. | Correct the request. A well-formed option that the backend cannot grant goes through the capability check. |
| Entry · `ErrNotExist` | A required virtual entry or component is confirmed missing under the live view. | Create only at a permitted vacant slot with a resolved parent. Skip or accept absence only where that helper permits it. |
| Entry · `ErrExist` | An operation requiring vacancy observed an occupied slot at the decisive check. A dangling link occupies its name. This also covers an authorized `Mkdir("/")`. | Honor the collision policy. An exclusive creator acquired no handle. A no-replace rename preserves both names. |
| Entry · `ErrNotDir` | A directory is required at this component or operand and the selected entry has another kind, subject to the symlink rule. | Inspect the failing operand. For replacement rename, a directory source needs a directory destination if the slot is occupied. |
| Entry · `ErrIsDir` | A stream or regular file was requested at a directory, or a non-directory source would replace a directory. | Use a directory operation or supply the intended file path. Exclusive creation checks occupancy first. |
| Entry · `ErrNotEmpty` | A directory must be empty at removal or replacement and still has children at that instant. | Preserve the directory. Recursive deletion requires the caller's separate intent. |
| Entry · `ErrNotSymlink` | `Readlink` selected an existing entry with another kind. A concurrent change can cause this after a successful link lookup. | Propagate the change or restart a bounded, fresh resolution when the operation permits it. |
| Entry · `ErrSameFile` | Copy compared two live handles in one identity domain and proved that they select the same object. | Leave the destination intact. Incomparable domains give `ErrNotSupported` before truncation. |
| Traversal · `ErrSymlink` | The operation would follow a link under a no-follow rule, or atomic publication selected a final link. | Honor the operation's final-component policy. Choose explicit following only where the caller permits it. |
| Traversal · `ErrSymlinkLoop` | Expansion would exceed the remaining hop budget. Even a long acyclic chain can exhaust it. | Stop this resolution. Inspect the link chain before changing its limit. |
| Traversal · `ErrEscape` | A parent step would climb above the view root, or the backend confirmed a violation of its scoped lookup boundary. | Stop at the view boundary and report the offending operand. |
| Authority · `ErrPermission` | Credentials, granted access mode, read-only policy, or protection of a root or mount boundary denies this operation. | Surface the denial under the same authority. A denied lookup supplies no evidence of absence. |
| Capability · `ErrNotSupported` | A valid, authorized primitive cannot provide the requested guarantee on this receiver, path, object or store. This capability refusal leaves the primitive's target unchanged. | Propagate it for a required guarantee. A helper with an explicit fallback can act on a confirmed refusal of that primitive. |
| Routing · `ErrCrossDevice` | An ordinary or atomic rename of movable entries would cross distinct mount instances. A scoped lookup can assign a different meaning to the same native error. | Strict rename returns the routing error. A caller accepting a coordinated copy and separate deletion can use the proposed [move policy](#moving-an-entry-across-mounts). |
| Contention · `ErrConflict` | A confirmed change defeated an operation's guard and no more specific result applies. This includes exhausted confirmed insertion races on a nonexclusive open. | Refresh the relevant state and reconsider the guard. A new attempt needs a live context and a bounded policy. |
| Contention · `ErrLocked` | `TryLockExclusive` definitively failed to acquire ownership because the object is already locked, including by this handle. | A contender may back off under its own policy. Reacquisition on the owning handle leaves its earlier lock held. |
| Lifetime · `ErrClosed` | A call on a closed view, cursor or implemented file method observed local closure. The absent-file-method exception is in [dispatch](#dispatch-and-error-precedence). | Stop using that receiver. Other independently acquired handles keep their lifetimes. |

#### Other values a caller can receive

| Result | What the implementation returns | What the consumer does |
| --- | --- | --- |
| Orderly end of input | A stream may return final bytes with exact `io.EOF`. An exhausted directory returns exact `io.EOF` with zero entries for a positive limit, or a non-nil empty slice and nil error for a nonpositive limit. | Process the returned bytes or entries first. Accept `err == io.EOF` only at an interface that defines it. A wrapped EOF from a failed page fetch or close still ends the operation with an error. |
| `context.Canceled` or `context.DeadlineExceeded` | When context cancellation determines the failure, return a nil code, preserve `ctx.Err()` for `errors.Is`, and report the effect at interruption. An additional application-specific cancellation reason belongs in the cause chain. A definitive success at handoff still returns its result. | Stop work on that context. Use the effect and [submission evidence](#disconnects-cancellation-and-retries) to decide whether recovery is needed. |
| Invalid archive data or an exceeded archive budget | `fsarchive.ErrFormat` and `fsarchive.ErrLimit` are adapter codes. Use them in `OpError.Code` and preserve the member, phase, budget or cause as applicable. A recognized unsupported format feature gives `gofs.ErrNotSupported`. | Reject malformed data, including a failed integrity check after the expected byte count. For a limit, inspect which budget was exceeded. A busy decoder can become available after another handle closes. [Archive failure rules](#reads-rights-and-failure) |
| Native, protocol or I/O failure | A disk-full error, stale handle, lost session, failed flush or ambiguous status can have a nil code and a known effect. Preserve the original cause. Supply the last confirmed stage for an uncertain result. | Propagate the error unless the application has a recovery rule for that cause and effect. Keep the original error available to the caller. |
| Short or partially successful I/O | Return the accepted byte count with the error. Every short write requires a non-nil error. A buffered writer can accept bytes before public contents change. | Consume the returned count, check the error and check close. A byte count alone cannot establish a remote restart offset after ambiguous delivery. |

A context governs the call that accepts it. The basic `File.Read`, `Write` and
`Close` methods take no context. Helpers can check cancellation between stream
operations. Interrupting an already blocked stream call requires backend
support. [Go I/O conventions](https://pkg.go.dev/io#EOF)

**Progress in a read loop.** When a `gofs` helper drives a reader with a
nonempty buffer, process every positive count before its error. A `(0, nil)`
result leaves the operation pending. Check cancellation before the next read.
After 100 consecutive empty successes on that stream, stop with
`io.ErrNoProgress` as a cause and a nil portable code. Any positive count resets
the counter. This bounds an actively spinning helper even with a background
context. Close owned handles and report any earlier public changes. A caller
reading a raw `File` retains control of its own loop.
[Go reader contract](https://pkg.go.dev/io#Reader) ·
[No-progress error](https://pkg.go.dev/io#ErrNoProgress)

#### Classifying a returned error

Check for success first. `Classify(nil)` returns `(nil, EffectUnknown)`
because there is no failure to classify.

The first `*gofs.OpError` on a single chain owns the classification of the
call. Its code must be nil or a documented sentinel safe to compare by value.
The underlying cause can be any error, including a slice-valued error such as
`go/scanner.ErrorList`. A caller can retrieve that value with `errors.As`,
including when it was supplied through `context.WithCancelCause`.
A malformed boundary with an uncomparable code or invalid effect yields
unknown classification. Keep the dynamic comparability check in the Go adapter.
Use only normalized observations when deciding whether to retry. `Error` also
handles a nil `*OpError` receiver with a fixed diagnostic. Its cause remains
available for diagnostics. A tracing wrapper can add context with `%w`. A helper
that changes the operation's meaning or has already changed its target must
establish its own boundary.

For example, cancel a context with `cancel(gofs.ErrNotExist)` before
looking up an existing file. The resulting cancellation error matches
both `context.Canceled` and `gofs.ErrNotExist` through `errors.Is`.
`Classify` yields `nil, EffectNone`. The lookup supplies no evidence
of absence and cannot authorize creating a file.

```go
type Effect uint8

const (
    EffectUnknown Effect = iota // Available evidence leaves the public outcome uncertain.
    EffectNone                  // This call made no change to the public target.
    EffectPartial               // Some requested changes are confirmed and some did not occur.
    EffectApplied               // The requested public change is confirmed despite the error.
)

type OpError struct {
    Op, Stage     string // Public operation and failing step, for diagnostics.
    Path, NewPath Path   // Virtual operands when available, in caller order.
    Component     Path   // Failing virtual prefix when known. Zero means unknown.
    Code          error  // One confirmed, comparable sentinel for this call, or nil.
    Effect        Effect
    Err           error  // Original cause, including any independent cleanup failure.
}

func (e OpError) MarshalJSON() ([]byte, error)
func (e *OpError) Error() string        // Format virtual operands with Display().
func (e *OpError) Is(target error) bool {
    if e == nil || e.Code == nil || target == nil {
        return false
    }
    return comparableError(e.Code) &&
        comparableError(target) && e.Code == target
}

func (e *OpError) Unwrap() error {
    if e == nil {
        return nil
    }
    return e.Err
}
```

`OpError.Error` prints identical code and cause text only once. It keeps
any extra context in a differing cause. This changes only the display.
The original code and cause retain their separate identities.

For JSON diagnostics, `OpError` always includes the numeric `Effect`.
It emits nonempty `Op` and `Stage`, valid `Path`, `NewPath` and `Component`
in canonical ASCII, and nonempty diagnostic text for `Code` and `Err`.
An absent operand is omitted. Directly marshaling a zero `Path` still
fails. A diagnostic record cannot reconstruct error identities, joins
or wrapping. Classify the original error. Bare sentinels and third-party
wrappers retain their own encoding.

`Classify` uses exact identity for a bare core code. A one-child join is
transparent. An outer `OpError` can supply a known effect even when its cause
contains several failures. A join with multiple children, a leaf known only
through a custom `Is` match and an unfamiliar bare error all produce
`(nil, EffectUnknown)` in the absence of an enclosing `OpError`. Check for
success or orderly end of input before passing a failure to this algorithm in
package `gofs`. [Go error matching](https://pkg.go.dev/errors#Is)

```go
func Classify(err error) (code error, effect Effect) {
    for err != nil {
        switch e := err.(type) {
        case *OpError:
            if e == nil {
                return nil, EffectUnknown
            }
            if e.Effect > EffectApplied ||
                (e.Code != nil && !comparableError(e.Code)) {
                return nil, EffectUnknown
            }
            return e.Code, e.Effect
        case interface{ Unwrap() error }:
            err = e.Unwrap()
        case interface{ Unwrap() []error }:
            causes := e.Unwrap()
            if len(causes) != 1 {
                return nil, EffectUnknown
            }
            err = causes[0]
        default:
            switch err {
            case ErrInvalidPath, ErrInvalidName, ErrNameTooLong, ErrInvalidLink, ErrInvalidOptions,
                ErrNotExist, ErrExist, ErrNotDir, ErrIsDir, ErrNotEmpty, ErrNotSymlink,
                ErrSameFile, ErrSymlink, ErrSymlinkLoop, ErrEscape, ErrPermission,
                ErrNotSupported, ErrCrossDevice, ErrConflict, ErrLocked, ErrClosed:
                return err, EffectNone
            }
            return nil, EffectUnknown
        }
    }
    return nil, EffectUnknown
}
```

#### Choosing a code and effect

1. **Identify the failing step.** Apply the
   [dispatch and precedence rules](#dispatch-and-error-precedence) to this call.
   Record its virtual operands, any known failing prefix and the original cause.
   Preserve rejected parser input as quoted bytes when the diagnostic fits in a
   Go string. For a remote operation record the last confirmed stage and omit
   credentials and tokens.
2. **Choose the reason.** Use a core or documented adapter code when the
   observation establishes its meaning for this public call. A primitive may
   return its own bare core sentinel for a sole, confirmed, effect-free refusal.
   Use an `OpError` when there is a native cause to retain, an adapter code to
   publish, or an effect to report. Use a nil code for an incidental failure, an
   ambiguous cause or multiple independent failures. Preserve independent causes
   with `errors.Join` inside `OpError.Err` and assign the enclosing effect from
   the available evidence.
3. **Account for the whole call.** Include changes to namespace entries, file
   contents, metadata and lock ownership. Count both names of a rename and all
   completed mutations of a helper. Use the evidence below. Input consumed,
   bytes delivered to the caller, cursor position, local handle release and
   private staging cleanup have their own contracts. Record them separately when
   relevant.

| Effect | Evidence needed | Example on an error return |
| --- | --- | --- |
| `EffectNone` | The public target experienced no change from this call. Another actor may have changed it. | A reader fails during private atomic staging. The reader can have advanced. |
| `EffectPartial` | A proper subset of the requested public changes occurred and the remaining disposition is known. | A recursive remove with `CrossMounts` deleted a child before the mount point refused removal. |
| `EffectApplied` | The requested public change occurred and a subsequent step failed. | The manifest binding was published, then directory sync failed. Its durability is unconfirmed. |
| `EffectUnknown` | The evidence leaves at least one potentially effective change unresolved. The zero value preserves that uncertainty. | A first chunk is confirmed and the next chunk's acknowledgement is lost. Report the confirmed prefix as well. |

For example, an atomic writer can receive `gofs.ErrNotSupported` from its input
reader. After a failed read and successful private staging cleanup, the error
identifies the reader as the source.

```go
return &gofs.OpError{Op: "WriteAtomic", Stage: "read source", Path: path,
    Effect: gofs.EffectNone, Err: readErr}
```

If the backend itself definitively refused publication, left the target
untouched and completed cleanup, it supplies the capability code.

```go
return &gofs.OpError{Op: "WriteAtomic", Stage: "publish", Path: path,
    Code: gofs.ErrNotSupported, Effect: gofs.EffectNone, Err: backendErr}
```

A wrapper can keep an inner code when it still describes the enclosing failure.
For example, `RemoveAll` can report `ErrPermission / EffectPartial` after
deleting a sibling. A close error carrying `ErrPermission` describes cleanup and
needs a nil public code when reporting a failed collection. If both the
operation and its cleanup fail, preserve both causes and report a nil code even
if both match the same sentinel. A backend-specific sentinel used as a public
code must be a stable, comparable value. Return it in `OpError.Code` so
`Classify` can expose it across packages.

#### Handling a failed call

Check success and the operation's end-of-input convention first. For a failure,
classify the error returned by the exact call whose result you are acting on.
Category names, stage strings and error messages are for people. Use `errors.Is`
and `errors.As` for cause-specific handling, such as reporting a deadline, and
retain the original error when propagating it. A match anywhere in the tree
supplies insufficient evidence to retry a mutation, suppress absence or weaken a
guarantee.

| Decision | Required evidence | Action |
| --- | --- | --- |
| Create at a missing name | The lookup at the intended final name reports `ErrNotExist / EffectNone`, the parent has been resolved, and creation is requested. | Pass the intended slot to a create primitive that enforces its guard at insertion. A missing ancestor or an internal reopen failure cannot establish vacancy at that leaf. |
| Choose another name | This exclusive create reports `ErrExist / EffectNone` and the collision policy allows another name. | Check the context and retry limit before the next exclusive create. |
| Skip a walk error | The descendant lookup, open or enumeration reports `ErrNotExist` or `ErrPermission` with `EffectNone`, cleanup succeeded, and `OnSkip` is set. | Notify the caller of the omitted path. Propagate root, visitor and close failures. |
| Use the ordinary-write fallback | The attempted atomic primitive reports `ErrNotSupported / EffectNone` under `WriteFilePreferAtomic`. | Check the context and write the original bytes from the beginning. A strict atomic writer returns the refusal. |
| Handle partial, applied or uncertain effects | `Classify` returns `EffectPartial`, `EffectApplied` or `EffectUnknown`. | Preserve confirmed progress. After partial change, recover the incomplete work. After an applied change, handle the failed remaining step. If a mutation could have occurred, reconcile an unknown result before submitting a dependent mutation. |
| Any other non-nil error | No rule for this operation matches, including a nil code or an unfamiliar extension code. | Return the original error with its causes. |

A read-only call with `EffectNone` can still have advanced a stream or directory
cursor. Follow the handle's rules for its next read, including any latched
terminal error.

For example, this consumer tries at most two names for a new file. It preserves
the error from the last attempted open and transfers a successful handle to its
caller.

```go
func createWithAlternate(ctx context.Context, view gofs.FS, first, alternate gofs.Path) (gofs.File, error) {
    opts := gofs.OpenOptions{Write: true, Create: true, Exclusive: true}
    f, err := view.Open(ctx, first, opts)
    if err == nil {
        return f, nil
    }
    code, effect := gofs.Classify(err)
    if code != gofs.ErrExist || effect != gofs.EffectNone {
        return nil, err
    }
    if err := ctx.Err(); err != nil {
        return nil, &gofs.OpError{Op: "createWithAlternate", Path: alternate,
            Stage: "before alternate open", Effect: gofs.EffectNone, Err: err}
    }
    return view.Open(ctx, alternate, opts)
}
```

#### Mapping backend failures

Translate the observation at the failing step. A later lookup can describe a
different entry. A memory backend can report its own confirmed refusal directly.
Native, archive and remote adapters also preserve the cause they translated.
Unless an effect is stated below, the examples describe a single failure before
any public change.

| Evidence at this operation | Public classification | Diagnostic detail to retain |
| --- | --- | --- |
| Linux returns `EXDEV` from a scoped lookup, or from rename between mount instances | Confirmed scope violation → `ErrEscape`. Cross-mount move → `ErrCrossDevice`. | The syscall and virtual operands distinguish the two uses of the same errno. [Linux errors](#linux-errors-and-capability-checks) |
| Darwin returns `EINVAL` | Confirmed non-link at `Readlink` → `ErrNotSymlink`. Confirmed move below the source directory → `ErrInvalidPath`. Ambiguous native failure → nil code. | Keep the errno and operation. Reject a syntactically invalid public option before invoking Darwin. [macOS operation evidence](#macos-publication-and-storage) |
| Windows reports access denial, sharing violation or lock contention | Confirmed ACL denial → `ErrPermission`. Sharing violation → nil code. Definite contention at `TryLockExclusive` → `ErrLocked`. | Preserve the native status and the handle operation. [Windows file operations](#windows-file-io-and-storage-guarantees) |
| An invalid component appears in a caller path, an enumerated name or an archive record | Malformed canonical path → `ErrInvalidPath`. Unrepresentable directory entry → `ErrInvalidName`. Invalid stored member spelling at image admission → `fsarchive.ErrFormat`. | Preserve rejected bytes for display. An archive can expose the parser error as a cause while classifying the public failure as a format error. [Archive errors](#reads-rights-and-failure) |
| WebDAV reports absence for a child, an optional property or a retired revision | Confirmed missing required child of a live view → `ErrNotExist`. Missing optional property → return the entry with unknown metadata. Revision loss → nil code. | Preserve the response for failures and indicate which resource was being read. [WebDAV reads](#webdav-paths-and-directory-reads) |
| A remote mutation fails its vacancy or revision guard, or loses its reply | Confirmed vacancy collision → `ErrExist / EffectNone`. Confirmed revision conflict → `ErrConflict / EffectNone`. Possible delivery with no definitive result → `nil / EffectUnknown`. | Retain guard, status and last confirmed stage. A partial multi-resource reply can establish some changes. [Remote outcomes](#disconnects-cancellation-and-retries) |

At a mount wrapper, report both operands in the caller's virtual namespace when
there are two. Preserve the child's cause when translating its paths. An
`ErrNotExist` for a two-path call can concern the source, either parent, or a
required destination. A caller that lacks evidence about the failing operand
must propagate it. Parsing a formatted path or guessing from the current
contents of the destination is unsafe.

#### Concurrency and lifetime

An `FS` supports concurrent method calls. Closing it releases that view's
resources. Subsequent valid path operations on the view return `ErrClosed`.
Calls already in progress may finish or return `ErrClosed`. A parent view, a
subview (including `Sub("/")`), an opened file, and an opened directory each
have independent lifetimes. Cancellation of an open call’s context after a
successful return leaves the returned handle usable.

An open file continues to identify the selected object even if its old name is
reused. If that object becomes unavailable, fail the operation. A writable
handle must never commit into a different object that later reuses its name.
After `File.Close`, valid calls to all methods on that handle, including
`Size` and `Truncate`, return `ErrClosed`. A previously obtained
positioned-I/O interface has the same lifetime as the file. A caller closes a
file once. A failed `Close` ends local ownership even when it reports a commit
error. If closing may have submitted buffered bytes and the reply was lost,
classify that call as `nil / EffectUnknown`. An earlier successful exclusive
creation still reserved the name. A helper that owns both calls reports the
whole sequence and preserves the confirmed creation in its diagnostic.

For a view, close and acquisition must agree on ownership. A successful
acquisition obtains its own live reference before a competing `FS.Close`
releases the view’s reference. If closure prevents acquisition before any
effect, return a nil handle and `ErrClosed / EffectNone`. If creation or
truncation has already taken effect and handoff fails, return a nil handle and
an `OpError` accounting for that change. A caller can use an acquired file,
cursor or subview immediately, even if the parent has already closed.

Concurrent calls to `FS.Close` retire a view exactly once. One caller owns the
release and receives its result, including a cleanup failure. Each other close
returns `ErrClosed`. A failed release still ends local use. Repeating the close
never retries backend cleanup. A call already holding a live reference may
finish under its original rights and must report any public effect it produced.
A visitor, skip reporter or reader can close the view while the enclosing
operation holds its own reference. Retire the view without waiting for the
external method to return. The operation releases its reference at completion.
Callers close each `File` or `Dir` they own once.

Separate filesystem calls can observe different namespace states. Each backend
documents concurrency on a single stream cursor. Exposing `io.ReaderAt` permits
parallel reads, and exposing `io.WriterAt` permits parallel writes to disjoint
ranges. Both preserve the stream offset.
[Go positioned I/O](https://pkg.go.dev/io#ReaderAt) ·
[Go positioned writes](https://pkg.go.dev/io#WriterAt)

## 3. Core methods and extensions

Use `view.Chmod(ctx, path, mode)` to change a directory entry and
`file.Size(ctx)` to query the opened object even after its name changes.
The package dispatches specialized operations for atomic publication,
stable identity, durability and locking. Seeking and positioned I/O also
remain optional so callers can select algorithms using Go's standard
interface assertions. A sequential stream must never advertise random
access just to return `ErrNotSupported`.

The [fallback coverage table](#fallback-coverage-by-feature) lists
alternatives when a caller can accept a weaker guarantee.

### Direct helpers in package gofs

The following functions dispatch extensions. Path operands use the same
canonical paths and no-follow rules as `FS` methods. Use the
[high-level helpers](#common-helpers) for path expressions and traversal
policy.

```go
// FileID identifies the opened object while the issuing handle remains open.
type FileID struct{ Domain, Object string }

func WriteAtomic(ctx context.Context, view FS, path Path, src io.Reader, security CreateSecurity) error
func RenameAtomic(ctx context.Context, view FS, oldPath, newPath Path, opts RenameOptions) error
func SyncDir(ctx context.Context, dir FS) error

func Seek(file File, offset int64, whence int) (int64, error)
func ReadAt(file File, p []byte, off int64) (int, error)
func WriteAt(file File, p []byte, off int64) (int, error)
func Identity(ctx context.Context, file File) (FileID, error)
func Sync(ctx context.Context, file File) error
func TryLockExclusive(ctx context.Context, file File) error
```

These helpers dispatch on the receiving view or file. Each operation has a
corresponding method. The method has the helper’s name and signature with the
receiver argument removed. For example, an atomic writer implements
`WriteAtomic(ctx, path, src, security)`. The seek and positioned-I/O helpers use
`io.Seeker`, `io.ReaderAt`, and `io.WriterAt`. Handles expose each standard
interface only when the operation is available in their open mode.

#### Proposed namespace extensions

In milestone 10 add `Exchange` as an optional operation separate from
`RenameOptions`. It atomically swaps two existing literal entries in one
view. A successful swap preserves both objects and their open handles.
Two separate lookups can straddle the swap. There is no durability guarantee.
Never emulate it with a sequence of renames. Use a native exchange primitive
or one indivisible memory namespace update.

Validate both paths before lookup. Apply the root and parent rules of
`RenameAtomic` and require both final entries to exist. For identical paths
check the same existence and authority as an identical-path rename. A
confirmed no-op changes nothing. If the method is absent, apply the
missing `RenameAtomic` probes with both operands treated as sources before
returning `ErrNotSupported`. Read-only views deny the change. Mounts protect
both operands and require a single route.
Record both names in failures and never replay an uncertain exchange.

For milestone 13, evaluate optional `HardLink` for an existing regular file
and a vacant destination in the same view. Require a literal source and
atomic vacancy enforcement. Both names must share subsequent writes.
Removing one leaves the other usable. A copy cannot supply this guarantee.
Before adoption qualify source selection under replacement, alias identity,
permissions, link counts where observable and refusal across routes.
Keep both proposals outside the required `FS` method set.

### Dispatch and error precedence

Validate the syntax of all operands and option combinations first, including on
direct method calls. For example, invalid open flags give `ErrInvalidOptions`
even on a closed, read-only view. A malformed second rename operand rejects the
request before either path lookup. If several arguments are independently
invalid, any applicable validation error is allowed.

For an implemented method with valid arguments, check known local closure, then
any denial established by receiver policy alone, before looking up a name. Apply
root, traversal, final-entry and capability rules at the step that can establish
them. This gives the following precedence when conditions overlap.

| Competing conditions | Result |
| --- | --- |
| Closed read-only view, valid create | `ErrClosed`. The same call on a live read-only view gives `ErrPermission` before lookup, even at a missing path. |
| Terminal failure or exhausted directory, then another read | A nil context gives `ErrInvalidOptions`. A valid read after close gives `ErrClosed`. On a live cursor a terminal failure persists. Exhaustion gives `io.EOF` for positive limits and nil for collection. |
| Supported exclusive create at a final symlink or directory | `ErrExist` at the vacancy check. An ordinary no-follow stream open at those entries gives `ErrSymlink` or `ErrIsDir`, respectively. |
| A valid guarantee cannot be enforced for this path shape | A permitted pre-lookup capability check can give `ErrNotSupported` before inspecting the leaf. The result conveys no information about occupancy. |

Core methods check their own arguments, lifetime, policy and root rules.
A backend that lacks an operation entirely may then return
`ErrNotSupported` without a lookup. The caller must not infer that either
operand exists. No preliminary `Lstat` is required to call a core method.

Only extension dispatch uses the following missing-method probes.

| Receiver | Dispatch rule |
| --- | --- |
| View or file implements the operation | Call it once. The receiver checks lifetime, authority and operation-specific conditions. It can refuse a guarantee for this object or mount. An implemented method on a closed receiver returns `ErrClosed` for a syntactically valid request. |
| View lacks `WriteAtomic` or `RenameAtomic` | For an operand at `/`, probe the root with `Lstat` and apply any unconditional [root refusal](#core-interfaces) before inspecting the other operand. For a non-root operand, inspect each required parent with `Lstat`, source first for rename. A symlink at the parent gives `ErrSymlink`, a different non-directory gives `ErrNotDir`, and a missing parent gives `ErrNotExist`. Check the final entry with `Lstat` for operations that require an existing operand, including a rename source. A destination slot may be vacant. Propagate lookup errors, including `ErrClosed`. Once these checks pass, return the dispatcher's own `ErrNotSupported` refusal. |
| View lacks the directory sync pair | Probe `Lstat(Root())` on that view. Propagate its error or return `ErrNotSupported`. |
| File lacks an optional method | Return `ErrNotSupported`. Dispatch never calls `Size` to infer lifetime. Previously obtained interfaces on a closed file still return `ErrClosed` when invoked. |

A negative `File.Truncate` size gives `ErrInvalidOptions` before closure or
mode checks. Return `ErrInvalidOptions` before extension dispatch for a nil
`WriteAtomic` reader interface, a negative `ReadAt` or `WriteAt` offset, an
unknown `Seek` whence, or a negative offset with `io.SeekStart`. A negative
offset relative to the current position or end can be valid. For a regular
file, a seek that establishes a negative resulting position returns
`ErrInvalidOptions` without moving the cursor.

For absent `WriteAtomic`, a valid vacant slot under an existing directory
permits `ErrNotSupported`. When a required probe itself fails, classify
that evidence at the dispatch boundary. Preserve a confirmed missing
required operand, traversal error, closure or denial. An incidental
unsupported metadata lookup keeps its cause under a nil code, so it cannot
authorize ordinary-write fallback. A probe establishes only what the caller
could look up at that instant. It cannot authorize a later operation.
Implement policy denials explicitly on the outermost receiver so that a
missing-method probe cannot disclose a denied location.

For a primitive mutation, `ErrNotSupported` means the receiver declined the
requested guarantee and left the target unchanged. Wrappers propagate any
uncertainty after submission. The
[preferred-atomic fallback](#writing-with-preferred-atomic-visibility) checks
the code and effect of this one atomic call.

### When to check support in advance

| Caller decision | Advance check | At invocation |
| --- | --- | --- |
| Start a durable manifest update | Bind the directory with `Sub` and call `gofs.CheckDirSync(ctx, dir)` before creating the temporary manifest. | Check the result of `gofs.SyncDir(ctx, dir)` after publication. Storage or policy can change in between. |
| Select a decoder for an open file | Assert `r, ok := file.(io.ReaderAt)` before selecting a random-access decoder. Use a sequential decoder when the assertion fails. The same pattern applies to seeking and positioned writes. | Handle errors from each I/O call on the returned handle. |

```go
func CheckDirSync(ctx context.Context, dir FS) error
```

A view offering directory sync implements the pair `CheckDirSync(ctx) error` and
`SyncDir(ctx) error`. The dispatcher recognizes the pair as one optional
capability. The check examines the same bound directory, mount, and policy as
the operation. It returns nil for observed support, `ErrNotSupported` for an
unavailable guarantee, or the applicable closure, permission, cancellation, or
operational error. A minimal view without either method returns
`ErrNotSupported` after applying the view-root lifetime check. The check
performs no sync or mutation. Callers that only need a barrier call
`gofs.SyncDir` directly. Add another advance check when a caller can identify a
decision it needs to make before performing the operation.

### V1 operation contracts

| Anchor | Invocation contract |
| --- | --- |
| Final symlink | `FS.Readlink` returns the stored bytes. If the entry has disappeared, return `ErrNotExist`. If a non-link has replaced it, return `ErrNotSymlink`. |
| Vacant link slot | `FS.CreateSymlink` stores the supplied `LinkTarget` byte for byte, including a leading slash or dot components. If another entry occupies the slot at creation, return `ErrExist`. |
| Regular file or vacant slot | `gofs.WriteAtomic` publishes a complete file. At commit, a final symlink gives `ErrSymlink` and a directory gives `ErrIsDir`. Other entry kinds give `ErrNotSupported`. |
| Rename source | `gofs.RenameAtomic` accepts an absolute destination in the same view. Both paths and the replacement policy are checked at invocation. It applies the [rename rules](#rename) and [publishes the destination atomically](#7-visibility-durability-and-remote-failures). |
| Existing entry | `FS.Chmod` changes supported mode bits and `FS.SetModTime` sets modification time at the backend’s documented precision. Unsupported mode bits give `ErrNotSupported` before mutation. |
| Existing entry with assignable ownership | `FS.Chown` sets each supplied principal and leaves an omitted field unchanged. Omitting both fields gives `ErrInvalidOptions`. Apply two supplied fields together or return `ErrNotSupported` before either change. |
| Opened file | `gofs.Identity` returns nonempty, opaque domain and object identifiers for the opened object. Possession of the pair grants no access. For simultaneously live handles in one domain, equal object IDs identify the same object and different IDs identify distinct objects. Keep the ID stable across rename and unlink for the lifetime of each issuing handle. Wrappers preserve it across views and mounts. |
| Writable regular-file handle | `file.Truncate(ctx, size)` sets the length of the opened object and preserves the stream offset. Growth reads back as zero bytes. A negative size gives `ErrInvalidOptions`. A read-only handle gives `ErrPermission`. Support this on writable append handles whenever the backend can resize the same object while preserving append placement. The next write uses the new current end. If resizing is unavailable, return `ErrNotSupported`. Refusal preserves contents and offset. |
| Opened file | `ReadAt` and `WriteAt` respect the open mode. Omit `WriteAt` on read-only and append handles. |
| Open regular file | `file.Size(ctx)` reports the exact logical length in bytes visible to this handle at some instant during the call. It preserves the stream offset, reflects length changes from the handle's own completed writes and truncations, and works independently of access direction. If exact length is unavailable, return `ErrNotSupported`. |
| Writable regular file | `gofs.Sync(ctx, file)` waits for this handle's prior completed writes and length changes to reach stable storage under the [durability contract](#syncing-file-contents-and-directory-entries). |
| View root | `gofs.SyncDir(ctx, dir)` makes covered entry changes durable. The [coverage interval](#syncing-file-contents-and-directory-entries) begins at acquisition of the bound view. To select another directory, pass the view returned by `Sub`. |
| Writable coordination file | `gofs.TryLockExclusive(ctx, file)` takes a nonblocking, whole-file ownership lock. The opened file owns the lock until close. See [exclusive ownership](#exclusive-ownership). |

A path `Lstat` can select a different object after a rename. Seeking to the end
to measure size also disturbs a shared cursor. Use `f.Size(ctx)` for an
exact handle-relative length, including zero. On error, `Size` returns
zero, so check the error before interpreting the length.

`Chmod`, `Chown` and `SetModTime` address the entry itself. On a final symlink
they must update the link’s own metadata or return `ErrNotSupported` with both
link and target untouched. `Chown` validates the same principal syntax as
creation.

### Wrapping optional operations

A tracing wrapper in a debug subpackage can instrument one operation and
dispatch it once to the wrapped view.

```go
func (d *DebugFS) WriteAtomic(ctx context.Context, path gofs.Path, src io.Reader, security gofs.CreateSecurity) error {
    d.trace("WriteAtomic", path)
    return gofs.WriteAtomic(ctx, d.inner, path, src, security)
}
```

Dispatch starts at the outer view or handle. A rights-enforcing wrapper forwards
only reviewed operations. It must explicitly deny each prohibited core
mutation with `ErrPermission`, including `Truncate` on read-only files.
Embedding an `FS` or `File` can silently forward a newly added method to
the underlying backend. Apply policy to returned files and subviews too.
A read-only file may expose `io.ReaderAt` and `io.Seeker` while omitting
`io.WriterAt`. Embedding a concrete backend can accidentally expose its methods.
A mount wrapper translates both rename operands in the
[composite namespace](#6-mounts-and-composite-namespaces).

Both an advance check and a later operation enforce the current policy. A
read-only wrapper denies file sync, directory sync, directory-sync preflight,
and lock acquisition. A wrapper that granted a lock routes close to the owning
handle even if policy changes after acquisition. Wrappers must honor
`OpenOptions.Coherent` through their own caches. Review each new operation’s
routing and rights before forwarding it. This includes Go methods outside the
`gofs` interfaces. For example, `io.Copy` may call a source's `WriteTo` or a
destination's `ReadFrom`. A wrapper that exposes either fast path must enforce
its granted direction, lifetime and error semantics there too. A copy helper
that delegates transfer must still meet its byte-count and error contract.
[Go copy dispatch](https://pkg.go.dev/io#Copy)

## 4. Helper resolution

High-level helpers in `gofs` accept path expressions such as `../config`. A
relative expression starts at an explicit virtual working directory (`cwd`). An
absolute expression starts at the current view's root. Virtual path resolution
never reads the process working directory. The separate
[host path converters](../README.md#converting-host-paths) use it for
relative native filenames. `ResolveLexically(cwd, input)` is available for
callers that want string processing only. It validates the base grammar,
processes dot components purely as text and returns `ErrEscape` on an above-root
step. It performs no lookup, even for the CWD.

```go
type SymlinkMode uint8
const (
    RejectSymlinks SymlinkMode = iota
    FollowSymlinks
)

type AbsoluteSymlinkMode uint8
const (
    AbsoluteTargetsAtViewRoot AbsoluteSymlinkMode = iota
    RejectAbsoluteTargets
)

type Options struct {
    Symlinks        SymlinkMode
    AbsoluteTargets AbsoluteSymlinkMode
    MaxSymlinkHops  int
}
```

`Options{}` returns `ErrSymlink` wherever traversal would require following a
link. With `Symlinks: FollowSymlinks`, the helper can expand link text in the
current view. In that mode the default permits 40 expansions, and absolute
targets start at this view’s root. A positive hop limit overrides that default.
A negative limit or unknown mode returns `ErrInvalidOptions`. Pass a valid
canonical `cwd`, using `Root()` for the root. An absolute expression ignores the
location of `cwd` and consumes no hops there. For filesystem-aware helpers, a
relative expression first resolves the CWD to an existing directory.

Helper input may be relative and may contain dot components. Empty input,
NUL and repeated separators give `ErrInvalidPath`. The root spelling `/`
remains valid everywhere. A single trailing slash after a component has
the following rules.

- `Resolve`, `Stat`, `Lstat`, `Lookup` and `ReadlinkAt` treat it as a final
  `/.`. Require a directory at that point. A regular file gives `ErrNotDir`.
  Missing entries give `ErrNotExist`, subject to the usual `Lookup` absence
  rule. A successful `Resolve` returns a canonical path.
- `OpenDir`, `ReadDir`, `Sub`, `MkdirAt` and `MkdirAll` accept the slash as
  directory syntax. Keep their existing link and occupancy rules. In
  particular, `MkdirAt("/reports/")` can create a missing directory and
  gives `ErrExist` at an occupied slot.
- Other helpers, including stream opens, file writes, `RemoveAt`,
  `RemoveAll`, `RenameAt` and `ResolveLexically`, reject the slash.
  `ParsePath` stays strict. Stored link targets have their own
  [directory requirement](#resolution-order).

For example, `Lstat("/alias")` describes a final symlink. In
`Lstat("/alias/")` the link must be traversed to reach the final dot.
Default traversal gives `ErrSymlink`. Explicit following can return the
target directory's metadata and spends the usual hop budget. The same
distinction applies to `Lookup`. `ReadlinkAt` on a resolved directory
gives `ErrNotSymlink`.

An operation that mutates a literal entry or slot requires an ordinary final
name. For `MkdirAt`, `CreateSymlinkAt`, `RemoveAt`, `RemoveAll`, either operand
of `RenameAt`, exclusive create, `WriteFileAtomic`, and `WriteFilePreferAtomic`,
a final `.` or `..` gives `ErrInvalidPath`. The root path `/` has its own
operation-specific rules. For a lookup ending in `.` or `..`, even `Lstat`,
resolve the full expression and require a directory. Apply the requested
operation to that directory. For example, `Lstat(".")` describes the CWD and
`Open(".")` for reading returns `ErrIsDir`. For `MkdirAll`, process dot
components in order as directory steps. For example, on an empty writable
tree `MkdirAll("/a/../b")` creates both `/a` and `/b`. The `..` step leaves
`/a` in place. If `/a` is a file, the call fails with `ErrNotDir` before
reaching `/b`. Any directories already created remain if a later step fails.
Validate every operand’s syntax before starting a mutation. A recursive helper
can still fail after earlier steps have succeeded.

### Resolution order

Validate the caller’s syntax and options first. Then choose what to resolve from
the [final-component table](#the-final-component). For a lookup that follows the
final name, process the entire expression. For a literal-entry operation, set
aside the final name, resolve its parent as a directory, then pass the original
name to the backend. For `/`, use the core root rules. For a terminal dot
component, use the directory or mutation rule above.

1. Start with a stack representing `/` and a queue of unprocessed components.
   For relative input, resolve the CWD as a directory first, using the same
   view, options, and hop budget. Preserve `.` and `..` for processing in order.
2. Before consuming any component, require the resolved prefix to be a
   directory. For `.`, stay put. For `..`, pop one directory or return
   `ErrEscape` at the root.
3. Inspect an ordinary name with `Lstat`. For a non-link, push the name and
   continue. When following a path for a single-entry operation, accept a
   missing final slot only if the request permits creation. A missing
   intermediate directory gives `ErrNotExist`. A full-path failure that could
   mean either a missing parent or a missing leaf supplies insufficient evidence
   to take the leaf-creation branch. Establish the parent through the view and
   let the create primitive enforce its conditions at insertion. The recursive
   helper `MkdirAll` applies a separate creation step at each missing directory.
4. On a link, `RejectSymlinks` gives `ErrSymlink`. In follow mode, check the
   remaining budget. If zero, return `ErrSymlinkLoop`. Otherwise read the target
   once with `FS.Readlink`, propagate any error, and charge a hop for
   expansion.
5. For a relative target, keep the stack at the link's parent. For an absolute
   target, reset the stack to the root of the **current view**, or return
   `ErrInvalidLink` under `RejectAbsoluteTargets`. Prepend the target to the
   remaining components and continue. A target uses the same component grammar,
   including `.` and `..`. A single trailing slash after a component
   requires a directory at that point, just like a final `/.` in the
   expansion queue. Apply this check before consuming any remaining input,
   including through further links. Repeated separators or other unsupported
   syntax give `ErrInvalidLink` when followed. `Readlink` returns the original
   text, including any trailing slash.

For a link storing `reports/`, following to a regular file gives `ErrNotDir`.
If `reports` is missing, nonexclusive `Open(Create)`, `WriteFile` and
`Copy` through that link give `ErrNotExist`. File creation cannot satisfy
the directory requirement. With explicit following, `MkdirAll` can create
missing directories inside a dangling target. For example, if `/alias`
stores `data/reports/`, `MkdirAll("/alias/today")` can create `/data`,
`/data/reports` and `/data/reports/today`. The link stays intact.
Apply the supplied creation policy to each new directory and
account for earlier creations on failure. A missing CWD still fails before
creating anything.

With explicit following enabled, suppose `/link` stores `/a/b`. To resolve
`/link/../x`, first look up `/a/b`. If it is a directory, `..` takes the lookup
to `/a`, so the result is `/a/x` if that entry exists. If `/a/b` is a regular
file, `..` fails with `ErrNotDir`. Lexically cleaning the original expression
would incorrectly produce `/x` in both cases.

#### Internal partial resolution

Share the component walk between ordinary resolution and recursive creation
in milestone 12. Internally retain the resolved virtual prefix, pending
components, directory requirements from expanded targets, remaining hop
budget and the exact failing step. Distinguish an absent component from
a non-directory, a failed link read and a missing CWD. Only the applicable
creation rule may consume an absence. Never clean the remaining expression
or restart the hop budget when returning from a nested expansion.

For example, let `/a` store `b/c`, `/b/c` store `../d`, and `/d` store
`e/../missing/leaf`. With `/e` a directory and `/missing` absent, following
`/a/..` encounters the missing component before it can pop `leaf`.
With explicit following, `MkdirAll("/a")` can create both missing levels.
If `/e` is a file the walk stops there with `ErrNotDir`. Keep this state
private. Each core call still starts at the receiving view.

### Creating links for use in subviews

At creation, only the **new link’s location** is resolved in the caller’s view.
The target is data. Backends and mount wrappers pass it through without cleaning
it, expanding it, prepending a host root, or converting it between absolute and
relative form. A target may be dangling. If the backend cannot store the
supplied target bytes, it returns `ErrInvalidLink` and leaves the slot vacant.
`RejectAbsoluteTargets` applies when following a link. It has no effect on
creation or `Readlink`.

The proposed `SymlinkOrCopyFile` can separately check the target before
asking the backend to create a link. That check uses the caller's
resolution policy. It leaves the creation rules above unchanged.

`CreateSymlinkAt` forwards `SymlinkOptions` unchanged. `Directory` selects
the native link kind on backends that distinguish file and directory links.
It requires no lookup of the target, even when the link is dangling. Backends
with a single link kind ignore this hint. It never changes the stored target
or the helper's traversal policy. Link creation uses `Security` for the link.

**Prefer relative symlink targets in subviews.** The following examples assume
the caller enabled link expansion. Use an absolute target only when it should be
looked up from the root of whichever view follows the link. For example, suppose
the same native link at `/srv/app/releases/current` contains `/shared/config`.
With ordinary directories and no intervening mounts, the starting root
determines which file is looked up. On Unix, an ordinary host process starts an
absolute lookup at its own root.
[Unix pathname resolution](https://man7.org/linux/man-pages/man7/path_resolution.7.html)

| Reader of the same link | Host path looked up for `/shared/config` |
| --- | --- |
| Host process rooted at `/` | `/shared/config` |
| Helper in a view rooted at `/srv/app` | `/srv/app/shared/config` |
| Helper in that view’s `Sub("/releases")` | `/srv/app/releases/shared/config` |

The link can work in one view and be dangling in another. If several of those
files exist, all three lookups can succeed and return different contents. A host
tool can also reach a file outside the application’s view when it follows the
link directly. If the intended file is under `releases/shared`, store
`shared/config` instead. Each lookup then starts at the link’s parent and
reaches the same file in this layout. A relative target containing `..` still
gives `ErrEscape` if following it would climb above the current view root.

### The final component

Apply the [trailing slash rules](#4-helper-resolution) before using this
table. The operation determines whether to inspect the final link or
traverse it. `RejectSymlinks` rejects a link only where traversal would
be required. Inspecting, removing, or moving the link entry remains possible.

| Helper operation | Rule at the final name |
| --- | --- |
| `Resolve`, `Stat`, ordinary `Open`, `ReadDir`, `ReadFile` | Return `ErrSymlink` by default. With explicit following, require an existing target. |
| Nonexclusive `Open(Create)`, `WriteFile` | Return `ErrSymlink` by default. With explicit following, a dangling file target can be created if its parent exists and expansion permits a file. |
| `Open(Create + Exclusive)` | Resolve only the parent. Ask the backend to create at the literal final name. Every occupied slot gives `ErrExist`. |
| `Lstat`, `Lookup`, `ReadlinkAt`, `RemoveAt`, `RemoveAll` | Resolve the parent and operate on the entry. `RemoveAll` also treats links encountered while descending as leaves. |
| `RenameAt`, `MkdirAt`, `CreateSymlinkAt` | Resolve each parent and leave its final name unexpanded. `MkdirAt` and `CreateSymlinkAt` return `ErrExist` for an occupied slot. Rename applies its replacement policy. |
| `MkdirAll` | Resolve existing components as directories under the selected link policy. Create missing directories in order. An existing directory, including the root, succeeds. |
| `Copy` | By default, reject traversal through either operand’s links. A missing literal destination can be created. See [single-file copy](#single-file-copy) for overrides and collision rules. |
| `WriteFileAtomic` | Resolve the parent. Reject an observed final link with `ErrSymlink`. A directory gives `ErrIsDir`. At a regular file or vacant slot call `gofs.WriteAtomic`. The backend rechecks the slot at commit. |
| `WriteFilePreferAtomic` | Apply the same parent resolution and final-link rule as `WriteFileAtomic`. If atomic publication is unsupported, open the literal slot for an ordinary regular-file write under the [write policy](#writing-with-preferred-atomic-visibility). |

For `Stat`, return the metadata from the final successful lookup that satisfied
the link policy. Reusing that observation avoids a second lookup. If an
implementation does look again, apply the same final-link policy to the new
observation and retain the remaining hop budget. In default mode a successful
`Stat` on a final name cannot report `KindSymlink`. `Lstat` at that same name
can.

For example, suppose `/alias` points to the missing name `/new`. The default
`WriteFile("/alias", …)` returns `ErrSymlink`. With `FollowSymlinks` it creates
`/new`. An exclusive create at `/alias` returns `ErrExist` under either policy.
All three preserve the link itself.

Keep the resolver’s stack in virtual components. Pop it for `..` and reset it
for an allowed absolute target. Never send stored link text, a host absolute
path or a native `..` to the kernel for expansion. Issue each lookup and the
final backend call through the original receiving view, even when a helper has
already inspected a directory or followed a link. A resolved `Path` remains a
name. The final backend call enforces no-follow again. If a component changes to
a link, an operation that would traverse it fails. An entry operation may act on
a replacement entry, and an ordinary directory may replace another directory
between calls. Any retry of a changed lookup must be bounded. See
[interpreting failure](#interpreting-failure) for the retry rule after
submission.

### Common helpers

These helpers belong to `gofs`. Several path-expression helpers add `At` to
the corresponding core method name. For example,
`view.Remove(ctx, path)` takes a parsed `Path`, while
`gofs.RemoveAt(ctx, view, cwd, input, opts)` resolves the input’s parent before
removing the entry. Shared `Options` governs resolution. `WalkOptions`,
`CopyOptions` and `OpenOptions` carry operation-specific settings.

See the [core interfaces](#core-interfaces) for direct methods and the
[public helper index](#public-helper-index) for path utilities, expression
helpers and extension dispatch.

All three file-writing helpers forward `security` to the destination operation.
`MkdirAll` applies it to each newly created directory and leaves existing
ancestors untouched.

- `ReadFile` and `ReadFileLimit` open with `Read + RegularOnly`, read through
  exact EOF for success and check close. Return a nil byte slice on any
  error, including a late integrity check or close failure. A complete
  byte sequence can still fail validation. Use a stream to consume partial
  data. The collecting `ReadDir` helper preserves completed entries because
  each describes a separate observation.
- `WriteFile` opens with
  `Write + Create + Truncate + RegularOnly`. A failure can leave partial
  contents. It reports write and close errors. `WriteFileAtomic` requires
  [atomic visibility](#7-visibility-durability-and-remote-failures).
- `MkdirAll` handles one component at a time. If its own `Mkdir` reports
  `ErrExist / EffectNone`, re-resolve that component under the selected symlink
  policy and continue only if it is a directory. An uncertain create or an
  incidental collision in a cause ends the helper. Include any earlier
  directories created in its effect. Apply the requested policy immediately
  and never add temporary permissions. For example, with `WithMode(0400)`
  and ordinary Unix owner rights, `MkdirAll("/a/b")` can create `/a` and
  then fail with `ErrPermission / EffectPartial`. The new parent lacks
  search and write permission. Use a directory mode such as `0700` when
  the owner must create descendants.
- `RemoveAll` removes a tree using the [recursive removal rules](#recursive-removal).
- [Walk](#walking-a-tree) visits links as leaves by default.

Treat a directory listing as a source of child names for recursion. A walk,
recursive removal or copy that acts on a child by path must resolve that path
again from the supplied view. An internal directory handle confers only its
enumeration rights. Explicit symlink expansion also hands a canonical virtual
path back to that view for a fresh no-follow call.

The
[proposed configured `View`](#reusing-a-working-directory-and-traversal-policy)
bundles the backend, CWD and resolution options for repeated calls. Helpers
close each handle they use internally exactly once on every exit and report
cleanup errors alongside operation errors. A successful `Open` transfers the
handle to the caller. Preserve simultaneous failures with `errors.Join` as the
cause of an enclosing `OpError`. Report a nil code and the effect established
for the helper. A helper that created, truncated, removed or published anything
accounts for those effects even if its last primitive returned a bare refusal. A
close error after a successful read belongs to cleanup. Preserve it with its
origin so a caller cannot mistake it for absence at open.
[Go error handling](https://pkg.go.dev/errors#Join)

#### Creating and binding a subview

The proposed `MkdirAllSub` runs the `MkdirAll` walk and acquires `Sub` on
the resulting canonical path through the original view. Preserve the same
link budget, creation policy and wrapper restrictions. A successful result
owns a separately closable view of the directory selected by `Sub`.
Another actor can replace a directory between creation and acquisition.
The result can therefore bind a replacement directory. A replacement link
cannot redirect the final core call.

Return a nil view on failure. Preserve the whole walk's effect. If only the
final acquisition fails, report `EffectApplied` when this call completed
the requested creation and `EffectNone` when everything already existed.
Leave created directories in place. Test independent lifetime after parent
close, name reuse before and after acquisition, partial creation and a
failed final handoff.

### Recursive removal

```go
type RemoveAllOptions struct {
    Resolution  Options
    CrossMounts bool
}
```

`RemoveAll` resolves the input's parent using `Resolution`. A request to
remove the view root always returns `ErrPermission` before deleting any
children. By default check `Info.MountProtected` on each literal lookup
before listing or removing the entry. Refuse a protected entry with
`ErrPermission`. With a configured mount at `/work/cache`, requests for
`/work` and `/work/cache` both fail before deleting anything. An explicit
request for `/work/cache/old` removes that ordinary subtree under the
child's rules. Native mount layout remains the caller's responsibility.

`CrossMounts: true` permits descent into protected directories. It grants
no authority to remove a mount point or its required ancestors. Removing
`/work/cache` with this option can delete its writable contents and then
fail with `ErrPermission` when removing the directory itself. To delete
only a subtree inside a mount, name that subtree directly.

1. Inspect the final entry and each descendant through the original receiving
   view with core no-follow calls. Remove links as leaves. If a directory
   becomes a symlink, a subsequent lookup can fail or a single-entry removal can
   remove the link. Its target survives.
2. Collect each directory listing and close its cursor before removing children.
   A failed listing or close stops the helper before it uses any entries
   from that listing. Independent insertion can leave
   the final directory nonempty and cause `ErrNotEmpty`.
3. Accept `ErrNotExist / EffectNone` only from the lookup or single-entry
   removal that establishes the requested entry or its parent is already absent.
   This includes a child that disappears during descent. A missing working
   directory during relative resolution, an incomplete listing and a cleanup
   error propagate to the caller.
4. Report the effect of the whole call. Children removed before a later error
   stay removed. This includes deletions explicitly allowed by `CrossMounts`
   below a [protected mount entry](#6-mounts-and-composite-namespaces).

### Choosing a file-writing helper

| Helper | Final symlink | What another reader may observe |
| --- | --- | --- |
| `WriteFile` | Reject by default. Explicit following permits creation at a dangling target. | The regular file can be empty or partially written during the update or after failure. |
| `WriteFileAtomic` | Reject the link at the literal slot. | A fresh open selects the old or complete new file. Unsupported publication returns an error. |
| `WriteFilePreferAtomic` | Reject the link under either procedure. | Try atomic publication first. Only a confirmed unsupported refusal permits an ordinary in-place write. |

All three report write and close failures that occur in their procedure. A
successful write alone provides no portable crash-durability guarantee.

### Walking a tree

```go
type WalkVisitor interface {
    Visit(path Path, info Info) error
}

type WalkSkipReporter interface {
    Skipped(path Path, cause error)
}

type WalkOptions struct {
    Resolution           Options
    FollowDirectoryLinks bool
    OnSkip               WalkSkipReporter // A nil interface selects strict traversal.
}

func Walk(ctx context.Context, view FS, root Path, visitor WalkVisitor, opts WalkOptions) error
```

Visit the root once, then visit each directory's descendants depth-first. Call
`visitor.Visit` before opening a directory. Both visitor and optional reporter
are borrowed for the call. Their methods run synchronously, serially, outside
filesystem locks and may re-enter the view. The walker retains neither interface
after return. The visitor can retain the path and metadata snapshots. The
reporter receives the actual traversal error, including its diagnostic cause.
Sibling order is unspecified. Report the paths as reached from the walk root,
including any link names in that path. For a link, pass the link's own metadata.
By default every encountered link, including a link at the walk root, is a leaf.

Recognize the exact [Go walk controls](https://pkg.go.dev/io/fs#WalkDirFunc)
only from `Visit`. Returning `fs.SkipDir` for a directory skips its subtree
before opening it. For a non-directory, including a link reported with its
own metadata, skip the rest of the containing directory without expanding
that entry. At the walk root either case ends the walk. Returning
`fs.SkipAll` anywhere ends the entire walk. Both controls are successful
and produce no `Skipped` notification. Close every owned cursor on exit
and propagate cleanup failures. Wrapped or joined controls remain visitor
errors, and the same sentinels from filesystem operations are errors.

With `FollowDirectoryLinks: true` and `Resolution.Symlinks` set to
`FollowSymlinks`, visit the link once, resolve its target, and descend only if
the target is a directory. A dangling target produces a lookup error at the
link's walk path. Each branch inherits the hops already spent reaching its
parent. Charge each newly expanded link, restore the parent's budget when
returning to a sibling, and return `ErrSymlinkLoop` when an expansion exceeds
the limit. This bounds a link back to an ancestor without requiring directory
identities. A non-link directory descent costs no hop. A missing visitor, a
typed-nil visitor or reporter, or a request to both follow directory links and
reject symlink traversal gives `ErrInvalidOptions` before traversal begins.

| Condition | Walk outcome |
| --- | --- |
| Descendant lookup, open or enumeration returns `ErrNotExist` or `ErrPermission` and cleanup succeeds | By default, return the error. With a reporter, call `opts.OnSkip.Skipped(path, cause)` with the affected walk path and cause, then continue with reachable siblings. A late listing error identifies the incomplete directory. Already delivered visits stand. |
| Root lookup, open or enumeration fails | Return the error, including when `OnSkip` is set. |
| Other visitor error, cancellation, close failure, or any other traversal error | Stop and return the error. A visitor's own `ErrPermission` is still a visitor error. Check cancellation before continuing after a skip. |

Use `gofs.Classify` on the descendant traversal error at the point where it
occurred. Skip only a confirmed `ErrNotExist` or `ErrPermission` with
`EffectNone` for that traversal under the declared policy. Treat an unclassified
or mixed error as terminal. For a failed listing, close the owned cursor before
invoking `OnSkip.Skipped` for that failure. If close fails too, stop, preserve
both causes, and report `nil / EffectNone` for the read-only walk. Report a
visitor failure at the `Visit` return with a nil code. Changes the visitor makes
in independent calls belong to the visitor. A nil return with `OnSkip` means the
walk completed under the requested policy. Each `Skipped` call identifies an
omission caused by a traversal failure. Directory enumeration under
concurrent changes can also miss entries without reporting an error.

### Writing with preferred atomic visibility

Choose `WriteFilePreferAtomic` when readers may see an update in progress. The
helper resolves the parent, checks the literal destination under the
`WriteFileAtomic` rules, and calls `gofs.WriteAtomic` with a reader over the
supplied bytes. It keeps the canonical path and creation settings for fallback.
Each primitive enforces no-follow again. A concurrently replaced parent
directory can change which slot that path selects.

`WriteFilePreferAtomic`, `WriteStreamPreferAtomic` and `CopyFilePreferAtomic`
return `(atomic bool, err error)`. With a nil error, true means atomic
publication and false means an ordinary write. On error, return true
only if atomic publication is confirmed, including `EffectApplied` from
the atomic operation or a later cleanup failure after atomic success.
Return false for failures before publication, an uncertain commit, or
any ordinary attempt, even if the ordinary write fully applied. Always
check the error. A false flag alone cannot establish whether the
destination changed.

| Atomic operation outcome | `WriteFilePreferAtomic` behavior |
| --- | --- |
| `gofs.WriteAtomic` succeeds | Return `true, nil`. |
| The atomic call itself classifies as `ErrNotSupported / EffectNone` and the context is still live | Make one ordinary `Open` with `Write + Create + Truncate + RegularOnly` on the resolved literal path using the original security. On success write the original bytes from the beginning and check close. A refusal from that open ends this v1 helper. The proposed [`WriteFilePortable`](#copying-opening-and-overwriting-regular-files) has a separate contract for trying other open modes. |
| The atomic call returns any other error, or the context expires before fallback | Return the applicable error. If the refusal was definitive but the context has since expired, report the context error with `EffectNone`. A denial, mixed failure or lost commit acknowledgement ends the operation. |

If the ordinary open succeeds at an existing file, hard links and open readers
can observe the in-place update under their usual visibility rules. Propagate
its open, write or close error with the effect of the whole helper.

### Single-file copy

`gofs.Copy` takes one source and one exact destination. Both paths are absolute
within their respective views. With `CopyOptions{}`, both paths reject symlink
traversal. An ordinary regular-file source can be copied to a vacant name or
over an existing regular file in place. Existing destination hard links see the
new contents. To copy through links, set `Resolution.Symlinks` to
`FollowSymlinks`. With the default final-component settings, a source link then
selects its regular-file target, a destination link to an existing regular file
stays in place, and a dangling destination link can create its target under
an existing parent, just as with `WriteFile`. The
[directory requirement](#resolution-order) on a trailing slash still
applies. To copy into a directory, pass the full destination filename.
A directory operand gives `ErrIsDir` and a special file gives
`ErrNotSupported` in the default mode.
[GNU Coreutils, cp invocation](https://www.gnu.org/software/coreutils/manual/html_node/cp-invocation.html)

```go
type CopySourceLink uint8
const (
    FollowSourceLink CopySourceLink = iota // Subject to Resolution.Symlinks.
    RejectSourceLink
    PreserveSourceLink
)

type CopyDestinationLink uint8
const (
    FollowDestinationLink CopyDestinationLink = iota // Subject to Resolution.Symlinks.
    RejectDestinationLink
    FollowExistingTarget
)

type CopyOptions struct {
    NoClobber                bool
    SourceLink               CopySourceLink
    DestinationLink          CopyDestinationLink
    DestinationLinkDirectory bool // Directory hint when creating a copy of a source link.
    Resolution               Options
    Security                 CreateSecurity // Applies only to newly created entries.
}
```

| Option | Behavior |
| --- | --- |
| `NoClobber: true` | Reserve the literal destination with exclusive creation. Any occupied name, including a directory or dangling symlink, gives `ErrExist`. The helper addresses the literal destination in this mode. |
| `SourceLink: RejectSourceLink` | A final source symlink gives `ErrSymlink`. |
| `SourceLink: PreserveSourceLink` | For a final source symlink, read its stored target and create a symlink with those exact bytes at the literal destination. This operation requires a vacant slot even when `NoClobber` is false. An occupied destination gives `ErrExist`. Dangling source links can be copied. A regular source uses the ordinary file-copy rules. |
| `DestinationLink: RejectDestinationLink` | A final destination symlink gives `ErrSymlink` when copying regular-file contents in overwrite mode. |
| `DestinationLink: FollowExistingTarget` | With explicit following, require a final destination link to resolve to an existing file. A dangling link gives `ErrNotExist`. A vacant literal name can still be created. |
| `Resolution` and `Security` | Resolve each operand in its own view with its own hop budget. `RejectSymlinks` refuses any link that would need traversal. Reading a link for preservation and testing literal occupancy require no final-link traversal. New entries use destination creation defaults unless explicit settings are supplied. Overwrites retain the existing file’s ownership and access policy, subject to native write rules. |

Validate both paths and all options before mutation. Unknown enum values give
`ErrInvalidOptions`. Resolve the source first. A missing or dangling source in
follow mode gives `ErrNotExist`. For link preservation, call `FS.Readlink` on
the source and pass its exact result to `FS.CreateSymlink` at the destination.
Pass `SymlinkOptions{Security: opts.Security, Directory: opts.DestinationLinkDirectory}`.
This preserves the link text and lets callers choose the destination's
native link kind. On Windows the default creates a file symlink. Set
`DestinationLinkDirectory: true` for a directory symlink, including one with
a dangling target. `Copy` does not probe the target or infer its kind from the
source. The hint applies only when creating a copy of a symlink and has no
effect on backends with a single link kind.
A caller assigning ownership across principal authorities supplies explicitly
mapped destination principals. Principal identity governs ownership. `FileID`
governs object comparison.

**Opening the destination.** Keep the source open with `Read + RegularOnly`.
After resolving the destination parent, choose the primitive from the final name
and the requested policy. The table assumes a regular-file source and a live,
authorized view.

| Destination and policy | Operation | Result if the namespace changes |
| --- | --- | --- |
| Any literal final name, `NoClobber` | Open that name with `Write + Create + Exclusive + RegularOnly`. Apply `Security` at insertion. | An occupied slot gives `ErrExist`. Leave its occupant intact. |
| Vacant literal final name, overwrite allowed | Use the same exclusive open. A new object is distinct from the live source by construction. | On a confirmed collision at this insertion, re-resolve the destination within the retry budget. |
| Existing regular file, including a target selected under a permitted final-link policy | Open the resolved file with `Write + RegularOnly`, then compare the live handles as described below. | A missing target at open gives `ErrNotExist`. A replacement file must pass the same identity check. |
| Dangling final link, explicit following enabled | For a vacant file target under an existing parent, default to exclusive creation with `Security`. A target requiring a missing directory gives `ErrNotExist`. `FollowExistingTarget` gives `ErrNotExist`. | A confirmed collision on the permitted create goes through bounded re-resolution. The literal link stays in place. |

Default traversal rejects a final destination link in overwrite mode. Explicit
`RejectDestinationLink` also rejects it when intermediate links may be followed.
A link in the **parent** is governed by the traversal policy. Following a parent
link to a directory still permits creation of a vacant literal child. A link at
the **final name** invokes the destination-link policy in the table. With
`PreserveSourceLink` and a symlink source, use the earlier link-creation rule.

Only `ErrExist / EffectNone` from the helper's own exclusive destination open
permits the overwrite retry. Keep the source handle open, check the context and
return the last collision if the budget runs out and cleanup succeeds. A
backend's nonexclusive `Open(Create)` has a separate collision budget and
reports `ErrConflict` on exhaustion.

**Overwriting an existing file.** The helper owns the same-file decision and
sequences the following steps.

1. Open the destination with `Write + RegularOnly`. Leave `Create`, `Append`,
   and the open-time `Truncate` flag clear. Hold both source and destination
   handles until cleanup.
2. Call `gofs.Identity` on each handle and propagate either error. In a shared
   identity domain compare object IDs. Equal IDs give `ErrSameFile`. Unequal IDs
   identify distinct objects. If the domains differ, v1 returns
   `ErrNotSupported` before truncation. The API supplies no trusted cross-domain
   comparison. Independent adapters that can identify the same objects may
   expose a common identity domain. Different paths, mount instances and domain
   labels alone cannot prove distinctness.
3. Once the objects are known to be distinct, call `dst.Truncate(ctx, 0)`.
   An unsupported refusal leaves the contents intact. After success, write
   through that same handle, already positioned at offset zero. Reopening the
   destination by path here could select an alias installed after the
   comparison.

The vacant-slot branch needs neither identity nor handle truncation.

If identity is unavailable for an existing destination, keep the in-place
copy refusal. Reading the source first would still allow a later write
failure to damage the source through a hard link. When the caller accepts
replacement or rewriting an alias, the proposed
[`CopyFilePreferAtomic`](#copying-opening-and-overwriting-regular-files)
captures and closes a bounded source before touching the destination.
It has different alias and failure semantics, so `Copy` never switches to
it implicitly.

**Transferring bytes.** Process a positive read count before its accompanying
error. Write the returned prefix and record the actual write count. Exact
`io.EOF` then completes input. A different read error fails the copy even when
the total read matches an advertised length. If writing that prefix also fails,
retain both errors. Treat a short write with a nil error as `io.ErrShortWrite`.
If destination acquisition fails, close the source. Once both opens succeed,
close the destination and then the source on every exit, including when
destination close fails. Include independent close failures in the helper's
error. [Go reader and writer contracts](https://pkg.go.dev/io#Reader)

Success copies the byte sequence read. Concurrent changes to the source can
affect that sequence because an ordinary open provides no portable snapshot. A
failed copy can leave a new or overwritten file partial. A lost close
acknowledgement can leave the outcome unknown. An ordinary copy promises neither
atomic publication nor rollback. A caller building a move between independent
views must handle deletion separately, including the possibility that the source
name has been reused. For paths reachable through a common composite view, the
proposed [move helper](#moving-an-entry-across-mounts) defines when the copy may
be followed by removal.

The [public helper index](#public-helper-index) lists the helper signatures. The
[fallback table](#fallback-coverage-by-feature) gives the minimum guarantee of
each proposed alternative.

## 5. Backend implementations

### In-memory reference

`mem.NewMemory()` starts with an empty root directory and a tree of nodes. A
directory owns a map from names to children, a regular file owns its data, and a
link stores its uninterpreted `LinkTarget`. A subview holds a reference to its
root directory node. An opened file holds a reference to its file node and owns
its stream offset and access mode.

The creating handle retains its requested access. Subsequent opens check
the stored owner bits, including when read access is implicit. For example,
with explicit mode `0000` the creator can still write through a handle
opened for writing. Reopening that file gives `ErrPermission`.

One shared `sync.RWMutex` is sufficient for an initial implementation. All views
of the same tree share it. Hold the write lock through each namespace mutation,
including checking a rename destination or inserting an exclusively created
file. At `OpenDir`, copy the entries and their metadata under the read lock,
including the two optional principal values. Release the lock and sort the
snapshot by raw name bytes. `OpenDir` uses memory proportional to the
entire directory, even for a single-entry read. Serve batches from that
snapshot. A first read that takes every entry can transfer the array
directly. When a read splits the snapshot, copy each batch into its own
array, including the final remainder. A caller retaining one small batch
can then release the rest by closing or draining the cursor. An unchanged
tree yields the same sequence across opens, insertion orders and batch sizes.
Synchronize file contents across handles and document how each handle protects
its offset. Renaming or unlinking an entry preserves identity for outstanding
handles.

The memory backend can implement link creation and reading, seeking, and atomic
replacement directly. For an atomic write, validate the arguments, lifetime,
view policy and root refusal before reading the source. For a permitted non-root
destination, consume the caller’s reader into private storage before taking the
tree write lock. Under the lock, check the current destination, apply its
creation or replacement policy and install the completed node. Calling a reader
while holding the tree lock could deadlock on a read from the same tree.
Existing open handles retain the old node. The ordinary volatile memory backend
omits persistence operations. A test backend may implement the same barriers
against a declared simulated storage and failure model so an engine can exercise
recovery through the production API.

### Read-only archive images

A caller mounts a release bundle, lists `/docs`, and opens two files in either
order. Each open starts at byte zero. A caller that only wants to visit the next
record can use a format reader directly. The adapter indexes the members at
construction and shares that index across views and handles.

#### Binding the image

The proposed `fsarchive` subpackage accepts three explicit formats, `Tar`,
`TarGzip` and `ZIP`.

```go
func Open(ctx context.Context, src io.Reader, format Format, limits Limits) (gofs.FS, error)
```

The caller owns `src` on every return. During construction the adapter captures
the supplied byte sequence in private, bounded storage. On success the caller
can close, replace or reuse the source immediately. This gives a snapshot of the
bytes received. A caller requiring a particular publisher revision must supply
that revision. An implementation can avoid a copy when it privately owns an
immutable backing object for the full lifetime. An open descriptor, a length or
an `io.ReaderAt` alone cannot prevent in-place modification.

| Input profile | Work before returning the root | Independent regular-file opens |
| --- | --- | --- |
| Uncompressed tar | Scan headers and padding to the end of the image. Record each admitted regular member’s payload offset and logical length in the pinned tar bytes. | Give each handle its own bounded section and position. |
| gzip-compressed tar | Inflate one gzip member to a private tar spool and validate the gzip trailer. Apply the same tar index to the inflated bytes. | Read sections of the retained tar spool. Offsets refer to the decompressed tar. |
| Single-disk ZIP, Store or Deflate | Index the central directory. Reconcile each entry with its local header, payload range and any trailing data descriptor. Keep the original ZIP bytes pinned. | A stored member can use a bounded section after a CRC check. Each deflated open gets its own decoder. |

**Tar framing.** Verify header checksums, complete member extents, block padding
and two zero end blocks. Accept additional zero padding. Reject trailing garbage
as malformed and decline a recognizable concatenated archive or additional gzip
member as unsupported. Consume the gzip trailer even when the inner tar parser
has already reached its end blocks.
[libarchive tar format](https://manpages.debian.org/bookworm/libarchive-dev/tar.5.en.html)
· [Go gzip reader](https://pkg.go.dev/compress/gzip#Reader.Close)

**ZIP framing.** Check single-disk ZIP64 sizes, counts and offsets where
supplied, even for small members. Require names, methods and relevant flags to
agree across headers. Without a data descriptor, reconcile the local and central
sizes and CRC directly. With the data-descriptor flag set, allow the specified
local placeholders and check the descriptor against the central CRC and sizes,
with or without its signature. Check that member extents fit the source, are
disjoint and do not overlap the central directory. Check central-directory
bounds and entry count as well. Reject an ambiguous descriptor.
[PKWARE APPNOTE §§4.3.9 and 4.5.3](https://pkware.cachefly.net/webdocs/casestudies/APPNOTE.TXT)

Construction publishes the root only after the complete namespace, hard-link
bindings, symlink data, ranges and supported feature set have passed admission.
A late failure discards the index and releases private storage. Use anonymous or
privately created spool files. Member names are keys in the index and never
select host paths. Keep the backing until the last view, directory cursor or
file that needs it closes. Synchronize reference acquisition with close so a
concurrent open gets a live reference or `ErrClosed`. A subview binds an indexed
directory node and re-roots traversal there. Each directory cursor owns a
position in that node’s immediate children. An acquired cursor can continue to
EOF after its opening view closes.
[Directory batch and EOF rules](#directory-enumeration) ·
[Go tar reader](https://pkg.go.dev/archive/tar#Reader) ·
[Go ZIP reader](https://pkg.go.dev/archive/zip#NewReader)

#### Building the namespace

**Tar.** Before validating member names, assemble the ustar prefix and name and
consume GNU long-name or long-link records. Apply per-member PAX fields such as
`path`, `linkpath` and `size` before indexing. If competing extensions assign
different effective values to the same field, reject the ambiguity. The baseline
declines global PAX headers and extensions with unsupported name, kind or layout
semantics. Control records have no directory entries of their own.
[Go tar header](https://pkg.go.dev/archive/tar#Header)

**ZIP.** Use the central filename bytes. Require valid UTF-8 when bit 11
declares it. Otherwise preserve the raw bytes in `Name`. This byte-oriented
profile has one spelling even when a ZIP includes a Unicode path extra field.
Use the entry table directly and apply this grammar independently of the host OS
and Go path-check settings. Go’s `zip.Reader.Open` uses a cleaned namespace with
different spelling rules.
[PKWARE APPNOTE §§4.3–4.5 and Appendix D](https://pkware.cachefly.net/webdocs/casestudies/APPNOTE.TXT)
· [Go ZIP directory implementation](https://go.dev/src/archive/zip/reader.go)

| Member records | Image rule |
| --- | --- |
| Relative member name | Split on literal slash and validate each component as a core `Name`. Reject empty names, leading slash, NUL, repeated separators and interior `.` or any `..` component. Preserve case and Unicode spelling. In tar, backslash and colon are ordinary bytes. In ZIP, reject backslash and an initial ASCII drive-letter prefix. |
| Directory markers | Accept a final slash only on a directory and remove exactly that marker. For tar, accept one leading `./` on a member and either `.` or `./` as an explicit root directory. Test absolute and empty spellings before removing markers. Validate every remaining component, including an empty component left by an extra slash. An empty archive with valid framing exposes an empty root. |
| Missing parent records | Intern one directory per prefix. A single explicit directory record may supply metadata for that node before or after its children. It keeps its children and appears once in its parent. |
| Repeated name or incompatible kind | Reject the whole image on a second explicit record at the same canonical path, including two explicit root or directory records, or tar `x` and `./x`. Reject a non-directory at a required prefix in either record order, including a symlink with children. |

For example, tar records `./docs/readme`, `docs/`, and `empty/` produce two root
children. `Sub("/docs")` exposes `/readme`. If a subsequent record also defines
`docs/readme`, construction fails and no caller observes the earlier tree.
Updated tar archives with repeated members require a separately specified
history or overlay policy.

#### Member kinds and metadata

| Record kind | Visible result |
| --- | --- |
| Regular file or directory | `Lstat` and the parent’s listing agree on kind and metadata. Report stored mode bits only when the producer’s encoding defines them, even if they include write permission. The image grants read access independently. Report a timestamp at its recorded precision when its time basis is known. Synthetic directories carry unknown size, time, mode and principals. |
| Tar symlink or recognized Unix ZIP symlink | Return `KindSymlink`. Store the effective tar link text, or fully decode and CRC-check the ZIP link payload under the target-length limit at admission. `Readlink` returns those exact bytes, including dangling, relative and absolute targets. Core traversal yields `ErrSymlink`. Only the helper interprets target syntax and hop limits. |
| Tar hard link | Resolve the effective link name as a member name from the **archive root**. After all names are indexed, bind each link, including a forward reference, to its final regular-file object. Follow only hard-link records in this pass. Reject absent targets, cycles, symlink or directory targets, and hard-link records carrying data. Every alias reports the referent’s metadata and reads its bytes, including from a subview that contains only the alias. |
| Known FIFO or device record | List as `KindOther`. Opening it for reading returns `ErrNotSupported`. Keep all access inside the image. |
| Unsupported feature | Decline the image with `ErrNotSupported` for recognized features outside this profile, including sparse tar, encrypted or multi-disk ZIP, or an unsupported compression method. A solid archive such as 7z can use a bounded spool of the decoded block and member ranges. Qualify that layout separately before offering independent opens. [7z format](https://www.7-zip.org/7z.html) |

Tar IDs may be reported as `unix-uid` and `unix-gid` in an image-specific
authority. They convey provenance. Applying them to another backend requires
explicit mapping. For ZIP, interpret type and mode only under a recognized
creator convention. A slash directory marker must agree with any explicit type
bits. A ZIP without type metadata supports ordinary files and slash-marked
directories with unknown mode. An explicit directory has zero logical payload.
For compatibility accept a Deflate encoding of an empty directory after
verifying it decodes to zero bytes with the expected CRC. Reject a directory
carrying logical file data. Return independent copies of metadata exposed
through pointers.

#### Reads, rights and failure

| Read operation | Guarantee in this profile |
| --- | --- |
| `Open(Read)`, `RegularOnly`, `Coherent` | Admit regular files at any depth. Grant `Read + Coherent` on admitted regular files because every handle sees one immutable revision. On a read open, a directory gives `ErrIsDir`, a final symlink gives `ErrSymlink`, and unsupported special-file access gives `ErrNotSupported`. Each file has an independent stream offset. Callers serialize operations that share the stream cursor. |
| Tar, inflated tar, or ZIP Store | Report the checked logical size. Offer `Size`, `io.ReaderAt` and `io.Seeker` over the member only. For Store, first check equality of compressed and logical sizes and verify the complete member CRC before returning a handle, even for empty files. Cache successful verification against the immutable member. An overlong `ReadAt` returns the bytes available and `io.EOF` without crossing into padding or the next member. It preserves the stream cursor. |
| ZIP Deflate | Stream with a fresh decoder. Reject excess output before delivering it beyond the declared length. Verify the final compressed extent, decoded length and CRC through EOF. An early close releases the decoder without draining or certifying the unread suffix. The central directory supplies a declared size. The baseline reserves known size for checked lengths, so it reports `SizeKnown=false` for these files and returns `ErrNotSupported` from `Size`. It omits `io.ReaderAt` and `io.Seeker`. A separately qualified implementation can support all three after acquiring a bounded, verified decoded copy. |
| Mutations | For valid requests on a live image, deny `Open` with `Write` or `Create` (including `Read + Create`) with `ErrPermission` before lookup. On the view, implement policy denial for namespace and metadata mutations and for `CheckDirSync` and `SyncDir`. On the file, deny `Truncate`, `Sync` and `TryLockExclusive` with `ErrPermission`. A denied `WriteAtomic` consumes no input. Open files reject `Write` with zero bytes and `ErrPermission`, and omit `io.WriterAt`. Apply the existing validation, closure and absent-method rules. |

`gofs.Identity` returns one opaque domain for the captured image and one object
ID per regular-file node, shared by its hard links. Views and wrappers over that
image preserve the pair. A separately captured image gets its own domain. A copy
to a vacant writable slot succeeds through exclusive creation and needs no
identity comparison. Overwriting an existing file in a different domain returns
`ErrNotSupported` before truncation. [Single-file copy](#single-file-copy)

EOF on a sequential ZIP read through the complete member means the size and CRC
checks completed. If a decoder produces bytes and then detects corruption,
preserve the count and deliver the error on that read or the next. A checksum
failure is terminal for that stream. `gofs.ReadFile` returns a nil slice on that
error. A streaming copy can already have written part of its destination.
Ordinary tar provides header checksums only. CRC checks detect accidental
corruption. [Go ZIP checksum reader](https://go.dev/src/archive/zip/reader.go) ·
[libarchive tar format](https://manpages.debian.org/bookworm/libarchive-dev/tar.5.en.html)

Bound resource use before allocating index nodes or accepting declared lengths.
`Limits{}` selects documented finite defaults. Count input bytes, retained spool
bytes, records including control headers, synthesized nodes, total name and
metadata bytes, depth, link length, and per-member and total logical bytes. Use
checked arithmetic for offsets, lengths, padding and conversions to `int64`.
Enforce decoded-output limits while bytes are produced as well as against
declarations. Count each distinct payload once toward the image’s logical total
and each alias toward the node and name limits. Resolve hard-link chains with
visited states and reuse the resulting object binding.

Share the concurrent-decoder and live-spool budgets across the image and all
subviews. An open that cannot reserve a decoder returns `ErrLimit` without
disturbing other handles. Release the reservation when decoding ends or the
handle closes. Apply limits during capture, parsing and decompression, before
calling a library routine that could allocate from unchecked counts. Check
context between chunks and release reservations on cancellation and close. An
arbitrary blocked read on caller-owned input can return control only when the
source unblocks. A context that expires after construction leaves issued handles
usable.

Preserve the failing phase and member spelling in archive errors when known.
Invalid member spellings in the image have primary code `fsarchive.ErrFormat`
and retain the path or name validation error as a cause. Malformed framing, name
conflicts, invalid hard-link bindings, truncated data and checksum failures
match the adapter’s `ErrFormat`. Preserve more specific causes such as a
checksum error or `io.ErrUnexpectedEOF` when available. Exceeding a configured
budget matches the adapter’s `ErrLimit`. Invalid constructor options give
`gofs.ErrInvalidOptions`. A non-EOF error from the caller's source while
capturing the image has a nil constructor code and `EffectNone`, even if the
source supplies an archive sentinel. Preserve the source or cancellation cause.
Only a lookup of an absent name in an admitted tree yields `ErrNotExist`.

### Native construction and traversal

Callers use `native.OpenLocal` on every supported OS. The `native` package
shares the public `LocalOptions` type across platforms and selects its
implementation at build time. Files such as `native_linux.go`,
`native_windows.go` and the planned `native_darwin.go` use Go’s OS filename
constraints for Linux, Windows and macOS respectively.

Passing `""` or `"/"` to `native.OpenLocal` selects the same root.
On Linux and macOS this is the process's filesystem root.
On Windows it is a [read-only directory of drives](#windows-virtual-root).
The empty string is special only at construction. A virtual `Path` still
requires a leading slash.

For any other `root`, require an absolute host directory. Accept one optional
trailing native separator after a final component. Preserve the volume root
and reject repeated separators. Do no other cleaning. Document how the host
path selects the initial directory, including symlink handling. After
construction, the acquired directory handle anchors all operations. For
example, the virtual path `/src/main.go` uses the same spelling whether the
host root is `C:\work` or `/srv/work`. A `Sub` repeats the selection within
the current view. Validated path strings alone cannot preserve directory
identity through concurrent renames.

Native backends accept any filesystem type that the host exposes through
the supported path and handle interfaces. Never gate an operation on a list
of filesystem names, magic values or tested deployments. Document the native
semantics needed by each operation. Check API availability and handle
reported errors. Do not run probes to test whether the filesystem tells the
truth. A read or ordinary write requires no support for unrelated operations
such as append, locking or durable publication.

| Platform | Implementation requirement and evidence |
| --- | --- |
| Linux | Bind the root once. Use a kernel-scoped lookup for each object acquisition and apply the [slot rules](#linux-namespace-mutations) to name changes. |
| macOS | Bind a directory descriptor. Use a scoped whole-path operation where available or walk literal directories from that descriptor. See the [Darwin operation mapping](#macos-operations). |
| Other Unix systems | Use the available descriptor-relative primitives and verify each advertised operation on that OS. The final open, mutation, or metadata call must preserve the no-follow decision. A preliminary metadata check cannot guarantee a later pathname lookup sees the same entry. |
| Windows | Select a bound drive from the [virtual root](#windows-virtual-root) or bind an [explicit host directory](#windows-roots-names-and-reparse-points). Resolve native components relative to that handle. |

Go's `os.Root`, introduced in Go 1.24, is a useful model for a rooted directory
handle. Its ordinary open permits in-root relative symlinks. The native backend
must check each traversed component with the no-follow primitives available on
that platform. Verify the chosen method on each supported platform. Return
`ErrNotSupported` for an operation or construction mode whose required
guarantees cannot be met. [Go package documentation](https://pkg.go.dev/os#Root)
· [Go's design discussion](https://go.dev/blog/osroot)

#### Binding an open directory

`native.OpenLocalFromFile` borrows an open native directory during construction.
The caller supplies the authority to that directory, including when its
original pathname has changed. Never resolve `dir.Name()`, reopen a host
pathname or change the process working directory. Do not read, seek or
close the input. Acquire an independently closable reference with the
platform's inheritance protections. Check the selected object's kind and
the same scoped lookup facilities required by `native.OpenLocal`. Each `OpenDir`
must acquire a fresh enumeration position.

Reject nil with `ErrInvalidOptions`. Linux gives the same result for a
zero-value `os.File`. On a supporting platform reject a closed file with
`ErrClosed` and a non-directory with `ErrNotDir`.
An unsupported construction mode gives `ErrNotSupported`. On every error
release acquired references, retain any cleanup failure and return a nil
view with `EffectNone`. Coordinate acquisition with close so a reused
descriptor number can never select an unrelated object.

Start on Linux with a close-on-exec duplicate taken while the input
descriptor is live. Probe scoped directory lookup of `.` relative to it.
Test ordinary and `O_PATH` directory inputs, a regular file, a literal
symlink descriptor, and closure during acquisition. Rename the directory
and reuse its old name before construction, then repeat after construction.
Verify the original marker, independent cursor positions and both close
orders. Apply these cases on each platform claiming the constructor.

### Native regular-file opens

For `RegularOnly`, `Truncate` and `Coherent`, including the opens used by
`WriteFile` and `Copy`, prefer a kernel type check or data access to the same
object already inspected through a metadata handle. When neither is available,
support existing regular files on shared trees with these checks.

1. Inspect the literal entry without following links. Reject an observed
   link, directory or special file before requesting stream access.
2. Open the existing name with no following, creation or truncation. Use
   nonblocking acquisition and suppress controlling-terminal acquisition
   where supported. Preserve requested access and append mode.
3. Check the actual opened handle. Close it on a kind mismatch or failed
   check. Restore normal blocking mode, preserving other flags. Close on
   failure. Check any requested coherence before changing the file.
4. Only a verified regular handle can be returned, read, written or truncated.
   Apply any requested truncation through that same handle.

A replacement regular file can win the second lookup. Even on a correct
filesystem, a substituted FIFO can briefly acquire a peer or a device can
react to being opened and closed. The checks prevent data I/O and truncation
on such objects. They cannot undo open-time effects or guarantee every device
opens without blocking. Callers that cannot tolerate those effects must keep
special files out of the tree or prevent concurrent substitution.
`EffectNone` describes the requested file or namespace change and gives no
guarantee about incidental device behavior.

Keep the original access policy and traversal constraints. A permission
denial, I/O failure or ambiguous result does not authorize a weaker retry.
Only confirmed absence of the virtual entry can lead to exclusive insertion.
Creating a new regular file exclusively needs no second lookup.

### Nested paths on macOS and Windows

An operation available on a direct child also accepts nested paths under
existing directories. Apply the same access, entry kind, creation and storage
rules at each depth. A missing ancestor gives `ErrNotExist`, an intermediate
link gives `ErrSymlink`, and an ordinary file used as a directory gives
`ErrNotDir`. An inability to lock out every concurrent rename is never by
itself a reason for `ErrNotSupported`.

Start each operation and each retry at the receiving root. Prefer one
root-relative native operation that enforces all required traversal and leaf
rules. Otherwise open one literal directory at a time, keep the selected
parent live through the final relative call, and release temporary handles on
every exit. Use a guard that prevents displacement where available. Keep the
interval between parent selection and use short. If a move is detected before
any effect, restart within a finite budget or report `ErrConflict`. Never replay
a change whose outcome is uncertain.

**What a concurrent rename can change.** If another process replaces
`/reports` before selection, `Open("/reports/file.txt")` can use the replacement
directory. If it moves the selected directory or an ancestor outside the view
during the call, the remaining walk can read or create a file there, bind a
subview there, or change an entry there. This can include a child added after
the move. A rename can be affected on either side. The same risk applies to
staging and cleanup. A fresh call resolves the path again. An issued handle
continues to refer to its selected object.

Document which operations prevent moves, which can continue through a moved
directory, and when the risk starts and ends. Callers needing strict
confinement must prevent competing moves for that interval. Use `Sub` when
the selected directory should remain the target wherever it moves. Continue
to enforce no-follow traversal, exclusive creation, requested access controls,
and any advertised atomicity or durability guarantees.

### Linux support at a glance

`native.OpenLocal("/srv/app", native.LocalOptions{})` selects an ordinary host directory.
Other processes may rename entries, change permissions or hold open handles. The
baseline makes no assumption that they use this Go package.

| Caller request on that view | Linux v1 decision for an authorized request |
| --- | --- |
| Read `/config/current`, inspect a link, or bind `Sub("/data")` | Select the full path from the receiving root in a single scoped lookup. The issued handle continues to refer to the selected object. |
| Create `/ready`, remove `/old`, or rename two children of the root | Operate on basenames relative to the bound root, subject to rights and support for the requested operation. |
| Create `/data/ready` | If `/data` exists, create with the full path from the view root. See the [rename race](#linux-namespace-mutations). An explicit `Sub("/data")` instead targets that directory wherever it moves. |
| Create a directory or link under `/data`, remove a child or rename into or out of it | Support nested names. Select each parent from the root and keep it open for the operation. A move can affect either side of a rename. |
| Open an existing file with `RegularOnly`, or run a helper that requires it | Prefer a kernel type check, then a pinned reopen. If both are unavailable, [check the entry and the opened descriptor](#regular-file-admission). |
| Request coherent I/O, an ownership lock, persistence, or atomic publication | Decide each guarantee for the opened object or destination storage. A process-wide “Linux supports it” bit cannot describe two different mounts in one view. |

For example, `gofs.MkdirAll` on `/data/cache` can create both components
through the original view. If a later call fails, the first directory
remains. Use `Sub` to target a specific directory wherever it moves.

### Linux path resolution

**Bind the root.** Map `""` to `"/"` before validation. Strip one optional
trailing slash after a component, keeping `/` intact and rejecting `//`.
Apply the canonical path grammar to the host bytes, including its checks for dot
components, redundant separators and NUL. Preserve non-UTF-8 names. Open the
process root `/` with `O_PATH | O_DIRECTORY | O_CLOEXEC`. For any other root,
strip its initial slash and select the full directory path relative to that fd
using the `Sub` operation below. Release the bootstrap reference on every exit
unless ownership transfers to the returned root. A constructor symlink gives
`ErrSymlink`. Verify the required resolver even when the requested root is `/`.

**Resolve from the receiving view.** For `/src/main.go`, submit `src/main.go` to
`openat2(rootFD, relative, how)` with `RESOLVE_BENEATH | RESOLVE_NO_SYMLINKS`
and `O_CLOEXEC`. Zero-initialize `open_how`, including `mode` for existing
opens. The resolver covers every component and rejects magic-link traversal.
Retain both flags on every retry. A full path that exceeds the kernel limit
returns the native length error. Splitting it across intermediate fds would
change the authority used for the final lookup.
[Linux scoped lookup](https://man7.org/linux/man-pages/man2/openat2.2.html)

| Request | Selection and result |
| --- | --- |
| `Sub` | Use `O_PATH \| O_DIRECTORY` on the full path. For `Sub("/")`, use an independent close-on-exec fd reference to the current directory. Search and read permission are checked as required by later operations. |
| `OpenDir` | Open a fresh `O_RDONLY \| O_DIRECTORY` description. At the root, open the literal internal name `.` relative to the bound fd. Duplicating a readable fd would share its directory offset. |
| `ReadDir` | Consume the selected cursor. Omit dot entries, copy raw name bytes and buffer unused records. For `DT_UNKNOWN` or additional fields, use `fstatat(cursorFD, basename, …, AT_SYMLINK_NOFOLLOW)`. Build one entry from one metadata observation. Skip a child that disappeared before inspection and keep reading to fill a batch or reach EOF. Retain uninspected names on cancellation. Latch other failures under the [cursor contract](#directory-enumeration). [Linux directory entries](https://man7.org/linux/man-pages/man3/readdir.3.html) |
| `Lstat`, `Readlink` | Select with `O_PATH \| O_NOFOLLOW`. This combination returns a descriptor for a final link itself. Inspect the fd with `statx` and `AT_EMPTY_PATH` or an equivalent descriptor stat. For a link, use `readlinkat(fd, "", …)`. Grow a full buffer and use the returned byte count. At the root, stat the bound fd directly. `Readlink("/")` gives `ErrNotSymlink`. [Reading a link](https://man7.org/linux/man-pages/man2/readlink.2.html) |
| `Chmod`, `Chown`, `SetModTime` | Select as for `Lstat`. Use a supported fd operation on that object. Use empty-path operations where supported. Examples are `fchmodat2` with `AT_EMPTY_PATH`, `fchownat` with `AT_EMPTY_PATH \| AT_SYMLINK_NOFOLLOW` and native `-1` for an omitted principal, and `utimensat` with the corresponding literal-entry flags and `UTIME_OMIT` for access time. Ordinary Linux symlink permissions are fixed. Check kernel support for each flag combination. [Mode](https://man7.org/linux/man-pages/man2/fchmodat.2.html) · [Owner](https://man7.org/linux/man-pages/man2/fchownat.2.html) · [Times](https://man7.org/linux/man-pages/man2/utimensat.2.html) |

A literal selection with `O_PATH | O_NOFOLLOW` can return the final link itself.
Interpret that fd according to the operation. `Lstat` inspects the link, while a
stream request rejects it. All virtual path components are resolved from the
bound root. A [descriptor reopen](#regular-file-admission) accepts only an
already-selected file and internal access flags.

**Descriptor lifetime.** A path call takes its own live reference before
releasing the view’s lifetime lock. One implementation duplicates the required
descriptors with `F_DUPFD_CLOEXEC` under that lock. `FS.Close` marks the view
closed, detaches its references and closes them once. Each in-flight call
releases its own references and reports any cleanup error with its result.
Release the lifetime lock before invoking a reader supplied to `WriteAtomic`.
The reader may itself close the view. A new directory cursor always needs a
fresh description with its own position.

A file owns its stream description. Mark the file closed to new calls, finish or
interrupt active I/O according to its documented concurrency policy, then close
its last reference. This also releases any description-owned lock before a
successful `File.Close` returns. Set close-on-exec at acquisition or
duplication. Keep raw fds and embedded `*os.File` out of exported method sets.
Even a failed native close ends local ownership. Retrying it could close a newly
reused descriptor.
[close(2)](https://man7.org/linux/man-pages/man2/close.2.html)

### Opening a Linux file

Validate options and view rights, then retain the root for the call. For `/`,
return `ErrExist` on exclusive create and `ErrIsDir` on other authorized stream
requests. Choose exactly one of `O_RDONLY`, `O_WRONLY` and `O_RDWR`. Set
`O_CLOEXEC` and `O_NOCTTY` on stream acquisition. An append request also needs
`O_APPEND` and storage that honors the append contract.

| Requested open | First action | When the call may change the file or its name |
| --- | --- | --- |
| Existing only | Select the full path from the receiving root. Linux applies the regular-file checks below to every stream. | Omit `O_TRUNC` during acquisition. Once the selected fd satisfies the requested guarantees, apply `ftruncate(fd, 0)` on that same writable fd if requested. |
| `Create + Exclusive` | Check the parent and the creation policy. Pass the full relative path to scoped `openat2` from the view root with `O_CREAT` and `O_EXCL`. | The insertion claims the slot and creates a regular file with its initial access policy. A confirmed occupied slot gives `ErrExist`, including a dangling link. |
| `Create` without `Exclusive` | Try the existing-file branch first. Valid creation settings have no effect there. | Only `ErrNotExist` from **virtual entry selection** permits an insertion attempt. Resolve the parent from the original root. Apply the exclusive branch under the slot rules. On a confirmed collision, return to existing-file selection within the call’s retry budget. |

Before insertion, validate creation settings and select flags that provide
the requested guarantees. Refuse unsupported settings before exposing a
name. Rely on the [underlying filesystem](#linux-file-handles-and-storage-guarantees)
to implement those flags. A vacant nested slot on a shared tree follows the
[namespace mutation rules](#linux-namespace-mutations).

Transfer one independently owned file description to the returned handle.
Preserve errors from releasing intermediate resources. A failure after insertion
or truncation can leave an empty file or changed length. Report that effect and
the failure. Cleanup by unlinking the former spelling could remove a replacement
entry.

### Regular-file admission

Linux implements [native regular-file opens](#native-regular-file-opens)
in this order. Each pathname lookup starts at the bound root with the same
scoped no-symlink resolution. Descriptor checks require the native type
`S_IFREG`. Use the same descriptor stat as `Lstat`. A Go `FileMode` with
zero type bits alone cannot establish that Linux reported a regular file.

| Mechanism | Selection and access |
| --- | --- |
| Kernel type check | Prefer scoped `openat2` with `OPENAT2_REGULAR` in the 64-bit `how.flags`. A successful open grants the requested access. On `EFTYPE`, a fresh scoped literal selection can identify an observed directory or special file. If it selects a regular file, retry the type-checked acquisition within the same budget. [openat2(2)](https://man7.org/linux/man-pages/man2/openat2.2.html) |
| Reopen a pinned regular file | Select the full virtual path once with scoped `O_PATH` and `O_NOFOLLOW`. Check the type on the pinned fd. For a regular file, hold the fd live through a trusted reopen that obtains a fresh description of **that object** with the requested access. Omit create, exclusive and truncate flags. Apply any requested truncation on the resulting description. A rename or unlink after selection leaves the pin valid. [Linux reopen helper](../native/local_reopen_linux.go) |
| Check before and after opening | When pinned reopening is unavailable, use the regular-file observation on the pin as the preliminary check. Open the full name again with `O_NONBLOCK`, `O_NOFOLLOW` and `O_NOCTTY`, omitting creation and truncation. Check the type on the resulting fd. Clear only `O_NONBLOCK` on an accepted regular file. [Linux open(2)](https://man7.org/linux/man-pages/man2/open.2.html) |

**Trusted reopen.** Use a hardened reopen routine that verifies the procfs
descriptor directory for the calling task and protects the fd entry against
substitution. Rely on reopening the live descriptor to preserve the selected
object. A comparison of device and inode numbers across reopen is unnecessary
and can reject legitimate copy-up. Pass the live fd and internal access flags.
Keep virtual paths and link text out of this routine. Reject a pinned link,
directory or special file before calling it. Reopening checks access under the
calling credentials. Only a confirmed lack of support permits the fallback.
Propagate denials, I/O errors and unexpected procfs validation failures.
An unsupported operation from the selected file does not establish that
procfs is unavailable. If the descriptor directory cannot be cloned into
a detached mount, the host must prevent mount changes to the numbered
entry between validation and opening.
A plain `dup` of an `O_PATH` fd still lacks stream access.
[Linux descriptor access](https://man7.org/linux/man-pages/man5/proc_pid_fd.5.html)
·
[Go implementation precedent](https://pkg.go.dev/github.com/cyphar/filepath-securejoin/pathrs-lite#Reopen)

Linux man-pages documents the type flag from Linux 7.2. Probe it independently
of baseline scoped lookup. A successful reopen grants stream access. Coherence,
append, locking and durability each have their own storage requirements.
[openat2(2)](https://man7.org/linux/man-pages/man2/openat2.2.html)

### Linux namespace mutations

A bound root is a stable parent. For a nested regular file, `Open` checks
the parent to diagnose traversal errors before submission, closes that
descriptor, and submits the full relative path to
[scoped openat2](https://man7.org/linux/man-pages/man2/openat2.2.html)
from the original root. This applies to both exclusive and nonexclusive
creation. If the parent moves before that syscall, the new lookup can select
a replacement directory or fail. It cannot follow a replacement symlink.

**Rename race.** The kernel can select a parent and then insert the file
while another process moves that directory or an ancestor outside the view.
A file can therefore appear outside the view even if the call reports an
error. Callers that require confinement at insertion must prevent these moves.
A later ancestry check cannot undo exposure. Never unlink a possibly
replaced name to compensate for a failed open.

**Other name changes.** Support nested `Mkdir`, `CreateSymlink`, `Remove`,
`Rename` and publication wherever the corresponding direct operation works.
Prefer a scoped whole-path primitive when available. Otherwise resolve the
full parent path with scoped `openat2` and `O_PATH | O_DIRECTORY`. Keep each
parent open through its relative operation and release it on every exit.
Bind both parents for rename. Reuse one parent for two entries in the same
directory. Prevent moves when possible and minimize the interval before use.
A detected move before any effect permits a bounded restart from the root
or `ErrConflict`. Never retry after an uncertain mutation.

Either parent or an ancestor can move after selection. The call may then
change a name outside the view, including during staging or cleanup. A
replacement at the old parent path does not redirect a retained descriptor.
A later path call starts again at the receiving root. Callers requiring
confinement throughout the operation must prevent competing moves. Lack of
a move guard alone never disqualifies a nested path.

[Linux directory descriptors](https://man7.org/linux/man-pages/man2/open.2.html)

| Change | Linux operation |
| --- | --- |
| File creation | Use the full scoped create above. Apply the requested mode at insertion. |
| Directory or link creation | Use `mkdirat` for a directory and `symlinkat` for an opaque link target. Use exactly one validated basename under the selected parent. Requested creation policy must hold on first exposure. |
| Removal | Use `unlinkat` with flags zero for a non-directory or `AT_REMOVEDIR` for a directory. The kernel checks emptiness. A confirmed directory/type mismatch can switch forms within a bounded retry. Preserve a permission denial or uncertain result. A final link is an entry in its own right. [Linux unlink](https://man7.org/linux/man-pages/man2/unlink.2.html) |
| Ordinary rename | After exact-path no-ops, use `renameat2` with `RENAME_NOREPLACE` for the default policy. With `Replace: true`, use flags zero or the equivalent `renameat`. In each case pass the selected parent and one basename for each operand. Map the source/destination kind mismatches to the [rename outcomes](#rename). Preserve native cross-mount refusal. An occupied-destination precheck cannot implement no-replace. [Linux rename](https://man7.org/linux/man-pages/man2/rename.2.html) |
| `RenameAtomic` | Use the same native rename as above when it provides atomic destination visibility. Enforce no-replace at submission when requested. Both names may transiently point to the moved file. [Linux rename visibility](https://man7.org/linux/man-pages/man2/rename.2.html) |
| `WriteAtomic` | For a vacant name prefer a linkable `O_TMPFILE` in the selected directory and publish with `linkat` using a supported descriptor source. Omit `O_EXCL` on the anonymous open. Otherwise use a protected staging name and no-replace rename. For an existing file apply the [replacement checks](#publishing-an-atomic-write) separately. [Anonymous staging](https://man7.org/linux/man-pages/man2/open.2.html) · [Publishing by descriptor](https://man7.org/linux/man-pages/man2/link.2.html) |

For an identical-path rename, Linux checks parent access and uses a literal
lookup with `RESOLVE_NO_XDEV` to refuse an active mount point. The kernel's
same-slot rename confirms source existence. Entry-specific restrictions such
as sticky-directory ownership can still deny a subsequent move to a new name.

An explicit `Sub("/data")` changes which directory the caller authorizes as
root. A helper executing `RemoveAll("/data/tree")` on the original view keeps
that original boundary for every mutation. It cannot obtain more authority by
rebinding a nested parent internally.

### Linux errors and capability checks

`OpenDir` can succeed on a readable directory without search permission.
`ReadDir` inspects each child to report its kind. If that inspection is
denied, report `ErrPermission` for the single failure and latch it on the
cursor. Restore access and open a fresh cursor to retry. Keep `OpError.Path`
at the original directory and set `Component` to the original virtual path
plus the child's name when representable. This identifies the failed
observation even if enumeration also failed. A concurrent move may have
changed the current spelling. A vanished child can be skipped.

Probe baseline `openat2` with a valid, side-effect-free scoped open of `.` on
the bootstrap directory. A confirmed unavailable syscall or required resolver
flag gives `ErrNotSupported` at construction. Linux 5.6 introduced the syscall.
Newer optional flags require their own evidence. Probe the type flag on a known
regular file or a known directory with the documented type-mismatch result. Keep
the result within the execution environment that issued the probe. A different
syscall filter can produce a different outcome.
[Linux openat2](https://man7.org/linux/man-pages/man2/openat2.2.html)

| Where the error arose | Portable interpretation |
| --- | --- |
| Scoped traversal | `ELOOP` from no-symlink resolution gives `ErrSymlink`. `EXDEV` from the scope check gives `ErrEscape`. Map a path operation’s `ENAMETOOLONG` to `ErrNameTooLong` and preserve the native cause. |
| Create, remove or rename | A confirmed `EEXIST` gives `ErrExist` for exclusive create or no-replace rename. For nonempty directory removal or replacement, the applicable `ENOTEMPTY` or equivalent means `ErrNotEmpty`. |
| Rename between mounts | Native rename `EXDEV` gives `ErrCrossDevice`, including between distinct mount points backed by the same filesystem. |
| Denial or failure | Map an access denial (`EACCES`, `EPERM`, or a read-only mount rejecting a write) to `ErrPermission` and preserve the native cause. Resource exhaustion, I/O failure and ambiguous `EINVAL` retain their cause. Interpret `EINVAL` as unavailable functionality only for a validated, otherwise unambiguous request. A directory move below itself is an invalid path. |
| Retry or cancellation | Use one finite retry budget for a public open, shared by lookup, type classification and confirmed nonexclusive-create collisions. Check cancellation between attempts and preserve the resolver flags on every new selection. On exhaustion, return the last classified cause. Repeated confirmed insert collisions on a nonexclusive open give `ErrConflict`. Only a confirmed pre-effect outcome permits retry. After a committed syscall, return its result. An uncertain remote-mounted mutation, including an NFS rename, ends the call without replay. [Linux rename failures](https://man7.org/linux/man-pages/man2/rename.2.html) |

Keep the failing step, native cause and caller’s virtual paths available for
diagnosis. Preserve a scoped lookup’s `EAGAIN` if its retry budget runs out. For
`ENOENT`, distinguish three cases. A missing virtual entry can enter the create
branch. A confirmed missing reopen facility permits a checked open by name.
A missing internal fd entry is an operational error at the reopen step.
Neither reopen failure establishes a vacant virtual name. Confirm any
subsequent stream-open `ENOENT` with a scoped literal lookup before insertion.
[openat2(2) errors](https://man7.org/linux/man-pages/man2/openat2.2.html)

Treat kernel features, storage semantics and permissions separately. A positive
syscall probe establishes that the kernel recognizes a request. Document
which mount semantics the request relies on.
Recheck authority at invocation. A read-only mount or a denied reopen retains
its permission outcome.

### Linux creation credentials and metadata

Pass the requested creation bits to the creating syscall. With no explicit mode
use `0666` for a file or `0777` for a directory. For `OwnerOnly`, use `0600` or
`0700`, or the caller's narrower owner bits, including zero. With a POSIX
default ACL, the kernel derives the new access ACL from that ACL and the
supplied mode. Otherwise the process umask filters the supplied bits. Leave the
process umask alone throughout the call. An owner-only directory can itself
inherit a default ACL governing future children. Each private child needs its
own creation policy.
[Linux ACL inheritance](https://man7.org/linux/man-pages/man5/acl.5.html) ·
[Linux umask](https://man7.org/linux/man-pages/man2/umask.2.html)

The baseline uses the process's filesystem credentials and the rights of the
receiving view. Group inheritance can depend on the parent's setgid bit and the
mount. Assign an explicit owner or group on direct creation only when the
kernel's creation rule guarantees that value at insertion. Otherwise return
`ErrNotSupported` before a visible create. A later `chown` leaves an interval
with the wrong owner. For `symlinkat` the kernel supplies link ownership and has
no mode argument. Decline an owner-only link or other settings the kernel cannot
establish. [File creation](https://man7.org/linux/man-pages/man2/open.2.html) ·
[Linux symlinks](https://man7.org/linux/man-pages/man7/symlink.7.html)

Translate `st_mode` into Go's `Mode` by mapping the file type and special bits
and copying the permission bits. In the reverse direction, translate supported
Go bits explicitly. The Linux and Go type-bit encodings differ. Report UID and
GID in the authority that interprets the observed numbers, taking the user
namespace and any mount ID mapping into account. Return `ErrNotSupported` for a
requested UID or GID that cannot be represented, including a value that would
encode the native “leave unchanged” sentinel.
[Go file modes](https://pkg.go.dev/io/fs#FileMode) ·
[Linux ID mappings](https://docs.kernel.org/filesystems/idmappings.html)

### Linux file handles and storage guarantees

The Linux adapter relies on the following properties only when the operation
uses them. The mount may be local, layered, remote or volatile.

| Operation | Required host behavior |
| --- | --- |
| Lookup and enumeration | Honor scoped no-follow lookup, report the selected kind, keep descriptor bindings live, and return each immediate child of an unchanged directory once per scan. |
| Existing stream | Preserve ordinary file contents and independent offsets. Pinned reopening requires access to the same object through procfs. The fallback by name needs accurate descriptor metadata and restorable status flags. None requires stable inode numbers across time. |
| New name | Honor `O_CREAT \| O_EXCL` atomically and report an occupied name without changing it. Even nonexclusive creation uses this for insertion so a concurrent winner can be reopened safely. Enforce any requested access restrictions at first exposure. |
| Truncate | Apply `ftruncate` to the selected regular file. |
| Append | Place each native write at the current EOF atomically with respect to concurrent writers. |
| Coherent | Make completed writes and length changes visible across participating handles on the same file, including readers at an earlier EOF. |

A filesystem that silently ignores an operation's flags can invalidate its
guarantee. The adapter cannot infer this from a successful call. For example,
a network client that simulates append can lose concurrent writes. A layered
mount can leave a reader on the lower object after copy-up. Use coherent
access only where the participating handles see the same live file.
[Linux open flags](https://man7.org/linux/man-pages/man2/open.2.html) ·
[OverlayFS](https://docs.kernel.org/filesystems/overlayfs.html)

Each successful independent `Open` returns a fresh open file description. Keep
the fd, granted access, append flag, close state and any acquired lock with the
handle. Expose seek and positioned I/O only for storage that supports them. The
concrete Go method set must match the handle's rights. A method returning an
error still satisfies a Go interface assertion. Apply the
[open-mode table](#opening-writing-and-closing) when constructing wrappers.

| API | Linux implementation and condition for offering it |
| --- | --- |
| Stream, seek and positioned I/O | Use ordinary reads/writes, `lseek` where meaningful, and `pread` / `pwrite` for independently positioned I/O. Keep any transferred byte count when returning an error. Return EOF for a nonempty read at end of file and a non-nil error on a short write. Omit `io.WriterAt` for append handles. Linux `pwrite` on an `O_APPEND` description can append even when given offset zero. Require a mount with correct concurrent append semantics before offering append. [Positioned I/O](https://man7.org/linux/man-pages/man2/pread.2.html) · [Append](https://man7.org/linux/man-pages/man2/open.2.html) |
| `Size`, `Truncate`, `Coherent` | Use `fstat` for logical length on storage with an authoritative `st_size`. Use `ftruncate` on the selected writable descriptor for open-time truncation, including in append mode. Use the same descriptor for later resizing, preserving the offset and any `O_APPEND` setting. Grant coherent opens only when participating handles, including independent clients, observe completed writes and length changes under the [visibility contract](#cross-handle-visibility). A pseudo-file can report regular-file type without a meaningful length. |
| `Identity` | On a qualified local filesystem, encode the device and inode from `fstat` in a domain shared by views that can compare those identifiers. Compare while both handles are live. A per-view token breaks alias detection. OverlayFS inode behavior depends on its layers and configuration. If copy-up or aliases break the required equality, decline identity there and preserve any copy destination. [Inodes](https://man7.org/linux/man-pages/man7/inode.7.html) · [OverlayFS inode properties](https://docs.kernel.org/filesystems/overlayfs.html) |
| `TryLockExclusive` | On a qualified local filesystem, use `flock(fd, LOCK_EX \| LOCK_NB)` on the dedicated writable regular file. Serialize acquisition and close for that handle. Record ownership after success and return `ErrLocked` on reacquisition by the same handle. Native `flock` accepts that reacquisition. Map contention on another description to `ErrLocked`. Closing the final reference releases the lock. Keep private duplicates from outliving the owner. NFS and SMB mount settings can change the exclusion domain. [Linux flock](https://man7.org/linux/man-pages/man2/flock.2.html) |
| `Sync` | Use `fsync` on the opened writable regular file where the documented store honors the persistence contract. Retain a reported writeback failure, such as delayed `EIO` or `ENOSPC`, for this handle. A subsequent sync on the same handle must still report that failure if it could cover lost data. [Linux file sync](https://man7.org/linux/man-pages/man2/fsync.2.html) |
| `CheckDirSync`, `SyncDir` | On a qualified persistent store, acquire an independent readable directory description for `.` on the bound fd **before returning a sync-capable view**. Hold it for the view’s lifetime. Preflight checks rights, support and any recorded writeback error. It issues no barrier. Serialize barriers on this description, call `fsync`, and retain any reported writeback failure for the view. A search-only directory view can still serve authorized path calls and reports the applicable denial on sync. An `O_PATH` descriptor cannot issue the barrier. [Directory sync](https://man7.org/linux/man-pages/man2/fsync.2.html) · [Linux writeback errors](https://docs.kernel.org/filesystems/vfs.html#handling-errors-during-writeback) |

Linux can advance a file description’s writeback-error cursor when reporting a
failure. Serialize the native sync and the recording of its result so concurrent
callers both learn of the loss. Duplicates of the same description share this
state. A fresh description cannot reconstruct earlier errors. The
[directory barrier](#syncing-file-contents-and-directory-entries) therefore
covers changes completed during the life of its view. Offer it only where the
storage reports failures over that interval.
[VFS writeback error reporting](https://docs.kernel.org/filesystems/vfs.html#handling-errors-during-writeback)

On SSHFS, derive a file ID from `fstat` only if the qualified mount guarantees a
stable number shared by all aliases of an object and distinct across live
objects. Separate mount-side inode numbers can refer to one server object. The
[SSHFS mapping](#direct-sftp-and-mounted-sshfs) specifies the resulting
overwrite-copy refusal.

Qualify optional guarantees independently. For example, local volatile storage
can offer coherent reads and locks while declining power-loss durability even if
its `fsync` returns success. For a network or layered mount, identify which
clients participate, where bytes become durable, and which file identities
survive rebinding. Look at the object actually selected, since one root can
cover several storage configurations. Record the mount and options exercised
in tests. If the adapter lacks a primitive for a requested guarantee, decline
that option before its first effect. Preserve native permission and I/O errors.

### macOS support at a glance

`native.OpenLocal` binds a host directory once. Direct and nested paths
start at that descriptor. A component walk can continue inside a directory
moved during the call. See
[nested paths on macOS and Windows](#nested-paths-on-macos-and-windows).

| Caller request | Shared-tree v1 result for an authorized caller |
| --- | --- |
| `Lstat("/")`, `OpenDir("/")`, `Sub("/")` | Stat the bound directory, start an independent scan, or acquire another view of the same directory. Root removal and either root rename operand give `ErrPermission`. |
| `Open("/message", Read)`, `Readlink("/latest")`, `Mkdir("/inbox")` | Select one literal name relative to the root. Read an ordinary file, return a link's stored bytes, or claim a vacant directory slot with supported creation settings. |
| `Open("/inbox/message", Read)` on the original view | Open the readable file inside `inbox`. Nested stat, directory scans, subviews, creation and supported mutations use the same traversal rules. |
| `inbox = view.Sub("/inbox")`, then `inbox.Open("/message", Read)` | The caller has selected `inbox` as its root. The open reads a direct child of that directory even after it moves. Closing `view` leaves `inbox` usable. |
| `gofs.WriteFile` in the bound `inbox` | Create a vacant file exclusively or overwrite an existing regular file through its [verified descriptor](#opening-a-macos-file). Use the same checks on a copy source. |
| Rename or publish an entry | Resolve both rename parents from the view root and protect both against moves where possible. No-replace needs volume support. Atomic publication and power-loss durability have [separate requirements](#macos-publication-and-storage). |

For example, `MkdirAll("/inbox/new")` can create both levels through the
original view. If a later step fails, directories already created remain.

### macOS root and handle lifetime

**Construction.** Map `""` to `"/"` before validation. Allow one trailing
slash as on Linux. Validate the remaining canonical bytes before calling
Darwin. Open the host root `/` as a directory with
close-on-exec. For another path, strip its leading slash and open the relative
path from that fd with `O_DIRECTORY | O_NOFOLLOW_ANY | O_CLOEXEC`. A single
component can use `O_NOFOLLOW`. The host root contains every ordinary directory
move in scope during this bootstrap. A link in the constructor path, including a
system alias, gives `ErrSymlink`. If whole-path no-follow is unavailable,
walk from the host root using directory-only, no-follow opens on individual
components. If neither method can reject links, return `ErrNotSupported`.
Transfer or close the bootstrap reference on every exit.
[Darwin open(2)](https://keith.github.io/xcode-man-pages/open.2.html)

**Directory access.** Prefer `O_SEARCH` for an anchor on a deployment that
supports its search semantics. A backend using `O_RDONLY` for the anchor
documents the additional read permission needed at bind time. `Sub("/")` can
duplicate the anchor with `F_DUPFD_CLOEXEC`. `OpenDir("/")` opens the internal
name `.` for reading on a fresh description so that two cursors advance
independently. Discard the host spelling after binding. Supply only validated
relative operands to descriptor-relative calls, including both operands of
rename. Parse a stored absolute link target only when the caller asks the helper
to follow it inside the receiving view.
[Darwin open(2)](https://keith.github.io/xcode-man-pages/open.2.html) ·
[Darwin fcntl(2)](https://keith.github.io/xcode-man-pages/fcntl.2.html)

**Concurrent close.** Take a live reference under the view's lifetime lock
before starting native work. `Close` marks the view closed and detaches its
references. An in-flight operation releases its own reference exactly once. No
lifetime lock spans a user-supplied reader callback. Keep a file's data fd
private, reject new calls after close and finish active uses before reporting a
successful close. A child view inherits the parent's restrictions. Each view,
file and cursor owns its references. Report a cleanup failure alongside the
operation result and retain the caller's virtual paths in diagnostics.

**Nested operations.** Prefer a single root-relative call with
`O_NOFOLLOW_ANY` and, where supported, `O_RESOLVE_BENEATH` for opens that
can enforce all component rules this way. Otherwise walk from the root with
directory-only `openat` calls, using `O_NOFOLLOW | O_CLOEXEC` on each
basename. Use a snapshot for reads or a guard covering relevant movers when
available. Protect both rename chains together where possible. Without such
protection an ancestor can move after any step, including before the final
lookup, modification, or cleanup. A later `F_GETPATH` check cannot establish
where an earlier operation took effect.

A file is a leaf even when Darwin recognizes the resource-fork suffix
`/..namedfork/rsrc`. For a regular `/report`, lookup of
`/report/..namedfork/rsrc` gives `ErrNotDir`. Walk the components individually
if needed to enforce this. A real directory component named `..namedfork`
remains an ordinary name.
[XNU pathname lookup](https://github.com/apple/darwin-xnu/blob/main/bsd/vfs/vfs_cache.c)
·
[Darwin open(2)](https://keith.github.io/xcode-man-pages/open.2.html) ·
[XNU open implementation](https://github.com/apple-oss-distributions/xnu/blob/main/bsd/vfs/vfs_vnops.c)

### macOS operations

In this table, `d` is the live descriptor for the containing directory, or
the bound root for a direct child or root operation. `n` is one validated
basename. For a rename, resolve the source parent first and retain it while
selecting the destination parent from the original root. Hold both descriptors
through the call.

| Request | Darwin operation and result |
| --- | --- |
| `Lstat`, `Readlink` | At the root use `fstat(d)` or return `ErrNotSymlink` for link reading. For a child use `fstatat(d, n, …, AT_SYMLINK_NOFOLLOW)` or `readlinkat(d, n, …)`. Grow a full link buffer and repeat the literal read. Return exactly the bytes from the final call. A disappeared entry gives `ErrNotExist` and a non-link gives `ErrNotSymlink`. [Darwin stat(2)](https://keith.github.io/xcode-man-pages/stat.2.html) · [Darwin readlink(2)](https://keith.github.io/xcode-man-pages/readlink.2.html) |
| `Sub`, `OpenDir` | Open a child with a directory-only, no-follow operation. A selected link gives `ErrSymlink` and a regular file gives `ErrNotDir`. Use a fresh readable description per cursor. If a whole-path open has been qualified, choose `O_NOFOLLOW_ANY` as its symlink policy. XNU rejects that flag combined with `O_NOFOLLOW`. [XNU open implementation](https://github.com/apple-oss-distributions/xnu/blob/main/bsd/vfs/vfs_vnops.c) |
| `Dir.ReadDir` | Consume native entries in batches. Skip dot entries and copy the names. For child metadata use a single literal status observation relative to the cursor fd. If the child disappears during inspection, continue. Returned `Info` owns its values. Retain uninspected records across cancellation. A terminal read error follows any already-delivered entries under the [cursor contract](#directory-enumeration). A Go `DirEntry.Info` that lazily stats a saved pathname would inspect a different parent after a move. [Go Unix directory entry implementation](https://go.dev/src/os/file_unix.go) |
| `Mkdir`, `CreateSymlink` | Use `mkdirat(d, n, mode)` or `symlinkat(target, d, n)` after qualifying the creation settings. An occupied slot gives `ErrExist`. Keep the link target's original bytes, including any leading slash or `..`. |
| `Remove` | Use `unlinkat(d, n, 0)` for a non-directory or `unlinkat` with `AT_REMOVEDIR` for a directory. The kernel checks emptiness. A literal kind observation can choose the form. On a confirmed type mismatch, reselect within the retry budget. Preserve a real denial. A final link is removed as an entry. [Darwin unlink(2)](https://keith.github.io/xcode-man-pages/unlink.2.html) |
| `Rename` | Handle exact-path no-ops first. Use `renameatx_np` with `RENAME_EXCL` for no-replace on a qualified volume, and `renameat` for replacement where the [rename table](#rename) holds. Supply one live parent descriptor and basename per operand. Move a source link literally. A destination link occupies its slot. See the [name-equivalence rules](#macos-names-and-creation-security) before enabling either form. [Darwin rename(2)](https://keith.github.io/xcode-man-pages/rename.2.html) |
| `Chmod`, `Chown`, `SetModTime` | Apply the change to the bound root or the literal child. Use a qualified `fchmodat` or `fchownat` with `AT_SYMLINK_NOFOLLOW`. For `Chown` use one call and native `-1` for an omitted field. Where supported, `setattrlistat` with `FSOPT_NOFOLLOW` and only `ATTR_CMN_MODTIME` preserves the access time. If the volume cannot update the link's own metadata, decline before changing either object. [Darwin symlink(7)](https://man.freebsd.org/cgi/man.cgi?manpath=macOS+26.7&query=symlink&sektion=7) · [Darwin setattrlist(2)](https://keith.github.io/xcode-man-pages/setattrlist.2.html) |

Darwin flag families are specific to the call. For example,
`AT_SYMLINK_NOFOLLOW_ANY` on a qualified `fstatat` can inspect a final link and
reject intermediate ones. `readlinkat` has no flag argument. Any proposed
whole-path rename must preserve the contract for **both literal leaf entries**
and reject intermediate symlinks on both paths. A beneath check starting at
a selected parent covers only the remaining path from that parent.
[Darwin stat(2)](https://keith.github.io/xcode-man-pages/stat.2.html) ·
[Darwin rename(2)](https://keith.github.io/xcode-man-pages/rename.2.html)

### Opening a macOS file

Validate options, check view rights and retain the anchor before selecting the
entry. At `/` an authorized exclusive create gives `ErrExist` and other stream
requests give `ErrIsDir`. For a child, choose exactly one native access mode.
Use `O_NOFOLLOW` for a basename or `O_NOFOLLOW_ANY` for a whole path.
Add `O_CLOEXEC` and `O_NOCTTY`. Use `O_APPEND` for a granted
append request. Document which special files an ordinary stream accepts and when
opening one can block.
[Darwin open(2)](https://keith.github.io/xcode-man-pages/open.2.html)

| Requested open | Selection | First allowed effect |
| --- | --- | --- |
| Existing, ordinary stream | Use `openat(d, n, flags)` without create or truncate. Reject a final link. If a readable open selects a directory, close the fd and return `ErrIsDir`. | Return the selected description with its granted access and append mode. |
| Existing with `RegularOnly`, `Truncate` or `Coherent` | Prefer a native type check or pinned acquisition. Otherwise inspect the literal entry with `fstatat` and `AT_SYMLINK_NOFOLLOW`. For a regular entry, use the no-follow open above with `O_NONBLOCK`, without create or truncate. | Verify the selected fd with `fstat`, clear `O_NONBLOCK` and check any requested coherence. For open-time truncation, call `ftruncate(fd, 0)` only on this writable description. |
| `Create + Exclusive` | For a possible insertion, establish creation security, requested append/coherence semantics and other required guarantees from the parent and store first. Use one `openat` with `O_CREAT` and `O_EXCL`. An occupied slot gives `ErrExist`, including a dangling link. | A successful insertion creates a known regular file and returns its open description, without a second lookup. |
| `Create` without `Exclusive` | Try existing selection first. Valid creation settings are ignored on this branch. Only absence at the virtual leaf permits exclusive insertion. On a confirmed insertion collision, repeat existing selection. | Existing-file changes and new insertion follow their respective rows. A capability error, permission denial or failed post-open check never authorizes insertion. |

On a shared tree, use the [checks before and after opening](#native-regular-file-opens)
for ordinary overwrites and copy sources. Use `F_GETFL` and `F_SETFL` to
clear only `O_NONBLOCK`, preserving `O_APPEND`. Reject known FIFOs and devices
before opening. A concurrent substitution can still trigger an open-time
effect before `fstat` detects it. Close the descriptor on any failed check or
flag change. A stable parent alone cannot prevent substitution of its child.
[Darwin stat(2)](https://keith.github.io/xcode-man-pages/stat.2.html) ·
[Darwin fcntl(2)](https://keith.github.io/xcode-man-pages/fcntl.2.html)

Use one finite retry budget across a public call and check cancellation before
another attempt. Repeated confirmed collisions on a nonexclusive create end in
`ErrConflict`. A known successful mutation keeps its result if cancellation
arrives afterwards. On a failure after insertion or truncation, preserve the
native error, release the descriptor and report the possible empty file or
changed length. Cleanup by the old name could remove a replacement. An uncertain
reply from a mounted provider ends the call without replay.

### macOS names and creation security

**Volume-specific names.** Keep `Path` and `Name` byte-based. APFS requires
valid UTF-8 for creation and preserves the spelling of a created name. Return
`ErrInvalidName` for an unrepresentable spelling and `ErrNameTooLong` for a
confirmed name or path length limit. Preserve bytes on filesystems that can
represent them and copy the spelling enumeration actually returns. APFS
can be case-sensitive or case-insensitive.
Even a case-sensitive volume can resolve composed and decomposed Unicode
spellings to the same entry.
[Apple APFS guide](https://developer.apple.com/library/archive/documentation/FileManagement/Conceptual/APFS_Guide/FAQ/FAQ.html)

After authorization and source validation, return success for identical
paths without calling native rename. For an alias of that slot, replacement
must leave the *stored spelling* untouched and no-replace must report
`ErrExist`. If native rename
could change only the spelling, use a volume-correct equivalence decision for
the bound parent or decline that ambiguous operation before submission. For
distinct hard links to the same file, the [same-object rule](#rename) preserves
both bindings. A comparison of two unguarded path stats cannot authorize a
subsequent replacing rename. Mount routing, shadowing, enumeration and boundary
protection must all use the backing directory's lookup equivalence. A
case-sensitivity bit or Go's `strings.EqualFold` alone cannot supply it.

**Creation and ownership.** Default file and directory modes request `0666` and
`0777` respectively, subject to umask and inherited ACLs. Pass an explicit
`0000` through as a supplied mode. Keep the process umask unchanged. File and
directory inheritance can differ, and a volume can ignore ownership. Grant
`OwnerOnly` or explicit principals only where the complete policy holds on first
exposure. A one-time inspection of mutable parent ACLs cannot qualify later
creates. Keep a native write denial from an ACL, immutable flag, append-only
flag or read-only volume distinguishable from an unavailable guarantee.
[Apple filesystem permissions](https://developer.apple.com/library/archive/documentation/FileManagement/Conceptual/FileSystemProgrammingGuide/FileSystemDetails/FileSystemDetails.html)
·
[Apple ownership checks](https://developer.apple.com/library/archive/documentation/Security/Conceptual/AuthenticationAndAuthorizationGuide/Permissions/Permissions.html)

Convert Darwin status into Go `io/fs.FileMode` explicitly, including the kind
bits. Report caller-owned copies of UID and GID as decimal IDs with the
appropriate authority and scheme. For assignments, validate the principal
domain, native range and reserved unchanged-field value before making a call. An
omitted principal leaves the corresponding field alone. An unmappable principal
gives `ErrNotSupported`. A representable assignment denied to the caller gives
`ErrPermission`.

### macOS publication and storage

**Ordinary rename.** Qualify the runtime entry point and the source/destination
volume. If using `ATTR_VOL_CAPABILITIES`, inspect both `valid` and
`capabilities` for `VOL_CAP_INT_RENAME_EXCL` at `VOL_CAPABILITIES_INTERFACES`.
An unknown bit supplies no positive evidence. Retain the actual rename result at
invocation, including a confirmed collision, `ErrCrossDevice` for `EXDEV`, or a
native I/O error.
[Darwin rename(2)](https://keith.github.io/xcode-man-pages/rename.2.html) ·
[Apple volume capabilities](https://developer.apple.com/library/archive/documentation/System/Conceptual/ManPages_iPhoneOS/man2/getattrlist.2.html)

**Publication.** Offer `RenameAtomic` when native rename makes the
destination switch in one step. Use `RENAME_EXCL` for no-replace where
supported. `RENAME_SWAP` leaves the old destination at the source.
For `WriteAtomic` at a vacant name, stage privately on the same volume,
apply the intended creation policy and publish with no replacement.
Enable replacement independently where the [publication rules](#publishing-an-atomic-write)
hold. An ordinary replacement rename carries the source's security metadata.

[Darwin rename(2)](https://keith.github.io/xcode-man-pages/rename.2.html) ·
[Atomic-write contract](#publishing-an-atomic-write)

| Open-file or directory operation | Darwin implementation and evidence required |
| --- | --- |
| Stream, `Seek`, `ReadAt`, `WriteAt` | Each independent open owns a fresh file description. Use `lseek` where supported and `pread` or `pwrite` for positioned I/O. The Go method set follows [granted access](#opening-writing-and-closing). Omit `io.WriterAt` on read-only and append handles. Preserve counts on partial transfers and report a short write as an error. |
| `Size`, `Truncate`, `Coherent` | Use `fstat` for an authoritative regular-file length and `ftruncate` on the selected writable handle, including in append mode. Preserve the stream position and append setting. Grant coherent opens only where independent participating clients observe completed data and length changes, including append at a reader's former EOF. |
| `Identity` | On a qualified local store, derive the object key from `fstat` on the live fd, using the full device and inode values in a common identity domain. All views comparing the same backing objects need that domain. Hard links compare equal and independently mutable APFS clones compare distinct. Keep comparisons within the issuing handles' lifetimes. [Darwin stat(2)](https://keith.github.io/xcode-man-pages/stat.2.html) · [Darwin clonefile(2)](https://keith.github.io/xcode-man-pages/clonefile.2.html) |
| `TryLockExclusive` | On a qualified writable regular file, use `flock` with `LOCK_EX` and `LOCK_NB`. Serialize acquisition and close. Map contention (`EWOULDBLOCK`) and reacquisition on an already-owning handle to `ErrLocked`. Account for duplicated and fork-inherited references when qualifying last-close and owner-death release. Keep the locked description private to the owner. Qualify same-process, cross-process and, for shared storage, cross-client exclusion. [Apple flock(2)](https://developer.apple.com/library/archive/documentation/System/Conceptual/ManPages_iPhoneOS/man2/flock.2.html) · [Apple close(2)](https://developer.apple.com/library/archive/documentation/System/Conceptual/ManPages_iPhoneOS/man2/close.2.html) |
| `Sync` | On qualified storage, use the documented stable-storage barrier for the selected file, including `F_FULLFSYNC` where required. `F_BARRIERFSYNC` orders writes and does not establish that earlier data is durable at return. Propagate a failed full flush. A weaker retry cannot turn it into successful power-loss durability. [Darwin fsync(2)](https://keith.github.io/xcode-man-pages/fsync.2.html) · [Darwin fcntl(2)](https://keith.github.io/xcode-man-pages/fcntl.2.html) |
| `CheckDirSync`, `SyncDir` | Qualify the pair independently on the bound directory. Preflight is side-effect-free. The barrier must cover immediate entry changes, including those made through other handles since this view was acquired. An available file flush or a successful directory syscall alone cannot establish that scope. Without a documented barrier and failure model, decline the pair. [Directory barrier contract](#syncing-file-contents-and-directory-entries) |

Decide support at the opened object or destination parent. A local APFS result
cannot qualify a removable volume or an SMB share reached through the same view.
Keep runtime flag availability separate from volume semantics and caller rights.
In a controlled fixture, exercise each required no-follow flag on both a link
and an ordinary entry. Maintain the same constraints on every retry. `ELOOP`
from a no-follow rejection gives `ErrSymlink`, while `ENOTCAPABLE` from a
confirmed beneath-boundary rejection gives `ErrEscape`. Classify `EINVAL` by
operation. It can mean a non-link on `readlinkat`, an invalid flag combination,
or a directory rename below itself. Map `EACCES`, `EPERM` and a write denied by
`EROFS` to `ErrPermission` with the native cause. Preserve cancellation,
resource, length and I/O errors.
[Darwin open(2)](https://keith.github.io/xcode-man-pages/open.2.html) ·
[Darwin rename(2)](https://keith.github.io/xcode-man-pages/rename.2.html)

### Windows support at a glance

The proposed Windows backend presents one tree. From `/`, open
`/diskC/data/report` to read `C:\data\report`. From `Sub("/diskC")` the
same file is `/data/report`. A caller that only needs the data directory
can bind `C:\data` directly and open `/report`.

Once a drive or directory is selected, direct and nested operations start
at its bound handle. Other processes can move directories, change ACLs or
hold incompatible handles. An operation can continue in a moved directory
if sharing permits the move.
See [nested paths on macOS and Windows](#nested-paths-on-macos-and-windows)
and the [Windows release cases](#windows-release-cases).

| Caller request | Windows v1 decision |
| --- | --- |
| Inspect or scan the [virtual root](#windows-virtual-root) | List drive directories such as `diskC` and `diskD`. Only the host supplies these entries. |
| Create `/ready` or `/diskC/ready` | Deny insertion at the virtual root. On C, select the literal name relative to the drive handle. A supported private create installs its security descriptor at insertion. |
| Read or create `/diskC/data/report` | Traverse `data` and open or create `report`. Nested stat, directory scans, subviews and `Mkdir` also work. A missing ancestor, ordinary file or junction gives `ErrNotExist`, `ErrNotDir` or `ErrSymlink`, respectively. |
| Work in the selected data directory | Bind `data = view.Sub("/diskC/data")` once, then open `/report` on `data`. The child remains usable after `view.Close()`. The host may refuse a move while the directory is open. |
| Overwrite an existing file with `gofs.WriteFile` | Overwrite the regular file through its [verified handle](#opening-a-windows-file). An overwrite copy also requires comparable handle identities and handle truncation. |
| Remove or rename entries within a drive | Use [handle-relative operations](#windows-removal-rename-and-publication). Check the requested disposition and replacement policy. A sharing violation remains an operational error. |
| Read or create a symlink | Support [losslessly representable targets](#windows-roots-names-and-reparse-points), including relative dangling links. Keep junctions opaque to link expansion. |
| Publish atomically or sync a directory | Check [publication](#windows-removal-rename-and-publication) and [storage guarantees](#windows-file-io-and-storage-guarantees) separately. |

For example, a service can read a configuration file while another program has
it open when each handle’s share mode permits the access requested by the other.
A sharing violation is an operational failure the caller can report. Preserve
the native error so the caller can distinguish contention from an ACL denial.
[Windows sharing modes](https://learn.microsoft.com/en-us/windows/win32/api/fileapi/nf-fileapi-createfilew)

### Windows virtual root

For `native.OpenLocal("", native.LocalOptions{})` and `native.OpenLocal("/", native.LocalOptions{})`,
build a synthetic directory at `/`. Enumerate the caller's visible drive
letters, including mapped drives. Each letter contributes one directory
named `disk` followed by the uppercase ASCII letter. For example, with C
and D available, the view contains the following paths.

```text
/
├── diskC/
│   └── data/
│       └── report
└── diskD/
```

**Route one component.** Compare the first name byte for byte. Looking up
`/diskc`, `/diskC-old` or an absent drive gives `ErrNotExist`. An exact
`/diskC` selects the root of `C:\`. Pass only the remaining components to
the native directory operations below. A directory named `diskD` inside
`/diskC` is an ordinary entry on C. No lookup falls back to the current
drive. The [path grammar](#paths-and-names) is unchanged. Neither `/C:/work`
nor `/C:\work` selects a drive.

**Bind once per view.** Capture the drive table and acquire a root handle
for each drive at construction. If enumeration fails, fail construction.
If an individual drive cannot be opened, keep its directory visible and
return the recorded error on access to its contents or acquisition of a
drive subview. Other drives remain usable. Never reopen a drive by letter
after removal or reassignment. An existing binding continues to select the
original drive or reports failure. Open a new view to refresh the table.

`Lstat("/")` reports `KindDirectory` with unknown optional metadata.
Each `OpenDir("/")` has its own cursor over the table and lists each drive
once. Listing and `Lstat` agree on `KindDirectory` even for an unavailable
drive. `Sub("/")` retains the same table independently.
`Sub("/diskC")` binds just that drive and rebases its paths at `/`.
Closing the parent leaves existing cursors, files and subviews usable.
Release each drive handle when its last reference closes.

**Protect the root.** Apply the [core root rules](#core-interfaces) to
`/` and deny changes to its metadata. After argument and lifetime checks,
return `ErrPermission / EffectNone` for any attempt to change an immediate
child slot. This includes `Open` with `Create`, `Mkdir`, `CreateSymlink`,
`Remove`, either operand of `Rename` and the corresponding atomic operations.
Check both rename paths before dispatch, even for identical paths or
replacement. Deny publication before staging or consuming input.

Treat drive entries as [protected mounts](#6-mounts-and-composite-namespaces).
Report `Info.MountProtected` in listings, lookup and rebased views so
default `RemoveAll("/diskC")` stops before descent. Inside each drive,
native permissions and operation support govern changes. A rename between
entries on different drives gives `ErrCrossDevice` without changing either
entry.

### Windows roots, names and reparse points

**Explicit host directory.** For a narrower initial view, accept a canonical,
drive-qualified directory such as `C:\work` or `C:\`. Allow a single trailing
backslash, as in `C:\work\`, and preserve the drive root separator. Bind the
selected drive root first. Resolve the remaining host components from it
using a qualified whole-path no-reparse lookup or a literal component
walk. A constructor symlink or junction gives
`ErrSymlink`. Relative or drive-relative roots, dot components, redundant
separators, raw device paths and caller-supplied NT namespace prefixes give
`ErrInvalidPath`. A UNC path is outside this drive-qualified constructor and
gives `ErrNotSupported`. Apply the same handle and traversal requirements to
mapped drives. Discard the bootstrap handle after transfer or failure.
[Windows namespaces](https://learn.microsoft.com/en-us/windows/win32/fileio/naming-a-file)
·
[Go's Windows relative opens](https://go.dev/src/internal/syscall/windows/at_windows.go)

**Validate each virtual component before native use.** Encode valid UTF-8 scalar
values as counted UTF-16. Reject invalid UTF-8, backslash, colon (including
alternate streams), the other Win32 reserved characters (`<`, `>`, `"`, `|`, `?`,
`*`), control characters U+0001 through U+001F, and trailing spaces or periods
with `ErrInvalidName`. Reject reserved DOS device spellings case-insensitively,
including extension forms such as `NUL.txt`, `COM¹.log` and the console aliases
`CONIN$` and `CONOUT$`. The virtual parser has already excluded NUL and slash
within a component. Preserve the original case and Unicode sequence. Apply the
same accepted-name rules to listings. An unpaired surrogate or another native
spelling outside this policy ends the scan with `ErrInvalidName`. Length checks
use UTF-16 code units and the selected provider's component limit. Report
`ErrNameTooLong` for a confirmed length limit and retain any native cause.
[Windows naming rules](https://learn.microsoft.com/en-us/windows/win32/fileio/naming-a-file)

**Select a literal entry.** Pass the live directory handle in
`OBJECT_ATTRIBUTES.RootDirectory` to `NtCreateFile`, with one validated relative
name. Use `FILE_OPEN_REPARSE_POINT` for inspection of the leaf itself. Query
`FileAttributeTagInfo` on the returned handle to distinguish directory, reparse
attribute and tag. For a no-follow data open or constructor lookup, qualify
`OBJ_DONT_REPARSE` with the actual disposition and provider. Resolve an
ambiguous rejection by a literal, side-effect-free selection within the same
boundary. Retry only with the original no-follow constraints. A final-component
flag on a multi-component string protects only the leaf. Never reconstruct a
Win32 pathname from the anchor for a later open.
[NtCreateFile](https://learn.microsoft.com/en-us/windows/win32/api/winternl/nf-winternl-ntcreatefile)
·
[Go's Windows relative opens](https://go.dev/src/internal/syscall/windows/at_windows.go)

| Object selected literally | Metadata and traversal |
| --- | --- |
| Untagged disk file or directory | Return `KindFile` or `KindDirectory` once the handle and provider establish that kind. An ordinary file in a parent position gives `ErrNotDir`. |
| `IO_REPARSE_TAG_SYMLINK` or `IO_REPARSE_TAG_MOUNT_POINT` (junction or mounted folder) | Treat as `KindSymlink` for stat and enumeration, including when the directory attribute is set. Stream open, directory open, subview acquisition and traversal through it give `ErrSymlink`. Exclusive creation at its name gives `ErrExist`. |
| Other tag, including a cloud placeholder or an unrecognized tag | Report `KindOther`. A classified non-directory in a parent position gives `ErrNotDir`. A request for its data gives `ErrNotSupported`. Read metadata without resolving the entry or hydrating its contents. If even literal inspection is unavailable, propagate the refusal. |

**Link targets.** Read a symlink's reparse data through its literal handle.
Check lengths, offsets and the relative flag. Use the substitute name for
resolution. Never follow the link to discover its target. A confirmed
non-link gives `ErrNotSymlink`. Support file and directory symlinks whose
targets the adapter can round-trip, including dangling relative links.

For example, encode the relative virtual target `../assets/logo` as UTF-16
with native separators. Decode those separators back to slashes on read.
Preserve every component and any trailing separator without cleaning.
Accept this mapping only when reversible. Reject literal backslashes in
virtual targets, invalid UTF-8, NUL, drive and device prefixes and any
absolute spelling without a lossless view-relative interpretation. Never
rewrite a native absolute target such as `C:\data` to `/diskC/data` based
on the drive table. A junction, unsupported target representation or
unpaired surrogate on read gives `ErrNotSupported`.
An unrepresentable target at creation gives `ErrInvalidLink`.

Create a complete link with the requested security before exposing its
name. Use a relative native link operation or prepare the reparse point in
private storage and publish it with no replacement. Never expose a regular
placeholder at the requested name. Use a file symlink by default. With
`SymlinkOptions{Directory: true}` create a native directory symlink, even
for a missing target. Never infer the kind by looking up the target.
Host consumers depend on this distinction. Explicit
gofs following resolves the decoded target through the receiving view.
Preserve a privilege denial as `ErrPermission`, an occupied slot as
`ErrExist`, and a missing required creation primitive as `ErrNotSupported`.
[Windows reparse data](https://learn.microsoft.com/en-us/windows-hardware/drivers/ddi/ntifs/ns-ntifs-_reparse_data_buffer)
·
[Windows reparse tags](https://learn.microsoft.com/en-us/windows/win32/fileio/reparse-point-tags)
·
[Symbolic link data](https://learn.microsoft.com/en-us/openspecs/windows_protocols/ms-fscc/b41f1cbf-10df-4a47-98d4-1c52a833d913)

**Case and short names.** Use the backing directory's lookup semantics
consistently for selection, creation and mutation. Enumerate the stored long
name once. A case-insensitive directory can resolve `report` and `REPORT` to one
slot. A case-sensitive directory can contain both. An enabled DOS short name can
supply a second spelling unrelated to case. Mount routing, shadowing and
protected boundaries must account for every accepted alias, including changes to
case policy and short names during the mount's lifetime. Refuse the affected
mount configuration if the wrapper cannot enforce this. A textual fold or a
one-time enumeration cannot identify all future aliases.
[Per-directory case sensitivity](https://learn.microsoft.com/en-us/windows/wsl/case-sensitivity)
·
[Windows long and short names](https://learn.microsoft.com/en-us/windows/win32/fileio/naming-a-file)

### Windows handles and directory cursors

The following native operations use paths relative to a bound drive or
directory. The [virtual root](#windows-virtual-root) handles the drive
component before native traversal.

Acquire a noninheritable anchor with the access required for traversal and
attributes. Keep `FILE_TRAVERSE` distinct from `FILE_LIST_DIRECTORY`. Request
listing rights for a cursor. If the chosen root-scan implementation needs
listing rights at bind time, document that requirement. A path call retains a
live reference before releasing the view's close lock. `Sub("/")` can share the
anchor with independent ownership. `Sub("/data")` owns the selected child. Close
detaches each receiver once, waits for or safely transfers outstanding work, and
balances every native reference. With overlapped I/O, own the buffer, event and
`OVERLAPPED` until completion, including after cancellation. A previously
returned file or cursor survives parent close.

For `OpenDir("/data")`, open the literal directory with listing rights.
`Lstat("/")` queries the anchor directly. A stream open of `/` gives `ErrIsDir`,
or `ErrExist` for exclusive creation. At `/`, obtain a fresh enumeration context
on the bound object. Query by handle, for example with `NtQueryDirectoryFile`
and extended directory records carrying `ReparsePointTag`. A duplicate handle
refers to the same file object and cannot create an independent native scan
position. If reopening the same object for an independent scan is unavailable, a
serialized scan restarted at the beginning and copied into an owned per-cursor
snapshot is a valid fallback on a listable anchor. Enumeration by wildcard on
the old host name could scan a replacement directory.
[Directory queries](https://learn.microsoft.com/en-us/windows-hardware/drivers/ddi/ntifs/nf-ntifs-ntquerydirectoryfile)
·
[Extended directory records](https://learn.microsoft.com/en-us/windows/win32/api/winbase/ns-winbase-file_id_extd_dir_info)
·
[DuplicateHandle](https://learn.microsoft.com/en-us/windows/desktop/api/handleapi/nf-handleapi-duplicatehandle)

Decode complete records using their byte lengths and offsets. Skip only dot
entries, copy names and metadata before buffer reuse, and retain surplus records
across `ReadDir` calls. Handle a buffer too small for the next name without
emitting a truncated entry or silently skipping it. EOF follows the final batch.
Retain unprocessed records on cancellation. Latch decode and native errors
under the [cursor contract](#directory-enumeration). Report unavailable
optional metadata as unknown. If a record lacks the tag needed to classify
a child, use a literal child lookup relative to the cursor’s own directory,
even after that directory moves. Build the entry from one consistent
observation. If the child has disappeared, continue the scan.

**Nested paths.** Prefer a single root-relative `NtCreateFile` where the
provider enforces no reparse traversal and the required leaf behavior for
the requested disposition. Otherwise open one validated directory name at a
time relative to the previous handle. Use `FILE_OPEN_REPARSE_POINT` for
literal inspection, check each opened directory’s tag, and reject junctions
and symlinks before descending. Never traverse an unknown reparse tag.
For a literal final entry, issue the appropriate operation relative to the
selected parent. Preserve the no-reparse policy on every retry.

Where effective, retain the directory chain with traverse access and omit
`FILE_SHARE_DELETE` to limit moves. Check existing handles, replacement,
reparse-state changes and the actual share checks on that provider. An
attributes-only handle can be excluded from sharing checks. Cover both
rename chains where possible and keep any guard through native completion,
including after cancellation. Preserve real ACL and sharing failures.
When ancestors remain movable, proceed with literal handle-relative
operations and document that a lookup, insertion or other change can follow
a moved parent outside the view. This includes either side of a rename.
[Windows share-access checks](https://learn.microsoft.com/en-us/openspecs/windows_protocols/ms-fsa/8c0e3f4f-0729-49f4-a14d-7f7add593819)

### Opening a Windows file

Validate option combinations, lifetime and view rights before opening. Preserve
native ACL and share checks on every acquisition. For ordinary handles, allow
compatible readers, writers and deleters unless a documented guard requires a
narrower share mode. An I/O right and a share permission are independent. Only
the former grants the caller access.

| Request | Native decision |
| --- | --- |
| Existing file | Select with `FILE_OPEN` and no overwrite, supersede or delete disposition. Grant the requested data access on the selected object. A link gives `ErrSymlink`, a directory gives `ErrIsDir`. An ordinary write starts at zero and preserves the old tail until a write or explicit resize changes it. |
| `RegularOnly`, `Coherent` or `Truncate` | Prefer native type enforcement or a metadata handle with data access to that same object. Otherwise inspect the literal child first, then request data access with a no-reparse `FILE_OPEN` relative to the bound parent. Verify the opened handle identifies a regular file and its ordinary unnamed data stream. Check all requested guarantees before truncating **that handle**. |
| `Create + Exclusive` or `Mkdir` | Issue one relative `FILE_CREATE` for a new non-directory file or directory as appropriate, with the complete creation descriptor. Request the file handle's final access rights in that operation, including for `Read + Create`. The parent authorizes insertion. The new handle exposes only the granted Go access directions. A confirmed occupied slot, even a dangling link or directory, gives `ErrExist`. Qualify the requested flags on the parent before insertion. |
| Nonexclusive `Create` | First try the nondestructive existing-file path. Valid creation settings have no effect on an existing entry. After confirmed absence, preflight the creation guarantees and issue `FILE_CREATE`. Retry selection only after confirmed insertion collision, within a bounded budget and the live context. Exhausted collision retries give `ErrConflict`. |
| `Append` | Use native append placement for each write on the selected regular file, e.g. `FILE_APPEND_DATA` without `FILE_WRITE_DATA` on qualified local storage. Preserve requested read access. Combine with open-time truncation only if both can be enforced on the selected file, otherwise refuse the combination before mutation. Omit `io.WriterAt`. On a read/write handle the next read must start just after this handle's append. A later size query can include peer appends and skip unread bytes. Apply the [handle resize rules](#windows-file-io-and-storage-guarantees) to later truncation. Seeking to EOF before each write leaves a race between appenders. |

For example, `Open("/report", Write + Truncate + RegularOnly)` selects an
existing object without truncation, admits it as a regular file, then sets
length zero on the same live handle. `FILE_NON_DIRECTORY_FILE` alone also
allows devices and volumes. Keep all name, stream and reparse restrictions
on both lookups. Apply the [native fallback](#native-regular-file-opens)
when the leaf can change. A substituted special object may react to the
open before rejection. Close any handle whose kind cannot be established
and return `ErrNotSupported` if the necessary check is unavailable.
Check coherence for an existing file or the proposed creation separately.
After insertion or a successful truncate, a later
initialization or close error is an operational failure. Close owned handles and
report the possible effect. An unlink by the old name could delete another
writer's entry.
[NtCreateFile dispositions and options](https://learn.microsoft.com/en-us/windows/win32/api/winternl/nf-winternl-ntcreatefile)
·
[Windows data-access rights](https://learn.microsoft.com/en-us/windows/win32/fileio/file-access-rights-constants)

### Windows creation security and metadata

Default creation uses the effective token and normal descriptor inheritance. For
`OwnerOnly`, resolve the actual creation owner under that token, including
impersonation. For a supported user SID, pass a security descriptor with that
owner and a present, protected DACL granting the permitted data or directory
rights only to that SID. Use the same effective token when building the
descriptor and issuing the creation call. In Go, keep thread-local impersonation
on its owning OS thread. A null DACL grants unrestricted access. In a directory
exclude grants to others for listing, adding children and deleting children. If
the chosen owner is a group and an allow ACE would grant access to other users
through membership, decline `OwnerOnly` before insertion. A parent granting
broad inheritable rights is a required fixture. Applying a DACL after creation
exposes the entry too early.
[Windows file security](https://learn.microsoft.com/en-us/windows/win32/fileio/file-security-and-access-rights)
·
[Default owner](https://learn.microsoft.com/en-us/windows-hardware/drivers/ddi/ntifs/ns-ntifs-_token_owner)
·
[ACE inheritance](https://learn.microsoft.com/en-us/windows/win32/secauthz/automatic-propagation-of-inheritable-aces)

Report owner and primary group as separate, caller-owned `PrincipalID` values
with the documented authority and `windows-sid` scheme. An owner or group that
cannot be read stays unknown. Set `ModeKnown=false` on the baseline. Go’s
Windows `os.Chmod` maps the owner-write bit to the read-only attribute, and
`os.Chown` returns an error. Reporting Unix permission bits requires more
information than the read-only attribute provides. Decline explicit `Perm`
(including a present zero mode) on creation and decline `Chmod` when the
requested semantics cannot be implemented. Default and `OwnerOnly` without
`Perm` remain distinct requests. Return `ErrNotSupported` for an unmappable
principal or unsupported policy and `ErrPermission` for a permitted mapping
whose assignment the token lacks rights to perform.

For an offered `Chown`, open the literal entry with the required rights. Select
the owner and/or group fields in one `SetSecurityInfo` operation that the
provider qualifies for the requested combination. Preserve omitted fields. An
offered `SetModTime` calls `SetFileTime` on the selected handle with only the
last-write-time argument supplied. Report the provider's actual precision.
Metadata operations on a link must affect the link object itself. A second
principal with traversal bypass can still open a separately accessible file by
known name in an owner-only directory. To protect the child's contents apply its
own creation policy.
[SetSecurityInfo](https://learn.microsoft.com/en-us/windows/win32/api/aclapi/nf-aclapi-setsecurityinfo)
·
[SetFileTime](https://learn.microsoft.com/en-us/windows/win32/api/fileapi/nf-fileapi-setfiletime)
·
[Windows traversal policy](https://learn.microsoft.com/en-us/previous-versions/windows/it-pro/windows-10/security/threat-protection/security-policy-settings/bypass-traverse-checking)

### Windows removal, rename and publication

Apply [virtual root protection](#windows-virtual-root) before native
dispatch. Within a drive, support removal and rename for direct and
nested entries. Select the literal source with the required delete access.
Prefer a name-based operation relative to the bound parent or hold a handle that
excludes conflicting moves through completion. Otherwise check the source
binding as close as possible to submission. A confirmed change before
effects gives `ErrConflict` or a bounded restart from the view root.

**Source race.** A handle can follow its selected entry through a concurrent
move. When a guard is unavailable, disposition or rename can affect that
entry at its new location, even outside the view. A fresh call uses the
original root. Never act on a replacement by reopening the old source
name for cleanup. Callers needing a fixed location must prevent moves of
the source and either parent until completion. Preserve sharing denials,
destination vacancy checks and the [rename rules](#rename).

| Operation | Native implementation and limits |
| --- | --- |
| `Remove` | Prefer a dedicated noninheritable handle that excludes competing deleters through disposition **and native close**. Use a qualified `FileDispositionInformationEx` with `FILE_DISPOSITION_DELETE` and `FILE_DISPOSITION_POSIX_SEMANTICS`. Complete the deleting close before reporting success. On success the removed name is available for reuse, subject to concurrent claims. Compatible existing handles retain their object. The filesystem checks directory emptiness at deletion. Use classic delete-pending only if the name will be reusable on success. Otherwise decline that request before disposition. |
| `Rename` to a vacant name | Use the source selection above and retain both parent handles through native completion. One mapping is `FileRenameInformation` on that source handle with a validated destination basename relative to the bound destination directory and `ReplaceIfExists=FALSE`. Handle exact names and known aliases as described below. A destination lookup can detect occupancy but only the native mutation can claim vacancy. A cross-volume move gives `ErrCrossDevice`. |
| `Rename` with replacement | For a move between distinct objects, the old source name disappears and the new binding carries the source object's security. Honor the [type and alias outcomes](#rename), including empty-directory replacement and moves below self. Windows can reject replacement of an existing directory. Decline a shape whose required semantics the provider cannot deliver. A delete of the destination followed by rename would expose a gap and could destroy the old entry on failure. |
| `RenameAtomic`, `WriteAtomic` | Offer atomic rename where the native operation publishes the destination in one transition. Atomic write additionally needs private staging and enforcement of destination kind, ownership and access restrictions at publication. Check the [publication rules](#publishing-an-atomic-write) for each case. `ReplaceFileW` has distinct metadata-merge and failure behavior. |

Check handles that predate the guard and destination replacement with
POSIX semantics. A supported request denied by sharing keeps its native
error. Never retry an uncertain disposition or rename.

[Disposition and deletion visibility](https://learn.microsoft.com/en-us/windows-hardware/drivers/ddi/ntddk/ns-ntddk-_file_disposition_information_ex)
·
[Native rename](https://learn.microsoft.com/en-us/windows-hardware/drivers/ddi/ntifs/ns-ntifs-_file_rename_information)
·
[ReplaceFileW](https://learn.microsoft.com/en-us/windows/win32/api/winbase/nf-winbase-replacefilew)

**Same slot and hard links.** Confirm source existence and authority.
Byte-identical paths succeed without native submission. For a different
spelling, check case and 8.3 aliases and hard links using the parent’s
lookup rules and live file identity where available. A confirmed alias gives
`ErrExist` for no-replace and a no-op for replacement. Preserve the original
spellings. A negative preliminary check cannot reserve the destination.
Always request the actual replacement policy in the native operation.
Guard alias changes where possible. Document any race in which a newly
created alias can turn a move into a native no-op or spelling change.
Never emulate no-replace by checking first and then overwriting.

[Microsoft filesystem rename algorithm](https://learn.microsoft.com/en-us/openspecs/windows_protocols/ms-fsa/87f86c9b-6c2a-4803-84b7-131a74a434fa)

### Windows file I/O and storage guarantees

| Operation | Mapping and limits |
| --- | --- |
| Stream, `Seek`, `ReadAt`, `WriteAt` | Each open owns its logical stream offset. Serialize sequential access. For positioned I/O, use explicit 64-bit offsets and independent per-request overlapped state on a qualified handle. Complete the transfer before returning or releasing its buffer. Preserve counts and Go EOF/short-write semantics. Expose only methods allowed by the opening mode. [WriteFile](https://learn.microsoft.com/en-us/windows/win32/api/fileapi/nf-fileapi-writefile) |
| `Size`, `Truncate` | Query end-of-file on the live regular handle. On a writable handle use an absolute `FileEndOfFileInformation` update and preserve the logical cursor. If an append handle lacks the necessary rights or cannot retain enforced append placement, refuse resizing with `ErrNotSupported`. Never reopen by name to resize. Require zero-filled reads from an extended region, including after shrinking and regrowing a file. The generic `SetEndOfFile` documentation leaves extension contents undefined. Qualify the actual mapping. [NT end-of-file operation](https://learn.microsoft.com/en-us/windows-hardware/drivers/ddi/content/ntifs/nf-ntifs-ntsetinformationfile) · [SetEndOfFile](https://learn.microsoft.com/en-us/windows/win32/api/fileapi/nf-fileapi-setendoffile) |
| `Identity` | Query `FileIdInfo` on a live handle. Use the complete 128-bit file ID and 64-bit volume serial together with a qualified volume identity in a common domain that disambiguates machines, providers and simultaneously mounted volumes. Two views of the same underlying local files must agree. Do not use drive letters, path strings, truncated IDs or an unqualified remote volume serial as proof of distinctness. Omit identity on providers that cannot keep IDs unique and stable for overlapping handle lifetimes. [FILE_ID_INFO](https://learn.microsoft.com/en-us/windows/win32/api/winbase/ns-winbase-file_id_info) |
| `Coherent` | Grant only on a provider where another participating handle observes a completed write, append or resize, including a read past a previously observed EOF. Read through the live object and avoid stale adapter caches. Qualify remote clients and redirector caching separately. Preflight this option before create or truncate. |
| `TryLockExclusive` | On a qualified local file, use `LockFileEx` on one fixed, documented byte of the coordination file (offset zero, length one) with `LOCKFILE_EXCLUSIVE_LOCK` and `LOCKFILE_FAIL_IMMEDIATELY`. The range may extend beyond EOF. Track ownership per independent open. Reentry and confirmed contention give `ErrLocked`. The range also restricts ordinary I/O to that byte through other handles. Resolve any pending native completion before returning an acquisition result, including after cancellation. Unlock explicitly as part of close, surface errors, and rely on OS cleanup after process death. Qualify eventual reacquisition after owner death and release before reporting a successful close. Keep remote locking disabled without the [partition guarantee](#exclusive-ownership). [LockFileEx](https://learn.microsoft.com/en-us/windows/win32/api/fileapi/nf-fileapi-lockfileex) |
| `Sync`, `CheckDirSync` and `SyncDir` | For file sync, qualify `FlushFileBuffers` on a handle with the requisite access, storage stack and failure model. It must cover prior data and length changes through that handle. Preserve a failed flush. The baseline declines the directory pair. A file flush, write-through rename flag or successful close supplies no evidence of a barrier covering all immediate name changes through other handles. A durable manifest caller therefore stops at directory preflight, before staging. [FlushFileBuffers](https://learn.microsoft.com/en-us/windows/win32/api/fileapi/nf-fileapi-flushfilebuffers) · [Directory barrier contract](#syncing-file-contents-and-directory-entries) |

**Errors at the call site.** Keep the original NTSTATUS or Win32 error and the
caller's virtual operands. A confirmed exclusive-create or no-replace collision
maps to `ErrExist`. A confirmed missing component maps to `ErrNotExist`, and a
nonempty-directory refusal to `ErrNotEmpty`. Preserve ACL denial as
`ErrPermission`. Preserve sharing violations and delete-pending as native
operational errors. An already-owning handle and confirmed contention in the
ownership-lock operation give `ErrLocked`. Classify a reparse rejection from
evidence about the literal entry, or return the native error if the cause is
ambiguous. Use `ErrNotSupported` only for a confirmed, effect-free capability
refusal. Propagate cancellation, disk-full, mapped-file and I/O failures. A
canceled or disconnected request already submitted may have completed. Reconcile
native completion and release local resources once, without replaying a
mutation.
[Windows I/O cancellation](https://learn.microsoft.com/en-us/windows/win32/api/ioapiset/nf-ioapiset-cancelioex)

### Platform permissions and identity

| Backend | Creation, inspection, and mutation |
| --- | --- |
| Linux | [Creation credentials and metadata](#linux-creation-credentials-and-metadata) defines what the Linux adapter can apply on first exposure. |
| macOS | Apply the [creation and principal rules](#macos-names-and-creation-security) at first exposure. For later changes use the [literal-entry metadata operations](#macos-operations). |
| Windows | Apply the [creation descriptor and SID rules](#windows-creation-security-and-metadata) at first exposure. Check parent and child rights independently, including traversal bypass and delete-child rights. |
| Memory | Keep principals and modes on nodes, and enforce them using the view’s configured identity and group membership. Initialize security and insert the new node under the same tree lock. Snapshot metadata for listings. |
| WebDAV and other remote services | Use the authenticated session and the service’s principal domain. Report unknown fields individually. Default creation can use service policy. Advertise ownership and permission changes only where supported. Explicit private creation requires a service operation that protects the entry from first exposure. |
| Mounts and restricted views | Forward the complete creation request to the responsible child, retain principal authorities in returned metadata, and apply the wrapper’s rights to every mutation. |

Mode and principal representations follow Go conventions. The additional
authority field disambiguates equal IDs issued by different systems.
[Go file modes](https://pkg.go.dev/io/fs#FileMode) ·
[Go OpenFile](https://pkg.go.dev/os#OpenFile) ·
[Go Chmod](https://pkg.go.dev/os#Chmod) ·
[Go Chown](https://pkg.go.dev/os#Chown) ·
[Go user IDs](https://pkg.go.dev/os/user#User) ·
[Windows file security](https://learn.microsoft.com/en-us/windows/win32/fileio/file-security-and-access-rights)

### Native no-replace rename

Handle byte-identical paths as [validated no-ops](#rename) first. For
different paths use the native replacement policy. Qualify the occupied-slot
outcome, including aliases of the source, and resolve both operands from the
receiving root. Apply the
[platform rules for concurrent ancestor moves](#subview-lifetime-and-confinement)
to both parents. Capability varies by filesystem or network provider.

| OS | Operation for `RenameOptions{}` |
| --- | --- |
| Linux | `renameat2` with `RENAME_NOREPLACE`. The kernel and mounted filesystem must support the flag. [Linux rename(2)](https://man7.org/linux/man-pages/man2/rename.2.html) |
| macOS | Use the [Darwin rename mapping](#macos-operations) and qualify `renameatx_np` with `RENAME_EXCL` on the selected volume. Darwin reports this capability with `VOL_CAP_INT_RENAME_EXCL`. [macOS rename(2)](https://keith.github.io/xcode-man-pages/rename.2.html) |
| Windows | Qualify the [handle-relative rename and alias rules](#windows-removal-rename-and-publication). A no-replace flag can protect a vacant slot, but Windows has distinct behavior when the destination identifies the source. [Native rename algorithm](https://learn.microsoft.com/en-us/openspecs/windows_protocols/ms-fsa/87f86c9b-6c2a-4803-84b7-131a74a434fa) |

### Scope of confinement

The [subview contract](#subview-lifetime-and-confinement) governs how gofs
uses names and handles. The host, filesystem implementation and mount layout
are trusted. Each path call starts at the receiving root. The adapter enforces
the chosen traversal policy and documents concurrent rename races. A faulty
or malicious filesystem can expose objects outside that root. gofs does not
attempt to detect or contain such behavior.

A bind mount below the root can expose a directory from another tree.
A hard link inside the view can name an object also accessible outside it.
Changing that object through either name affects the same file. Native views
do not reject mount crossings, inspect link counts for outside aliases, or
isolate a mount namespace. A caller requiring isolation must control the host
namespace and backing store. An explicit virtual mount in the next section
is part of the namespace managed by gofs and follows its routing rules.

## 6. Mounts and composite namespaces

A mount maps a virtual directory to a child `FS`. With `/cache` backed by memory
and `/documents` by WebDAV, `/cache/index` is `/index` in the memory child.
`/cache-old/index` does not match `/cache`. Route on the longest
**whole-component** prefix. A lookup exactly at a mount point selects the child
root.

`NewMountFS` binds the base view at `/` and each supplied `Mount.Root` at its
`Mount.At` path. A mount path must be a valid, non-root `Path`. A zero path
gives `ErrInvalidPath`. A second binding for `/`, a duplicate mount point or a
nil view gives `ErrInvalidOptions`. An empty table yields an independently
closable view of the base.

Build the table from shallowest mount point to deepest, independent of input
order. Acquire an independent reference to the base and to each child root, even
when two entries use the same supplied view. `Sub("/")` can acquire these
references. If construction fails, release every acquired reference once and
report any cleanup failure. The caller retains all supplied views on every
return. Closing the composite releases only its own references. Files, cursors
and subviews already issued retain theirs.

| Visible entry | Lookup and enumeration | Changes through the composite |
| --- | --- | --- |
| Mount point | An exact match selects the child root. Its parent lists it once and filters any shadowed backing entry, including accepted aliases. | Removing, moving or replacing the mount point gives `ErrPermission`. Ordinary entries within it use the child's rules. |
| Synthetic ancestor | A fixed virtual directory supplies a missing prefix. It appears once in its parent. A backing entry shadowed at that prefix stays hidden. | Protect the directory from removal, relocation or replacement. |
| Backing directory used as a mount ancestor | Traverse it under the core rules. For a mount at `/a/b`, lookup of `/a/b/x` requires a traversable `/a`. A missing `a`, a link, or another non-directory gives `ErrNotExist`, `ErrSymlink` or `ErrNotDir`, respectively. | Protect this ancestor through the composite. An independent backing-store writer can still change which routes are reachable. |
| Ordinary entry | Route to the deepest matching mount on a whole-component boundary. A cursor may stream backing entries while filtering the relevant mount names. The collecting helper sorts. | For unprotected entries in different mount instances, rename gives `ErrCrossDevice`, even if both mounts use the same backend. |

For each proper prefix below the nearest mounted root, inspect the visible entry
under the core no-follow rules. A backing directory supplies a real ancestor.
Only confirmed absence under an established parent creates a synthetic ancestor
in the table. A link gives `ErrSymlink`, another non-directory gives `ErrNotDir`,
and a denied or failed probe ends construction. An exact mount point shadows the
backing leaf regardless of its kind. For example, with mounts at `/a` and
`/a/b/c`, classify `b` in the root mounted at `/a`. The base's hidden `/a/b` has
no bearing on that decision.

A synthetic directory stays virtual for the lifetime of the table. It lists its
immediate configured children and reports `KindDirectory` with unknown optional
metadata. Lookups for other names there give `ErrNotExist`. Its own metadata and
child slots are read-only. Creating an unconfigured child or changing the
synthetic directory's metadata gives `ErrPermission`. An operation on a
configured child uses the mount-point and root rules above. Operations *inside*
a mounted child use that child's rights. A later backing entry at the synthetic
path stays hidden.

Name equivalence in the containing directory governs duplicate detection,
routing, enumeration, shadowing and boundary protection. Two mount paths known
to be equivalent give `ErrInvalidOptions`. Return `ErrNotSupported` if the
composite cannot enforce that directory's equivalence rules. A fixed synthetic
directory compares its configured child names by raw bytes. If equivalent
spellings in a backing parent denote the same synthetic prefix, install that
prefix once and list its smallest configured spelling in raw-byte order. Input
order cannot change the listing.

**Routing under concurrent changes.** For each new call, check real backing
ancestors through the receiving view without following links. Validate both
routes for rename. Hold an available guard through selection or mutation
where possible. Otherwise recheck the mutable prefixes immediately before
dispatch and proceed through the bound child. Propagate observed traversal
errors before dispatch. Lack of a move guard alone never prevents nested
operations. Keep enforcing name equivalence, mount protection and the
child's own rights.

For example, with a mount at `/a/b`, another writer can move `/a` between
the last check and a create in `b`. The file can appear in the configured
child even if `/a/b` is temporarily unreachable. A replacement symlink
does not redirect the operation. The next call checks `/a` afresh. Never
replay a submitted mutation to repair a changed route. Callers requiring
continuous visibility must coordinate changes to the backing ancestors.
Synthetic ancestors are fixed. Previously granted handles retain their
bindings.

**Protected entries.** Report `Info.MountProtected` on exact mount points
and every protected ancestor, real or synthetic, including accepted aliases.
A nested composite preserves protection reported by its child. Keep this
flag consistent in `Lstat`, directory listings, wrappers and rebased
subviews. An ordinary path inside a mounted child has the child's normal
protection status. The flag covers configured namespace boundaries, including the
[Windows drive entries](#windows-virtual-root). It does not require
detecting native mounts within a drive or host directory.

A composite `Sub` binds the selected directory and rebases only descendant
mounts visible through it. Resolve link text from the root of the receiving
view. With explicit following, a link in `/cache` can reach `/documents` in the
composite. Inside `Sub("/cache")`, the same absolute target selects a child of
the cache root. [Recursive removal](#recursive-removal) respects configured
mount protection before descending by default.

For a release bundle at `/bundle`, suppose its `current` symlink stores
`/config`. An explicit follow from the composite root selects the composite’s
`/config`, which can be writable. An explicit follow from `Sub("/bundle")`
selects the image’s own `/config`. The receiving view and the selected mount
both enforce their rights. A composite subview also retains any nested mounts
below it. For traversal confined to archive bytes alone, pass the original image
view or one of its own subviews to the helper. The raw target stays `/config` in
both views.

### Routing core methods and extensions

Dispatch path operations to the child responsible for the operand and file
operations to the handle actually opened. For example, a local handle can
support `ReadAt` even when a file on a remote mount offers sequential reads
only.

| Operation | Mount wrapper responsibility |
| --- | --- |
| `Rename`, `RenameAtomic` | Bind the composite source, route the composite destination, enforce boundary rules, then translate both to the same child. Refuse cross-mount moves. |
| Proposed `Exchange` and `HardLink` | Check both literal operands and applicable rights. Refuse protected slots and cross-mount changes before submission, even if two mounts share a backend. Dispatch once on a single eligible route. |
| `WriteAtomic` | Publish only at the bound destination slot. Preserve the child’s visibility guarantee and the composite view’s mount-boundary rules. |
| `Chmod`, `Chown`, `SetModTime` | Route metadata updates to the visible entry. Enforce the current view’s rights and the final-link rule at invocation. |
| `SyncDir` | Route both the advance check and the barrier through the bound view. At a mounted child root, sync that child's directory. Expose the operation on a composite or synthetic root only if the wrapper can persist every mutable immediate entry it presents. |
| `Size`, `Truncate`, `Sync`, `TryLockExclusive` | Bind to the returned file. Preserve its lock domain across aliases and across independently constructed mounts of the same backing store. |
| Other operations | Forward an operation only when its operands, rights, lifetime, and results remain correct in the composite view. |

## 7. Visibility, durability, and remote failures

| Guarantee | What the caller can rely on |
| --- | --- |
| Atomic visibility | At the destination, an atomic write publishes complete contents and an atomic rename publishes the moved object. A replacement changes directly from the old binding to the new one. |
| Durability | The documented data or namespace changes survive the specified failure, such as a crash or power loss. |
| Conditional update | The operation may commit only if a specified condition holds at commit time. |
| Isolation | An isolation level defines which changes from concurrent operations a transaction may observe. The core supplies no multi-call transaction. |

`Rename` protects its requested replacement condition. `RenameAtomic` also
guarantees a single transition at the destination. In the absence of
other changes, lookups during replacement can see the old object or the
moved object, never a missing destination, placeholder or partial copy.
A previously vacant name becomes occupied in one step. Existing handles
keep their bindings. An implementation must not unlink the destination
before moving the source.

Both names may refer to the moved object during the call. Success requires
the move to be complete, including removal of the source binding, except
for the [no-op cases](#rename). Applications requiring a consistent view
of both names during the move must coordinate observers and writers.
No atomic rename freezes concurrent writes to the file's contents.

Exclusive creation reserves a name atomically. It does not atomically publish
the contents written afterward.

### Cross-handle visibility

The default open permits buffering, a snapshot selected at open, or publication
on successful close. On a readable and writable regular file, a later read of
the same range through the same handle reflects its own completed write in the
absence of an intervening change. A second handle may still see earlier bytes or
an earlier length. Each backend documents when it publishes ordinary writes and
when existing or newly opened readers refresh. A successful close reports
completion under those rules. It carries no portable power-loss guarantee.

Use `OpenOptions.Coherent` on **each participating reader and writer** when the
reader must see a completed write while the writer is still open. Once a
successful `Write`, `WriteAt`, or `Truncate` returns, a read or handle-size
query begun afterwards on another coherent handle to the same object must
observe the changed bytes and length, subject to intervening changes. This
includes append, growth, shrinkage, and truncation by a successful coherent
open. An already-open reader at the former EOF can read newly appended bytes at
that offset. The rule applies across subviews, aliases, and independent clients
of the same backing store that grant coherent opens. Replacing a pathname leaves
existing handles bound to their original object.

Overlapping operations have no additional ordering or whole-page atomicity
guarantee. A coherent open grants neither durability nor additional I/O methods.
An engine can select a positioned-I/O algorithm using the returned file’s
interfaces and call `File.Size` when it needs the current length. A helper
cannot force a cached reader to refresh, and reopening by name could select a
replacement object.

### Syncing file contents and directory entries

Success means the covered state can be recovered after an abrupt process or
storage-host restart, including power loss, assuming functioning storage that
honors its documented persistence barriers. For remote storage the boundary
includes the authoritative store. Each supporting backend documents that
boundary. A client-cache flush, queued writeback, or successful upload
acknowledgement alone is insufficient evidence of stable storage.

| Operation | State covered by a successful call |
| --- | --- |
| File `Sync` | The effects of writes and resizes completed through this handle before the call began, including any open-time truncation and metadata needed to retrieve the bytes at the correct length. Later changes can supersede them. The caller may keep writing after sync. The file's name and unrelated attributes have separate persistence rules. |
| Directory `SyncDir` | The effects of creates, unlinks and rename bindings among immediate entries that completed after this view was acquired and before the barrier began. Changes through other views of the same directory are included. Acquire both parent views before a cross-parent rename and sync both afterwards. File contents and descendant directories require their own barriers. |

Acquire the directory view before starting the changes whose durability matters.
`CheckDirSync` is an optional early check and does not start or reset this
interval. A fresh `Sub("/")` starts its own interval. Opening a new view after a
failed barrier gives no evidence about the failed update. After a writeback
error, recovery must establish the intended contents and bindings before
acknowledging them as durable.

**Publishing a durable manifest.** Assume the database directory already has a
durable name. The publisher controls the staging slot from creation through
rename and serializes competing manifest updates. An ownership lock can provide
that coordination among cooperating clients. This protocol requires a backend
that grants `RenameAtomic` for this directory and policy. `Sub` pins the
directory, while the staging name can still be reused by anyone with authority
to change its entries.

| Step | Required result before proceeding |
| --- | --- |
| 1. Bind the directory | Obtain `dir` with `Sub` and call `gofs.CheckDirSync(ctx, dir)`. On error, stop before creating a staging file. Keep this view open through step 4. |
| 2. Prepare the file | In `dir`, exclusively create a fresh regular file with the owner and access policy intended for the published manifest. Write the complete contents, call `gofs.Sync(ctx, f)`, then close `f` and check the close error. A failure at any of these steps ends the update before rename. |
| 3. Publish the name | Call `gofs.RenameAtomic` once with both names in `dir`. For replacement of an existing manifest, pass `RenameOptions{Replace: true}`. A first publication that requires a vacant name uses the zero value. Rename carries the staging file's metadata into the destination. |
| 4. Make the binding durable | After a successful rename, call `gofs.SyncDir(ctx, dir)`. Acknowledge a durable update only after this barrier succeeds. If it fails, the new name can be visible while its crash outcome remains unknown. |

**Linux manifest publication.** Use the same `RenameAtomic` step with
native destination replacement. Readers open the published name. The
staging name can still exist during the rename. File sync, close and
directory sync remain necessary for the durability claim.

[Linux rename](https://man7.org/linux/man-pages/man2/rename.2.html) ·
[Linux sync](https://man7.org/linux/man-pages/man2/fsync.2.html)

A caller can remove a known, still-owned staging entry after a confirmed
pre-publication failure. After an uncertain rename, use the application's
recovery procedure before attempting cleanup. Reopening the directory by its old
name can select a replacement. Syncing the original bound directory also works
after it moves. File and directory sync are independently optional. A failed
barrier gives no new persistence guarantee and leaves earlier successful
barriers in force.
[Linux file and directory sync](https://man7.org/linux/man-pages/man2/fsync.2.html)
· [SQLite durable deletion](https://sqlite.org/c3ref/vfs.html)

### Exclusive ownership

An engine that admits one owner opens a dedicated regular coordination file with
`Write + Create + RegularOnly`, leaving `Exclusive`, `Append`, and `Truncate`
clear. It calls `gofs.TryLockExclusive(ctx, f)` directly. Only after success may
it start protected work, and it keeps `f` open until that work ends. Cooperating
callers keep that directory entry in place, including after release. Opening or
creating a file alone establishes no ownership. A helper based on exclusive
creation leaves a stale name after owner death.

Acquisition succeeds for at most one open handle to the same object at a time. A
competing call returns `ErrLocked` without waiting for the owner. Transport or
OS calls may still take time and honor context cancellation. Independent opens
contend in the same process, across processes and clients, and through aliases,
subviews, or mounts of that object. Reacquiring on the owning handle also
returns `ErrLocked`. The lock coordinates participating callers. Ordinary access
to database files is governed by their own rights.

Ownership lasts until the owning handle closes or its process terminates.
Closing an unrelated handle or the originating view, or canceling the
acquisition context after success, leaves the lock held. The backend reclaims an
abandoned lock without requiring removal of the file and without granting
ownership to two live holders. After successful close a new acquisition can
succeed. If acquisition or release acknowledgement is lost, propagate the error.
The caller must do no protected work on an uncertain acquisition and must close
its handle once. Close always ends local use, even if release cannot yet be
confirmed. A live holder must never silently lose exclusion during a network
partition. Expiring leases alone cannot implement this contract.
[Pebble ownership locks](https://github.com/cockroachdb/pebble/blob/master/vfs/vfs.go)
·
[Windows lock lifetime](https://learn.microsoft.com/en-us/windows/win32/api/fileapi/nf-fileapi-lockfileex)

### Publishing an atomic write

The publication point is the instant the complete new file becomes reachable at
the destination name. Opening that name before publication selects the old file,
if present. Opening it afterwards selects the new file, absent a later change. A
replacement leaves other hard links and already-open handles on the old object.
The destination at publication determines which creation or replacement rules
apply. An earlier lookup can describe a slot that another caller has since
filled.

| Destination at publication | Required result |
| --- | --- |
| Vacant slot | Publish the complete file with the requested creation settings. |
| Regular file | Publish the complete contents with the destination’s ownership and access restrictions at commit. Valid creation settings have no effect on replacement. |
| Symlink, directory, or other kind | Leave the entry untouched. Return `ErrSymlink`, `ErrIsDir`, or `ErrNotSupported`, respectively. |

Restrict staging access to the writer and trusted backend components until
publication.

**Vacant names.** Support this case independently of existing-file
replacement. Apply the creation policy for the destination
and publish with a native vacancy check. A private staging area on the same
store must allow publication with the intended inherited permissions. A
concurrent claim must survive. On a confirmed collision classify the
observed entry and apply the corresponding rules, or return `ErrConflict`
when the observation is unstable. Never replay the reader or switch to an
unconditional replacing rename. Release private resources on every exit
and remove only staging entries that are still under the writer's control.

**Replacement.** Apply the destination owner, group, and access restrictions
that hold at commit, including applicable ACLs. A concurrent restriction
must survive publication or cause the commit to fail.
Honor native rules that clear execution privileges when contents change.
Modification time can reflect the new write. If the backend cannot preserve the
required security metadata and publish the contents in one visible change, it
must decline replacement with `ErrNotSupported` before altering the destination.

Read `src` through EOF and honor the Go reader contract, including bytes
returned with EOF. A non-EOF source error or staging failure leaves the
destination untouched by this call. Preserve its cause and identify the step.
Classify a source failure with a nil code even when the reader returns a
filesystem sentinel. The caller retains ownership of the reader. A refusal may
already have consumed input. Any permitted retry needs a replayable source and
must start again at byte zero. Advertise `WriteAtomic` only where the backend
can enforce the final-entry rule at publication. A temporary file followed by an
unconditional replacing rename can overwrite a newly installed link or discard
an ACL tightened during staging. A native adapter may support `RenameAtomic` and
still decline `WriteAtomic` on the same volume.

### Interpreting failure

Use the effect of the call being handled. The same deadline can expire before a
request is sent or while its commit reply is in flight. An observed
pre-submission cancellation gives `EffectNone` for that primitive. For an
enclosing helper, include earlier successful mutations before assigning the
effect.

| Evidence at the operation boundary | Classification and retained evidence | Consumer action |
| --- | --- | --- |
| Atomic publication definitively declined, with clean staging teardown | `ErrNotSupported / EffectNone`. The source might have advanced. | A strict writer returns the refusal. A preferred-atomic byte writer can enter its ordinary write procedure once after checking the live context. It replays its own bytes from offset zero. |
| A non-EOF source error ends atomic staging | `nil / EffectNone`. Keep the reader's error and any cleanup failure. | Report the failure. No fallback open is permitted, even when the source's error matches an unsupported operation. |
| Cancellation before a mutating request could reach the backend | `nil / EffectNone`, with the context cause. | Stop on this context. Any later request needs live authority, the intended operands and valid preconditions. |
| Create, append, publish, lock acquisition or close-time upload might have reached the store | `nil / EffectUnknown`, with the last confirmed stage and the original cause. A later collision or a matching file cannot establish who committed. | Reconcile before a fresh mutation or staging cleanup. After uncertain acquisition, do no protected work and close the handle once. |
| An in-place copy completed truncation and wrote a known prefix before a definitive write failure | `EffectPartial` for the copy. Keep counts, the I/O error and any close error. A lost acknowledgement for the last chunk changes the effect to `EffectUnknown`. | Report the incomplete copy. Recovery must establish which bytes reached the destination. |
| A recursive remove with `CrossMounts` deleted a child before a protected mount entry refused removal | The failing primitive reports `ErrPermission / EffectNone`. The enclosing remove reports `ErrPermission / EffectPartial` if this is its only failure. | Report what was removed and where traversal stopped. The earlier removal stands. |
| Publication succeeded and the subsequent directory barrier reported an I/O failure | The publish-and-sync procedure reports a nil code and `EffectApplied` for the binding when the barrier has an operational I/O failure. Retain the barrier error and stage. Persistence is unconfirmed. | Report the durability failure. Use the application's recovery protocol before acknowledging the update. |

Failure classification does not grant a general retry. Check the operation's
collision, replay, skip or fallback policy. Stop submitting dependent changes on
an uncertain result. Close each owned handle once, including when close itself
reports failure. An effect-free refusal at the last step cannot erase earlier
work. [Remote retry rules](#disconnects-cancellation-and-retries) ·
[Preferred-atomic policy](#writing-with-preferred-atomic-visibility)

### Remote adapters

Each supported direct protocol has its own subpackage, with connection setup and
protocol dependencies local to that adapter. An OS-mounted SSHFS, v9fs or NFS
export uses `native.OpenLocal` and follows the qualification rules for that mount
configuration.

A release reader calls `Sub("/releases")`, lists `/` in the child view, then
opens `/manifest.json` through that view. If another client moves the directory
between those calls, the open still starts at the selected directory. A pinned
WebDAV revision can serve that workload. A 9P server can retain a live directory
reference. Both start each call at the acquired root under the
[subview contract](#subview-lifetime-and-confinement).

| Deployment | Candidate workload | Condition for offering it |
| --- | --- | --- |
| Immutable WebDAV export | Bind an export revision as `/`, use `Sub("/releases")`, list its children and read a manifest. | One revision pins the entire namespace and its contents. The service exposes a literal tree of collections and regular files, with a lossless spelling for each visible member. Close the parent and keep using the child. Use a read-only view that returns `ErrPermission` on writes. |
| Mutable WebDAV service | Read a selected representation. Offer writable opens or namespace changes individually. | The service must bind the initial root, use literal lookups from that root, and enforce the operation-specific conditions below. A GET response bound to the selected file can back an ordinary sequential reader. Later URL requests need their own binding evidence. |
| Direct SFTP client | Read an open file or enumerate an open directory over one session. | The deployment must support literal no-follow selection from a bound root. The returned server handle then serves file I/O or enumeration. An immutable, link-free export is one possible starting configuration. |
| Native adapter over SSHFS | Perform a native workload on a particular mounted export. | Qualify the kernel, SSHFS build and options, SFTP server, credentials and backing filesystem together. A local-volume result does not qualify the mount. |
| Direct 9P client | Bind an attach root, open a child directory as a view, then list and read its direct children. | Qualify the negotiated dialect and export. The server must preserve directory references, resolve names literally and report file kinds and required errors faithfully. Exercise nested operations and [moves during a walk](#direct-9p-and-mounted-v9fs). |
| Linux v9fs mount, including virtio-9p | Run a native workload against a named mount and export. | Record the kernel client, server, negotiated dialect, transport, identity mapping and cache mode. Exercise changes from outside the mount. Results from the direct 9P adapter qualify a different access path. |

**Admission starts at the root.** A constructor that lacks a mechanism to bind
the selected root returns `ErrNotSupported`. A missing export, denied
credentials or failed connection retains its own error. Read-only credentials
restrict one actor. Other writers can still rename, replace or insert links. For
a mutable export, a service can supply an object-addressed root plus literal
relative operations, or enforce a guard over every relevant writer through the
operation. An immutable export needs a version selector whose meaning cannot be
reassigned while a view is live. If the service retires the revision, serve only
bytes and entries still bound to it under the view's rights. Fail operations
that need access to the retired revision. The adapter can keep its binding
private. These reads need no public `gofs.Identity`.

An admitted read profile must succeed on a named workload. Stat and read
both direct and nested files, enumerate an unchanged directory completely
and keep using a child view after closing its parent.

**Concurrent moves on direct remote adapters.** Support nested paths
wherever the corresponding direct operation works. For example, allow
`Open("/releases/manifest.json")` without requiring a separate `Sub`.
Start each operation from the bound root and resolve every component
literally. Prefer a scoped server operation, a stable revision or a guard
against ancestor moves. Otherwise use fresh directory references for this
call, minimize the interval before use and recheck the route when practical.
Apply this to nested reads, `Sub`, mutations, both parents of a rename,
staging and cleanup. A mounted export follows its native backend's rules.

A move before selection can expose a replacement at the old name. A
move during the call can carry a selected directory outside the view
before a later lookup or change relative to it. Document which operations
permit this race. Callers needing continuous containment must prevent
competing moves. Never reuse the intermediate reference for another
call or replay an uncertain mutation. Lack of an ancestor guard alone
does not justify refusal. Still require a stable root, no symlink
traversal, binding of acquired objects and each operation's own guarantees,
including exclusive creation and no-replace rename. A check followed by
an unrelated request to a reusable URL cannot establish those guarantees.

**Round trips.** Keep the wire batch size independent of `ReadDir(ctx, n)`. One
reply can serve many calls with `n = 1`. For a full scan, use metadata carried
in directory replies and fetch only information required to identify a literal
kind. Leave unavailable optional fields unknown. On an immutable revision, reuse
validated ancestor metadata within its authority and revision. On a mutable
export, a cached ancestor can never supply the final confinement check. Measure
requests, transferred bytes and peak buffered bytes for a full scan and for
stopping after one entry.

#### WebDAV paths and directory reads

Configure the origin and the export's root path once. Encode each virtual `Name`
into one URI path segment. For an absolute URI or absolute-path `DAV:href`,
validate the wire path before normalization, reject malformed escapes, split on
literal slash, then decode each segment exactly once. Require the configured
scheme, host and effective port. Compare the decoded root and parent paths by
whole components. The baseline accepts a final collection slash as a wire
convention and rejects userinfo, query, fragment, dot components, decoded
separators, NUL and ambiguous aliases. Preserve a literal plus. A virtual name
containing the three characters `%2F` travels as `%252F`. An encoded slash
cannot denote a child name. Apply the same mapping to both operands of `MOVE`
and to returned locations. Return `ErrInvalidName` for an unrepresentable
virtual or enumerated name. A malformed or out-of-scope server reference is a
protocol error. Read the member's name from its validated href. A display name
is presentation metadata and may be shared by several members. Disable automatic
redirects in this profile.
[WebDAV URL handling](https://www.rfc-editor.org/rfc/rfc4918.html#section-8.3) ·
[URI encoding](https://www.rfc-editor.org/rfc/rfc3986.html#section-2.4)

Use depth-zero `PROPFIND` for literal metadata and depth one for an opened
collection. Request `DAV:resourcetype` and the optional metadata the adapter can
represent. Parse the XML by expanded names. A `207 Multi-Status` carries
resource and property results. Omit the collection's own response after checking
its status, accept immediate children only, and require a known literal kind for
each emitted entry. An unavailable optional size or time leaves its known flag
clear. A property-level `404` says that property is missing. A missing or
inaccessible required kind, a failed member, or truncated XML ends the scan with
an error. A service exposing only regular files and collections can map an
explicitly empty resource type to `KindFile`. Establish how the service exposes
links and special objects before using that mapping. For a stream open, the
literal kind check and the GET body must describe the same selection. A
collection can have its own downloadable representation.
[WebDAV PROPFIND](https://www.rfc-editor.org/rfc/rfc4918.html#section-9.1) ·
[Multi-Status](https://www.rfc-editor.org/rfc/rfc4918.html#section-13)

An immutable export must also present a finite directory tree. DAV binding
extensions can expose an ancestor again as a child collection. An ordinary
collection edge consumes no symlink hops in `gofs.Walk`. Qualify the exported
topology or use a service-provided tree projection. Decline the tree profile if
the export can expose a collection loop.
[WebDAV collection binding loops](https://www.rfc-editor.org/rfc/rfc5842.html#section-2.1.1)

Bind a `Dir` at `OpenDir` and establish its directory kind before returning. On
the immutable profile a depth-zero type check and depth-one scan can share the
pinned revision. On a mutable namespace both must refer to the same selected
collection. A streamed response may supply a directory snapshot if the service
binds its enumeration at acquisition. Deferring the first request on a reusable
URL can enumerate a replacement directory. Stream the response into bounded
batches. A short batch has no bearing on EOF. A paged service keeps tokens
private to the bound directory, revision and credentials, consumes empty pages
with a continuation, and treats an expired or nonadvancing token as a terminal
error. Preserve already delivered batches and close the body or cursor on early
exit. Use one listing's properties for its children where possible. Per-child
probes add round trips and can describe replacement entries. Bound response
buffers and any private spooling. If a limit is exceeded, report a resource
error and release the transfer. Never turn a truncated listing into EOF.

For `ReadAt`, a private snapshot gives each call the same bytes without another
request. A range-based reader must bind each request to the selected object and,
for snapshot reads, its exact representation and content coding. An immutable
URI or a service-enforced binding plus a strong representation validator can do
this. A weak ETag alone cannot validate byte equality. Keep a range-based reader
on one content coding, for example by requesting identity coding and checking
the response. For a single-range `206`, verify `Content-Range`, the body length
and the requested offset. Slice a full `200` only after verifying it belongs to
that selection. Translate `416` to EOF only when the length of the bound
representation establishes that the offset is at or beyond its end. A short
transfer before a promised boundary is an I/O error. Omit `io.ReaderAt` when
only sequential access qualifies.
[HTTP ranges](https://www.rfc-editor.org/rfc/rfc9110.html#section-14.4) ·
[HTTP validators](https://www.rfc-editor.org/rfc/rfc9110.html#section-8.8.1)

#### WebDAV writes and namespace changes

| Caller request | Conditions at the server |
| --- | --- |
| `Open(Write + Create + Exclusive)` | Reserve the actual vacant slot before returning a usable handle. A conditional `PUT` with `If-None-Match: *` can contribute the vacancy check if every occupied slot counts and the service enforces it on this method. Also require literal traversal, creation security at first exposure and a binding for subsequent I/O. A deferred upload at close leaves the slot unreserved during the open. |
| Ordinary writable `Open` | Keep the selected object's identity through flush or close. A plain writable open starts with existing bytes and zero offset. A no-write close on a nontruncating open preserves concurrent updates. A staged whole-file upload requires the ability to update that same object and to preserve unaffected bytes. Grant append only if each write appends at the authoritative end with competing appenders. Computing an offset from an earlier size query leaves a race. |
| `Mkdir`, `Remove` | `MKCOL` can implement one creation in a bound parent if the requested initial rights take effect at insertion. For `Remove`, enforce file/link removal or empty-directory removal at the mutation. WebDAV collection `DELETE` recurses. An earlier empty listing or file stat leaves a race. Refuse before sending a delete that could remove anyone's children. |
| `Rename`, `RenameAtomic` | `Overwrite: F` on `MOVE` covers destination occupancy only. Require bound parents, source identity and metadata preservation, same-object and kind rules, and protection of a nonempty destination directory. A recursive collection move can partially succeed even with a vacant destination. Offer directory rename only with a service primitive that moves the entry as a unit. Qualify atomic destination visibility separately for `RenameAtomic`. |
| `WriteAtomic` | An in-place `PUT` can change the object seen by old aliases. Require private staging, complete publication, old-object survival and commit-time destination kind, ownership and access checks. A temporary URL followed by ordinary `MOVE` cannot establish these by itself. If staging consumes `src` and then fails, preserve the destination and report the source or staging error. |
| `Coherent`, `Sync`, `SyncDir`, `TryLockExclusive` | Admit each guarantee independently. HTTP success gives no evidence of stable storage. Readers retaining an old response can serve ordinary snapshots. A DAV lock with a renewable timeout alone cannot protect a live owner through a partition longer than its lease. |

A strong ETag can guard the representation read at a URL with `If-Match`. A
replacement object can have the same bytes and tag. Even a service exposing
`DAV:resource-id` needs an object-addressed operation or a server-enforced
identity check **in the mutation itself**. A separate identity query leaves a
race. For a whole-file upload based on old bytes, guard their revision too, or
otherwise serialize the update. A confirmed revision conflict ends that write.
These checks implement the existing handle contract. A caller-specified
conditional-write API remains deferred.
[HTTP preconditions](https://www.rfc-editor.org/rfc/rfc9110.html#section-13.1) ·
[WebDAV resource identity](https://www.rfc-editor.org/rfc/rfc5842.html#section-3.1)
·
[Collection deletion](https://www.rfc-editor.org/rfc/rfc4918.html#section-9.6.1)
· [MOVE](https://www.rfc-editor.org/rfc/rfc4918.html#section-9.9) ·
[Lock timeouts](https://www.rfc-editor.org/rfc/rfc4918.html#section-6.6)

#### Direct SFTP and mounted SSHFS

| Operation | Direct SFTP v3 (as used by OpenSSH) | Through an SSHFS mount |
| --- | --- | --- |
| Select a file, directory or subview | `OPEN` and `OPENDIR` select by path. `LSTAT` or `REALPATH` before `OPEN` leaves a race. A directory handle supports `READDIR`. It supplies no general directory-relative open for `Sub`. Require a stable namespace or a server mechanism that binds the root and enforces literal no-follow lookup. Apply the remote move rules to nested calls. A server jail alone still allows in-tree link traversal. | Check how the mount presents remote links and resolves parents. A mount that follows links on the server can hide the entry from local no-follow checks. Qualify the bound root, subviews and live directory cursors against an independent server-side mover. |
| Use an issued handle | Use the session's handle for offset reads/writes, `FSTAT` and supported handle-based resize. Match pipelined replies by request ID. Drain pending writes and report their failures before a successful close or barrier. Distinct open-handle tokens can designate the same file. Treat loss of the session as loss of those handles unless the service provides verified recovery. | SSHFS documents failures on pre-reconnect opens. Propagate the failure. A new caller open can select the current name. Never repair an old handle, subview, cursor or unacknowledged write by opening its old pathname. |
| Compare identities and copy | Offer `Identity` only with a common domain and stable object IDs across independent opens and aliases. | SSHFS can report different inode numbers for hard links to one server file. Withhold `Identity` when that is the available evidence. Existing-file overwrite-copy then stops before truncation. A proven exclusive create can still support copying to a vacant slot. |
| Create, remove and rename | `SSH_FXF_CREAT` plus `SSH_FXF_EXCL` is a candidate for reservation. `REMOVE` and `RMDIR` distinguish removal operations. Base rename and `posix-rename@openssh.com` have different replacement semantics. Verify all slot conditions under competition before enabling either rename policy. | Exclude replacement workarounds that remove the destination before attempting rename. They can lose the destination if the second step fails. Record independent evidence for no-replace, replacement and atomic destination visibility. |
| Cache, ownership and persistence | Negotiate extension names **and versions** for each session. `fsync@openssh.com` requests a file barrier on the server handle. Establish the backing store's failure boundary. Directory durability, cross-client coherence and exclusive ownership each need their own mechanism. | Account for kernel and SSHFS data, name and attribute caches, writeback, credential mapping and the service beyond the mount. Synchronous writes or disabling one cache establish only that setting's behavior. Verify append, coherence, owner-only access, locks and both barriers separately wherever claimed. |

For a direct SFTP listing, read `filename` and the structured `attrs` from each
`SSH_FXP_NAME`. Honor the attribute-presence flags. A zero size with the flag
set is known, and a missing size flag leaves it unknown. The human-readable
`longname` has no portable layout. If the entry kind is unavailable, obtain it
from a confined, literal selection in the bound directory or fail the scan. Keep
one outstanding read per cursor unless the service can preserve batch order and
recover gaps. Consume the batch before requesting another and finish on
`SSH_FX_EOF`. A lost `READDIR` reply may already have advanced the server's
directory cursor. Report a terminal error unless the *same batch* is
recoverable. Sending another `READDIR` could omit entries from an unchanged
directory.
[SFTP directory reads](https://datatracker.ietf.org/doc/html/draft-ietf-secsh-filexfer-02#section-6.7)
·
[SFTP name replies](https://datatracker.ietf.org/doc/html/draft-ietf-secsh-filexfer-02#section-7)

On SSHFS, check the actual workarounds and principal mapping. `workaround=fstat`
can query a pathname for a handle operation. If that path can be reused,
withhold handle-relative size and identity based on that query.
`workaround=truncate` can replace a server resize with a whole-file transfer.
Qualify it under competing writes and path replacement before exposing handle
truncation. With `allow_other`, several local users can act through one SSH
credential. Record which checks occur in the kernel and which principal the
server sees. Test `OwnerOnly` from both sides wherever claimed.
[SSHFS permissions, ID mapping and workarounds](https://man7.org/linux/man-pages/man1/sshfs.1.html)

Scope cached entries, negative lookups, attributes and bytes to the export,
principal, view policy and binding or revision that makes reuse valid. A TTL can
improve listing performance. It cannot authorize a fresh selection, establish
slot vacancy, prove ancestry during a mutation or prove that two objects differ.
On reconnect or remount, recheck negotiated capabilities before granting new
handles. A handle that loses its binding fails further operations that need it.
A credential refresh can continue an existing operation only under the same
authority, view restrictions and binding. For ownership locks, failing a later
I/O call cannot retroactively exclude another owner. Grant that capability only
under the [partition contract](#exclusive-ownership).
[SFTP v3 operations](https://datatracker.ietf.org/doc/html/draft-ietf-secsh-filexfer-02#section-6)
·
[OpenSSH extensions](https://github.com/openssh/openssh-portable/blob/master/PROTOCOL)
·
[SSHFS options and limitations](https://man7.org/linux/man-pages/man1/sshfs.1.html)

#### Direct 9P and mounted v9fs

A **fid** refers to a server-side selection within one 9P session. A **qid** is
the server's description of the selected object's identity and type. Negotiate
the dialect and maximum message size (`msize`), then attach to the intended tree
with the view's authority. Use the dialect returned by the server. A 9P2000.u or
classic session needs its own operation mapping after a downgrade from 9P2000.L.
Keep an unopened directory fid for walking each bound view. A zero-element
`Twalk` to a fresh fid can give `Sub("/")` its own lifetime. Use a separate fid
for a directory cursor or stream. Opening a view's walking fid for I/O would
also disable future walks from it. Each child view, file and cursor retains the
session after the parent closes.
[9P walk](https://9fans.github.io/plan9port/man/man9/walk.html) ·
[9P version negotiation](https://9fans.github.io/plan9port/man/man9/version.html)

**Where a fid helps.** Suppose the view binds directory `A`. On a server with
literal, identity-preserving walks, a one-component walk from `A` selects its
child at that instant. A later open can use the returned fid even if the child
moves, provided the server continues to address that object. For a create
directly in `A`, create relative to a private clone of the bound fid. Classic
`Tcreate` changes that fid to the opened file on success. If the caller requests
`/work/x` and another client moves `work` outside `A` after the first walk,
a create on the retained `work` fid can put `x` in the moved directory.
Prefer server-enforced ancestry, immovable ancestors or a move guard
through insertion. Without these, walk from `A` for this call, keep the
selected parent fid only as long as needed and issue the create promptly.
Apply the same rule to later steps of a deep read and both parents of a
rename. A single multi-component message alone promises no atomic
ancestry check. A fresh call must walk again from `A`.

[9P create](https://9fans.github.io/plan9port/man/man9/open.html) ·
[Subview confinement](#subview-lifetime-and-confinement)

| Operation | Adapter rule |
| --- | --- |
| `Lstat`, `Sub`, `Open` | Accept a walk to a fresh fid only if its returned qid count equals the number of requested components. A short successful `Rwalk` leaves the proposed fid unbound and supplies no cause for the failing component. Use individually guarded, diagnosable steps where the profile needs precise errors. Classic textual errors require a documented server mapping. Decode 9P2000.L `Rlerror` using Linux errno values. For `RegularOnly`, verify kind on the same fid used for open before any effect. Establish which entries on a synthetic export implement ordinary file semantics. A read from an event file, for example, may consume the next event. [9P control files](https://9fans.github.io/plan9port/man/man4/acme.html) |
| `OpenDir`, `ReadDir` | In classic 9P2000, `Tread` on an open directory returns whole stat records. Advance the wire offset by the bytes received. In 9P2000.L, `Treaddir` resumes with the offset in the last returned wire entry. Keep this opaque cookie private to that open cursor. Buffer complete records beyond the caller's entry limit and drain them before fetching again. Validate record lengths and names, omit dot entries, and use only valid attributes. Resolve an unknown kind under the same view and binding, or fail the scan. [Classic directory reads](https://9fans.github.io/plan9port/man/man9/read.html) · [9P2000.L readdir and getattr](https://github.com/chaos/diod/blob/master/protocol.md) |
| File I/O and identity | Keep the open fid for offset reads and writes. Size each request to fit negotiated framing and any smaller nonzero I/O unit. Advance by the actual returned count. A qid describes an object on the server. Use its path field for `gofs.Identity` only in a qualified identity domain with stable alias equality and no reuse across live handles. Its version can change on write and its type describes kind. Including either a mutable version or an ordinary session-local fid in the object ID breaks comparison across opens. [9P objects](https://9fans.github.io/plan9port/man/man9/intro.html) · [9P read and write](https://9fans.github.io/plan9port/man/man9/read.html) |
| Create, remove and rename | For 9P2000.L, evaluate `Tlcreate` with exclusive flags, `Tunlinkat` on the bound parent and `Trenameat` on both parent slots against the requested semantics. `Trenameat` has no no-replace flag. Decline the default rename unless the service guards vacancy at commit. Classic `Tremove` consumes its fid even on a reported failure. Use a disposable fid only where the server enforces the requested parent and name at removal. A moved-object removal can otherwise affect the wrong name. [9P2000.L operations](https://github.com/chaos/diod/blob/master/protocol.md) · [9P remove](https://9fans.github.io/plan9port/man/man9/remove.html) |
| Sync, locks and mounted access | 9P2000.L supplies `Tfsync` and a record-lock protocol. Qualify the covered file or directory, authoritative persistence and handle-owned lock lifetime independently. For native access through Linux v9fs, verify the actual dialect, cache and access options with a second client or a host-side writer. Virtio names the transport. Guest and server caches can still affect a result. [9P2000.L fsync and locking](https://github.com/chaos/diod/blob/master/protocol.md) · [Linux v9fs options](https://docs.kernel.org/filesystems/9p.html) |

A new session can reuse fid numbers. A successful `Tversion` on an existing
connection also discards that session's fids. Invalidate the old references,
including parked directory cursors. A new attach starts a new view. Preserve an
old view only with a separately qualified recovery mechanism that proves the
same root, authority and pending-operation outcome.
[9P session reset](https://9fans.github.io/plan9port/man/man9/version.html)

#### NFSv4.1 mounts

An expired NFSv4.1 filehandle can leave a name occupied by a replacement.
Propagate a stale-handle failure unless lower-layer recovery proves the original
binding. A successful unstable `WRITE` can still require `COMMIT`. If the
verifier changes across server restart, the client must recover the affected
unstable data or fail the file barrier. A mounted adapter depends on that client
behavior. Session replay can recover a cached reply for the original request
within the protocol's replay guarantees. If session state or the reply is
unavailable, a new application-level rename cannot establish the earlier result.
[NFS filehandle recovery](https://www.rfc-editor.org/rfc/rfc8881.html#section-4.4)
· [NFS COMMIT](https://www.rfc-editor.org/rfc/rfc8881.html#section-18.3) ·
[NFS session replay](https://www.rfc-editor.org/rfc/rfc8881.html#section-2.10.6)

#### Disconnects, cancellation and retries

Consider a client creating `/out` exclusively. The server creates it, the reply
is lost, and a second client replaces the entry. Repeating the create may now
return a perfectly accurate collision for the **second** attempt. Reporting that
collision for the first attempt would tell its caller that nothing changed. Keep
the first outcome uncertain.

| Evidence available to the adapter | Result exposed to the caller |
| --- | --- |
| Cancellation or connection failure before any effective request could reach the server | Return the original cause with `EffectNone`. A bounded retry of a pre-effect failure may proceed while the context is live, using the same operands, authority and guards. |
| Definitive refusal of the only attempted mutation | Translate the operation-specific cause. A `412` caused solely by a failed vacancy condition gives `ErrExist`. A failed revision guard on the selected object gives `ErrConflict` if no more specific outcome applies. Map a confirmed access denial to `ErrPermission`. Keep an ordinary DAV resource lock distinguishable from contention on `TryLockExclusive`. |
| Generic SFTP `SSH_FX_FAILURE`, ambiguous HTTP `409` or an unexpected mutation `207` | Preserve the protocol error, virtual operands and any reported member outcomes. A partially applied request gives an operational error even if a member reports a refusal. A later stat cannot diagnose an earlier collision, missing parent or unsupported operation. A profile that cannot distinguish a contractually required refusal cannot advertise that operation. |
| Mutation possibly delivered, including cancellation while awaiting its reply | Report a nil portable code and `EffectUnknown` with the transport, protocol or context cause. Identify the last confirmed stage in the diagnostic. Keep it ineligible for fallback. Submit no fresh create, append, truncate, rename, close-time upload or deletion to resolve it. A lookup can guide application recovery, but identical bytes at the same name cannot establish who published them. |
| Cancellation races a definitive reply | Honor the known result, including a committed mutation. If acquisition succeeded, hand the usable handle to the caller. If local setup fails before handoff, release the acquired handle and report the setup error with any confirmed effect. A later cancellation cannot turn a known creation into an effect-free refusal. |
| Accepted write followed by a failed flush or close | Report the failure even when every earlier write succeeded. End local handle ownership on close, release local resources once, and preserve any earlier I/O error alongside the close error. Clean up a remote staging entry only while its identity and the caller's right to remove it remain established. |

In diagnostics, distinguish a request never submitted, a confirmed result and an
unknown outcome. Include the virtual path, protocol status and request
identifier where available. Omit credentials, lock tokens and signed URL
parameters. Account for redirects and retries below the adapter, including the
HTTP client, proxy or mount. HTTP method idempotence alone cannot tell this
caller which actor installed the current object. Protocol-level retransmission
is safe only where the service recognizes the *same* operation and preserves its
result, authority and preconditions across the relevant failure. A replayable
body or a client-generated request ID alone supplies no such guarantee. A read
can be retried within budget only if it is repeatable at the same logical
position and still addresses a selection allowed by the call. A cursor-advancing
request and a read from a synthetic event stream can consume data at the server.
For either consuming operation, fail after ambiguous delivery unless the exact
outstanding result is recoverable. An issued handle must resume against its
original object or snapshot.
[HTTP retries](https://www.rfc-editor.org/rfc/rfc9110.html#section-9.2.2) ·
[Go HTTP transport](https://pkg.go.dev/net/http#Transport) ·
[SFTP status replies](https://datatracker.ietf.org/doc/html/draft-ietf-secsh-filexfer-02#section-7)

A wire request can cover only part of one Go `Write`. Keep the accepted byte
count separate from remote publication. A synchronous stream can submit chunks
in order and report the confirmed prefix with an error. A buffered writer can
acknowledge a prefix it has copied into its own buffer, then surface a later
publication failure at flush or close. Every short Go write has a non-nil error.
If a chunk's effects are uncertain, the reported count gives the caller no safe
restart offset at the server. Stop further submissions that depend on that
outcome, preserve the error through close and release the handle once. A
successful exclusive open still reserves the name even if a later write fails.
[Go writer contract](https://pkg.go.dev/io#Writer)

On 9P, `Tflush` requests cancellation of one tagged exchange. Honor an original
reply that arrives before `Rflush`, including a successful create or allocated
fid. Once a flush is sent, withhold the old request tag from reuse until the
flush completes or the session ends. If `Rflush` is the only reply and a
mutation could already have taken effect, report uncertainty. A flush
acknowledgment supplies no rollback or storage barrier. Release each remaining
live private fid once through `Tclunk`. Account for fids already consumed by
`Tremove` or session reset. Keep session-scoped identifiers out of circulation
while a late reply could still affect their accounting.
[9P flush ordering](https://9fans.github.io/plan9port/man/man9/flush.html)

An HTTP request context also controls response-body reads. For a streaming
`Open` or `OpenDir`, give the transfer to a handle-owned cancellation scope.
Honor the opening context until acquisition finishes, and detach its
cancellation atomically at handoff. An individual `ReadDir(ctx, n)` still honors
its own cancellation, including during a blocked page fetch. Release the
canceled response. Keep buffered entries and any token that can recover
the same position. If that position is lost, report terminal cancellation
under the [cursor contract](#directory-enumeration).

Document how a blocked stream or close-time request ends, including any
transport timeout. Bound in-flight bytes, requests and staging per handle
and across the shared session. When the limit is reached,
apply backpressure or return a resource error. Release capacity on early close,
cancellation and protocol failure. For shared SFTP sessions, account for late
replies to canceled requests and retain the connection while sibling handles
depend on it.
[Go HTTP request lifetime](https://pkg.go.dev/net/http#NewRequestWithContext)

## 8. Conformance and failure cases

Use the reusable FS conformance tools in `gofs` to run the mandatory cases on
every backend and through wrappers. For each optional primitive, run the
corresponding cases wherever it is offered. Test the shared helper policies
against a minimal backend and again with the required capabilities enabled. The
cases that require controlled interleavings or failures describe the
observations a test implementation must enable. Validate native behavior
separately on Linux, macOS and Windows for the operations each implementation
claims. Record the backend, volume or service configuration and rights for each
run. On a supported readable fixture demonstrate actual success opening and
reading a known file, obtaining metadata, scanning a directory and using an
independent subview. Record path-specific refusals separately from successful
capability tests. Exercise direct and nested workloads on each native backend.
Run the [nested path cases](#nested-path-tests-for-macos-and-windows) on
both macOS and Windows.

### Error classification and consumer actions

The proof-oriented interface changes add the following conformance cases
alongside the existing backend cases.

| Case | Expected observation |
| --- | --- |
| A nil or typed-nil required input, a value-backed visitor, and an absent skip reporter | Invalid interface arguments fail validation before I/O or method dispatch. The value-backed visitor runs. An absent reporter preserves strict walk errors. A visitor that closes the supplying view returns without deadlock and the walker releases all owned cursors. |
| A reader returns its last three bytes with EOF, or a short count with another error | Consume the valid prefix in both cases, preserve the operational error and check close. Exercise nil and empty buffers, counts at both endpoints and the exact no-progress threshold. |
| An open fails before acquisition and after confirmed exclusive creation | Both errors return a genuine nil file. Only the latter accounts for creation. A separate successful open returns a usable handle across parent close. |
| Omitted and explicit zero mode, independently unknown owner and group | The published request distinguishes absent mode from mode 0000. Editing returned metadata never changes an earlier snapshot or the backend. Ignored payloads on absent fields never trigger an ownership or mode change. |
| An extension supplies an uncomparable error value and a malformed `OpError.Code` | `OpError.Is` can inspect an uncomparable target without panicking. A malformed uncomparable code yields `nil / EffectUnknown` and cannot authorize fallback. A documented, comparable adapter sentinel still round-trips. |
| Cancel a lookup of the root with `ErrNotExist` as the cause | `errors.Is` finds cancellation and the cause. `Classify` reports `nil / EffectNone`. A fresh lookup still returns a directory. |
| Marshal an `OpError` with zero, one and two operands | Always include numeric `Effect`. Check omitted paths, a root component, distinct spellings for byte FF and literal `%FF`, code text and joined causes. The original error still classifies and unwraps identically. |
| Repeated diagnostic text | Give an `OpError` two distinct errors with identical text. Expect the text once in `Error()`, both fields in JSON, both identities reachable with `errors.Is` and the original classification. A cause with additional context keeps that context. |

Run these cases at the public call and through a transparent wrapper. Use a
recording backend or a fault-injecting transport to count lookups, submissions,
closes and fallback opens. Check the returned code and effect, the cause
available via `errors.Is` or `errors.As`, and the observable target state. The
expected results below are acceptance criteria for implementations.

| Inject or arrange | Expected observation |
| --- | --- |
| Invalid flags on a closed read-only view, then valid flags on that view, then a valid create on a live read-only view | In order, `ErrInvalidOptions`, `ErrClosed`, `ErrPermission`. All have `EffectNone`. The denied call performs zero entry lookups and zero creates. |
| A missing virtual leaf, then an internal reopen failure carrying the same native “missing” error, then a retired remote revision | Only the first classifies as `ErrNotExist` and can enter a permitted create-on-missing branch. The latter two retain diagnostic causes and perform zero inserts. A wrapper adding context preserves each result. |
| No-replace rename collides, a revision guard fails, then a reply is lost after the change | The first two yield `ErrExist / EffectNone` and `ErrConflict / EffectNone` respectively. The last yields `nil / EffectUnknown`. The loss remains visible through the cause. No second rename is submitted. |
| Pass a reader that returns `gofs.ErrNotSupported` to `gofs.WriteAtomic`. Separately inject a backend refusal and a refusal plus an independent cleanup error. | The reader failure gives `nil / EffectNone`. The sole refusal gives `ErrNotSupported / EffectNone`. The refusal plus a private cleanup failure gives `nil / EffectNone` when the public target is known untouched. It retains both causes. Return each result through a recording atomic receiver to the byte-slice preferred helper. Only the sole refusal permits an ordinary branch. On a backend supporting the first ordinary open mode, count one fallback open. Repeat with a missing-method metadata probe that fails as unsupported and expect zero fallback opens. |
| Ordinary fallback also refuses | Return an eligible unsupported result from `WriteAtomic`, then an eligible refusal from the combined ordinary open. The v1 `WriteFilePreferAtomic` makes one atomic call, one ordinary open and zero subsequent opens or writes. Its result preserves the ordinary refusal. |
| Publication result | For byte, stream and bounded copy helpers, verify `true, nil` on atomic success and `false, nil` on ordinary success. Inject an atomic `EffectApplied` error and a cleanup error after atomic success. Both keep true. A lost acknowledgement returns false with `EffectUnknown` and no replay. Pre-publication and ordinary failures always return false. |
| Wrap a refusal with `%w`, put it in a one-child join, then join it with an independent timeout. Separately wrap the sentinel in an `OpError` with nil code. | The first two classify identically to the refusal. The multi-cause join yields `nil / EffectUnknown`. The enclosing `OpError` supplies its own effect and nil code. All four may match the sentinel through `errors.Is`. |
| A descendant lookup is denied, a visitor returns `ErrPermission`, then listing and close both fail | The descendant denial can invoke `OnSkip.Skipped`. The identical value from the visitor stops the walk without a skip. When a skippable listing failure and close failure coincide, expect zero skip notifications for that failure, no further visits, both causes and `nil / EffectNone`. |
| Cancel before sending an exclusive create, then cancel after sending and discard the reply | Both errors match `context.Canceled` (or `context.DeadlineExceeded` for deadline expiry) and have a nil public code. Only the first has `EffectNone`. The second has `EffectUnknown` and the caller tries zero alternate names. In a third run, deliver a definitive success before cancellation wins and return the handle. |
| Enable `CrossMounts` and remove one child before a protected mount refuses removal, then separately fail directory sync after publication | Check the enclosing effects, respectively `EffectPartial` and `EffectApplied` for the visible binding. Inspect the surviving entries. The barrier failure prevents a durability acknowledgement. |
| Exhaust a clean directory, truncate a listing page, and corrupt a ZIP payload that reaches its declared byte count | Only clean exhaustion yields exact `io.EOF`. A valid read on the failed cursor repeats its terminal error. A ZIP integrity failure exposes `fsarchive.ErrFormat` and its cause. A collecting `ReadFile` returns a nil slice and the error. |

Run these additional cases at the boundary where a caller would make its decision.

| Fixture | Expected classification and action |
| --- | --- |
| For every core code in the catalog, return the bare sentinel, a single `%w` wrapper and a one-child join. Then return an unrelated error with the same text or only a custom `Is` match. | The first three produce that exact core code and `EffectNone`. The lookalikes produce `nil / EffectUnknown`. Test an unfamiliar non-comparable error value too. Classification must return without panicking. |
| Return `fsarchive.ErrLimit` in `OpError.Code`, then as a bare reader error during archive capture. Repeat the first case with a new adapter-defined sentinel. | The archive budget failure classifies as `fsarchive.ErrLimit / EffectNone`. Capture wraps the reader error as `nil / EffectNone` and preserves its cause. A new explicit adapter code survives classification and takes the generic consumer's default branch. |
| Close an exclusively created empty session file with a cleanup error | The reservation helper returns a nil code and `EffectApplied` with the close cause. With no other actor, the name is still occupied. Count one create and one close. |
| Make a listing fail with a wrapped `io.EOF`, then separately exhaust a clean listing and make only its close return `io.EOF`. | Return the sorted entries collected before failure, including the full listing on a close-only failure, with an error distinct from exact EOF. The cleanup-only failure has `nil / EffectNone`. A stream consumer can still process a nonzero count delivered with exact EOF. |
| On a closed cursor with a latched page error, try a nil context, then valid contexts with zero and positive limits. On a file without positioned I/O, try `ReadAt` with negative and valid offsets. | Cursor gives `ErrInvalidOptions`, then `ErrClosed` twice. File dispatcher gives `ErrInvalidOptions`, then `ErrNotSupported`. All give `EffectNone`. |
| Confirm the first write chunk, lose the second acknowledgement, then fail close independently. Separately inject a definitive rejection of the second chunk after the first became visible and allow close to succeed. | The enclosing write in the first run has `nil / EffectUnknown`, retains the confirmed prefix and both failures, closes once and sends no replacement write. The second run has `EffectPartial` with the known prefix. |
| During a two-path copy, return `ErrNotExist` for a missing source. In another run let a competing creator win the first exclusive destination open. | The first performs zero destination creates. Only a confirmed destination collision takes the overwrite helper's bounded re-resolution branch. A two-path diagnostic retains the caller's operands in order. |

### Paths, handles, and resolution

At each string or adapter boundary, test an embedded NUL whose prefix
alone would succeed. Include an existing input and a vacant output.
Check both operands of two-name operations separately. A rejected path
must leave contents and vacancy intact. In archive fixtures use an
effective name with an embedded NUL in a length-delimited field, distinct
from format padding. Check remote names after protocol decoding and before
issuing a request using that name. Keep opaque `LinkTarget` round trips
separate from storage and traversal validation.

| Case | Expected observation |
| --- | --- |
| Path grammar and display | Round-trip valid names with non-UTF-8 bytes, literal backslashes, controls, and printable Unicode. Check valid UTF-8 display, exact recovery with `strconv.Unquote`, and distinct display for a raw invalid byte and its literal escape spelling. Reject NUL, invalid components, zero paths, and unrepresentable native names at the appropriate boundary. Verify that `Parent` and `Base` on a zero path yield invalid values. A valid one-component path has `Root()` as its parent. |
| Text codecs | Round-trip values, JSON map keys and entry names containing arbitrary bytes, including a literal percent escape. Reject a malformed or noncanonical escape, encoded slash, dot component or invalid path without changing the receiver. Zero paths and names fail to render or marshal. Decode JSON `null` into a populated value and check the corresponding error and intact prior contents. Optional pointer fields become nil. |
| Principal JSON | Round-trip the triple with Unicode, literal percent escapes and a real replacement character. Check invalid UTF-8 separately in each field. In-memory validation accepts a nonempty triple. Marshaling the principal, its policy or its metadata fails with `ErrInvalidOptions` when that principal is present. |
| Principal decoding | Decode a valid surrogate pair and a literal U+FFFD. Refuse malformed UTF-8 and an unpaired high or low surrogate with `ErrInvalidOptions`. Include an input with a valid first field and a malformed later field. Verify the populated receiver is unchanged after failure, including through an optional principal. |
| Optional JSON encoding | Marshal an absent mode with a nonzero stored value and an absent owner with invalid UTF-8. Both encode like zero optional values, including inside a policy. A present mode `0000` remains distinguishable. A present principal with invalid UTF-8 still fails. |
| Optional mode decoding | Decode a valid presence flag followed by an out-of-range mode, then a valid mode followed by a malformed flag. Both failures leave the original flag and mode unchanged. Updating only the value to zero keeps a present mode present. |
| Link target codecs | Round-trip empty, relative, absolute, repeated-slash and trailing-slash targets, dot components, byte FF and literal percent escapes through text, JSON values and map keys. Reject noncanonical escapes and JSON `null` without changing the target. |
| Optional creation fields | Compare `WithMode(0400)`, `WithMode(0)` and an absent field carrying `0400`. Verify the first two are present. Use `WithPrincipal` for both owner and group. Validate malformed IDs and disallowed bits at the policy boundary. |
| Metadata | Check `KindUnknown` on zero metadata and failed lookups. Verify all three type predicates for every kind with an unknown mode. They all return false for `KindOther` and `KindUnknown`. Reject a full directory mode in creation settings and accept its ordinary permission bits. |
| Reported size | Have a regular file report `SizeKnown` with size zero and yield bytes. Verify content helpers read through EOF or enforce their actual byte limit. |
| Filesystem root | On a stable tree, look up the same file by absolute path through views opened with `""` and `"/"`. On Windows include the [drive component](#windows-virtual-root) in that path. |
| Host directory | Bind the same directory with and without a final native separator. Check the volume root, duplicate separators, dot components, a symlink and a regular file with a trailing separator. |
| Path operands | Check invalid receiver, invalid base and two zero paths for `RelativeTo`. Expect `nil, false` with `ErrInvalidPath`. A valid mismatch has no error. A backend length refusal matches `ErrNameTooLong` and retains its native cause. |
| View path translation | Round-trip paths through equal and nested roots, including the root itself and non-UTF-8 names. Check disjoint roots and partial component matches. Distinguish a mismatch from each zero operand. After a rename, compare the recorded path with the still-bound subview. |
| Directory expressions | Accept `/reports/` in directory helpers and metadata lookups. Verify canonical `Resolve`, `ErrNotDir` for a file, `ErrNotSymlink` from `ReadlinkAt` on a directory and normal absence rules. Reject `/reports//` everywhere. Reject `/reports/` in `ParsePath`, `ResolveLexically`, file writes, removal and rename before mutation. Verify both directories survive `MkdirAll("/a/../b")` and a file at `/a` prevents creating `/b`. |
| Sorted collection | Fail a scan after two entries in reverse order. Return both sorted with the error. Repeat with cancellation, a close-only failure and simultaneous read and close failures. Close once and never delete children from a failed listing. |
| Truncate and append | Read the first byte of a nonempty file on a fresh read/write append handle. Write a byte and verify it was appended. A subsequent read on the same handle returns EOF on an unchanged file. Append via a coherent peer and verify a coherent reader on the first handle receives just the new byte. Open a nonempty regular file with both flags and `Write`. Verify immediate empty contents, then interleave writes with another appender. Verify the whole append sequence. If unsupported, verify no change to a file or vacant slot. Omit `Write` and expect `ErrInvalidOptions`. |
| Root refusals | On a live view and a minimal view lacking optional methods, check the root table. Include a valid reader for `WriteAtomic("/")` and verify zero bytes consumed. Repeat with a closed view, and with an explicitly denied mutation on a live read-only view, to check precedence. |
| Core methods on a minimal backend | Call each method through `FS` or `File`. Check invalid arguments, then closed receivers, read-only denial and root rules before an unsupported result. A valid unsupported mutation yields `ErrNotSupported / EffectNone`. Confirm unchanged entries, metadata, bytes and offsets. No helper probes for a missing core method. |
| Extension dispatch | Without atomic extensions, `gofs.WriteAtomic` at a vacant slot returns `ErrNotSupported` and creates nothing. Exercise missing and symlink parents, a missing `RenameAtomic` source, root restrictions and closed views. An absent file extension returns `ErrNotSupported` even after close. Denied wrapper mutations return `ErrPermission`. An implemented extension receives one invocation and zero preflight calls. |
| Directory scans | On a fixed tree, compare sets across backends and include every immediate child exactly once. Exercise batch size one, a short nonfinal batch, empty directories, an empty remote page with a continuation token, terminal EOF, cancellation, late page errors, and early close. Keep a returned batch across the next read. Check sorted results for `gofs.ReadDir` and for raw scans from the in-memory implementation across different insertion orders and batch sizes. |
| Memory snapshot retention | Verify a full first read transfers the snapshot. Retain a single-entry batch, drain the cursor and close. Neither that batch nor the final remainder should share the original array. |
| Collecting a cursor | After a positive batch, use zero and negative limits on independent cursors. Check every remaining entry, a non-nil empty slice at exhaustion, then exact EOF with a positive limit. Check JSON `[]` on an initially empty directory and after repeated drains, including the sorted helper. Interrupt collection after progress. Verify the prefix accompanies the error, cancellation resumes without duplicates, and terminal errors repeat. |
| Linux child inspection | With ordinary owner credentials, open a directory containing `file.txt` with mode `0400` on the directory. Opening succeeds. The first read reports `ErrPermission` and the child's virtual path in `Component`. Restore `0700` and check the same error repeats until close. A new cursor lists the child. Also inject concurrent enumeration and inspection failures and verify both causes and the child path. |
| Directory cancellation | Cancel before the first read and between batches. Resume with a fresh context. Interrupt a buffered batch before and after decoding one entry, then resume with a smaller limit. Verify each child exactly once on an unchanged tree, retained earlier batches and repeated EOF even with a canceled context. Close early with buffered names outstanding. |
| Default access | Verify `OpenOptions{}` reads an existing file, refuses writes and leaves a missing slot vacant. `Create` alone grants read access on creation. A read-only view still denies creation. Check write-only and read/write modes separately. |
| File modes | For each row of the mode table, check return counts, `errors.Is`, positioned-I/O interfaces, and unchanged data and offset after denial. Check that a sequential-only handle fails the `io.ReaderAt` assertion and a positioned reader passes it. Include zero-length I/O, denied reads at EOF, failures opening read-only objects for writing, and `ErrClosed` precedence. |
| Independent stream positions | Open the same regular file twice for read. Advance the first cursor, then read byte zero on the second. Repeat with a non-truncating read/write open. Verify each offset after a positioned read and confirm the original contents after both handles close. |
| Peer offset after truncation | Write `abc` through a coherent handle. Truncate through another coherent open. A non-append write of `d` through the first handle resumes at offset three and leaves three zero bytes followed by `d`. A peer reader retains its own offset. An append write still uses the current end. |
| Traversal and final links | Exercise every row of the backend table with a link in the middle and at the end. Include a dangling final link, a missing parent, optional creation at a vacant slot, and directory operations at `/`. |
| Final metadata observation | Read `Stat` and `Lstat` at a final link under the default policy. Only `Lstat` returns link metadata. If `Stat` performs two lookups, replace an ordinary entry with a link between them. A successful result must come from a policy-compliant observation. Explicit following can return target metadata or a bounded resolution error. |
| Resolver order | Resolve relative input against a non-root CWD. First check default rejection of links in the CWD, an ancestor and the final name. With following enabled, exercise relative and absolute targets, `/link/../x`, `/file/../x`, above-root traversal, absolute-target rejection, terminal dots on lookups and entry mutations, and a link chain that uses the last permitted hop. One more expansion must give `ErrSymlinkLoop`. Include hops consumed while resolving the CWD. |
| Directory link targets | Preserve the slash in `reports/` on readback. In follow mode check directory success, `ErrNotDir` for a file, `ErrInvalidLink` for `reports//` and no file creation for a missing directory. Repeat through a second link. With a dangling `/alias` storing `data/reports/`, check that default `MkdirAll("/alias/today")` refuses and explicit following creates all three directories with the supplied policy. |
| Restrictive `MkdirAll` | Under ordinary owner permissions create `/a/b` with `WithMode(0400)` on a backend enforcing these bits. If the first creation prevents descent, verify `ErrPermission / EffectPartial`, the original mode on `/a`, no `/a/b` and no attempt to widen permissions. Inspect with separate authority if necessary. |
| Symlink target round trip | Create representable absolute, relative (`./shared/config`) and dangling targets. Check `ErrInvalidLink` for unrepresentable targets. Read their exact bytes through the creating view, subview and mount, and via host readlink using the documented reversible native encoding when supported. Give the three destinations in the [subview example](#creating-links-for-use-in-subviews) distinct contents. Rejecting absolute targets permits creation and reading but following gives `ErrInvalidLink`. |
| Creation through a link | For a dangling `/alias`, default helper create returns `ErrSymlink` with its target absent. Explicit following permits ordinary helper create at that target. Exclusive create returns `ErrExist`. Atomic write rejects the link. Check both names afterward. |

#### Chained links and recursive changes

Run these milestone 12 cases in memory and on applicable native fixtures.
Use a recording view for precise interleavings and cleanup counts.

| Case | Required observation |
| --- | --- |
| [Chained targets](#internal-partial-resolution) | Exercise the missing and non-directory variants, a final target ending in a slash and a cycle. Repeat with the last expansion exactly at and one past the hop limit, including a hop spent in the CWD. Check that pending suffixes survive each expansion and links retain their original bytes. |
| [Nested link fixture](securejoin-libpathrs-review.md#recursive-helpers) | With `/a` pointing to `b/outer`, `/b` to `c` and `/c` to `d/inner`, resolve `/a/end`. Check the prefix `/d`, the failure at a missing `inner` and the pending suffix `outer/end`. A file at `inner` gives `ErrNotDir`. On the complete tree two hops give `ErrSymlinkLoop` and three reach `/d/inner/outer/end`. Repeat with an absolute target in a subview and verify the suffix survives the reset. |
| Linux link policy | Vary `fs.protected_symlinks` and `MS_NOSYMFOLLOW` independently. In a sticky world-writable directory use links owned by the caller, directory owner and a third user. Change only the group as a control. Include a nested mount with a different policy. Record active settings, compare literal `Readlink`, default refusal and explicit following, and verify zero writes through refused links. |
| Ordered creation and binding | On an empty tree `MkdirAll("/a/../b")` creates both directories. Exercise `MkdirAllSub` through a parent that grants search and creation but denies enumeration. Verify binding requires no listing. |
| Concurrent `MkdirAll` | Release several creators together on one deep path, then on overlapping prefixes. With sufficient rights and stable directories all succeed. Vary creation modes and verify only the winning creation sets each new directory's initial policy, subject to backend filtering. Existing directories retain their modes. |
| Interrupted `MkdirAll` | Between absence and insertion have a peer create a file, directory or symlink. Retry only a confirmed effect-free collision and reapply link policy. In separate runs, delete the top directory, the deepest existing prefix or a newly created child. Also test cancellation after one insertion and loss of a creation reply. Check remaining names, partial or unknown effects and no replay of an uncertain mutation. |
| Multi-batch `RemoveAll` | Force several listing batches. Inject a late read or close error, including one caused by `ENOENT`, and require propagation with zero child removals from that listing. Then exercise a vanished child, a directory replaced by a link and an insertion before final removal. Verify target survival, bounded completion and `ErrNotEmpty` for a confirmed nonempty directory. Account for earlier removals. |
| Competing `RemoveAll` calls | Start two removers together on the same deep, branching tree, then on overlapping subtrees. Rebuild the fixture each round. Include a link to an outside marker and verify its target survives. Count live cursors, require each listing to close before child deletion, bound completion and check each call's effects against the observed changes. |

### Acceptance cases for the recommended helpers

Run these when adopting a helper from the [public index](#public-helper-index).
Use a recording memory backend to check opens, mutations and closes, and a
restricted or mounted view for the routing cases.

| Helper | Cases that distinguish a correct implementation |
| --- | --- |
| `Path.Child` | Join a listed name at root and at a nested parent. Include a backslash, byte FF, and separate Unicode spellings. Check exact bytes, zero operands and zero backend calls. |
| `OpenDir`, `Sub` | Resolve a relative directory through a link with following off and on. Test a regular-file target, a root acquisition and a parent swapped to a link before the final call. Close the parent after acquisition and use the result. Mount a child under the selected directory and check it remains visible in the subview. |
| `Lookup` | Check an ordinary file, dangling final link, absent leaf and absent ancestor. Repeat with a missing CWD, a denied parent, a non-directory parent and an error joining absence with an I/O failure. Only known absence during operand lookup yields `false, nil`. Compare `Lookup` and `Lstat` at a directory link with and without a trailing slash. Check default refusal and explicit following with the slash. Repeat with a dangling link and a file target. |
| Whole-file reads | Verify `ReadFile` and `ReadFileLimit` request `Read + RegularOnly` even on a backend that offers special streams. Refuse a special entry. Inject read and close errors separately and together. Preserve all causes and return nil bytes. |
| `ReadFileLimit` | At limits zero and three, exercise lengths equal to the limit and one byte above. Include short reads, unknown or stale size, final bytes with EOF, final bytes with a different error, overflow plus close failure, and a small file with a `MaxInt64` limit. Bound bytes consumed, check nil results on errors and count one close per open. |
| Reader makes no progress | Return 99 empty successes, a byte, 99 empty successes and EOF. The byte survives. Return 100 empty successes with a live context and expect a nil result, `io.ErrNoProgress` as cause, `EffectNone` and one close. Cancel between empty reads in a separate run. |
| `WriteFileExclusive`, `AppendFile` | Race two exclusive creators and preserve the winner. Try a dangling final link under both policies. Append to a nonempty file and verify the open requested append with no seek or truncation. Check empty input, creation security, a short write and an ambiguous close. Count one submission of each write and zero cleanup removes. |
| `WriteAtomicAt` | Use a non-seekable reader. Try a final link, a root destination, a reader failure and a backend refusal after it consumed a prefix. Check the literal slot, caller ownership, a single atomic invocation on an admissible destination and zero ordinary writes. |
| `NewView` and its methods | Check zero-value and constructor errors. Compare each method with its package function for the same operands. After replacing the CWD directory, compare the configured value with an explicitly bound child. A closed borrowed view fails new calls while an earlier open remains usable. |

### Best-effort helper acceptance cases

Run the proposed helpers against the same workload with the strongest operation
enabled, definitively unsupported and operationally failed. Check the returned
method or flag as well as the filesystem state and the count of mutating calls.

| Case | Expected observation |
| --- | --- |
| Rename succeeds or refuses | An atomic success performs one rename and zero copies. A sole unsupported refusal permits one ordinary rename with identical operands and replacement policy. Exercise both successes on a directory and a final link. A cross-device refusal skips the remaining rename method. With copying disabled it leaves both names alone. |
| Conditions that end a move | Inject permission denial, collision, a wrapped cancellation, a refusal joined with an independent I/O failure, and a lost rename reply. Each stops at that method. Check zero weaker submissions, including after cancellation between an eligible refusal and the next attempt. |
| Coordinated copy and removal | Move a regular file across two mounted backends using owner-only creation. Compare bytes, observe the source still present during copy, and count one removal after both clean closes. An occupied name, including a dangling destination link or alias, retains its contents. Reject a directory or link source during fallback. Invalid security gives zero operations. Combine replacement with copy enabled. Verify replacement on both rename paths, then exercise fallback with a vacant and an occupied name. Only a vacant name permits copying and subsequent source removal. |
| Failure after transfer starts | Fail a read, a short write, destination close and source close in separate runs. Check `CopyComplete == false` and zero source removals in each. A partial or unknown destination is left for recovery. After clean closes, inject cancellation before deletion, a denied delete and a lost delete reply. Each returns `CopyComplete == true`. The first two report a partial move and the last reports an unknown outcome. No rollback or retry is submitted. |
| Reused name in a shared tree | Leave `CopyDelete` nil and replace the source after an effect-free cross-device refusal. Verify that the replacement survives and neither a copy nor removal was issued. This exercises the safe default where the caller cannot stabilize both slots. |
| Preferred file barrier | Compare a successful sync, a confirmed unsupported sync and a real sync I/O failure, including a separate close failure. Verify the flag, error and whole-call effect. Count one open, no replay, exactly one close, and zero sync calls after a short write. |
| Preferred coherent read | Count one open on coherent success and two on unsupported-then-ordinary success. Assert `RegularOnly` on both. Replace the final file with a link between attempts and expect `ErrSymlink`. Return a permission error, mixed failure or resolution error and verify zero fallback opens. |

#### Coverage tests for the portable alternatives

Run each group on a minimal backend and a capable backend. Disable the relevant
mechanism independently, including through a restricted wrapper or mounted
child. Count attempts, source bytes, destination mutations and closes. For every
mutating transition, test a sole wrapped capability refusal, denial, a refusal
joined with an independent error, cancellation before fallback, and a lost
acknowledgement after submission. Only the documented transition may issue a
weaker operation.

| Group | Observations to assert |
| --- | --- |
| Removal, links and temp names | A missing entry satisfies `RemoveIfExists`. A nonempty directory survives. Only an unsupported remove can rename to the spare, preserving a pre-existing spare. Observe a known, unknown and dangling link. Link-to-copy uses the link’s parent and current view root, honors rejection of absolute targets, never replaces an occupied name, and keeps target failure separate from capability refusal. Verify a nil policy requests owner-only access even on retries, an explicit zero policy requests backend defaults and an unsupported private creation never falls back. Race two temp creators. Exercise a collision and the 32-attempt bound. |
| `SymlinkOrCopyFile` | A dangling target succeeds on a link-capable backend by default and fails on the copy branch. With `RequireRegularTarget`, missing, denied, directory and special targets stop before creation on both backends. Verify a relative regular target on both branches and preserve its spelling on link success. Remove the target after the check. Link creation may leave a dangling link. A failed source open leaves the copy slot vacant. |
| Confirmed link or rename before an error | Inject a cleanup failure after `CreateSymlink` or a rename-aside is confirmed applied. Return true with the error, preserve its effect and cause, and issue no further mutation. Repeat with an unknown outcome and expect false with the error and zero retries. Successful copy or ordinary removal returns false with nil error. |
| Temporary file recovery | After a collision, inject random-source failure or cancellation before submission. Verify zero name and nil handle there and on a final collision. For applied, partial and unknown failures after submission, return that attempt’s exact name and nil file, preserve the diagnostic and verify no retry or cleanup even after name reuse. |
| Coherent opens and overwrite | With explicit `Coherent: true`, count one attempt on success and one on refusal with no weaker open. With the flag clear, verify coherent success or one eligible ordinary retry. Keep regular admission, access, exclusive create, append, security and truncate exactly as requested. No retry after potential creation. Validate every creation policy before lookup. Verify its returned index, unchanged flags, and zero retries on denial or uncertain creation. Disable open-time truncate, then handle truncate, then combined create/truncate. A shorter successful `WriteFilePortable` leaves no stale tail and preserves hard-link identity. |
| Stream and bounded copy publication | Refuse after consuming a prefix, call `ReplaySource.Open` twice and verify a full replay from byte zero. A non-repeatable caller must use another API. Fail a source open, a source close or a destination close independently. Check zero ordinary writes after a mixed error. Copy a bounded source onto a hard-link alias and across identity domains. Oversize input and source close failure leave the destination untouched. |
| Seek, ranges and measurement | Exercise native positioned I/O, seek-only and sequential-only handles. Poison the cursor on seek refusal. Check offset zero, exactly EOF, past EOF, empty ranges, positive counts with errors and write-only access on the read/write fallback. A payload prefix is never replayed. Test buffered decoders at and over their cap and compare native size with a stream count at a zero or finite limit. Rename an open file, measure it via its private cursor and verify the original position. Inject restoration failure and retain both errors. |
| Measuring across a rename | Refuse size and disturb the cursor on a refused end seek. Replace the path. A successful reset counts the original object's bytes with one open. An unsupported reset permits one fresh open for `MeasureFile` and can count the replacement. A wrong reset offset, I/O error, cancellation or close failure stops without reopening. `SizeWithPrivateCursor` never reopens. |
| Saving the borrowed cursor | Refuse `Size` and fail the initial current-position seek, once preserving position and once disturbing it. Report the failure, attempt no end seek, reset, scan or reopen, and leave ownership with the caller. A failed end seek after a successful save still requires restoration. |
| Error on the final skipped byte | For a sequential-only file containing `abc`, request one byte at offset 3. Deliver the last prefix byte with EOF, then separately with a checksum error. Clean EOF lets the writer append and gives the reader zero bytes with EOF. The checksum error gives both callers zero transferred bytes, the original cause and no write. A short successful payload read must continue filling the range. |
| Range positioning | Inject a seek that reports success at the wrong offset. Expect zero payload transfers, no fallback reopen and one close, with any close failure preserved. On a sequential-only backend, deny read access to a writer at a positive offset, then allow read access and request a start past EOF. Expect `ErrPermission` and `ErrNotSupported`, respectively, with no content changes. |
| Identity and metadata | Compare same, different and incomparable IDs while both handles live, plus unsupported and denied probes. Apply all metadata, then refuse one field, deny the next and separately lose its reply. Check masks, enclosing effect and that the link target survives a refused link update. |
| Metadata update that applied before an error | Confirm a mode change and return an `EffectApplied` cleanup error from that step. The mode bit is in `Applied`, the cause survives, and no later timestamp call is submitted. Repeat with an unknown outcome and keep mode out of both masks. |
| Barriers and locking | File-sync refusal yields false. Preflight success followed by a real directory sync failure is an error. Exercise wrapper denial, unsupported locking, `ErrLocked`, ambiguous acquisition and successful acquisition until close. No fallback reports a completed barrier or grants exclusion. |
| Coordinated writers | Compare native and guarded regular admission, append, exclusive creation, no-replace rename and resize with a serialized fixture. Include empty files, colliding links, hard-link aliases, shrink/grow with zeros, rewrite limit, read failure before truncate, partial write after truncate and commit uncertainty. For conditional replacement cover exact match, different bytes, missing source and cancellation before publication. Strict entry points on a shared fixture perform no guarded fallback. |
| Guarded no-replace rename | Refuse no-replace without effect. On identical paths verify a replacement-capable rename validates a movable source and succeeds without mutation. Check missing, denied, protected and unsupported sources. Distinct aliases still collide. Never start a copy or retry after an uncertain result. |
| Polling and core boundaries | Change a known field, swap two names, return duplicate names during enumeration and fail close. Retain the previous baseline on errors. Show that an entry created and removed between scans is unobservable. Verify a missing directory-creation primitive, an unsupported security policy and an unbindable root remain explicit where the goal requires them. |

### Identity, concurrency, and mounts

| Case | Expected observation |
| --- | --- |
| Subview identity and confinement | On native and remote backends that permit a move, put distinct files in the moved directory and the replacement at its old name. Verify that the child reads the original file and cannot traverse above its root. If a live handle blocks the move, verify that the child still resolves the original directory. A backend unable to preserve identity must refuse `Sub` with `ErrNotSupported`. |
| Root and wrapper constructors | Create two memory roots and add a file to one. The other stays empty. Build a read-only view, close its input, read the file and verify a denied create leaves no entry. In a separate run close the wrapper first and write through the original. Mutate the input mount slice after constructing a composite and verify routing still uses its original table. |
| Independent close and rights | Close the parent first and use the child. In a separate case, close the child first and use the parent, a sibling, and file and directory handles opened through the child. Path operations on the closed child return `ErrClosed`. Nested subviews preserve all inherited restrictions. |
| Acquisition and close | Coordinate `FS.Close` with `Open`, `OpenDir` and `Sub`. A successful acquisition remains usable after the parent closes. A pre-effect closure refusal returns a nil interface and `ErrClosed / EffectNone`. Fail handle setup after a confirmed exclusive insert. With clean teardown and the new empty file still present, expect a nil file, a retained setup error and `EffectApplied` for the creation. Count releases in both branches. |
| Competing closes | Race two view closes while a child view and file are live. Count one release of the parent reference and one repeat-close `ErrClosed`. Inject a release error and verify it reaches the releasing caller. The child and file remain usable. If close prevents handoff after a confirmed exclusive creation, a nil handle comes with the creation effect. |
| Concurrent namespace changes | After helper resolution, replace an intermediate directory. A symlink at the next traversal gives `ErrSymlink`. A replacement directory may be selected. An issued handle retains its rights if its directory moves. For a path operation still selecting an object or changing a slot, apply the [confinement rules](#subview-lifetime-and-confinement) to the receiving view. |
| Concurrent claims | Race two exclusive creates, two no-replace renames from distinct sources, and a no-replace rename against an exclusive create. For each vacant destination, expect one success, one `ErrExist`, the winner’s contents, and preservation of a losing rename source. |
| Rename collisions and support | Test an occupied destination, including a dangling link, and verify both entries after `ErrExist`. An identical existing movable path succeeds without changes under both policies. An identical missing path gives `ErrNotExist`. Occupied case aliases give `ErrExist` with no-replace. For distinct hard links to one object, test both policies and verify both names survive. Check the exact errors for each direction of a file/directory mismatch. Exercise an unsupported-volume response and verify `ErrNotSupported` without mutation. With replacement requested, cover nonempty directories, moves below self, and protected roots. |
| Wrappers and mounts | Trace every core method and extension through the wrapper. Verify rights on derived views and previously issued handles, mode denial, per-child capabilities, and translated operands. Ordinary and atomic renames of unprotected entries across mount instances give `ErrCrossDevice` even when both mounts share storage. |
| Mutable mount ancestor | Mount a child at `/a/b` under real `/a`. Exercise nested lookup, creation and both rename operands without a move guard. A change before the last check must follow the current traversal rules. A move afterwards can hide the route while the call finishes on the bound child. Verify no symlink redirection or mutation replay. Repeat with a guard, a fixed synthetic ancestor and an already-open handle. |
| Mount removal | With a mount at `/work/cache`, attempt `RemoveAll` on the mount, an alias and its parent. Verify `ErrPermission / EffectNone`, no listing of the protected tree and intact siblings and children. Repeat through a wrapper, a rebased subview and a synthetic ancestor. Allow an ordinary subtree within the mount. With `CrossMounts` enabled, verify deletion of a writable child, preservation of the mount, `ErrPermission / EffectPartial` and unchanged view-root protection. |
| Mount visibility | Verify whole-component matching, shadowed entries, aliases and a single listing for each synthetic ancestor. A real ancestor changed to a symlink gives `ErrSymlink` on direct descendant lookup. Construction fails when alias boundaries cannot be enforced. Close the supplied views after construction and confirm the composite and its independent subviews still reach the selected children. |
| Construct nested mounts | Install mounts at `/a` and `/a/b/c` in both input orders. Give the hidden base and the visible child different entries for `b`. Classify the visible one. Check directory, link, non-directory, denied and missing cases. With a synthetic `b`, later install a backing `b`: only `c` is listed, creating a sibling fails, and a permitted create inside `c` succeeds. Reject an explicit root mount. Inject failure on the last acquired reference and verify all earlier owned references are released and every supplied view remains usable. |

### Archive image release cases

Run these against the proposed adapter for **each input profile claimed**. Use
independently produced fixtures, including an empty image and a member larger
than the read buffer. Record the writer, format features, constructor limits,
stage of failure and actual result. A ZIP fixture should exercise both Store and
Deflate. The fixture walkthrough used GNU tar and Info-ZIP for the common tree
and Python’s archive writers for PAX links, ZIP64 descriptors and compressed
empty directories. Adapter conformance still requires the observations below.

| Case | Required observation |
| --- | --- |
| Same logical tree | Package `docs/readme`, `docs/`, `assets/logo` and `empty/` as tar, tar.gz and ZIP. Supply `docs/` after its child and omit the `assets/` record. Compare `Lstat`, child sets with batch size one, sorted `gofs.ReadDir` and file bytes. Each implicit parent appears once. Empty directories return EOF immediately. Reversing the records gives the same tree. |
| Spelling and collisions | Preserve distinct case, Unicode spellings and unflagged ZIP name bytes. Exercise valid tar `./`, raw backslash and single directory suffixes. Exercise invalid absolute, empty, NUL, repeated-separator and dot-parent names, ZIP drive prefixes and backslashes. For a duplicate explicit record or a file or symlink used as a parent, reverse the order and expect construction to fail both times, with no root. |
| Tar dialect and framing | Use a ustar prefix, a GNU long name and a PAX override. Look up the effective name only. Exercise a collision introduced by an override, a truncated header or payload, missing end blocks, a bad gzip trailer after a valid inner tar, and a declined sparse or concatenated image. Check the specific error class. |
| Hard and symbolic links | Include backward and forward hard links, a chain, a missing target, and a cycle. Accepted aliases return identical bytes, metadata and `FileID`, including after closing the view containing the target’s original name. For tar and Unix ZIP symlinks, check raw targets and `ErrSymlink` under core lookup. Follow relative, absolute, dangling and above-root targets through the helper. A listed FIFO or device refuses a stream open. |
| ZIP framing and integrity | Exercise single-disk ZIP64, signed and unsigned data descriptors, an empty stored file and a Deflate-encoded empty directory. Refuse conflicting headers, invalid ranges and descriptors at construction. For a structurally valid record with a bad payload CRC, a ZIP symlink fails construction, a stored regular file fails its first open, and a deflated regular file fails while draining. `ReadFile` returns a nil slice on a late CRC error. Closing after a short read releases the decoder and need not detect damage in the unread suffix. |
| Random and sequential reads | Interleave two opens of one member and one open of another. Check zero-length members, read at the last byte into a larger buffer, partial counts and EOF. `ReaderAt` and `Seek` are available on admitted tar and verified stored members. Check parallel positioned reads and an unchanged sequential cursor. Baseline Deflate handles fail both interface assertions and return `ErrNotSupported` from `Size`. |
| Source and reference lifetime | After construction, close the input or change its bytes in place. Close the parent while its child view, cursor and file are live. The child can reopen its file, the cursor can finish its listing, and the open file reads the original bytes. Cancel the constructor’s context after return. Close in different orders and check final backing release. A new mount of changed bytes sees its own image. |
| Rights, copy and mounts | Validate invalid flags first. On a live image, try `Read + Create`, `Write`, a metadata change, an atomic write with a counting reader, handle truncation and a zero-length handle write. Expect `ErrPermission`, zero input consumed and unchanged bytes. Recheck through a mount and subview. Follow an absolute link from both the composite root and the image subview, with different contents at the two targets. Copy to a vacant writable slot, then to an existing file in a different identity domain. The second call returns `ErrNotSupported` and preserves the destination. |
| Bounds and cleanup | Independently exhaust small input, inflated-spool, index-node, metadata, depth and decoded-byte limits. Count synthesized parents and extension records. Check out-of-range length fields before integer conversion or allocation. Inject a source I/O failure and cancellation during indexing. Expect the specified cause, no partial view and no leaked reservation. Reach the concurrent decoder limit, close one decoder, and open another successfully. |

### Native regular-file tests

Exercise the [fallback](#native-regular-file-opens) on each native backend
that uses it. Force the stronger mechanisms to be unavailable. First check
that a known special file is rejected before stream acquisition. Then replace
a regular file after the preliminary check and before the data open.

| Replacement or failure | Expected result |
| --- | --- |
| Another regular file | The verified handle selects the replacement. Truncate only that file. In a separate append run, verify normal blocking mode and append placement. |
| A link or directory | Reject the entry without following the link or changing its target. Verify the original file also retains its contents. |
| A FIFO or simulated special object | Exercise read, write and combined access. A native open may fail or briefly succeed. Return no handle, close any acquired descriptor and count zero reads, writes and truncations. Check FIFO behavior with a bounded deadline on Unix. |
| Failed handle inspection or flag restoration | Preserve the error and close the handle. Leave the original length and bytes intact. Never treat these errors as a missing entry. |
| Denial, I/O error or ambiguous failure on a stronger path | Preserve the failure. Count zero fallback opens and zero insertions. |

### Nested path tests for macOS and Windows

1. On a stable tree, create and read `/reports/daily/file.txt` through the
   original view. Check exclusive collision, metadata, directory enumeration,
   nested `Sub` and each supported mutation. Check a missing ancestor, a file
   in a directory position and a link at each intermediate position. Verify
   the error and inspect the target for unexpected changes.
2. In a second process, move an intermediate directory outside the view and
   reuse its old name. Give each directory a different marker. A call started
   after the move must use the replacement or fail. Repeat with a symlink or
   junction as the replacement and verify its target stays untouched.
3. Pause a component walk after acquiring an intermediate directory. Attempt
   the same move before the next step. A guard can block the move. A detected
   move can cause a bounded restart or a conflict before effects. If the
   operation continues through the moved directory, check which marker it
   reads or where it changes a name against the documented behavior. Inspect
   both directories. Verify a subsequent call starts at the original root.
4. Repeat at each supported mutation, including moves of either rename parent
   and moves during staging and cleanup. Verify exclusive creation, access
   policy and link handling throughout. Inject an uncertain failure after
   submission and check that the adapter does not replay the change.

For a single native call, record the guarantees of the specific primitive
and exercise concurrent moves. A stress run alone cannot establish that an
ancestor stayed inside the tree throughout the call.

### Windows release cases

Start on writable local NTFS with an ordinary token. Record the Windows build,
Go and binding versions, volume and provider, case/short-name settings, enabled
privileges, access and share masks for guard handles, and each option enabled.
Run a second process for independent opens and moves. Use a second ordinary
principal for ACL cases. Use barriers in the test adapter to pause between
selection and native submission. The tables are acceptance criteria. A result of
**passed**, **refused as specified**, **failed** or **unverified** belongs to a
particular configuration and operation.

Test the [virtual root](#windows-virtual-root) with a controlled drive table
and a writable fixture on C. Use a second drive for cross-drive cases.

| Virtual root case | Required observation |
| --- | --- |
| Discover drives | Open both `""` and `"/"`. Check root stat and alternate reads from two independent root cursors. Each lists `diskC` and `diskD` once as protected directories. Look up `/diskc`, `/diskC-old` and an absent letter and expect `ErrNotExist`. |
| Protect the namespace | Try file and symlink creation, `Mkdir`, `Remove` and atomic publication at an immediate child. Try both rename policies into and out of `/`, onto `/diskC` and from `/diskC` to itself. Deny root metadata changes. Expect `ErrPermission / EffectNone`, zero input consumed, an unchanged listing and intact drive contents. Default `RemoveAll("/diskC")` must refuse before listing C. |
| Work inside a drive | Create, read, rename and remove a file under `/diskC/work`. Compare its bytes through `Sub("/diskC")`, `Sub("/diskC/work")` and an explicit `C:\work` view before removal. Renaming `/diskC/work/file` to a vacant `/diskD/work/file` gives `ErrCrossDevice`. The source retains its bytes and the destination stays vacant. |
| Keep bindings stable | Keep a root cursor, `Sub("/")` and a drive subview across parent close. Reassign a letter and verify the old views never read a replacement marker. A fresh view sees the new mapping. Inject a drive binding failure and verify its error on access while another drive stays usable. |

Run the shared suite and the following native cases in a bound directory.
There, `/` names that directory and its children use native permissions.

| Baseline case | Required observation |
| --- | --- |
| Bind and use a local directory | Bind a drive root and an ordinary directory below it. `Lstat("/")` reports a directory. List it and read known bytes from a direct child. Open an existing file for ordinary write without truncation, close it without writing, and recover its original bytes. Create a vacant direct file and directory and read them back. Reject a constructor junction or symlink in either position. A drive-relative host spelling is invalid. For a mapped drive exercise the same binding rules and record any unavailable native operation. |
| Root lifetime and nested paths | Run the [nested path tests](#nested-path-tests-for-macos-and-windows) on local NTFS. Bind `data = view.Sub("/data")` and an independent `Sub("/")`. Close the parent and read a known file through each applicable child. If another process moves `data` and reuses the old name, the child still reads the original marker. A host refusal to move the open directory is also valid. |
| Virtual names | Round-trip a non-BMP character and a literal U+FFFD. Invalid UTF-8, a native unpaired surrogate on enumeration, reserved device names with extensions, stream syntax, backslash and trailing-dot/space spellings give `ErrInvalidName`. A refused create leaves the directory intact. Compare the stored spelling on case-insensitive NTFS and distinct names where case-sensitive directories are offered. |
| Literal entries and cursors | Cover a file link, directory link, dangling link, junction and opaque tag fixture. Stat and listing agree on kind. A recognized link gives `ErrSymlink` on a stream or directory open, and `ErrExist` on exclusive create. Targets retain their marker bytes. Alternate reads from two root cursors with batch size one. Close the view and one cursor, then drain the other. Verify complete names, retained batches, terminal EOF and a latched conversion or I/O error. |
| Creation and error precedence | Race two exclusive creates, including through case aliases on an insensitive directory. Exactly one claims the slot. Try `Read + Create` on an existing file with an otherwise valid, unsupported creation setting, then at a vacant name. The former opens the original with its metadata intact, and the latter declines without insertion. A denied write, incompatible share mode, confirmed collision and unknown post-submission outcome remain distinguishable. |
| Wrappers and helpers | Through a restricted view check write denial before native acquisition. Starting with both levels missing, run `MkdirAll("/a/b")` and write a new `/a/b/file` with `WriteFile`. Verify both directories and the file contents. Follow a representable relative link through the wrapper. A junction with no portable target gives `ErrNotSupported`. |
| Symlink targets | Create a relative file link with dot components and a dangling link. Round-trip both through the original view, a subview and a mount. Create a dangling directory link with the hint. Verify the native kind, unchanged stored target and zero target lookups. Read a native relative directory link. Test an unsupported junction target, an unrepresentable creation target, denied privilege, a collision and no visible placeholder after failure. |
| Removal | Hold a compatible ordinary handle open, remove one hard-link name and immediately create a different file at that name. The old handle and other link retain their bytes. Race a move of the selected source before disposition and again before close. Check whether the move is blocked, detected before submission or carries the operation with the selected entry. Verify a replacement at the old name survives after selection without a restart. A nonempty directory gives `ErrNotEmpty`. Test an existing handle that denies delete sharing. |
| Rename | Race two distinct sources to one vacant slot. One wins and the loser keeps its binding. Repeat both policies on an exact name, case alias, short-name alias and distinct hard link. Exact names are no-ops. Other known aliases give `ErrExist` for no-replace and a no-op for replacement. Install a same-object destination after the preliminary check and record the documented native alias race. A distinct competing entry must survive no-replace. Also cover file/directory mismatches, empty and nonempty destination directories, a source move before submission, and a cross-volume request. On a qualified move below self expect `ErrInvalidPath`. Test each advertised shape and its declared unsupported cases. |
| Reparse changes | Change an intermediate directory’s reparse state during a walk. Ensure traversal never follows the new target. Exercise the literal walk when a whole-path no-reparse operation is unavailable. |

| Additional capability | Evidence required before enabling it |
| --- | --- |
| Mount aliases | Through a mount, check case and enabled 8.3 aliases for lookup, listing, shadowing and both rename operands. Reject a configuration that cannot protect those aliases. |
| Regular files and copy | Overwrite longer direct and nested files with `WriteFile`. Check exact bytes and no stale tail. Run the [substitution cases](#native-regular-file-tests) with reparse points and unsupported kinds. With identity and handle truncation, copy between distinct files and expect `ErrSameFile` for a hard-link alias. Independent objects in the same domain compare distinct. |
| Creation security and metadata | Race a second principal's open against private file creation under a permissive parent DACL. Observe the allowed access from the instant a name first appears. Test a nested lookup from the original root and a direct lookup through a subview. Verify known-name access to a separately readable child and denial on a private child, with traversal bypass enabled. Exercise the effective impersonation token, unassignable SIDs, explicit mode zero and an inaccessible security descriptor. For offered `Chown` or `SetModTime`, verify selected fields on the literal entry, with other fields and the target of a link intact. |
| File I/O, coherence and ownership | Interleave stream and positioned transfers, shrink then regrow, and run two appenders. Verify cursor preservation, zero-filled growth and omission of `io.WriterAt` in append mode. Check that a resize on an append handle either preserves append placement or refuses without changing the file. For coherent opens, read appended data from a second handle at its former EOF. On a dedicated coordination file contend in one process, a second process and through an alias. Test unrelated close, owner close and owner termination. Repeat across independent clients and disconnection before claiming remote support. |
| Publication, durability and failures | Test atomic destination visibility when supported, effect-free refusal otherwise, and directory preflight before staging a durable update. On a qualifying extension, tighten the destination ACL or change its kind during staging, hold an old reader across replacement, and inject failure before and after publication. Run the [durable manifest protocol](#syncing-file-contents-and-directory-entries) with recovery at the stated failure boundary before claiming durability. A lost reply or a failed post-publication barrier causes no replay. |

For each optional feature keep a successful ordinary workload alongside its
refusal and race cases. Identify the native operation or enforced guard that
establishes the guarantee. Stress results alone cannot establish an atomicity or
durability contract. Qualify ReFS, removable filesystems, filters that change
access behavior, and SMB configurations separately when shipping support for
them.

### macOS confinement cases

Run the baseline on a writable macOS volume. Use a separate process for
independent namespace changes. Put distinguishable marker files in the selected
directory and at any reused pathname. Compare returned contents, names and
metadata with the expected directory after each call. Record native results for
each configuration being shipped.

| Case | Required observation |
| --- | --- |
| Bind a directory and keep its identity | Bind a canonical host directory and reject an intermediate or final constructor link. Select `inbox = view.Sub("/inbox")`, move it where the volume permits, reuse its old name and close `view`. Root stat, listing and direct-child reads on `inbox` identify the original directory. Check both root rename positions and root removal. On a supported search-only anchor, a known accessible child opens while listing a search-only directory gives `ErrPermission` under unprivileged credentials. |
| Direct and nested calls | Run the [nested path tests](#nested-path-tests-for-macos-and-windows) alongside direct operations. Exercise `MkdirAll("/a/b")` with both levels missing. Compare `Open("/a/b/file")` with opening `/file` on `Sub("/a/b")` on a stable tree. Check the file-as-directory rule for the Darwin resource-fork suffix. |
| Literal and followed links | Cover live, dangling and cyclic links, and links to files and directories. Stream and directory opens reject a selected link. Stat, listing and readlink describe the link. Exclusive create and mkdir report occupancy. Remove, rename and offered metadata operations act on the entry. Check a target's data and metadata afterward. In a subview, an explicitly followed absolute link uses that view's root, an above-root target gives `ErrEscape` and the hop limit gives `ErrSymlinkLoop`. Repeat via restricted and mounted views. |
| Helper boundaries | Run `Copy`, `Walk`, `RemoveAll` and `WriteFilePreferAtomic` on nested paths through the original view. Move a parent between helper steps and reuse its name. Verify that each new path call starts from the receiving root, previously issued handles keep their bindings, and completed effects survive a later failure. |
| Cursor and close | Interleave two cursors with batch limit one. Close one, move the directory and reuse its former name. Finish the other and verify its metadata still comes from its selected directory. Keep a returned batch across close. Inject a read failure after a good batch and check the latched error. Exercise in-flight view close and fd reuse. Issued files, cursors and child views retain their independent rights. |
| Deployment support | Simulate an absent syscall binding, a rejected flag and an ignored no-follow flag in a controlled fixture. A qualified bootstrap selects an ordinary directory and rejects a link. With whole-path flags unavailable, exercise the directory-by-directory fallback on an ordinary nested path and one with a link. Verify no retry follows a link. |

### macOS capability and failure cases

Record the Go binding version, target SDK, macOS build, filesystem, mount
options and test credentials with the run. Run case-sensitive and
case-insensitive APFS when claiming both. Exercise removable or network storage
only for claims about those configurations. Record each result as **passed**,
**refused as specified**, **failed**, or **unverified**. A positive capability
claim requires a successful ordinary workload as well as the applicable refusal
and failure cases below.

| Capability or workload | Positive case | Refusal or failure case |
| --- | --- | --- |
| Regular files and helpers | On the shared baseline, create and overwrite direct and nested files with `WriteFile`. Copy an existing regular file to a vacant name. Exercise the [substitution cases](#native-regular-file-tests) without a native type check. | Reject a known FIFO before stream open. Fail the descriptor check or blocking-mode restoration and verify no truncation and no leaked fd. A refused copy source leaves a vacant destination absent. Exclusive creation on any occupied kind gives `ErrExist`. |
| Nonexclusive create and late failure | With `Read + Create` and valid creation settings that the provider cannot apply to a new file, an existing readable file still opens and keeps its metadata. On confirmed absence the insertion path returns its own fd. | Simulate a claim between absence and insertion, then repeated confirmed collisions, cancellation, a denial, and an error after successful insertion or truncation. Repeated insertion collisions end in `ErrConflict`. Cancellation and denial retain their causes. Inspect the bytes and name after a late failure. Post-effect cleanup closes the fd and leaves any replacement name alone. |
| Filename equivalence and mounts | Create a name in decomposed Unicode, look it up by its composed form where the volume aliases them, and inspect the exact enumerated bytes. On a case-sensitive volume verify distinct `A` and `a` where supported. | For alias spellings, replacing rename preserves the stored spelling or declines before change. No-replace reports an occupied slot on a qualified implementation. A mount appears once in a parent listing and stays protected through each alias. An unrepresentable APFS creation name gives `ErrInvalidName`. |
| No-replace rename | Race two no-replace moves to a vacant name. One wins and the loser retains its source. Exercise `RenameAtomic` replacement without a destination gap. | Vary the valid and supported capability bits independently. An unsupported no-replace preserves both names. Also check exact-name no-ops and hard-link and dangling-link collisions. |
| Creation security and metadata | Check default modes, explicit `0000`, literal link metadata and an offered two-principal assignment. Verify `SetModTime` leaves access time intact at the volume's reported precision. | Exercise file- and directory-inherited ACL grants under a second ordinary principal. An unqualified private create refuses before insertion. A supported mutation denied by credentials or an immutable flag gives `ErrPermission`. |
| Handle I/O and identity | Check positioned reads/writes and size without disturbing the stream offset. Live hard-link handles compare equal through rename. An independent APFS clone has a distinct identity. | Omit `io.WriterAt` in append mode. Denied I/O transfers zero bytes. Overwrite copy to a hard-link alias returns `ErrSameFile` with both names and bytes intact on a configuration offering admission and identity. |
| Ownership lock | Acquire on one writable handle. After its close or the owner's process exit, another independent open can acquire. | Reacquisition, another open in the same process, and an open in a second process give `ErrLocked` while held. Closing an unrelated fd or the originating view leaves ownership intact. |
| Coherence, publication and barriers | On qualifying configurations, read newly appended bytes through a reader at its former EOF. Exercise the [durable manifest sequence](#syncing-file-contents-and-directory-entries) only when every operation it needs is offered. Verify recovered contents and bindings against the documented failure model. | Refuse unsupported coherence before create or truncate. Test atomic publication at a vacant name independently of replacement. An unsupported atomic write leaves the destination intact. For a qualified atomic writer, change the destination kind or tighten its ACL during staging and check the commit policy. Inject a failed file barrier before rename and a failed directory barrier after it. The first stops publication. The second reports visible publication with durability unknown. Neither replays the rename. |

Keep the release record with its test run. Record how the backend verified
the opened file and which identity domain it used for overwrite copy.
For nested operations record how each operation limits concurrent moves
and which races remain. For a lock or barrier on shared storage, name the
participating clients and the failure boundary. Record direct and nested
successes and any capability refusals. An unverified extension stays disabled.

### Linux confinement cases

Use a disposable host fixture with separate directories for the subview, its
sibling and the replacement at an old name. Give each its own marker bytes. For
a refusal, check the outside directory’s names, file contents, link text and any
metadata the operation could change. Coordinate rename interleavings with test
barriers. A stress loop alone cannot establish which ordering ran.

| Case | Required observation |
| --- | --- |
| Initial and nested roots | `native.OpenLocal` succeeds on an ordinary directory and rejects an intermediate or final constructor symlink. Obtain a nested `Sub`, move it, reuse its old name, and close the parent. `Lstat("/")`, `OpenDir("/")`, `Sub("/")` and an ordinary read select the original child. Direct `Remove("/")` and both root rename positions give `ErrPermission`. |
| View-relative inputs | Core parsing rejects `/../sibling`, dot aliases, NUL and duplicate separators. In a child, `/sibling/x` selects a child of that name or returns `ErrNotExist`. With explicit helper following, an absolute target restarts at the child’s root, and a relative target or input expression climbing above it gives `ErrEscape`. Repeat through a restricted view and a mounted subview. |
| Final and intermediate links | Try live, dangling and directory links with reads, writable/truncating opens, directory opens, subviews and each supported mutation. Only literal-entry operations may accept a final link. Check occupied-slot precedence for exclusive creation. Verify source and destination links separately for rename, and verify that target metadata and bytes survive link removal, replacement and metadata calls. Where procfs is available include a magic link to a fixture fd. |
| An intermediate directory leaves the view | Pause after parent selection, move an ancestor outside the view and reuse the name. Scoped existing-object lookups must reject escape. For directory creation, link creation, removal and publication, exercise guards and the documented moved-parent case. Check both locations, no symlink traversal, and a fresh call from the original root. |
| Nested regular-file creation | Create files with and without `Exclusive`. Move the parent outside the view after the parent lookup and before the create syscall. Reuse its name for a new directory, then repeat with a symlink instead. The replacement directory receives the new file, the symlink case fails, and the moved directory stays empty in both cases. This test does not cover a move during the syscall itself. |
| Two rename parents and staging | Move each parent independently before submission and during staging or cleanup. A guard can block the move. Otherwise a change may follow the selected directory. Check that name reuse cannot redirect a held descriptor or cause cleanup to delete a replacement. No uncertain mutation is replayed. |
| Helpers and later lookups | Change an intermediate directory into a link between helper resolution and the core call. Exercise `ReadFile`, `Copy` on each operand, `Walk`, `RemoveAll` and ordinary-write fallback. In default mode, check that no lookup or mutation reaches the target through the new component. An entry-wise removal may remove the link itself. |
| Refusal and lifetime | On a shared tree exercise direct and nested file, directory and link creation, removal and rename. Run `MkdirAll("/a/b")` with both components missing. Refuse only for an independent capability or policy reason. Verify that the Go types expose no raw fd, unwrapped backend or process-wide directory change. Simulate unavailable scoped lookup and denied lookup separately. Verify the documented errors and zero unscoped retries. Race view close with an active lookup and allocate other descriptors. The only allowed results are the selected object or an applicable error. Two root directory opens must advance independently. |

### Linux capability and failure cases

The shared-tree cases above check where a call may act. The following cases
check what a successful Linux call promises and what survives a refusal. Run the
positive branch for each supported configuration and the refusal branch wherever
the guarantee is unavailable.

Run selected cases in separate processes with `ENOSYS` for one syscall
at a time. Check construction refusal for `openat2`, legacy metadata for
`statx`, verified reopening without a clone for `open_tree`, and mutation
refusals for operations requiring `fchmodat2`, `faccessat2` or `renameat2`.
Verify the intended branch actually ran. Qualify timestamp fixtures outside
the affected process. Compare known 64-bit timestamps and unknown legacy
32-bit timestamps. Run the existing-file cases through automatic selection
and each available forced admission mechanism. Record the procfs layout,
mount isolation and any untested branch with the platform evidence.

| Scenario | Observation required of the Go adapter |
| --- | --- |
| Existing open, new create, occupied exclusive create | Disable the kernel type check and pinned reopen. Verify a regular-only open and overwrite succeed, exclusive creation succeeds at a vacant name and an occupied dangling link gives `ErrExist`. Exercise nonexclusive create with valid creation settings unsupported on new entries. An existing file keeps its metadata. A refused vacant-slot create leaves no entry. |
| Regular-only and coherent admission | Run the [substitution cases](#native-regular-file-tests) and exercise known regular files, directories, FIFOs and symlinks with each mechanism. Use a bounded deadline for FIFOs. Withhold coherence on a regular target, request it with truncate, and verify bytes and length through an already-open handle. |
| Pinned-file reopen | Keep a regular file pinned, retire its old name and reuse the name for a second regular file. A successful reopen reads or truncates only the original. Verify independent offsets for two reopens. A mode-zero file under ordinary credentials gives a stream-access denial. Check that rejection of a link or FIFO issues zero stream opens. |
| Failure at the reopen step | On `Open(Create)`, inject an unavailable procfs facility and expect a checked open of the existing name. A permission denial, I/O failure, invalid procfs root or missing internal fd entry stops the call. Repeat with `EOPNOTSUPP` from the selected file. Replace the name before reporting each failure and verify that a refused truncation preserves both files. Count zero insertions in all these cases. A genuine missing virtual child can still be created. Exhaust the nonexclusive retry budget with confirmed insert collisions and expect `ErrConflict`. |
| Open and close lifetime | Hold an in-flight operation while closing the view. An unrelated newly opened descriptor must receive none of its operations. Inject a delayed close error, confirm one native close, and call a retained interface to check `ErrClosed`. A child view and file outlive their parent. On a provider with `WriteAtomic`, let the input reader close the view. The call must finish or report closure without deadlock. |
| Cursor and metadata | Force `DT_UNKNOWN`, a vanished child, and an error after a partially decoded batch. Check raw names, kind, terminal error and independent positions. Exercise a link and its target separately for `Chown` and `SetModTime`. Check access time is preserved and the reported owner/group use the expected mapping. |
| Owner-only creation | Exercise explicit mode zero, a nontrivial umask, a default ACL granting a second principal access, and a setgid parent. Check effective access by that principal from first publication. A request for an owner or group that cannot be established at creation must leave the slot vacant. |
| File identity and modes | With two live hard-link handles, compare identity across views, then rename or unlink one name. Check `ReadAt` and `WriteAt` preserve stream position and that append handles omit `io.WriterAt`. Resize a writable append handle on a supporting mount and check the next write lands at the new end. Where layer copy-up prevents reliable comparison, verify the copy destination is intact after refusal. |
| Rename visibility | Run `RenameAtomic` for distinct occupied names under replacement and for a vacant name under no-replace. Observe the destination continually. During replacement both names may identify the source, but the destination must never disappear or expose a third object. After success the old name is gone absent a competing change. Verify a lost vacancy race leaves the winner intact. |
| Atomic creation | Publish at a vacant name. Interrupt staging before EOF and race a competing creator before publication. Verify no partial bytes, no clobber and cleanup limited to owned staging objects. Independently check refusal of an unsupported replacement. |
| Publication and error recovery | For the Linux manifest variant, inject staging, close, rename and directory-barrier failures separately. Check old/new manifest bytes, exactly one rename submission where publication is reached, and no second publish after a barrier error. Where storage can return an uncertain mutation, preserve the uncertainty even if an incidental error resembles a collision. |
| Repeated barriers after writeback failure | Inject a reported writeback error followed by a clean native return. Two concurrent barrier callers on one file or one directory view must both observe the recorded failure when their intervals include the loss. Directory preflight then reports the failure. Bind both parents before testing a cross-parent rename. |
| Storage-dependent capabilities | For a claimed sync, run the [recovery cases](#database-storage-contracts) on storage matching its failure model. For a claimed lock, test two opens in one process, a second process, same-handle reacquisition, unrelated close and owner termination. A volatile or unknown store must decline durability if it cannot meet the crash contract. |

#### Recorded Linux observations

Earlier reviews exercised private fixtures on x86-64 Linux 6.18.64 with ext4.
The descriptor checks used the process’s own procfs. The table records
observations from those fixtures. The hardened reopen routine and recovery after
a crash have separate release tests.

| Check | Observed result |
| --- | --- |
| Reopen a pinned regular file | After the original name was reused and the selected inode unlinked, two procfs reopens had independent offsets. Truncation changed the pinned inode. The replacement retained its original bytes. Reading a plain duplicate of the metadata fd returned `EBADF`. |
| Access at reopen | The unprivileged owner could acquire an `O_PATH` fd for a mode-zero file. Reopening it for read/write returned `EACCES`. |
| Publish one manifest name | File sync, close, ordinary same-directory replacement and sync of a previously opened readable directory all succeeded. A fresh reader saw the complete new bytes. A retained reader saw the complete old bytes. This observation covers visibility during normal execution. |
| Scoped lookup and admission | A regular read succeeded. Intermediate traversal and a final directory-link open returned `ELOOP`. A link fd returned its own metadata and stored text. Exclusive create on a dangling link returned `EEXIST`. A valid existing-file open with `OPENAT2_REGULAR` returned `EINVAL` on this kernel. |
| Directory binding and sync | After renaming the selected directory and reusing its old name, the bound fd still selected the original child's bytes. `fsync` returned `EBADF` on the `O_PATH` fd and succeeded on a fresh readable description of the same directory. |
| File I/O and identity | Two hard-link fds had equal device/inode pairs. Positioned I/O and truncation preserved the ordinary file offset. A peer saw the updated bytes and length. `pwrite` at zero on an append fd appended. The original handle remained readable after unlink. |
| Lock ownership | Reacquisition on the owning description succeeded in the kernel. An independent open in the same process and a second process both saw contention. Closing an unrelated handle left the lock held. The contender acquired after owner close and, in a separate run, after the owner process was killed while holding the lock. |
| Rename and creation modes | The raw no-replace syscall refused occupied, identical and hard-link destinations. The public API handles exact names before calling it. Replacing two aliases of the same file left both names intact. After replacement by a distinct file, an old handle retained its old bytes. In an isolated umask check, a request for `0666` with mask `0027` produced `0640`. Explicit `0000` remained zero. Under a parent default ACL with group access, `0600` produced an empty effective group mask and `0660` produced a read/write mask. |

The earlier review also recorded scoped refusal of a procfs magic link and of an
above-root lookup, preservation of link targets during entry mutations, and
independent offsets for two root directory opens. A successful kernel
type-checked open, the hardened reopen routine in its supported environments,
access by a second mapped principal, controlled interleavings, cross-client
guarantees and power-loss recovery remain acceptance cases for configurations
that offer those behaviors.

### Remote release cases

Use two independently authenticated connections (and a second ordinary principal
for access checks). For SSHFS, v9fs and NFS, make one actor use the server or an
independent client that bypasses the first client's caches. In a controlled
fixture record the authoritative namespace, bytes, identities where supplied,
and the number and order of effective requests. A protocol stub can drop a reply
at a known point. A real deployment run must also establish the server, mount
and storage guarantees claimed.

| Workload or interruption | Acceptance observation |
| --- | --- |
| Read an immutable WebDAV export | Bind revision A, list with batch size one, open a known file and keep a child view after closing the parent. Change the service's current revision to B, with different bytes at the same names. While A remains available, every A reference reads A. A newly bound B view reads B. A denied write through the read-only view returns `ErrPermission` without a mutating request. In a separate retirement case an old handle may fail or serve its pinned bytes, and never reads B. |
| Rebind a mutable root, file or parent | Have the second client move and replace the original directory. A new lookup in the child selects from the originally bound directory or fails on genuine loss. Repeat direct lookup with stale positive and negative cache entries and under another principal. A cache hit cannot bypass the second principal's rights. Reuse the old file URL with identical bytes and ETag before closing a dirty handle. The replacement survives. |
| Nested remote operations | Exercise direct and nested reads and every enabled mutation on a stable tree. Move a parent between selection and use, including either rename parent. Verify any promised guard. Without one, accept completion relative to the moved parent, fresh literal selection from the root or a genuine failure. Verify the next call starts at the bound root, rejects symlink traversal and never reuses the moved parent. Preserve collision rules and count submissions after a lost reply. |
| Decode and list DAV names | Round-trip a literal percent, plus, space and non-ASCII name. Give two different hrefs the same display name. Include self last, a trailing collection slash, and a missing optional property. Expect each valid child once with accurate known flags. In separate runs return a foreign href, a decoded separator, a grandchild or a failed required property. Expect an error and zero requests to an unintended resource. |
| Stream or page under failure | Deliver one batch, then truncate the XML, expire a continuation, or return the same continuation without progress. After any buffered entries are delivered, reads repeat the terminal error and the collecting helper returns the sorted completed entries with the error. An empty intermediate page with a fresh token continues. Early close releases the response and avoids fetching another page. |
| Read ranges across replacement | For an adapter advertising `ReadAt`, change the URL binding between two range reads. The reader returns bytes from its selected object or an error. For a snapshot reader also change the revision of the same object. Exercise a wrong range start, a short body, and a full response to a nonzero offset. Change the content coding, supply only a weak validator for a mutable representation, and try a 416 both at a verified EOF and inside the bound length. Only the verified boundary yields EOF. Incorrect bytes stay out of the returned count and the stream offset is intact. |
| Retain or cancel a live transfer | After a successful open or directory acquisition, cancel the opening context and read through the live handle. Cancel a blocked directory read. Resume the same listing with a recoverable page position. With an unrecoverable lost reply, verify repeated terminal cancellation and no new request. Drop a session with two live file handles, a directory cursor and a subview. None may reopen the replacement path or splice in a new listing. Surviving independent views keep their own lifetimes. |
| Reserve now, publish later | Race two exclusive opens with both callers paused before their first write or close. Exactly one succeeds and the slot is already occupied. For a nontruncating buffered writer, change the file from another client and close the first handle without writing. The second client's bytes survive. If append is offered, interleave two appenders and account for each successful write once. |
| Remove or move one entry | Install a child after an empty listing and replace a file with a nonempty collection before deletion. A generic DAV profile sends zero unsafe deletes. For a collection move on a service capable only of recursive partial success, expect refusal and zero such moves. On a qualified implementation race a no-replace move with a competing create and check the losing source. |
| Copy aliases on SSHFS | Create two hard links on the server, then copy from one name over the other via the mount. Expect `ErrSameFile` with proven equal IDs or `ErrNotSupported` with unresolved identity. Both names retain the original bytes and no truncate is submitted. Separately copy to a vacant name on a configuration offering exclusive create. |
| Lose a mutation reply | Inject failure before submission and after authoritative commit for a create, rename or close-time upload. Count submissions and effects separately below automatic retry layers. A lost commit reply remains uncertain, even if a later lookup or conditional retry would report occupancy. Expect zero fallback opens or cleanup deletes of a reused name. Check joined I/O and close errors. |
| Qualify stronger guarantees | Prime caches on both clients and run the [coherence, lock and barrier cases](#database-storage-contracts) for each advertised guarantee. Hold a lock across a partition longer than the configured lease. After a claimed durable manifest update, recover bytes **and** the binding after storage-host restart under the stated failure model. Record unsupported operations separately. |

#### Protocol-specific acceptance cases

Use these cases for the corresponding profile. When a primitive is withheld,
check the documented error and observe that the adapter sent no unsafe request.
A protocol trace can establish request order. A second actor observing the
backing store establishes which objects and names changed.

| Fixture and interleaving | Required observation |
| --- | --- |
| DAV tree and file admission | Serve a collection with a readable GET body. A stream open on that collection gives `ErrIsDir`. Present a collection binding back to its ancestor. Qualification accepts an enforced tree projection or declines that export. A recursive walk must terminate on an admitted immutable tree. Retire the pinned revision during a lookup through `Walk` with `OnSkip`. Genuine revision loss ends the walk as an operational failure. |
| SFTP cursor and metadata | Return a single `SSH_FXP_NAME` with multiple children, conflicting display text and structured attributes, and both unknown and known-zero sizes. Drain it with `ReadDir(ctx, 1)` on an unchanged tree. In a second run discard the next reply after the server advanced its cursor. The scan reports a terminal error, and `gofs.ReadDir` returns any completed entries in sorted order with the error. An independent cursor still returns the complete set while its session is healthy. |
| SSHFS handle operations and local users | Keep a writable file open, rename it and place an unrelated file of a different size at its old name. If offered, `Size` returns the open object's length, and `Truncate` changes that object only. Test the configured fstat and truncate workarounds. Where `OwnerOnly` is offered on a multiuser mount, both an unauthorized local user and an unauthorized server principal must be denied the new file's contents from first exposure. |
| 9P views, walks and moved parents | Attach, bind `Sub("/A")`, close the parent, list the bound directory and read a known child. Create `/work/x` on a stable writable export. Move `work` after selection and before insertion. On an unguarded server the create may land in the moved directory. Replace `work` and confirm a fresh call uses the replacement. A short multi-component `Rwalk` must never supply an unbound fid for open or create. |
| 9P directory dialect and identity | Put more records in one reply than the caller requests. On classic 9P check the next byte offset. On 9P2000.L supply distinct opaque cookies unrelated to record sizes and check the cookie on the next request. Two cursors enumerate independently. Where `Identity` is offered, change the qid version by writing, compare independent live opens and aliases, then rename the file and create a different file at its old name. Original aliases compare equal, and the replacement compares distinct in the same domain. |
| 9P flush, release and reset | Deliver a successful create reply before `Rflush`, then repeat with only `Rflush` after a possibly effective create. The first run honors the known effect and the second reports uncertainty. Verify no premature tag reuse or second create. Force a failed classic `Tremove` and count one consumed fid. Reset the session and reuse old fid numbers for different objects. Old views, streams and cursors must never target the new objects. |
| Split writes and session limits | Use a small payload limit so one Go write spans requests. Acknowledge the first chunk, apply the second and lose its reply. Inspect the authoritative bytes and count submissions. A synchronous writer reports the confirmed prefix with an error and leaves the next chunk's outcome uncertain. A buffered writer that already accepted the bytes reports the publication failure no later than close. Neither path resends the uncertain chunk. Run concurrent cursors at the buffer limit and close one early. Other healthy handles can proceed using the released capacity. |
| NFSv4.1 recovery, if claimed | Change the write verifier between an unstable write and its barrier. A successful `Sync` requires the correct data to survive a server restart, otherwise the barrier reports a failure. Expire a filehandle and reuse the old name. Subsequent access on the old handle reaches its selected object or reports a binding failure. |

For each configuration, publish **passed**, **refused as specified**, **failed**
or **unverified** per operation and option. Record path depth and open flags,
client and server versions, protocol dialect and extensions, export or mount
options, link and name handling, credential and ID mapping, cache and reconnect
policy, competing writers and persistence boundary. For each claimed read or
write workload, name the mechanism that enforces its contract and the case that
exercised it. All remote profiles in this proposal await deployment testing.

### Database storage contracts

| Case | Expected observation |
| --- | --- |
| Coherent handles | Use two coherent handles, including one through a subview. Prime data, length and EOF caches. After an overwrite, append or truncate returns, check the existing reader’s bytes, EOF and any advertised size before sync or close. Repeat across independent clients that support coherence. |
| Buffered backend | An ordinary open may stage a write until close. Verify its documented refresh behavior. Where coherence is unavailable, request it with create on a vacant slot and with truncate on an existing file. Expect `ErrNotSupported` with the slot or contents intact. |
| File size | Change stream position, obtain size, then verify the next sequential read uses the original position. Where rebinding is allowed, replace the file's former name with a different-sized object and query the original handle again. Even when exact length is unavailable, a valid `Size` call after close returns `ErrClosed`. |
| Handle truncation | Shrink, regrow and verify zero-filled bytes with the original stream offset. A negative length gives `ErrInvalidOptions` even after close. For a valid length expect `ErrClosed` after close and `ErrPermission` on a read-only handle. On writable append handles verify preserved offset and placement at the new end or an effect-free `ErrNotSupported` when resizing is unavailable. Confirm every refusal preserves the file. |
| File and directory sync | Exercise the [manifest protocol](#syncing-file-contents-and-directory-entries) at each interruption point. Failed preflight prevents staging. A staging write, file-sync or close failure prevents rename. After rename, verify the staging metadata and bytes. A directory-barrier error leaves durability uncertain with exactly one publication. After both barriers, recover the complete manifest by its new name. Repeat for durable deletion, cross-parent rename with both parents bound before mutation and both barriers completed, and a bound parent moved before sync. Cover an update through another view while the sync-capable view is live. |
| Exclusive owner | Race independent handles to a stable lock file. One succeeds and the other gets `ErrLocked`. Try a subview, a second process on native storage, and aliases where supported. Close an unrelated handle, then the owner's view, and check exclusion still holds. After owner close and, separately, after owner process termination, another opener can acquire without unlinking the file. |
| Middleware and remote refusal | Route coherent opens, size, both syncs, lock acquisition, and owner close through a wrapper. Verify errors reach the caller, an inaccessible guarantee is omitted or declined, and support on one mount never transfers to a different child. |

These cases specify observable outcomes. Debug backends, crash simulation, and
fault-injection configuration are implementation decisions for later work.

### Mutations and failure outcomes

| Case | Expected observation |
| --- | --- |
| Recursive helpers | Remove a final link and a tree containing links. Link targets survive. Check that a missing tree succeeds and an inaccessible tree reports its error. Check root refusal before deletion begins, default mount protection and the partial result with explicit crossing, walk cycles, and cancellation between entries. |
| Atomic updates | Open the old file during staging and the complete new file after publication. Keep an old handle and hard link across replacement and check their old bytes. Install a symlink before commit and verify `ErrSymlink` with both entries intact. Fill a vacant slot with a regular file and verify its commit-time access policy survives. For `RenameAtomic`, exercise both policies. Verify a gap-free destination switch and source removal by successful return. Allow overlap during the call. Reject cross-mount moves. |
| Visitor controls | At a directory return `fs.SkipDir` and verify zero opens below it and continued sibling visits. At a file or link verify remaining siblings are skipped. Test both controls at the root and `fs.SkipAll` deep in a tree. Expect no skip reports, no leaked cursors and propagation of close errors. Wrapped controls and backend errors still fail the walk. |
| Partial walks | Visit a readable sibling after a denied or vanished child only when `OnSkip` is set. Check the paths sent to both methods and link metadata. Inject late listing failures at a descendant and at the root. Root failure, visitor error (including `ErrPermission`), cancellation and close failure must terminate. A link to an ancestor exhausts the branch’s hop limit. Two sibling links can each use the last available hop. |
| Best-effort publication | A supporting writer publishes once with zero ordinary opens. On confirmed unsupported refusal after consuming a prefix, the strict helper stops and the preferred helper writes the full original bytes. Include a wrapped refusal and a mixed failure containing a refusal and a transport error. Only the former permits fallback. During fallback, check observable truncation, partial bytes, owner-only creation, rejection of a new final symlink and close failure. After denial, cancellation or lost acknowledgement, expect zero ordinary opens. |
| Handle truncation | Shrink and grow the opened file and check the offset after each call. Reject a negative length without mutation. Include writable append handles, `ErrClosed` after close and denial through a read-only wrapper. |
| Default copy | Create a missing file and overwrite a longer file with a shorter one. Default copy through a source or destination link gives `ErrSymlink`. Enable following explicitly and repeat both link cases. Verify exact bytes, no stale tail, preserved destination metadata and hard-link identity, and that the links survive. A dangling destination target stays absent under both default rejection and explicit following with `FollowExistingTarget`. Check source and destination directories and special files. |
| Copy destination selection | Given a directory link `/out` to `/data`, explicit following can copy to vacant `/out/new`. Given a final link `/alias` to missing `/data/other`, the same options create `other` exclusively with the requested security. Selecting `FollowExistingTarget` instead gives `ErrNotExist` on a fresh dangling fixture. Count destination opens, verify both link texts and include a competing insertion at the permitted create. |
| Copy stream termination | Supply a final nonempty read with exact EOF, then with a non-EOF error. The first copies the last bytes and succeeds after clean closes. The second returns the read error even at the advertised size. Fail the write of that final prefix and destination close in the same run. Verify all independent causes, the accepted byte count, both close counts and the effect on the destination. |
| Wrapped stream transfer | Use `io.Copy` with nonempty input and a rights-limited source or destination. Check the result when optional transfer methods are omitted and when a wrapper forwards a permitted method. Denied or closed handles transfer zero bytes. In a separate `gofs.Copy` run using a delegated transfer, inject a terminal source error and count both closes owned by the helper. |
| Copy variants | Race two no-clobber copies to a vacant name. Expect one success and one `ErrExist`. Check occupied and dangling links, each reject-link option, creation through a dangling link with explicit following, exact-byte preservation of a dangling source link, and refusal to overwrite when preserving a link. Verify that a rejecting traversal policy also applies to intermediate links. |
| Copying a native directory link | Copy a dangling directory symlink with `PreserveSourceLink` and `DestinationLinkDirectory: true`. On Windows verify the native directory kind and exact target bytes. With the hint clear verify a native file link with the same bytes. On a single-link-kind backend expect the same result with either hint. Count zero target lookups in each case. |
| Same-file and copy failures | Use one path, hard-link aliases and aliases across views. Equal identities give `ErrSameFile` with all bytes intact. Install an alias before destination open, then separately rebind the path after comparison. Only the opened, proven-distinct object may be truncated. Different domains (even with equal object strings), unavailable identity and missing truncate must preserve bytes through close. A vacant cross-domain copy still succeeds by exclusive create. Inject read, write and close failures and verify both handles are released. |
| Creation settings | Test zero-value defaults and explicit mode `0000`. On Unix test a supplied mode with a known umask in an isolated process. Opening an existing file with `Create` preserves its permissions and ownership. Verify explicit settings through `WriteFile`, `MkdirAll`, `Copy`, symlink creation, and a mounted child. |
| Owner-only access | From first exposure, a second ordinary principal cannot list or add to the private directory, or remove or rename a child absent independently granted rights. Opening an owner-only child file by exact name is denied. For atomic replacement, verify private staging, a tightened ACL at commit, ownership preservation and refusal without exposure when unsupported. |
| Windows traversal | On a Windows configuration offering owner-only creation, give the second principal ordinary traversal bypass. Bind the private directory as a subview for direct-child lookup, or use a qualified deeper lookup. In the same owner-only directory create two files. Grant that principal read access to one and create the other with `OwnerOnly`. With a view that permits reads, verify directory listing is denied, opening the first file by its known path succeeds, and opening the second by its known path is denied. |
| Ownership | Check known and unknown fields independently in stat and listings. Change only owner, only group, and both together. Changing the owner value in a returned listing must leave stored ownership unchanged. Exercise an unmapped ID, caller denial, a read-only view, a final symlink, and two mounted authorities with the same numeric ID. Verify the entry and its target after rejected changes. |
| Permissions and timestamps | Test `Chmod` and `SetModTime` independently on advertising backends. Verify supported mode changes, rejection of unsupported bits without mutation, and modification times at the documented precision. Exercise read-only views and final symlinks, and check that the target of a link is untouched. |
| Single-entry removal on remote services | Insert a child after a directory was observed empty. A supported `Remove` returns `ErrNotEmpty` if that child is present at deletion. On a service lacking a guarded single-entry delete, verify `ErrNotSupported` and that the collection and child survive. Also replace a file with a nonempty collection before deletion. |
| I/O and remote failure | Inject write, close, and page errors. Cancel during a context-taking operation and cancel the opening context after a successful return. Fail an atomic write during staging, then separately lose its acknowledgement after commit. Check the allowed destination states and count submissions to detect replay. Stage from a reader backed by the same memory tree and verify it completes. Return a final nonempty read with EOF, then try one with a non-EOF error. Only the first may publish. For a buffered remote writer, reuse the old URL with identical bytes before close and verify the replacement object survives. |

## 9. Implementation order and prior art

### Implementation sequence

Build the required interfaces on memory and Linux first. Their shared contract
becomes the test suite that every later backend runs. The numbered milestones
give the delivery order. A missing archive or remote test deployment leaves that
profile awaiting qualification while work proceeds on the portable features.
[V1 release scope](#10-v1-release-scope)

**Gobra starts with the first change.** Pin the verifier and run it in CI on the
first `Name` validator. Land each public declaration with its caller
obligations, result guarantees and ownership rules. As its Go body is
implemented, annotate the relevant loops, bounds and state transitions in that
same change. Keep previously passing proofs green. For a syscall, codec or
transport outside the verifier, give the adapter a narrow contract and record
what it assumes. Track pending proof obligations by function and property so
that an annotated declaration is distinguishable from a checked implementation.
[Public proof contracts](#public-proof-contracts) ·
[Verification plan](#verification-plan)

| Milestone | What to implement | How to tell it is complete |
| --- | --- | --- |
| **1. Values and errors** | Implement `Name`, `Path`, their parsers, navigation and display. Add opaque `LinkTarget` values and text and JSON codecs for all three types. Add `Kind`, `Info`, `Entry`, `Mode`, principal and creation-security values, the portable sentinels, `OpError`, `Effect` and `Classify`. | Valid byte strings round-trip, including invalid UTF-8. Invalid names and paths return their specified codes. Root and zero values stay distinct. Test wrapped and joined errors. Check the first parser bounds with Gobra and confirm that removing a bounds guard fails verification. [Paths and names](#paths-and-names) · [Error classification](#classifying-a-returned-error) |
| **2. Core interfaces and memory** | Start with `Open`, `Lstat`, `OpenDir`, `Sub` and `Close` on `FS`, the `File` stream methods and the `Dir` cursor. Implement `mem.NewMemory`, independent offsets, subviews, directory batches and close. `OpenOptions`, including `Exclusive`, `RegularOnly` and `Coherent`, belongs to the core contract. Honor the flags or return the specified refusal. Milestone 5 completes the core method sets. Seed directories and links using test fixtures. | A client using only the interfaces parses a path, opens and reads a file, consumes `p[:n]` on either read outcome and closes its handle. Run the Gobra client against the memory implementation. Test two independent opens, a child surviving parent close, terminal directory EOF and competing exclusive creates. [Core interfaces](#core-interfaces) · [Memory backend](#in-memory-reference) |
| **3. Linux core** | Implement `native.OpenLocal` on Linux for the same interface set. Bind the root, select literal entries, stream file data, enumerate directories and qualify direct and nested file creation. Keep the syscall layer separate from Go validation and reference management. | Run the core workloads on a named Linux filesystem. Check file and subview lifetime across a rename by another actor, regular-file admission, and parent replacement before nested creation. Record the kernel, filesystem and options exercised. [Linux profile](#linux-support-at-a-glance) |
| **4. Reusable conformance suite** | Extract the shared memory and Linux assertions into a runner usable by any `FS` implementer. Provide a fixture adapter for each backend and a minimal implementation exposing the core methods delivered so far. | One suite invocation per backend runs the same core cases in CI on memory and Linux. Confirm the suite catches a deliberately broken fixture, such as two opens sharing a stream offset. A new backend can register its fixtures without copying the assertions. [Maintaining the conformance suite](#maintaining-the-conformance-suite) |
| **5. Complete the core interfaces** | Add `Mkdir`, `Remove` and `Rename` directly to `FS` on memory and Linux first. Then add `Readlink`, `CreateSymlink`, `Chmod`, `Chown` and `SetModTime` to `FS`, and `Size` and `Truncate` to `File`. Extend the minimal backend and shared suite with each change. | Create a directory and file, rename the file and remove both. Test security at creation, nonempty directories, collisions, literal links, metadata, handle length and resize across name reuse. Check unsupported operations, root refusals and state after failure. [Core methods](#core-interfaces) · [Error precedence](#dispatch-and-error-precedence) · [Linux mutations](#linux-namespace-mutations) |
| **6. Windows backend** | Implement the [read-only virtual root](#windows-virtual-root), drive routing and explicit directory views. Cover reparse points, share modes, independent cursors and creation security. | Check protected drive entries, cross-drive refusal and view lifetime. Run the shared suite in a writable directory, including `Mkdir`, `Remove`, `Rename` and representable symlink operations. Check operation-specific limitations and source moves. On NTFS, exercise direct and nested paths, concurrent ancestor moves and a handle that remains bound after name reuse. [Windows release cases](#windows-release-cases) |
| **7. macOS backend** | Implement the bound-directory profile on macOS. Cover direct and nested access, no-follow selection, independent subviews and regular-file admission for the operations claimed on the target volume. | Run the shared suite on macOS, including namespace mutations and the supported rename policies. Show a child view still reads its original directory after a move. Exercise the fallback walk and check the documented outcomes of moves during nested operations. [macOS confinement cases](#macos-confinement-cases) |
| **8. Tar and ZIP** | Implement `fsarchive.Open` with a bounded, pinned image and a shared read-only namespace. Deliver plain tar first, then single-member tar.gz and single-disk ZIP. Give each format its own decoder and qualification fixtures. | Each format passes the read-only core suite with two independent opens and a subview. Test traversal names, conflicting members, byte limits, truncated data and format-specific integrity checks. Verify denial of write opens. Record the accepted formats and limits separately. [Archive release cases](#archive-image-release-cases) |
| **9. First remote backend — WebDAV** | Bind one immutable export revision in `webdav/`. Implement metadata, directory scans, file reads and independent subviews. Use a controlled service for faults and a named deployment for the support claim. | Bind revision A, open a file and a child view, switch the service’s current revision to B, and close the parent. While A remains available, both existing references still read A. After retirement they may serve pinned bytes or report the loss of A. Check exact EOF, interrupted listings, early close, and denial of writes before submission. [Remote release cases](#remote-release-cases) |
| **10. Remaining extensions and restricted views** | Implement the read-only wrapper, denying every prohibited core mutation. Add the extensions below. For each batch update dispatch, existing backend profiles, the wrapper and the suite together. | The same suite covers the new guarantee on an implementing backend, absence on a minimal backend, and denial through a restricted view. Every existing backend has a tested outcome for the applicable cases. [Optional dispatch](#dispatch-and-error-precedence) · [Wrapper policy](#wrapping-optional-operations) |
| **11. Mount filesystem** | Implement `NewMountFS`, ownership of its input references, longest whole-component routing, protected mount points, synthetic parents, subview rebasing and routing of the extensions already delivered. | Run the suite on a composite of different profiles. `/cache` and `/cache-old` route independently. Closing original views leaves the composite usable. Check mount shadowing, cross-mount rename, and protected-entry metadata and routing with and without a move guard. [Mounts and composite namespaces](#6-mounts-and-composite-namespaces) |
| **12. High-level helpers** | Implement the v1 helper index in dependency order. Start with lexical and backend-aware resolution, then single-operation helpers, collecting reads and listings, recursive walk/removal, preferred atomic write, and copy. Keep traversal, retry and cleanup policy in the helpers. | Run each helper against a minimal backend, the memory backend and an applicable native or composite fixture. Exercise short I/O, a late close error, a symlink at the final slot and a failure of uncertain effect. Verify that only the documented refusal permits a weaker write. [Helper index](#public-helper-index) · [Failure cases](#mutations-and-failure-outcomes) |
| **13. Remaining features and release qualification** | Reconcile every item in the release table and helper index against a working implementation, a named optional profile, or an explicit deferral. Qualify adopted additions and remaining workloads as described below. | Publish the backend/operation/configuration matrix with suite results, the scope of Gobra proofs, trusted assumptions and any outstanding work. Qualify the v1 baseline on its own release criteria. [V1 release scope](#10-v1-release-scope) |

**Why WebDAV first.** For this read-only workload, HTTP GET serves file bytes
and depth-zero/one PROPFIND supplies metadata and immediate children. A
service-provided immutable tree revision supplies the binding required by `Sub`
and open handles. An ordinary mutable URL or per-file ETag is insufficient. A
direct 9P implementation would also have to manage per-session fids, walk
results, clunk and disconnects in its first milestone. This choice depends on
having a genuinely revision-pinned WebDAV export.
[WebDAV profile](#webdav-paths-and-directory-reads) ·
[RFC 4918 §9.1](https://www.rfc-editor.org/rfc/rfc4918.html#section-9.1) ·
[9P protocol](https://9p.io/magic/man2html/5/intro)

#### Work carried into later milestones

| Milestone | Work and acceptance |
| --- | --- |
| 7 | Supply a Darwin actor for the [shared move assertions](../native/local_race_test.go). Run the [deleted-directory case](securejoin-libpathrs-review.md#a-deleted-directory-is-different-from-a-moved-directory) with cursors opened before and after removal. Verify isolation after name reuse or continued usability if deletion is blocked. Qualify [binding an open directory](#binding-an-open-directory) with both close orders and name reuse, or document the platform refusal. |
| 8 and 9 | Include the [valid-prefix NUL cases](#paths-handles-and-resolution) for effective archive names and decoded WebDAV names. Repeat at each later adapter boundary. |
| 10 | Evaluate optional read-only reopening alongside `ReadAt` and removal by kind alongside namespace mutations. Record adoption or deferral for each in the [extension batches](#extension-batches-and-remaining-work). Keep the required interfaces unchanged. |
| 10 | Add optional [atomic exchange](#proposed-namespace-extensions) alongside `RenameAtomic`. Swap a populated directory and a dangling link across parents in both orders. Verify markers, literal link text, children, live handles and a retained subview. Define and test the refusal when one operand is an ancestor of the other. Cover missing operands, unsupported dispatch and uncertain completion. Verify that read-only denial leaves both slots intact. |
| 11 | Exercise both exchange operands through mounts, aliases and rebased subviews. Repeat the mixed-kind exchange and check that protected and cross-route refusals leave both slots intact. Check routing and wrapper restrictions for each optional operation adopted in milestone 10. |
| 12 | Before implementing `FollowSymlinks`, specify whether it promises native enforcement or virtual expansion. Keep literal core lookup and default rejection. Native enforcement requires backend support to authorize and read the same link. Define the refusal when unavailable. Run the [Linux link policy cases](#chained-links-and-recursive-changes). |
| 12 | Implement [partial resolution](#internal-partial-resolution) with the helper walk. Run the [nested-link, interrupted creation and competing removal cases](#chained-links-and-recursive-changes) and string-boundary tests. Preserve `ErrEscape` above root and reject repeated separators. Add [`MkdirAllSub`](#creating-and-binding-a-subview) alongside `MkdirAll` as a separately qualified helper. |
| 13 | Evaluate [hard-link creation](#proposed-namespace-extensions), including wrapper and mount policy. Qualify remaining native directory-handle profiles, including Windows, and extend the [Linux observations](../ARCHITECTURE.md#linux-profiles-and-directory-races) to remaining architectures and kernel versions. Repeat unavailable admission, procfs clone and restricted-mount cases on each claimed configuration. Run the [remaining Linux capability cases](#linux-capability-and-failure-cases) on the target storage. Keep general-purpose procfs access outside the v1 API. |

#### Maintaining the conformance suite

For native races share the assertions across platforms and supply a
platform-specific second actor. Use barriers for known orderings and a
bounded stress pass with a deadline. Pause changes before inspecting
markers and final state. Compare each result against permitted combinations
of selected object, error, effect and state. Report outcome counts and
skips per profile even when combining coverage across test runs.

A fixture supplies a fresh root, a known tree, cleanup, and the workload the
backend claims to support. Set up files, directories and links outside the API
under test. An encoded archive or a preloaded WebDAV revision can therefore run
the same read cases as a writable memory tree. Test through the public
interfaces. Retain platform-specific setup and observations in each fixture.
Share typed fixtures across direct, restricted and rebased views as each
becomes available. Preserve raw name and link target bytes.

Keep ordinary CI coverage and unprivileged controls for permission tests.
If CI splits a suite, compare each build configuration's test inventory
with the union of its groups and run any remaining tests. Retain syscall
trace assertions and per-profile skips alongside merged coverage.

| When | What the runner does |
| --- | --- |
| A backend joins | Run all core method cases, including validation, nil results on failed acquisition, I/O bounds, EOF, cursor independence, subview lifetime, close, namespace changes, metadata, size and truncation. Exercise supported workloads and the specified refusals for the declared profile. A read-only backend must reject a write with the prescribed error. A backend claiming writable access must demonstrate a successful write. |
| A feature is added | Add success, refusal, invalid-input and post-failure cases alongside the feature. Give each existing backend an expectation based on its profile, including receiver, mode or path shape where they matter. Run the expanded suite across the full matrix. An unexpected `ErrNotSupported` fails a claimed capability. Missing test infrastructure leaves a profile unqualified. |
| A failure needs precise timing | Use recording backends or controlled transports to inject a short read, close failure, cancellation or lost reply at a known step. Assert the observed code, effect, final state and resource releases. Use a real second actor on the target filesystem for claims about the kernel or service. Keep each reproduced contract regression as a shared case wherever it applies. |

#### Extension batches and remaining work

1. **Opened-file extensions.** Add `Seek`, `ReadAt`, `WriteAt` and `Identity`.
   Test the interfaces exposed in each open mode. Positioned I/O preserves
   the stream cursor. Identity refers to the opened object across name reuse.
   In milestone 10, check whether `ReadAt` suffices for independent readers.
   If a read-only reopen is needed, require a readable regular file, preserved
   wrapper restrictions, independent offsets and independent close. Verify
   the same object survives rename, unlink and name reuse. Refuse reopening
   when the backend cannot preserve that identity.
2. **Atomicity, durability and ownership.** Add `WriteAtomic`, `RenameAtomic`,
   `Sync`, `CheckDirSync`, `SyncDir` and `TryLockExclusive`. Qualify each
   guarantee independently. Test competing operations, ambiguous outcomes and
   cleanup. When milestone 10 introduces `Sync`, add these opt-in conformance
   scenarios for profiles that offer the corresponding barriers under the
   [database storage contracts](#database-storage-contracts).

   - **File fsync.** Write and sync two batches on one open handle, resize,
     sync again and check that the cursor stays in place. Verify the length
     and bytes after reopening.
     Inject a writeback error and require subsequent syncs on that handle
     to retain the failure.
   - **Database journal.** Sync the rollback journal and its directory entry
     before overwriting pages. Sync the database before removing the journal,
     then sync its directory. Inject failures at each barrier and check which
     recovery data remains available.
   - **Durable publication.** Extend the staged file transfer and manifest
     workloads with directory preflight, file sync, checked close, atomic
     rename and a barrier on the original bound directory. Stop on any error.
     Check visible names and contents separately from recovery after restart.

3. **Removal by kind.** In milestone 10, evaluate optional `RemoveDir` for
   empty directories and `Unlink` for non-directories, including literal
   links. Require the kind check at the mutation. Swap kinds immediately
   before submission in both directions. A mismatch must preserve the
   replacement with `EffectNone` and zero retries using the other removal
   form. Cover nonempty directories and links to directories. Document
   that a replacement of the same kind can still be removed.

4. **Follow-on work.** Use the appendix’s **Proposed additions** as the backlog
   for bounded reads, reusable views, streaming and fallback helpers,
   single-writer operations, copy/delete moves and polling. Qualify each adopted
   helper separately. Remaining backend candidates include writable WebDAV,
   direct 9P and SFTP, and named SSHFS, v9fs or NFS configurations. Keep
   `TempCreate`, `ConditionalWrite` and `Watch` deferred pending their public
   contracts. The release matrix should identify any native, archive or remote
   profile still awaiting evidence. [Helper index](#public-helper-index) ·
   [Remote release decision](#remote-release-decision) ·
   [Deferred operations](#deferred-operations)

### Verification plan

Start Gobra on the value validators in milestone 1. The first proof across an
interface, in milestone 2, is a client that parses a path, opens a memory file,
reads into a supplied buffer, uses `p[:n]` even when the read returns an error,
and closes the file on both read outcomes. This exercises a parser
postcondition, an interface implementation proof, a slice bound, and transfer of
close responsibility. It can be attempted before implementing a native backend.

**Target panic-freedom claim.** For an identified set of implemented Go
functions, every execution that satisfies the public preconditions and the
stated contracts of external calls avoids Go-level panics in that code. Check
nil dereferences and dispatch, slice bounds and allocation lengths, unsafe type
assertions, interface comparison, nil map writes, division and explicit `panic`
wherever they occur. Check the integer widths of supported targets before
offsets, lengths, capacities or conversions reach these operations. `MustPath`
and `MustName` intentionally panic outside their contracts. Public validators
must still prove their error branches for malformed paths, options and counts.
Termination, deadlock freedom, process-level resource exhaustion, external
method bodies and platform persistence require separate evidence.
[Go language specification](https://go.dev/ref/spec) ·
[Gobra tutorial](https://github.com/viperproject/gobra/blob/master/docs/tutorial.md)

Gobra supports interface specifications, implementation proofs and
specifications for closures. Named methods let a visitor or replay source put
permissions for its own state in one receiver predicate. A verified backend must
establish the interface postconditions for every allowed input and may assume
only its interface preconditions. A conforming Go method set establishes the
signature. The extra step is proving the method bodies and their behavioral
subtyping obligations. Keep annotations alongside production Go and ghost
definitions in companion files. A separately maintained executable model needs
its own correspondence argument.
[Gobra on closures, §2.1.3](https://pm.inf.ethz.ch/publications/Wolf2024.pdf#page=25)
·
[Gobra tutorial](https://github.com/viperproject/gobra/blob/master/docs/tutorial.md)
· [VerifiedSCION project layout](https://github.com/viperproject/VerifiedSCION)

| Implementation area | First behavioral property to prove | Boundary or counterexample to preserve |
| --- | --- | --- |
| Path/name and option validation | Over the original bytes, parsing succeeds exactly for the grammar. For valid non-root paths, `Base` succeeds and the parent drops exactly one component. The root is a fixed point and invalid navigation never acquires root authority. Validation of open flags and present security values precedes dispatch. | Try `""`, `"/"`, `"/a//b"` and a name containing byte FF. Gobra documents limitations on strings. Prototype indexed byte access on the pinned version. If needed, prove a byte-slice scanner and isolate the exact string/byte bridge as an explicit assumption. Preserve the public string API. |
| One file and one directory in memory | Open success supplies an independent object. Show buffer/count bounds, cursor bounds, immutable returned snapshots and exactly-once local release on error paths. Verify a client through the interface. | Open twice, advance one offset, close the parent, then use the other handle. Force errors after acquisition and bytes with EOF. A file-close failure consumes the local close obligation. |
| Resolution, policy and dispatch | Model a path as a component sequence. Lexical root escape fails at the attempted ascent. Following links charges each expansion to that branch. A fixed mount selects the deepest matching whole-component prefix under its configured name equivalence. A read-only wrapper preserves its denial on every issued handle. | `/cache-old` must bypass `/cache`. Two sibling links may each spend the last hop. Lexical safety alone cannot establish confinement when a native parent can move before mutation. |
| Resource-owning helpers | Model the operation, stage, portable code and effect separately. Prove that a weaker write starts only on the atomic operation’s own `ErrNotSupported / EffectNone`, a live context and successful cleanup. For replay, the second stream starts at zero. For copy/delete, removing the source requires confirmed completion of the copy and both closes. | Use the identical sentinel once as an atomic refusal and once as a reader error. Only the first permits fallback. An unknown publication must stop. A source or cleanup method may have its own observable effects. |
| Shared memory state | Associate a view with a root object, a name with a directory slot, and a handle with an object ID. Protect the slot map and live-reference counts with the backend invariant. Identify where an exclusive insert or an acquisition wins against a competitor. | Under two competing creates in an initially vacant slot with no intervening removal, at most one can succeed. A close racing an open must result in either a valid independent file or the documented failure. |

Keep stdlib and foreign behavior visible in the proof. Give `context.Context` a
narrow model of observations at cancellation checks. Model `io.Reader`/`io.Writer`
with counts, EOF, other errors and permissions. At an unverified I/O boundary
validate reported counts before indexing or slicing. An impossible count is an
operational failure with a nil portable code. Account for prior and uncertain
effects. Access to the buffer alone says nothing about stream progress. Give
`time.Time` and identity domains only the observations used by the operation.
Keep reflection, foreign error unwrapping, native calls, codecs and transport
I/O in small adapters. For `Classify`, the external unwrap methods the algorithm
follows must be safe to invoke and expose a finite, stable chain for a
termination claim. Treat caller-defined formatting and error methods as
executable dependencies.

For native handles, state explicitly which system operation binds an object and
which change is atomic, with the rights and filesystem configuration that
justify it. For remote calls, the adapter model must allow a mutation to take
effect before a reply is lost. A successful model of a barrier depends on its
documented storage assumptions. Each assumed primitive should have a named
specification and a matching
[conformance case](#8-conformance-and-failure-cases). A body omitted from Gobra
or marked `trusted` is an assumption. Track those assumptions separately from
verified method bodies.
[Gobra declarations and trusted code](https://github.com/viperproject/gobra/blob/master/docs/tutorial.md)

**Checking the first proof.** Pin Gobra, its backend/solver, Go version, target
integer widths and verification options. Start with the actual byte scanner, a
concrete memory handle and the client above. Add a negative control for each
important obligation. For example, remove the count postcondition and require
the client’s `p[:n]` check to fail, or omit a close on an error branch and
require the helper’s resource postcondition to fail. Check that a normal client
can satisfy the preconditions. Record the exact packages and methods proved,
assumptions, any timeouts, and the result for each supported width. Report a
proof only after the corresponding implementation and clients pass.
[Running Gobra](https://github.com/viperproject/gobra#running-gobra)

#### A checked arithmetic obligation for bounded reads

`ReadFileLimit` accepts `MaxInt64`. Computing `remaining + 1` to include an EOF
probe can wrap. While bytes remain, request the smaller of the remaining
allowance and the available buffer length. Once the allowance reaches zero,
issue the one-byte probe separately. Exact EOF already received with the last
payload avoids the probe. The following internal helper takes the length of a
nonempty scratch buffer.

```gobra
requires remaining >= 0 && available > 0
ensures  0 < n && n <= available
ensures  remaining == 0 ==> n == 1
ensures  0 < remaining && remaining < int64(available) ==> int64(n) == remaining
ensures  remaining >= int64(available) ==> n == available
func readRequest(remaining int64, available int) (n int) {
    if remaining == 0 {
        return 1
    }
    if remaining < int64(available) {
        return int(remaining)
    }
    return available
}
```

The arithmetic in this fragment was checked independently with Z3 4.13.3 using
signed bit-vectors. The query asked for any nonnegative signed 64-bit
`remaining` and any positive signed machine `available` violating a
postcondition. For 32-bit `int`, it sign-extended `available` for comparison,
truncated the chosen `remaining` to 32 bits and sign-extended the result to
check it. For 64-bit `int` the conversions are the identity. Both counterexample
queries returned `unsat`. As a negative control, asking when
`remaining + 1 <= 0` under the same nonnegative input assumption returned
`remaining = 0x7fffffffffffffff`. This result covers request-size arithmetic.
The Go read loop, its ownership/EOF behavior and the Gobra annotations await
implementation verification.
[Z3 fixed-size bit-vectors](https://microsoft.github.io/z3guide/docs/theories/Bitvectors/)

<details>
<summary>Reproduce the arithmetic check</summary>

For a reproducible check, the following SMT-LIB input is the 32-bit instance.
For the 64-bit instance, give `cap` and `request` width 64, use `(_ bv1 64)` in
the first branch and replace both extensions and the extraction with their
operands. Running either instance with Z3 should print `unsat`.

```smt2
(set-logic QF_BV)
(declare-const rem (_ BitVec 64))
(declare-const cap (_ BitVec 32))
(define-fun cap64 () (_ BitVec 64) ((_ sign_extend 32) cap))
(assert (bvsge rem (_ bv0 64)))
(assert (bvsgt cap64 (_ bv0 64)))
(define-fun request () (_ BitVec 32)
  (ite (= rem (_ bv0 64)) (_ bv1 32) (ite (bvslt rem cap64) ((_ extract 31 0) rem) cap)))
(define-fun wide () (_ BitVec 64) ((_ sign_extend 32) request))
(assert (not (and (bvsgt wide (_ bv0 64)) (bvsle wide cap64)
  (=> (= rem (_ bv0 64)) (= wide (_ bv1 64)))
  (=> (bvsgt rem (_ bv0 64)) (= wide (ite (bvslt rem cap64) rem cap64))))))
(check-sat)
```

</details>

#### Complementary verification methods

| Method | Implementation trigger and first use | Evidence obtained |
| --- | --- | --- |
| TLA+ with TLC | When concurrent view close and acquisition first share references, model two clients, one parent and one child handle. Extend the model when atomic publication or a durability protocol lands in milestone 10. Add staging and published slots, commit, lost reply, file sync, directory sync and crash. Track the actual namespace separately from what the caller knows. Check for a released reference still in use and a second submission after an unknown first result. Under the manifest protocol’s assumptions, check that an acknowledged durable update survives a crash before any later update. | Exhaustive exploration of the configured finite model, with an event trace on failure. State the bounds and crash assumptions. Link transitions to Go operations before drawing conclusions about an implementation. [TLC documentation](https://docs.tlapl.us/using:tlc:start) |
| Linearizability checking with Porcupine | Once the in-memory exclusive create can run concurrently and its call and return events can be recorded, check successful and refused creates on one slot. Check histories against a sequential slot model. For `RenameAtomic`, model the destination transition and check source removal separately after success. | A passing result applies to the recorded history. A failing history identifies an observable contract violation or a model mismatch. Limit the model to operations with atomic semantics. For remote runs, explicitly model an ambiguous result or start with definitive outcomes. [Porcupine](https://github.com/anishathalye/porcupine) |
| Bit-vector SMT | When archive extent calculations, positioned I/O or a bounded-read loop lands, use the arithmetic check above as a template and match the production widths and casts. Reject overlarge offsets before narrowing to a Go `int`. | An arithmetic theorem over every value of the chosen width. Connect each formula to production expressions, conversions and guards. [Z3 guide](https://microsoft.github.io/z3guide/docs/theories/Bitvectors/) |

Run Gobra from milestone 1. Introduce each additional method in the change that
implements the corresponding behavior above. Keep a counterexample as a
regression case and rerun the relevant model when that behavior changes.
Alongside the proofs, add Go fuzzing when the path and archive parsers land,
race-enabled tests when views share state, and injected short reads, close
failures and lost replies as the adapters acquire those failure modes. These
yield evidence about executed behavior and help catch mismatches between a
trusted specification and a real backend.
[Go fuzzing](https://go.dev/doc/security/fuzz/) ·
[Go race detector](https://go.dev/doc/articles/race_detector)

### Prior art

Fuchsia's directory handles and composed namespaces inform the view model.
The following projects cover complementary parts of the design.

| Reference | Relevant design idea |
| --- | --- |
| [Fuchsia filesystem architecture](https://fuchsia.dev/fuchsia-src/concepts/filesystems/filesystems) | Directory handles and namespace routing |
| [Afero](https://github.com/spf13/afero), [go-billy](https://github.com/go-git/go-billy) | Go filesystem interfaces, wrappers, and scoped views |
| [go-vfs](https://github.com/twpayne/go-vfs) | Declarative filesystem fixtures |
| [filepath-securejoin](https://github.com/cyphar/filepath-securejoin/tree/9e667cafd6b022fac5ae8711ace2204eeec95207/pathrs-lite) | Handle-returning directory creation, partial lookup fixtures and concurrent creators |
| [libpathrs](https://github.com/cyphar/libpathrs/tree/1d5d9b0da32a053dc071ccaa5ca0c73d926b3913) | Directory-handle construction, atomic exchange, race outcomes and missing-syscall CI profiles |
| [gost](https://github.com/usmanhalalit/gost), [c2fo/vfs](https://github.com/C2FO/vfs) | File and directory facades for storage backends |

The [filepath-securejoin and libpathrs review](securejoin-libpathrs-review.md)
compares these projects with the current backends and proposes additional
tests for directory lifetime, link expansion and recursive operations.

### Directory API precedents

| Interface | Enumeration choice | Consequence for this design |
| --- | --- | --- |
| POSIX directory streams and Win32 file searches | Unix `readdir` advances a directory stream in filesystem-dependent order. Windows returns a search handle and the first match, then advances with `FindNextFile`. Win32 does no sorting. | A cursor can stream entries and release resources on early close. The [Windows adapter](#windows-handles-and-directory-cursors) enumerates the bound directory by handle. [readdir(3)](https://man7.org/linux/man-pages/man3/readdir.3.html) · [FindFirstFileW](https://learn.microsoft.com/en-us/windows/win32/api/fileapi/nf-fileapi-findfirstfilew) |
| Go `io/fs` and go-billy | Go’s `ReadDirFile.ReadDir(n)` supports batches in directory order. Its `iofs.ReadDir` helper collects entries sorted by filename. go-billy exposes a sorted whole-directory slice. | Keep the simple sorted call for callers who need it. A batch primitive also serves early-exit scans. [Go directory handles](https://pkg.go.dev/io/fs#ReadDirFile) · [Go collecting helper](https://pkg.go.dev/io/fs#ReadDir) · [go-billy](https://pkg.go.dev/github.com/go-git/go-billy/v5#Dir) |
| WebDAV | A depth-one `PROPFIND` can describe the collection and its immediate members in one multistatus response. Their order has no significance. | An adapter can parse the response incrementally, omit the collection itself, and return bounded batches without requiring server pagination. [RFC 4918 §9.1](https://www.rfc-editor.org/rfc/rfc4918.html#section-9.1) |
| Amazon S3 | `ListObjectsV2` returns pages with opaque continuation tokens. General-purpose buckets return keys in lexical order. Directory buckets provide no such order. | A directory handle can hold the token privately and buffer unused entries. A public offset or last-name cursor would promise semantics the provider need not support. [S3 ListObjectsV2](https://docs.aws.amazon.com/AmazonS3/latest/API/API_ListObjectsV2.html) |
| SQLite VFS | Neither `sqlite3_vfs` nor its per-file `sqlite3_io_methods` has a directory-listing method. The per-file table includes read, write, and close. `xOpen` reports actual read-only access through its output flags. | SQLite supplies a precedent for a combined file interface. Its database-specific API leaves directory ordering and pagination unspecified. Our `Open` has no output mode flags, so it must reject a requested write mode it cannot grant. [SQLite VFS](https://www.sqlite.org/c3ref/vfs.html) · [SQLite file methods](https://www.sqlite.org/c3ref/io_methods.html) |

## 10. V1 release scope

The v1 baseline includes the root `gofs` package, memory and native profiles,
restricted views, fixed mounts, conformance tools and the helpers marked
**Specified in the v1 design** in the [index](#public-helper-index). The helpers
marked **Proposed additions** qualify individually if adopted. Archive formats
and named remote deployments have separate gates below.

A release claim names the configuration, operation, path shape and access mode
that passed. For example, a successful create of `/ready` under a bound
directory establishes direct-child creation on that configuration. Native
and remote profiles offering creation must also demonstrate nested
creation at `/data/ready`
and record the outcomes of concurrent parent moves.

| Release target | What qualifies it | Qualification references and recorded observations |
| --- | --- | --- |
| Memory, helpers, restricted views and fixed mounts | Run the core suite and the advertised optional operations, including the same calls through wrappers and mounts. | [Reference behavior](#in-memory-reference) and [acceptance cases](#paths-handles-and-resolution) |
| Linux shared tree | Exercise scoped lookups, direct and nested creation, and the published limits on other nested changes. Identify how the backend admits an existing regular file before claiming overwrite support. | [Recorded ext4 syscall observations](#recorded-linux-observations) and [remaining capability cases](#linux-capability-and-failure-cases) |
| macOS shared tree | Exercise direct and nested workloads, ancestor moves and every enabled extension on its target volume. | [Confinement cases](#macos-confinement-cases) and [capability cases](#macos-capability-and-failure-cases) |
| Windows shared tree | Exercise direct and nested workloads, concurrent moves and independent handle lifetimes. Qualify source-link mutations, ACLs, storage guarantees and network shares individually. | [Baseline and extension cases](#windows-release-cases) |
| Optional archive and remote adapters | Qualify each archive format or named deployment on its own workload. A named remote service gates the core release only by release-owner decision. | [Archive fixtures and release cases](#archive-image-release-cases) and [remote release cases](#remote-release-cases) |

On each writable native baseline, demonstrate `WriteFile` overwriting an
existing regular file, including the [fallback cases](#native-regular-file-tests).
Overwrite copy additionally requires live handle identity comparison and
truncation. Strict publication is a separate
optional capability. The public operations below can vary by filesystem, path,
rights and open mode. The
[fallback coverage table](#fallback-coverage-by-feature) records the alternative
for each v1 capability and the limits on each substitute.

| Scope | Public API |
| --- | --- |
| Constructors | `mem.NewMemory`, `native.OpenLocal`, `native.OpenLocalFromFile` on supporting platforms, `ReadOnly` and `NewMountFS`. See [view ownership](#acquiring-the-first-view). |
| Public helpers | The [complete helper index](#public-helper-index) marks each declaration as baseline or proposed. |
| Core `FS` | `Open`, `Lstat`, `OpenDir`, `Sub`, `Mkdir`, `Remove`, `Rename`, `Readlink`, `CreateSymlink`, `Chmod`, `Chown`, `SetModTime`, `Close` |
| Core `File` | `Read`, `Write`, `Size`, `Truncate`, `Close` |
| Core `Dir` | `ReadDir`, `Close` |
| View extensions | `WriteAtomic`, `RenameAtomic`, `CheckDirSync` and `SyncDir` |
| Separately qualified proposals | [`Exchange` and `HardLink`](#proposed-namespace-extensions), [`MkdirAllSub`](#creating-and-binding-a-subview) |
| File extensions | `Seek`, `ReadAt`, `WriteAt`, `Identity`, `Sync`, `TryLockExclusive` |
| V1, selectable open guarantees | `RegularOnly`, `Coherent`, exclusive creation and creation security. Each successful open must satisfy all requested options. |
| Deferred | `TempCreate` (temporary file creation), `ConditionalWrite`, `Watch` |

### Archive release decision

Qualify `fsarchive` as an optional adapter on the
[archive image release cases](#archive-image-release-cases). Plain tar,
single-member tar.gz and single-disk ZIP each earn their own support claim.
Publish the accepted dialects, finite default limits, integrity-check timing and
handle capabilities with each passing profile. Existing v1 backends keep their
original release gates. Archive admission, indexing and spooling fit behind the
existing `FS`, `File` and `Dir` contracts.

### Remote release decision

Recommend shipping the native, memory and fixed-mount scope on its own gates.
Qualify WebDAV first on a named, immutable, read-only export that passes the
mandatory read, directory and independent-subview workloads. A mutable service
additionally needs evidence for root binding under replacement and each write
mode or namespace operation enabled. Release owners may make a named profile a
v1 gate once its configuration, successful workloads and
[remote release results](#remote-release-cases) are available. Direct SFTP and
9P are separate adapter candidates. Exercise both direct and nested reads on a
fid-bound 9P root, then test each offered mutation and its documented move
and failure cases. SSHFS, Linux v9fs and NFS claims
each qualify the named native mount configuration for the operations exercised.

### Deferred operations

The deferred primitives have narrower
[public helper substitutes](#fallback-coverage-by-feature). `CreateTempFileIn`
returns a name relative to an explicitly supplied directory. General temporary
creation still needs rules for returning paths and handles through mounts.
Conditional writes need a version tied to the contents read. Watchers need
overflow and cancellation semantics. Shared locks, byte-range locks, lock
upgrades, and the SQLite WAL shared-memory protocol are outside the v1
exclusive-ownership contract.

## Appendix. Public helpers and proposed extensions

### Public helper index

The index groups declarations by the work they perform. **Specified in the v1
design** identifies the baseline caller API. **Proposed additions** identifies
helpers that can be adopted individually without changing the required backend
interfaces. Each adopted helper carries its own acceptance cases. The
[coverage table](#fallback-coverage-by-feature) gives the alternatives for a
missing backend feature.

#### Path, name and error utilities

Start with byte-preserving accessors and validation. The
[proof contracts](#public-proof-contracts) apply to every entry point in this
index. Lexical resolution uses a component stack, and error classification
inspects the unwrap chain. [Paths and names](#paths-and-names) ·
[Lexical resolution](#4-helper-resolution) ·
[Error classification](#classifying-a-returned-error)

##### Specified in the v1 design

```go
func Root() Path
func (p Path) String() string
func (n Name) String() string
func (p Path) IsRoot() bool
func (p Path) Display() (string, error)
func (n Name) Display() (string, error)
func (p Path) ASCII() (string, error)
func (n Name) ASCII() (string, error)
func (p Path) MarshalText() ([]byte, error)
func (p *Path) UnmarshalText(text []byte) error
func (n Name) MarshalText() ([]byte, error)
func (n *Name) UnmarshalText(text []byte) error
func (p *Path) UnmarshalJSON(data []byte) error
func (n *Name) UnmarshalJSON(data []byte) error

func NewLinkTarget(raw string) LinkTarget
func (t LinkTarget) String() string
func (t LinkTarget) ASCII() (string, error)
func (t LinkTarget) MarshalText() ([]byte, error)
func (t *LinkTarget) UnmarshalText(text []byte) error
func (t *LinkTarget) UnmarshalJSON(data []byte) error
func (p Path) Base() (Name, bool)
func (p Path) Parent() Path
func (p Path) Child(name Name) (Path, error)
func (p Path) Join(names ...Name) (Path, error)
func (p Path) Components() ([]Name, error)
func (p Path) HasPrefix(prefix Path) bool
func (p Path) RelativeTo(base Path) ([]Name, bool, error)
func (p Path) InParentView(subRoot Path) (Path, error)
func (p Path) InSubview(subRoot Path) (Path, bool, error)
func (p Path) Translate(fromRoot, toRoot Path) (Path, bool, error)
func (p Path) IsValid() bool
func (n Name) IsValid() bool
func (n Name) SplitExt() (stem, ext string)
func (n Name) Ext() string
func ParseName(s string) (Name, error)
func MustName(s string) Name // Caller must establish a valid component.
func ParsePath(s string) (Path, error)
func MustPath(s string) Path // Caller must establish canonical spelling.
func WithMode(mode Mode) OptionalMode
func WithPrincipal(id PrincipalID) OptionalPrincipal
func (p PrincipalID) MarshalJSON() ([]byte, error)
func (p *PrincipalID) UnmarshalJSON(data []byte) error
func (m OptionalMode) MarshalJSON() ([]byte, error)
func (m *OptionalMode) UnmarshalJSON(data []byte) error
func (p OptionalPrincipal) MarshalJSON() ([]byte, error)
func (p *OptionalPrincipal) UnmarshalJSON(data []byte) error
func (i Info) IsRegular() bool
func (i Info) IsDir() bool
func (i Info) IsSymlink() bool
func (e OpError) MarshalJSON() ([]byte, error)
func Classify(err error) (code error, effect Effect)
func ResolveLexically(cwd Path, input string) (Path, error)
```

#### Direct dispatch and single-call checks

Call the [core methods](#core-interfaces) directly. These functions dispatch
extensions on the supplied view or handle. Directory barriers act on the
bound root. The proposed support checks classify one dispatcher result.
[Direct dispatch](#direct-helpers-in-package-gofs) ·
[Error precedence](#dispatch-and-error-precedence) ·
[Directory sync checks](#when-to-check-support-in-advance) ·
[Advisory metadata, durability and locking](#advisory-metadata-durability-and-locking)

##### Specified in the v1 design

```go
func Identity(ctx context.Context, file File) (FileID, error)
func Sync(ctx context.Context, file File) error
func TryLockExclusive(ctx context.Context, file File) error
func ReadAt(file File, p []byte, off int64) (int, error)
func WriteAt(file File, p []byte, off int64) (int, error)
func Seek(file File, offset int64, whence int) (int64, error)
func CheckDirSync(ctx context.Context, dir FS) error
func SyncDir(ctx context.Context, dir FS) error
func WriteAtomic(ctx context.Context, view FS, path Path, src io.Reader, security CreateSecurity) error
func RenameAtomic(ctx context.Context, view FS, oldPath, newPath Path, opts RenameOptions) error
```

##### Proposed additions

```go
func Exchange(ctx context.Context, view FS, first, second Path) error
func HardLink(ctx context.Context, view FS, source, destination Path) error
func SyncIfSupported(ctx context.Context, file File) (synced bool, err error)
func DirSyncSupported(ctx context.Context, dir FS) (supported bool, err error)
func SyncDirIfSupported(ctx context.Context, dir FS) (synced bool, err error)
func TryLockIfSupported(ctx context.Context, file File) (locked bool, err error)
```

#### Path resolution and one-operation helpers

Implement the shared filesystem-aware resolver, then reuse it for lookups,
acquisitions and namespace operations. The resolver handles CWD validation,
symlink expansion and the final-component policy.
[Resolution order](#resolution-order) ·
[Final-component rules](#the-final-component) ·
[Lookup and navigation](#building-and-looking-up-names) ·
[Publication](#creating-appending-and-publishing-contents)

##### Specified in the v1 design

```go
func Resolve(ctx context.Context, view FS, cwd Path, input string, opts Options) (Path, error)
func Stat(ctx context.Context, view FS, cwd Path, input string, opts Options) (Info, error)
func Lstat(ctx context.Context, view FS, cwd Path, input string, opts Options) (Info, error)
func ReadlinkAt(ctx context.Context, view FS, cwd Path, input string, opts Options) (LinkTarget, error)
func RemoveAt(ctx context.Context, view FS, cwd Path, input string, opts Options) error
func MkdirAt(ctx context.Context, view FS, cwd Path, input string, security CreateSecurity, opts Options) error
func CreateSymlinkAt(ctx context.Context, view FS, cwd Path, input string, target LinkTarget, link SymlinkOptions, opts Options) error
func Open(ctx context.Context, view FS, cwd Path, input string, open OpenOptions, opts Options) (File, error)
func RenameAt(ctx context.Context, view FS, cwd Path, oldInput, newInput string, rename RenameOptions, opts Options) error
func WriteFileAtomic(ctx context.Context, view FS, cwd Path, input string, data []byte, security CreateSecurity, opts Options) error
```

##### Proposed additions

```go
func OpenDir(ctx context.Context, view FS, cwd Path, input string, opts Options) (Dir, error)
func Sub(ctx context.Context, view FS, cwd Path, input string, opts Options) (FS, error)
func Lookup(ctx context.Context, view FS, cwd Path, input string, opts Options) (Info, bool, error)
func WriteAtomicAt(ctx context.Context, view FS, cwd Path, input string, src io.Reader, security CreateSecurity, opts Options) error
```

#### Stream and cursor ownership

These helpers acquire, consume or write, and close a handle. Bounded reads add
byte accounting and an EOF probe. The configured view delegates to the package
helpers once those functions are in place. [Common helpers](#common-helpers) ·
[Bounded reads](#reading-a-file-with-a-byte-limit) ·
[Configured view](#reusing-a-working-directory-and-traversal-policy)

##### Specified in the v1 design

```go
func ReadFile(ctx context.Context, view FS, cwd Path, input string, opts Options) ([]byte, error)
func WriteFile(ctx context.Context, view FS, cwd Path, input string, data []byte, security CreateSecurity, opts Options) error
func ReadDir(ctx context.Context, view FS, cwd Path, input string, opts Options) ([]Entry, error)
```

##### Proposed additions

```go
func WriteFileExclusive(ctx context.Context, view FS, cwd Path, input string, data []byte, security CreateSecurity, opts Options) error
func AppendFile(ctx context.Context, view FS, cwd Path, input string, data []byte, security CreateSecurity, opts Options) error
func ReadFileLimit(ctx context.Context, view FS, cwd Path, input string, maxBytes int64, opts Options) ([]byte, error)
func NewView(view FS, cwd Path, opts Options) (View, error)
func (v View) Open(ctx context.Context, input string, open OpenOptions) (File, error)
func (v View) Lookup(ctx context.Context, input string) (Info, bool, error)
func (v View) ReadDir(ctx context.Context, input string) ([]Entry, error)
func (v View) ReadFile(ctx context.Context, input string) ([]byte, error)
func (v View) ReadFileLimit(ctx context.Context, input string, maxBytes int64) ([]byte, error)
func (v View) WriteFile(ctx context.Context, input string, data []byte, security CreateSecurity) error
func (v View) Sub(ctx context.Context, input string) (FS, error)
```

#### Capability fallbacks and bounded retries

These helpers distinguish an eligible refusal or collision from a terminal
error, then make another observation or attempt. Some also track partial
effects, compare observations or restore a borrowed cursor.
[Preferred atomic visibility](#writing-with-preferred-atomic-visibility) ·
[Best-effort rules](#best-effort-helpers) ·
[Coverage by feature](#fallback-coverage-by-feature)

##### Specified in the v1 design

```go
func WriteFilePreferAtomic(ctx context.Context, view FS, cwd Path, input string, data []byte, security CreateSecurity, opts Options) (atomic bool, err error)
func MkdirAll(ctx context.Context, view FS, cwd Path, input string, security CreateSecurity, opts Options) error
```

##### Proposed additions

```go
func MkdirAllSub(ctx context.Context, view FS, cwd Path, input string, security CreateSecurity, opts Options) (FS, error)
func ReadlinkIfSupported(ctx context.Context, view FS, path Path) (target LinkTarget, known bool, err error)
func RemoveIfExists(ctx context.Context, view FS, path Path) error
func SameFileIfKnown(ctx context.Context, a, b File) (same, known bool, err error)
func OpenPreferCoherent(ctx context.Context, view FS, path Path, open OpenOptions) (file File, coherent bool, err error)
func OpenReadPreferCoherent(ctx context.Context, view FS, cwd Path, input string, opts Options) (file File, coherent bool, err error)
func OpenWithCreationPolicies(ctx context.Context, view FS, path Path, open OpenOptions, alternatives []CreateSecurity) (file File, policyIndex int, err error)
func CreateTempFileIn(ctx context.Context, dir FS, prefix string, security *CreateSecurity) (Name, File, error)
func WriteFilePreferSync(ctx context.Context, view FS, cwd Path, input string, data []byte, security CreateSecurity, opts Options) (synced bool, err error)
func SizeWithPrivateCursor(ctx context.Context, file File) (int64, error)

type OptionalTime struct {
    Set   bool
    Value time.Time
}

type MetadataUpdate struct {
    Owner, Group OptionalPrincipal
    Mode         OptionalMode
    ModTime      OptionalTime
}
type MetadataFields uint8
const (
    MetadataOwnership MetadataFields = 1 << iota
    MetadataMode
    MetadataModTime
)
type MetadataResult struct { Applied, Unsupported MetadataFields }

func ApplyMetadataIfSupported(ctx context.Context, view FS, path Path, want MetadataUpdate) (MetadataResult, error)
func PollDir(ctx context.Context, view FS, path Path, previous []Entry) (current []Entry, changed []Name, err error)
func OpenRegularSingleWriter(ctx context.Context, view FS, path Path, open OpenOptions) (File, error)
func WriteFileExclusiveSingleWriter(ctx context.Context, view FS, path Path, data []byte, security CreateSecurity) error
func CopyFilePreferAtomic(ctx context.Context, src FS, srcPath Path, dst FS, dstPath Path, maxBytes int64, security CreateSecurity) (atomic bool, err error)
```

#### Tree traversal and multi-step I/O

These helpers manage recursive state, switch I/O strategies under specific
failure conditions, or coordinate several acquisitions and mutations.
[Recursive removal](#recursive-removal) · [Walk](#walking-a-tree) ·
[Portable writes](#copying-opening-and-overwriting-regular-files) ·
[Offsets and lengths](#offsets-file-lengths-and-identity) ·
[Single-writer operations](#operations-with-a-single-writer)

##### Specified in the v1 design

```go
func RemoveAll(ctx context.Context, view FS, cwd Path, input string, opts RemoveAllOptions) error
func Walk(ctx context.Context, view FS, root Path, visitor WalkVisitor, opts WalkOptions) error
```

##### Proposed additions

```go
type SeekableReadFile interface {
    io.Reader
    io.ReaderAt
    io.Seeker
    io.Closer
}

func OpenSeekableRead(ctx context.Context, view FS, path Path, maxBufferBytes int64) (file SeekableReadFile, buffered bool, err error)
func MeasureFile(ctx context.Context, view FS, path Path, maxScanBytes int64) (size int64, scanned bool, err error)
func ReadFileAt(ctx context.Context, view FS, path Path, p []byte, off int64) (int, error)
func WriteFileAt(ctx context.Context, view FS, path Path, p []byte, off int64) (int, error)
func AppendFileSingleWriter(ctx context.Context, view FS, path Path, data []byte, security CreateSecurity) error
func ReplaceIfContentsMatchSingleWriter(ctx context.Context, view FS, path Path, expected, data []byte) (matched bool, err error)
func WriteFilePortable(ctx context.Context, view FS, path Path, data []byte, security CreateSecurity) error
type ReplaySource interface {
    Open(ctx context.Context) (io.ReadCloser, error)
}

func WriteStreamPreferAtomic(ctx context.Context, view FS, path Path, source ReplaySource, security CreateSecurity) (atomic bool, err error)
func ResizeFileSingleWriter(ctx context.Context, view FS, path Path, size, maxRewriteBytes int64) (replaced bool, err error)
```

#### Copy and move coordination

Implement single-file copy with identity checks, destination acquisition and
both handle lifetimes. The proposed helpers add link-to-copy or rename policies.
The full move contract adds cross-mount copy and source removal, including
partial results. [Copy](#single-file-copy) ·
[Link alternatives](#names-links-and-temporary-files) ·
[Move](#moving-an-entry-across-mounts) ·
[Acceptance cases](#best-effort-helper-acceptance-cases)

##### Specified in the v1 design

```go
func Copy(ctx context.Context, src FS, srcPath Path, dst FS, dstPath Path, opts CopyOptions) error
```

##### Proposed additions

```go
type SymlinkOrCopyOptions struct {
    Resolution           Options
    Security             CreateSecurity
    RequireRegularTarget bool
}

func SymlinkOrCopyFile(ctx context.Context, view FS, link Path, target LinkTarget, opts SymlinkOrCopyOptions) (linked bool, err error)
func RemoveOrRenameAside(ctx context.Context, view FS, path, aside Path) (movedAside bool, err error)
func RenameNoReplaceSingleWriter(ctx context.Context, view FS, oldPath, newPath Path) error

type MoveOptions struct {
    Rename     RenameOptions
    CopyDelete *CreateSecurity // Opt in for a stable source and caller-controlled names.
}

type MoveMethod uint8
const (
    MoveNotStarted MoveMethod = iota
    MoveAtomicRename
    MoveRename
    MoveCopyDelete
)

type MoveResult struct {
    Method       MoveMethod // Last method attempted, including on error.
    CopyComplete bool       // Copy reached EOF and both owned handles closed successfully.
}

func Move(ctx context.Context, view FS, oldPath, newPath Path, opts MoveOptions) (MoveResult, error)
```

Backend constructors have their own contracts for acquiring a root, including
`native.OpenLocal` and `fsarchive.Open`. The
[constructor table](#acquiring-the-first-view) gives the ownership of each new
root. The [core interfaces](#core-interfaces) define the methods used by the
helpers. The release decision for `TempCreate`, `ConditionalWrite` and `Watch`
remains in [deferred operations](#deferred-operations).

### Recommended helper contracts

Use `Path.Child` from the values milestone when implementing navigation
helpers. Start with `OpenDir`, `Sub`, `Lookup` and `ReadFileLimit` to cover
common read and navigation workflows on a minimal backend. Add the three write
helpers for callers that need a specific collision, append or publication
policy. Build the configured `View` last from the tested functions. The
[index](#public-helper-index) gives the signatures.

#### Building and looking up names

**`Path.Child`** constructs the path of one entry returned by enumeration. For
example, `Root().Child(entry.Name)` produces a single leading slash. Append
exactly the bytes of a valid `Name`, including invalid UTF-8 or a literal
backslash. Return a zero `Path` and an error wrapping `ErrInvalidPath` for an
invalid receiver or a result too long for a Go string, or `ErrInvalidName`
for an invalid name on a valid receiver.
This is a lexical operation and needs no view or context.

**`OpenDir` and `Sub`** let a caller scan a directory in batches or explicitly
bind a new root using an expression such as `../assets`. Resolve an existing
directory under `opts`, with the same CWD and hop budget as `Resolve`. A final
link gives `ErrSymlink` by default. Following it requires a directory target. A
missing target gives `ErrNotExist` and a regular file gives `ErrNotDir`. Perform
the final no-follow `view.OpenDir` or `view.Sub` on the supplied view. A
replacement at that step is subject to the core acquisition checks. The caller
owns the returned cursor or child view on success. At `/` each call still
acquires an independent object.

**`Lookup`** answers “is there an entry here, and what kind is it?” For an
ordinary final name, use the observation that `Lstat` would return. A dangling
final link yields its own `Info` and `true`. A terminal dot component or
trailing slash requires directory resolution under the usual link policy.
A confirmed missing component in the operand gives `Info{}, false, nil`,
including a missing ancestor. For relative input, first resolve the
configured CWD as a directory. Failure at that
stage, including a missing CWD, is an error. Suppress only a lookup's own
`ErrNotExist / EffectNone` while resolving the operand. A denied parent, a
regular-file parent, a rejected link and a mixed error all return
`Info{}, false, err`. Use exclusive creation when the next action requires
vacancy. Another caller can fill a name immediately after a lookup.

#### Reading a file with a byte limit

**`ReadFileLimit`** serves callers that need all the bytes of a config or
manifest and know the largest input they accept. Apply `ReadFile`'s resolution
and open rules. A negative `maxBytes` gives `ErrInvalidOptions` before lookup.
Zero accepts an empty file. Read the actual stream through exact EOF for
success. Metadata may be stale or unavailable. Consume at most the allowed bytes
plus a one-byte probe, even if the file grows during the read. At the limit, a
final positive read with exact EOF can already establish completion. Otherwise
request at most one more byte. A zero-byte read with a nil error leaves the
result undecided. Check cancellation between reads, including repeated empty
reads. Use a remaining-byte counter so the probe works at `MaxInt64`. Allocate
incrementally in proportion to data read.

The first excess byte establishes the proposed package sentinel `ErrReadLimit`.
Report it as the code of a helper `OpError` with `EffectNone` when it is the
sole failure. The bounded capture, scan and rewrite helpers use the same code
when their documented byte budget is exceeded. A non-EOF stream error remains an
error even when it arrives with the last allowed bytes. If excess data and an
independent read or close failure are both observed, retain both causes under a
nil code. Always close a successfully opened file once. Every error returns a
nil slice.

#### Creating, appending and publishing contents

| Proposed helper | What the caller asks for | Implementation and observable outcome |
| --- | --- | --- |
| `WriteFileExclusive` | Write these bytes only if this exact name is vacant. | Resolve the parent as for exclusive `Open`. Open the literal slot with `Write + Create + Exclusive + RegularOnly` and the supplied security. An occupied file, directory or link gives `ErrExist` at the vacancy check. An empty input still claims the name. |
| `AppendFile` | Add bytes at the end of a regular file, creating it if missing. | Use `Write + Create + Append + RegularOnly` with the supplied security and the nonexclusive `Open(Create)` link policy. Each write appends at the backend. Seeking to the end would race another writer. Concurrent appenders can interleave across writes. Empty input can create an empty file. |
| `WriteAtomicAt` | Publish a complete stream from a decoder or request body at a path expression. | Validate a non-nil reader interface and all options first. Use the literal final-slot and root rules of `WriteFileAtomic` and dispatch `WriteAtomic` once when the slot is admissible. Pass the original reader, which the caller owns. The backend may consume a prefix before refusing. Propagate its result without fallback, buffering for replay, or a second submission. |

For `WriteFileExclusive` and `AppendFile`, validate security at entry, forward
it to the open and preserve the security of any existing append destination. The
literal-slot rule rejects terminal dot components for `WriteFileExclusive` and
`WriteAtomicAt`. At the root, an authorized exclusive create gives `ErrExist`,
while append and atomic write give `ErrIsDir`. Write the supplied bytes, treat a
short nil-error write as `io.ErrShortWrite`, then check close on every acquired
handle. Return independent write and close failures together. Other readers can
observe a new name before its contents are complete. After failure, an exclusive
creation can have reserved the name or an append can have applied a prefix.
Account for that progress under the existing effect rules. An uncertain write or
close ends the call without replay or removal. For strict publication, the
caller can inspect the [atomic write contract](#publishing-an-atomic-write) for
commit-time checks and source errors.

#### Reusing a working directory and traversal policy

**`NewView`** gives repeated calls a short form. It stores a borrowed `FS`, a
canonical CWD and a copy of `Options`. Construction checks the arguments without
filesystem I/O. A nil `FS` interface or invalid resolution options gives
`ErrInvalidOptions`, and a zero CWD gives `ErrInvalidPath`. The zero `View` is
unusable and its methods return `ErrInvalidOptions` with the usual zero result.
The configured value has no `Close` method and stores no context. Each method
passes the caller's context and its stored arguments to the corresponding
package function exactly once, preserving results, errors, ownership and
cancellation semantics.

```go
func readManifest(ctx context.Context, files gofs.FS) ([]byte, error) {
    project, err := gofs.NewView(files, gofs.MustPath("/project"), gofs.Options{})
    if err != nil {
        return nil, err
    }
    return project.ReadFileLimit(ctx, "manifest.json", 1 << 20)
}
```

A relative call resolves the CWD afresh on the borrowed view. If another actor
replaces `/project`, the next call can see the replacement. To keep working in
the originally selected directory, explicitly request `project.Sub(ctx, ".")`
and close the returned `FS` when finished. Absolute input starts at the borrowed
view's root. Closing the borrowed `FS` makes subsequent valid filesystem calls
through the configured value return `ErrClosed`.

### Best-effort helpers

The [coverage table](#fallback-coverage-by-feature) covers core refusals,
extensions, selectable open guarantees and substitutes for deferred
operations. Use a best-effort helper when the caller can use either
successful outcome. Each helper specifies which guarantee it may relax. A
fallback still enforces the view’s rights, confinement, final-link policy,
creation security and collision rules. The
[public helper index](#public-helper-index) includes the proposed signatures.

| Caller needs to… | First choice | Permitted fallback | What success tells the caller |
| --- | --- | --- | --- |
| Move an entry, including a regular file between mounts | `Move` tries `RenameAtomic`. | Ordinary `Rename`, then an explicitly enabled copy and source removal under the conditions below. | `MoveResult.Method` identifies the operation that completed. |
| Publish a byte slice even on a backend that lacks atomic writes | `WriteFilePreferAtomic` tries `WriteAtomic`. | Write the original bytes from the beginning to the literal slot. | `atomic` records whether atomic publication was confirmed. |
| Write a file and flush its contents when the backend supports a barrier | `WriteFilePreferSync` writes once and calls `Sync` on that writable handle. | Finish the ordinary write by closing the same handle. | `synced` records whether the file barrier succeeded. |
| Read a regular file, preferring visibility of concurrent coherent writes | `OpenReadPreferCoherent` requests a coherent read handle. | Open for ordinary regular-file reads. | `coherent` identifies the guarantee granted to the returned handle. |

Classify the exact primitive result with `gofs.Classify`. After an attempted
primitive, a weaker attempt requires a live context and that primitive's own
`ErrNotSupported / EffectNone`, except for the explicit rename routing case. A
helper can select a different I/O algorithm before transfer when the
corresponding Go interface is absent. A confirmed `ErrCrossDevice / EffectNone`
from a rename has the specific transition described below. Permission denial,
collision, cancellation, path errors, mixed failures and uncertain outcomes end
the sequence. A sentinel found only in a cause cannot authorize a fallback.
Close acquired handles on every required exit and account for earlier changes in
the helper’s effect. No helper replays a mutation whose outcome is uncertain.

#### Moving an entry across mounts

`Move` takes two canonical, literal paths in one view. A composite view can
place them on different backends. Both rename attempts pass the same operands
and `RenameOptions` through that view. They retain the existing rename semantics
for directories, links, same-object aliases, protected mounts and the root. The
zero value tries both rename methods where applicable and requires a vacant
destination. Callers can set `Rename.Replace` to request replacement on the
rename paths.

| Result of the current step | Next action |
| --- | --- |
| `RenameAtomic` succeeds | Return `MoveAtomicRename`. The destination changed atomically and the move completed, subject to the existing no-op rules. |
| `RenameAtomic` returns `ErrNotSupported / EffectNone` | Try `Rename` once. Success returns `MoveRename` with ordinary rename visibility. |
| Either rename returns `ErrCrossDevice / EffectNone` | Go directly to the copy option. Both rename methods have the same mount boundary. |
| Ordinary `Rename` returns `ErrNotSupported / EffectNone` | Use the copy option if enabled. When it is disabled, return the refusal from the last attempted rename. The same rule applies after a cross-device refusal. |
| Any other rename error | Return the error with the attempted method. No copy or delete begins. |

**When to enable copying.** A non-nil `CopyDelete` opts into a regular-file copy
to a vacant literal name. Its value supplies the destination creation policy.
The helper borrows this optional pointer for a read, copies the policy at entry
and uses the copy for validation and dispatch. `&CreateSecurity{}` expressly
accepts the destination backend’s defaults. Pass `OwnerOnly` when the new file
must be private from creation. Renames carry the original object and its
metadata. A copy creates a new object with the chosen security and transfers the
bytes read. Hard links elsewhere still point to the old object. Ownership, ACLs,
modes and timestamps can differ. A reader can see a partial destination and both
names can coexist. None of the move methods promises crash durability.

Use the copy option when the caller controls both names, their parent routes and
writes to the source contents, including through other handles, for the duration
of the move. A queue with a single worker, immutable inputs, and an exclusively
managed output directory is one example. A coordination mechanism also suffices
if every actor that can change those bindings or bytes honors it. On a shared
writable tree, `Remove(oldPath)` could delete a new arrival and a successful
destination copy could already have been replaced. Comparing file IDs or
rechecking the names immediately before deletion leaves that race open. Keep
`CopyDelete` nil when these conditions cannot be established. The current
primitives can still provide either rename method in that setting.

Validate both paths, the copy security and the options before dispatch.
Validation failure leaves `Method` at `MoveNotStarted`. Callers can combine
`Rename.Replace` with `CopyDelete`. Both rename methods honor replacement.
The copy branch always requires a vacant destination, even with replacement
enabled for rename. If occupied, return `ErrExist` and keep the source.
In-place overwrite could change other hard links to the destination.

1. On entering the copy branch, set `Method` to `MoveCopyDelete`. Run `Copy`
   through the original view with `NoClobber: true`,
   `SourceLink: RejectSourceLink`, default no-follow resolution and the supplied
   security. Exclusive destination creation enforces vacancy even for a dangling
   link or a same-file alias. Source links give `ErrSymlink`, directories give
   `ErrIsDir`, and special sources give `ErrNotSupported` where kind is
   established. A failure ends the move. The destination can already contain a
   prefix. Keep the source and report any close failures.
2. Only after exact EOF, successful writes and successful closes on both
   handles, set `CopyComplete` to true. Check cancellation, then call `Remove`
   once on the original source path. Return success only after confirmed
   removal. Leave the copied destination in place on every removal error. Report
   both paths and the failing stage in the enclosing `OpError`.

| Failure in the copy branch | What the caller knows |
| --- | --- |
| Copy fails or either close fails | `CopyComplete` is false. No source removal was submitted. Report the copy’s effect on the destination, translated to the whole move. A confirmed destination change with removal pending is partial. An unresolved destination change is unknown. |
| Copy succeeds, then the context expires before removal or removal definitively refuses | `CopyComplete` is true and the move has `EffectPartial`. The destination copy completed. This call left the source in place. |
| The removal request may have committed and its reply is lost | `CopyComplete` stays true and the move has `EffectUnknown`. Reconcile the source binding before attempting any cleanup. |
| Source removal is confirmed applied and a later error is reported | Preserve the error and report `EffectApplied` for the move. |

For a worker that owns the input and output slots, the opt-in reads as follows.
Here `files` is a composite view and the destination backend must honor
owner-only creation if the copy path is taken.

```go
result, err := gofs.Move(ctx, files,
    gofs.MustPath("/inbox/report.csv"), gofs.MustPath("/archive/report.csv"),
    gofs.MoveOptions{CopyDelete: &gofs.CreateSecurity{Access: gofs.OwnerOnly}})
```

On error, `result.CopyComplete` distinguishes a finished copy from an incomplete
or uncertain transfer. Use `Classify(err)` to distinguish a definite refusal
from an unknown deletion outcome. Retrying the entire move after either result
could collide with the copy or act on a reused source name.

#### Writing with a preferred file barrier

`WriteFilePreferSync` uses the resolution, creation settings and ordinary
in-place open of `WriteFile`. Write the bytes once. After all writes succeed,
call `gofs.Sync(ctx, f)` on that same open file, then close it exactly once,
including on error. A write failure goes straight to close. On the sync call’s
own `ErrNotSupported / EffectNone` and a live context, a successful close yields
`false, nil`. Success at both sync and close yields `true, nil`. Checking for
support by writing the file a second time could truncate a newer version.

A sync I/O failure or cancellation returns an error even if close succeeds.
Preserve simultaneous sync or write and close failures. If sync succeeded and
close failed, return `true` with the close error. The flag records only the
completed barrier. Report the whole write’s effect from the available evidence.
An unknown close-time commit stays unknown. A successful file barrier covers the
handle’s prior writes under the
[durability contract](#syncing-file-contents-and-directory-entries). Persisting
a new directory entry requires its own directory barrier. Readers can observe
in-place updates under either result.

#### Opening with preferred coherence

`OpenReadPreferCoherent` resolves the existing operand once under the caller’s
traversal policy. Through the original view, open the resulting canonical path
with `Read + RegularOnly + Coherent`. On success return the file and `true`.
Only an effect-free unsupported refusal from that open permits one further open
with `Read + RegularOnly` on the same canonical path. On success return the file
and `false`. The second open performs fresh no-follow selection and can select a
replacement regular file. Failure at resolution or a terminal open failure
returns `nil, false, err`. The caller owns the one successful handle.

Coherence covers writes made through other coherent handles to the same object,
subject to intervening changes. An ordinary handle can retain older bytes under
its backend’s visibility rules. This helper suits a preview that can tolerate
stale contents. A reader whose correctness requires live updates requests
`Coherent` directly. [Cross-handle visibility](#cross-handle-visibility)

### Fallback coverage by feature

Start with the caller's minimum acceptable result. For example, a decoder can
use captured bytes when its file lacks random reads. A database writer that
requires exclusion must acquire a real lock. The public alternatives below
specify the difference and what the caller can observe. All new names are
proposals in the [helper index](#public-helper-index).

| Feature that can be unavailable | Public helper or caller choice | Minimum successful outcome |
| --- | --- | --- |
| `Mkdir` | `MkdirAll` when the goal is to ensure a directory exists. | An existing directory suffices. Creating any missing component still requires directory creation. A subsequent refusal can leave an earlier component in place. |
| `Remove` | `RemoveIfExists` for single-entry absence, `RemoveAll` for explicit tree removal, or `RemoveOrRenameAside` if retention elsewhere is acceptable. | The last helper can vacate a name while retaining the entry at a caller-specified name. Permanent deletion requires removal authority. |
| `RenameAtomic`, `Rename`, `RenameOptions.Replace` and no-replace | `Move` tries atomic then ordinary rename, with opt-in copy/delete. `RenameNoReplaceSingleWriter` can use replacement-capable rename at a proven vacant slot under external coordination. | `MoveResult` identifies the method and a completed copy. Occupied destinations keep the documented collision policy. |
| `Readlink` and link following | `ReadlinkIfSupported` for an inspector. `Lstat` or default `Walk` can describe a link as a leaf. | Link kind can be known while target bytes remain unknown. Resolving through that link still requires its actual text. |
| `CreateSymlink` | `SymlinkOrCopyFile` with optional `RequireRegularTarget`. | A vacant slot contains a link or a regular-file copy. The default permits dangling links. The optional check observes a regular target before creation. |
| `WriteAtomic` | `WriteFilePreferAtomic` for bytes, `WriteStreamPreferAtomic` for a repeatable stream, `CopyFilePreferAtomic` for bounded regular-file contents. | Each returns `atomic` for confirmed atomic publication. Ordinary fallback can expose partial contents and affect aliases. |
| `Chown`, `Chmod`, `SetModTime` | `ApplyMetadataIfSupported` for fields the caller treats as optional. | The result identifies applied and unsupported fields separately. A required access policy still uses strict operations. |
| `Seek`, `ReadAt` | `OpenSeekableRead` for a decoder making repeated requests, `ReadFileAt` for a single range. | Either random access to an open object or a bounded local capture. One range can instead stream past a prefix. |
| `WriteAt` | `WriteFileAt` positions a privately opened cursor. | A sequential-only fallback for a positive offset also needs read permission and returns `ErrNotSupported / EffectNone` if the offset is beyond EOF. |
| `Size`, unknown `Info.Size` | `MeasureFile` tries handle size, seek to end, then a bounded count. `SizeWithPrivateCursor` stays on an already-open object. | The caller learns whether the result counted bytes over time. Other unknown metadata stays unknown. |
| `Identity`, incomparable identity domains | `SameFileIfKnown` for comparisons. `Copy` to a vacant name needs no comparison. `CopyFilePreferAtomic` can publish captured contents when alias semantics are acceptable. | Unknown identity is explicit. Strict overwrite copy still requires proof of distinct live objects. |
| Handle `Truncate`, open-time `Truncate` | `WriteFilePortable` can select either mechanism for an ordinary overwrite. `ResizeFileSingleWriter` also offers a bounded rewrite for an arbitrary length. | Ordinary overwrite preserves the selected object. The resize helper reports if it published a replacement object. |
| `Sync` | `SyncIfSupported` for a borrowed handle, `WriteFilePreferSync` for a whole-file write. | An unconfirmed file barrier is visible in the return value. |
| `CheckDirSync`, `SyncDir` | `DirSyncSupported` for planning and `SyncDirIfSupported` for the actual barrier on the pre-bound directory. | A skipped or refused directory barrier leaves namespace durability unconfirmed. |
| `TryLockExclusive` | `TryLockIfSupported` lets the caller select a read-only or independently coordinated workload. | Only `locked == true` grants exclusion. Actual contention remains an error. |
| `Coherent` on readable or writable opens | `OpenPreferCoherent` for any valid open mode, or `OpenReadPreferCoherent` for a read-only expression. | An explicit `Coherent: true` requires coherence. Otherwise the returned flag identifies the guarantee obtained. All other requested open guarantees still apply. |
| `Append` | `AppendFile` for enforced append. `AppendFileSingleWriter` can position at EOF under external coordination. | With a sole writer, data starts at the previous end. Concurrent appenders require the backend append primitive. |
| `Create`, `Exclusive`, `Read` and `Write` access | `WriteFilePortable` can overwrite an existing writable file even if the combined create/truncate mode is unsupported. `WriteFileExclusiveSingleWriter` can reserve a vacant name in a serialized namespace. | Creating a missing file still needs a supported creation operation. An open requiring both directions needs the requested rights on one object. |
| `RegularOnly` | `OpenRegularSingleWriter` can check kind and open an entry whose binding the caller independently stabilizes. | Admission on an uncontrolled, changeable name requires the backend to check the selected object. |
| `OpenOptions.Security` and `CreateSecurity` (`Access`, `OwnerOnly`, `Perm`, `Owner`, `Group`) | `OpenWithCreationPolicies` tries only complete policies the caller explicitly accepts for first exposure. | The backend enforces the chosen policy at creation. Later chmod/chown cannot repair an earlier exposure. |
| Stable `Sub`, deeper path confinement and fixed mount routing | `NewView` supplies a working directory for fresh name lookups. Explicit `Sub` can select the parent for supported direct-child work. | A configured CWD is a convenience on the original authority. Stable root binding still needs backend support. A concurrent move can carry a nested operation outside the view or hide a configured route. |
| Directory enumeration, optional `Info` fields, `io.WriterTo` and `io.ReaderFrom` | `ReadDir` collects a cursor, `Walk` can report omissions under its documented policy, and `Copy` can use the normal read/write loop. | Child discovery needs an actual listing. Keep the per-field known bits. Select the transfer algorithm before consuming input. |
| Deferred `TempCreate`, `ConditionalWrite`, `Watch` | `CreateTempFileIn` reserves a name in an explicitly bound directory. `ReplaceIfContentsMatchSingleWriter` compares under external serialization. `PollDir` compares successive observations. | These narrower workflows are possible today. General version-guarded publication, crash cleanup and a lossless event stream have separate contracts. |

These choices apply on the receiving view, including through restricted views
and mounts. Adapter-specific refusal of a format, root binding, path
representation or remote operation stays with that adapter. A helper cannot
regain access by changing mount, unwrapping the view, converting a name lossily,
or using a host path. Deferred shared and byte-range locks, upgrades and shared
memory require their own coordination contracts.

#### Rules shared by portable alternatives

Use the [best-effort decision rules](#best-effort-helpers) at the exact
attempted step. An omitted optional Go I/O interface permits selecting a
different algorithm before attempting I/O. A returned refusal permits fallback
only where the individual contract allows it. In particular, `EffectNone`
describes the public filesystem target. It says nothing about stream position,
input consumed or bytes already delivered. A nonzero payload transfer count or a
close failure ends a retry sequence. A source deliberately obtained from
`ReplaySource.Open` follows the separate stream-publication contract. A received
EOF follows the count and EOF rules for that interface. All context-taking loops
check cancellation between chunks. Release backend locks before calling an
external source method.

Unless a signature says otherwise, these path helpers use canonical paths with
no-follow parents and literal final slots. A byte reader or writer that requires
a regular file sets `RegularOnly` at open. Validate paths, nonnegative offsets
and limits, security, and required interface arguments before acquiring
resources or making changes. A zero budget permits zero buffered or scanned
bytes, plus a one-byte probe where needed to distinguish EOF. Negative budgets
give `ErrInvalidOptions`. Report `ErrReadLimit`, defined with
[bounded reads](#reading-a-file-with-a-byte-limit), for exceeding a finite
capture or scan limit. It is a helper-specific code. Implement counters without
overflowing at the largest integer. Check addressable buffer sizes before
allocation. Reject nil view or file interfaces with `ErrInvalidOptions`.
Handle-only helpers borrow their arguments. Helpers own every file they open
until a successful explicit handoff. Retain independent close errors and account
for every change made by the whole call.

#### Names, links and temporary files

- **`RemoveIfExists`** calls single-entry `Remove`. Accept its own confirmed
  `ErrNotExist / EffectNone` for the operand or a required parent. On an
  eligible unsupported refusal, a fresh literal `Lstat` may establish that the
  operand or a required parent is already absent. Return success on that
  confirmed absence, propagate a failed observation, and return the original
  refusal for a present entry. Propagate root protection, `ErrNotEmpty`, a
  denied lookup or a mixed failure. No recursive descent occurs.
- **`RemoveOrRenameAside`** accepts a non-root source and a distinct non-root
  spare path in the same view. Try ordinary removal first. On its own
  unsupported refusal, use `Move` with zero options to rename to the spare path.
  Copy/delete is disabled. Return `movedAside=true` on confirmed rename,
  including a rename that reports `EffectApplied` with a cleanup error.
  Return false after ordinary removal or whenever the rename is unconfirmed.
  Check the error and effect before acting on either path. The spare may retain
  an entire directory. A reported `ErrNotEmpty`, an occupied spare, a protected
  mount or an uncertain remove is terminal. The caller owns any later disposal.
- **`ReadlinkIfSupported`** returns the exact link text and `known=true` on
  success. On an eligible unsupported refusal, inspect the literal entry with
  `Lstat`. A symlink yields unknown text, another kind gives `ErrNotSymlink`,
  and a failed lookup propagates. The second observation may see a replacement.
- **`SymlinkOrCopyFile`** validates `SymlinkOrCopyOptions` at entry.
  By default call `CreateSymlink` without looking up the target. Pass the
  original bytes and `SymlinkOptions{Security: opts.Security}`. Success
  returns `true, nil` even for a dangling link. If link creation reports
  `EffectApplied` with a cleanup error, return `true` with that error.
  Return false whenever link creation is unconfirmed, including an unknown
  outcome, and when the copy branch runs. With `RequireRegularTarget`,
  first resolve and check the target as described below. A failed check
  stops before either creation attempt.

  Interpret the stored target relative to the proposed link's parent or,
  for an allowed absolute target, the original view root. Apply the
  [stored-link grammar](#resolution-order) and `opts.Resolution`. Only
  actual links encountered during resolution require explicit following
  and spend hops. Require a regular file. A missing target gives
  `ErrNotExist`, a directory gives `ErrIsDir` and a special file gives
  `ErrNotSupported`. Propagate traversal and policy failures. Check as
  close to creation as possible. A concurrent rename or removal can
  still redirect the link or leave it dangling. Callers needing a stable
  target must coordinate changes to the target and its parent routes.

  Only `CreateSymlink`'s own `ErrNotSupported / EffectNone` with a live
  context permits copying. Resolve and check the target now if the option
  was clear. Otherwise use the canonical path from the check. Invoke
  `Copy` with fresh no-follow source selection, a literal destination,
  `NoClobber` and `opts.Security`. This can select a replacement regular
  file. A missing source fails without creating a copy. Successful copying
  returns `false, nil` and captures the bytes read. Later changes to the
  source leave the copy unchanged. On failure check the error and effect
  before interpreting the destination. A copy can be partial.
- **`CreateTempFileIn`** takes a caller-bound directory and returns one
  direct-child `Name` plus its independently owned, open file. Validate the
  prefix as bytes of a single name fragment, allowing empty and rejecting slash
  or NUL. Append the hexadecimal spelling of 16 fresh bytes from `crypto/rand`
  per attempt. With nil security use `CreateSecurity{Access: OwnerOnly}`.
  To explicitly request backend defaults pass `&CreateSecurity{}`. Copy a
  supplied policy at entry and validate it before generating a name. Apply
  the selected policy at insertion on every attempt with
  `Write + Read + Create + Exclusive + RegularOnly`. Propagate refusal of
  owner-only creation without weakening it. Make at most 32 attempts and
  choose another name only on that exclusive open’s confirmed collision and a
  live context. Propagate random-source failure, the final collision or any
  other error. Mount routing stays relative to the supplied root.

On success `CreateTempFileIn` transfers the name and file to the caller.
On error the file is always nil. Return the name according to the final
attempt, using the effect of the exclusive open at that slot.

| Failure | Returned name |
| --- | --- |
| Before submitting a create, including validation, cancellation or random-source failure | Zero `Name`, even after earlier confirmed collisions. |
| The create had `EffectNone`, including a final collision | Zero `Name`. No slot was claimed by the helper. |
| The create had `EffectApplied`, `EffectPartial` or `EffectUnknown` | The attempted direct-child `Name`. Preserve its virtual path, the effect and the failure cause in the diagnostic. Stop without retry or automatic cleanup. |

The name identifies a slot for reconciliation. Another actor may have
reused it, and an uncertain create may never have claimed it. Close any
successfully acquired file once. Remove a name only when ownership of the
current binding is established, including after a successful create.

#### Copying, opening and overwriting regular files

**`OpenPreferCoherent`** validates the supplied open flags. First open with
`Coherent` and `RegularOnly` set. Success returns the file and `true`.
If the caller supplied `Coherent: true`, that guarantee is mandatory.
Propagate any failure from this single attempt, including `ErrNotSupported`.

With the caller's `Coherent` flag clear, only that open's own
`ErrNotSupported / EffectNone` and a live context permit one more attempt.
Clear only `Coherent`. Keep `RegularOnly`, access directions, creation,
collision, append, truncation and security settings. Select the canonical
path afresh. Ordinary success returns the file and `false`. Any possible
creation or truncation prevents retry. On failure return `nil, false, err`.
`OpenReadPreferCoherent` uses this preference after resolving its read
operand.

**`OpenWithCreationPolicies`** requires `Create`. The primary policy is
`open.Security` (index zero), followed by each caller-supplied alternative in
order. Validate every policy and the fixed open flags before lookup. Each listed
policy must be acceptable in its entirety for first exposure. The helper never
constructs alternatives, appends backend defaults, edits principals or applies
permissions after open. A caller requiring `OwnerOnly` supplies it in every
policy. Try a subsequent policy only on the preceding open’s own effect-free
unsupported refusal. Pass the original view, literal path and identical access,
collision and visibility flags each time. Return the index used, or nil file and
index −1 on failure. Opening an existing file with `Create` can succeed without
creating anything. The index describes the policy submitted. Existing ownership
follows the normal open contract.

**`WriteFilePortable`** promises ordinary in-place overwrite of an existing
regular file, or creation of a missing file. First try the usual
`Write + Create + Truncate + RegularOnly` open. On a confirmed capability
refusal, try an existing-only `Write + RegularOnly` open and call handle
`Truncate(0)` before writing at the initial offset. If that existing-only open
or handle truncation definitively refuses, close any opened handle cleanly and
try an existing-only open with the truncation flag. Only confirmed absence of
the leaf under an established parent permits an exclusive creating open. Use the
supplied security there. A collision on that exclusive open ends this bounded
sequence with `ErrExist`. Each fallback open is a fresh selection in the
original view. Write the payload only after a successful truncation or new
creation. Never turn a refused truncate into a prefix overwrite that leaves an
old tail.

**`WriteStreamPreferAtomic`** borrows a `ReplaySource`. Each successful
`source.Open(ctx)` returns a fresh, independently closable stream at offset zero
over the same immutable bytes, even after a previous stream has advanced or
closed. A failed open returns a genuine nil stream and an error. The source
retains its own lifetime. The helper calls its method at most twice, serially
and outside backend locks. A nil or typed-nil source gives `ErrInvalidOptions`
before I/O. Validate the literal destination as for `WriteFileAtomic`. The
helper owns each stream the source successfully returns. Try `WriteAtomic` with
the first stream, then close it. On a confirmed unsupported publication and
clean source close, obtain a fresh stream *before* any destructive ordinary
open. Use the ordinary acquisition procedure of `WriteFilePortable` on the
literal regular destination. Stream the payload once, then check destination and
source close. A source-open, read or cleanup error has its own origin and never
licenses fallback. A non-repeatable reader can use strict `WriteAtomicAt` or can
be captured within an explicit application budget. On error, report partial
ordinary writes or an uncertain commit. The boolean records confirmed atomic
publication even if later source cleanup fails.

**`CopyFilePreferAtomic`** is for callers publishing the contents of a bounded
regular file. Open the source once with `Read + RegularOnly`, gather at most
`maxBytes` with the `ReadFileLimit` rules, and confirm source close before
touching the destination. Publish the captured bytes with
`WriteFilePreferAtomic` at the canonical literal destination. Return its
publication flag and error. A source failure returns `false, err` before
any publication attempt. Capturing before
truncation handles aliases and incomparable identity domains. The call can
republish bytes to the same object or sever a hard-link relationship through
replacement. Use strict `Copy` where the application needs `ErrSameFile`,
no-clobber, preservation of links, or in-place destination identity. For a large
immutable source that can be reopened, a replay source avoids whole-file
buffering.

#### Offsets, file lengths and identity

**`OpenSeekableRead`** opens a regular file for reading. If that open handle
exposes both `io.ReaderAt` and `io.Seeker`, transfer a read-only wrapper over it
at offset zero. Otherwise capture its bytes from the start through exact EOF
within `maxBufferBytes`, then check its close. Return a private seekable reader
at offset zero with `buffered=true`. Capture can observe concurrent changes
during the read. The returned buffer is fixed afterwards. Both variants
implement independent positioned reads and enforce closure. The native handle
can still report an operational error at invocation. Do not switch a live caller
to a different byte sequence mid-read.

**`ReadFileAt` and `WriteFileAt`** serve one range of an existing regular file.
For a nonempty range, a `WriteFileAt` fallback on a sequential-only backend
needs read permission to reach a positive offset. If clean EOF comes before
the requested offset, the fallback returns `ErrNotSupported / EffectNone`.

Open a private handle with the relevant direction, without create, append or
truncate. First use positioned I/O. If absent, or on its own zero-count
unsupported refusal, try `Seek(off, io.SeekStart)` and use sequential I/O.
Require a successful seek to return exactly `off`. If it returns a different
position, close the handle and report a positioning error with nil code
and `EffectNone`. Retain any close failure. Transfer no payload and end
the call. A zero offset can use the fresh cursor directly. A seek refusal
may disturb the cursor. Before a sequential fallback that needs a known
offset, close cleanly and reopen at zero unless the implementation can
establish the original cursor is still at zero. A new open can select a
replacement. Never reopen after any payload bytes were transferred.

For a sequential read, discard exactly `off` bytes with a bounded scratch
buffer, then fill `p` across short successful reads. For a sequential write at a
positive offset, acquire a private **read/write** regular handle and consume the
prefix on that same handle. Stop on access denial. Return only bytes transferred
into or out of `p`. For an empty `p`, validate the request and acquire and close
the appropriate handle without scanning or changing contents.

| Result while consuming the prefix for a nonempty range | `ReadFileAt` | `WriteFileAt` |
| --- | --- | --- |
| Clean EOF before `off` | Return zero payload bytes and exact `io.EOF` after a clean close. | Return `ErrNotSupported / EffectNone`. The sequential cursor cannot place the write beyond EOF. |
| Last prefix bytes arrive with exact EOF at `off` | Return zero payload bytes and exact `io.EOF` after a clean close. | The cursor is at the requested offset. Write the payload there. |
| Any non-EOF read error, even with the last needed prefix byte | Return zero payload bytes and the failure. | Return zero payload bytes and the failure. Issue no write. |

Preserve a non-EOF error received with payload bytes even if they fill `p`. A
short range ending at clean EOF returns its payload count and `io.EOF`. A
successful full read may return nil or exact EOF at the boundary. A partial
native transfer ends the operation. A short write carries an error. A close-only
failure carries a nil portable code and keeps the payload count. If a short
range reaches clean EOF and close then fails, preserve the count and report the
close failure so the result cannot be mistaken for orderly EOF. Include any
other independent close failure. A helper using `io.ReadFull` or `io.CopyN`
directly for the prefix could lose a read error delivered with its last byte.
[Go counted reads and copies](https://go.dev/src/io/io.go)

**`MeasureFile`** opens a regular file for reading and asks `Size` on
that handle. On a confirmed unsupported refusal, try `Seek(0, io.SeekEnd)`
on the same handle if available. If seeking is absent or definitively
unsupported, count bytes through EOF under `maxScanBytes`. Keep the
original handle for the scan whenever possible.

With no seeker or a known unchanged cursor, scan directly from offset
zero. If a refused end seek leaves the cursor uncertain, try
`Seek(0, io.SeekStart)` on the same handle. Require a successful reset
to return zero. Only an effect-free unsupported reset with a live context
permits one fresh open, after a clean close and before consuming any
bytes. Open the original canonical path with `Read + RegularOnly` and
scan directly. A rename can cause this scan to measure a replacement.
Propagate other failures, including an incorrect reset offset, without
reopening. Never combine bytes from different handles.

Return `scanned=true` on success only for a count. Native size reports
an observation of the live object. A count measures the sequence delivered
during a scan. Check close in every case and return a zero result on error.
Use `SizeWithPrivateCursor` when the measurement must stay on one object.

**`SizeWithPrivateCursor`** stays on the borrowed handle even after rename.
Never reopen by path. The caller grants exclusive use of its cursor and
retains ownership of the handle. Try `Size` first. On a confirmed refusal, use a
seeker on the same handle to save the current position with
`Seek(0, io.SeekCurrent)`, seek to end and restore the saved position
before returning. Backends should preserve the cursor on failed seeks
whenever possible. If the initial save fails, stop immediately and report
that failure. The position may already be uncertain, even on an unsupported
refusal with `EffectNone`. There is no saved offset to restore. Callers
requiring an undisturbed cursor should use `Size` directly. Once the
position is saved, attempt restoration even on cancellation or a failed
end seek. A restore error,
including a wrong returned offset, makes the call fail and the cursor position
uncertain. Join it with any measurement error. No seeker leaves the original
refusal in force. A path lookup or a destructive scan of a borrowed stream could
measure a different object or consume the caller's input.

**`SameFileIfKnown`** probes `Identity` on the two simultaneously live handles.
Compare object IDs only within a common domain. Return `known=false` when either
operation is definitively unsupported or the domains differ. A terminal error
from either probe propagates, including when the other result was unsupported.
Equal bytes, paths, sizes, timestamps and object strings from different domains
cannot establish identity. A nil handle interface gives `ErrInvalidOptions`.

#### Advisory metadata, durability and locking

**`ApplyMetadataIfSupported`** validates every requested field before a
mutation. Fields with `Set == false` are omitted, a present zero mode is
explicit, and an empty request gives `ErrInvalidOptions`. Call `Chown` once with
the requested owner/group pair, then `Chmod`, then `SetModTime`. Each addresses
the literal entry. Record a successful step in `Applied` and an eligible refusal
in `Unsupported`. At a terminal error, include the current field in `Applied`
only if the entire requested change for that field is confirmed, including an
`EffectApplied` result followed by a cleanup failure. A partially applied
ownership pair or an uncertain field appears in neither mask. Return the error
and masks immediately. Earlier confirmed fields remain in the result. The error
records its stage and accounts for earlier mutations. A later path operation can
select a replacement, so apply several fields this way only when independent
observations are acceptable or the caller stabilizes the name. This helper is
for advisory metadata such as an import’s modification time. Required access
restrictions belong on creation or on a strict, checked update.

**`SyncIfSupported`, `DirSyncSupported`, `SyncDirIfSupported` and
`TryLockIfSupported`** each call their corresponding dispatcher once. Success
gives `true, nil`. The individual operation’s own unsupported refusal on a live
context gives `false, nil`. A denied, canceled, mixed or indeterminate operation
returns an error. The file arguments are borrowed. An absent file extension
returns an unsupported result without probing the handle. A false result
therefore supplies no evidence that the file is still open.
Directory preflight uses `CheckDirSync` and confirms only support
observed at that instant. For a barrier use the original bound directory
acquired before the covered changes. Ordinary close, upload acknowledgement and
a barrier on a newly opened parent cannot stand in for it.

With `TryLockIfSupported`, `ErrLocked` remains contention, including reentry on
the same handle. A successful acquisition lives until the caller closes its
handle. After an unknown acquisition, do no protected work and close once. A
false result lets an application omit the protected task or use coordination
already honored by **every** participant. A process-local mutex or a stale-prone
lockfile could otherwise create two owners.

#### Operations with a single writer

The `SingleWriter` suffix is a caller precondition. The caller must already
serialize every actor that can change the relevant names, parent routes and file
contents, including via aliases and other views, from the first observation
through the last close. A private work directory under exclusive application
control is one way to do this. These functions never acquire that authority
merely by checking a pathname. All operations still go through the supplied
view. A partial or ambiguous mutation ends the call.

| Helper | Preferred operation | Allowed procedure after a capability refusal |
| --- | --- | --- |
| `OpenRegularSingleWriter` | Request the supplied valid flags with `RegularOnly` set. | On refusal, inspect the literal name under the guard. A regular file can be opened with the admission flag cleared. A vacant slot permits the requested regular-file creation. Preserve `Exclusive`, `Coherent`, security, access directions and no-follow lookup. Apply occupied-slot precedence and the core kind errors. If any actor can rebind the entry, use the strict open. |
| `AppendFileSingleWriter` | Native regular-file append with the normal create settings. | Open the existing regular file without truncation. Position a private writable cursor at EOF with `Seek`, or use a private read/write cursor and drain it to exact EOF. Then write the payload once. An established vacant leaf can be created under the stated serialization and security. An open that already created a file contributes to the effect if positioning later fails. |
| `WriteFileExclusiveSingleWriter` | Exclusive creation of a regular file at the literal slot. | Establish the parent, then check the literal name with `Lstat`. Every occupied entry, including a dangling link, gives `ErrExist`. Only confirmed leaf absence permits ordinary `Write + Create + RegularOnly` with the same security while the guard holds. |
| `RenameNoReplaceSingleWriter` | `Move` with no replace and copying disabled. | On its own unsupported refusal, apply the identical-path rule below. For different paths establish both parents and confirm the literal destination is vacant. While both slots remain guarded invoke `Move` with `Replace: true` and copying disabled. Cross-device, collision and permission errors stay terminal. An occupied alias remains a collision. |
| `ResizeFileSingleWriter` | Open the existing regular file for writing and call handle `Truncate(size)`. | For zero length, try an existing-only truncating open. For growth, prefer extending the same handle with explicit zeros. Shrink or unavailable in-place resize can use the bounded rewrite below. |
| `ReplaceIfContentsMatchSingleWriter` | Compare the existing regular file’s bytes with `expected` while the caller holds the guard. | On an exact match, use `WriteFilePreferAtomic` to publish `data` to the same literal slot. Return `matched=false, nil` for an observed difference and `matched=true` if the comparison passed, including when publication later fails. |

For `RenameNoReplaceSingleWriter` with byte-identical paths, skip the
vacancy check after an eligible refusal. Under the guard, try `Move` with
`Replace: true` and copying disabled on the same operands. Both policies
require an authorized, existing movable source and give the same no-op
on success. Let the backend check those conditions. Never infer success
from path equality or `Lstat` alone. Propagate a second refusal. Different
spellings, including hard-link aliases, still require vacancy.

For append, prefer an existing-only open during positioning so a failed attempt
does not create a name. If no seeker is available or an effect-free seek refuses
before writing, close cleanly and acquire the fresh read/write handle when
needed. Preserve the existing contents, forward security on every creating open
and check close after the write. Under the documented guard a missing name can
be created with ordinary create if exclusive creation is unsupported. A short
write or lost close acknowledgement never re-enters the selection sequence.

For resize, validate `size` and `maxRewriteBytes` up front. When the existing
length can be established under the guard, equality can finish immediately. To
grow, obtain the live end offset and write exactly the difference as zero-filled
chunks on the opened file using positioned writes or a private cursor at EOF.
The fallback does not depend on sparse-hole semantics. A confirmed written
prefix or uncertain submission ends any choice of another method. Report a
failed extension with its actual effect. The bound applies to the complete
in-memory result of a rewrite, including padding. Native truncate and a
truncating open need no buffer. If the fallback would exceed its budget, return
a helper `OpError` with `ErrReadLimit / EffectNone` before changing the file.
Close earlier handles successfully, read from an existing regular file until the
desired prefix or EOF, and check source close before writing. Keep an
operational read error returned with the last needed bytes. Try a truncating
existing-only open and rewrite that exact object under the caller’s guard. If
that open definitively refuses without effect, `WriteAtomic` can publish the
prepared bytes to the still-owned existing slot with its commit-time security
preserved. Return `replaced=true` for a confirmed replacement. An in-place
resize changes other hard-link aliases, while replacement leaves them on the
original object. Callers requiring live handle identity use strict `Truncate`.
An ordinary rewrite can fail after truncation. Return its partial or uncertain
effect without attempting publication.

For conditional replacement, compare at most the expected length plus a one-byte
probe. An early difference establishes mismatch after a clean close. Preserve a
real read error received with compared bytes, a close error, and every
permission or lookup error, including an absent source. Equality requires exact
EOF. On a match propagate the publication error. The `matched` result
records the successful comparison regardless of the publication flag.
External serialization prevents a competing update between compare and
publish. This helper compares contents and carries no revision token or version
history.

#### Directory polling

**`PollDir`** performs one complete sorted `ReadDir` and compares it to a
previous successful listing of the same directory under the caller’s naming
policy. A nil previous listing is the empty baseline. Validate the previous
entries before I/O and reject invalid or duplicate raw names with
`ErrInvalidOptions`. Return the new listing and the sorted union of names added,
removed or observed with different reported fields. Compare kinds, known bits
and known values, including the full principal triples by value and modification
times by instant. Include `MountProtected` in the comparison. Ignore field
payloads marked unknown. A duplicate current name
from a changing directory gives `ErrConflict`. A read or close failure
propagates. Discard any partial `ReadDir` result and return nil slices on
error so the caller can retain its last complete baseline. The caller
chooses its polling interval and cancellation.
Creation and deletion between polls can disappear entirely, metadata can stay
unchanged across a content write, and a rename can look like removal plus
addition. Consumers that need every event still require a qualified event
source.
