# Filesystem abstraction for Go

<!-- markdownlint-configure-file
{
  "MD013": { "code_blocks": false, "tables": false },
  "MD024": { "siblings_only": true },
  "MD033": { "allowed_elements": ["details", "summary"] }
}
-->

**Proposed v1 contract.** Declarations describe the intended API. See
[architecture](../ARCHITECTURE.md) for current code and checks. Qualify
support by operation and configuration.

## 1. Design in brief

An `FS` binds a directory as virtual `/`. A **path** selects afresh on each
call. A **slot** is a possibly vacant name in a directory. A **handle** stays
bound to the object it opened. If a deployment replaces `/data`, an earlier
`Sub("/data")` still sees the original directory. Look up `/data` again
through the parent for the current deployment.

- **Callers** — Use [canonical paths](#paths-and-names) for literal [core
  operations](#core-interfaces). [Helpers](#4-helper-resolution) add a working
  directory and explicit link policy. Check [effects](#handling-a-failed-call)
  before retrying a change.
- **Implementers** — Meet the [proof contracts](#public-proof-contracts),
  [confinement rules](#subview-lifetime-and-confinement) and [dispatch
  order](#dispatch-and-error-precedence). See
  [profiles](#5-backend-implementations),
  [mounts](#6-mounts-and-composite-namespaces) and
  [conformance](#8-conformance-and-failure-cases).
- **Guarantees** — Choose a [writer](#choosing-a-file-writing-helper) and
  acceptable [fallbacks](#fallback-coverage-by-feature). [Atomic visibility,
  file durability and directory
  durability](#7-visibility-durability-and-remote-failures) are independent.
- **Delivery** — [Milestones](#implementation-sequence),
  [verification](#verification-plan), [release gates](#10-v1-release-scope)
  and [baseline vs proposed helpers](#public-helper-index). POSIX
  compatibility, uniform name comparison, multi-call transactions and host
  sandboxing are out of scope.

### Project structure

`gofs` owns contracts, dispatch, helpers and the reusable conformance suite.
`mem`, `fsarchive` and platform-selected `native` import it. Optional protocol
packages (`webdav`, `sftp`, `p9`) can do the same, with their own constructors
and options, as can tracing, fault injection and fixture packages.

### Acquiring the first view

```go
// Package mem
func NewMemory() gofs.FS

// Package fsarchive
func Open(ctx context.Context, src io.Reader, format Format, limits Limits) (gofs.FS, error)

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

`NewMemory` always returns a fresh, empty, writable, volatile tree. For
[native views](#native-construction-and-traversal), `""` and `"/"` select the
filesystem root, including the [Windows drive tree](#windows-virtual-root).
[Binding a directory file](#binding-an-open-directory) leaves the file with
its caller. See [archive binding](#binding-the-image) for reader lifetime.

Both wrappers borrow inputs, reject nil views with `ErrInvalidOptions`,
acquire independent references and unwind on failure. `ReadOnly` uses
`base.Sub(ctx, Root())` and [restricts all
descendants](#wrapping-optional-operations). [Mount
construction](#6-mounts-and-composite-namespaces) copies the table. Callers
may reuse inputs and close originals and wrappers independently.

### Rule for future design changes

Start from the caller's required result. Keep traversal, ordering, streaming,
cleanup and retry policy in [helpers](#common-helpers). Put operations
requiring backend authority on the owning view or handle. Reserve extensions
for specialized guarantees or Go interfaces that guide advance decisions.
Document use, refusal and conformance for each method. For each optional
feature [record](#fallback-coverage-by-feature) the public alternative,
minimum guarantee and trigger, or why only the backend can enforce it. Test
eligible refusal and mandatory stop.

## 2. The backend contract

Success honors every requested guarantee, including through wrappers and
dispatch. A valid, authorized primitive that cannot do so gives
`ErrNotSupported` without changing the target. Keep invalid input, denial and
operational failures distinct. Backends validate and select suitable
primitives, assuming the [underlying system honors
them](#scope-of-confinement).

### Paths and names

```go
type Path struct{ value string }
type Name struct{ component string }
type LinkTarget struct{ raw string }
```

See the [signature index](#path-name-and-error-utilities). Parsing and
equality use [exact bytes](https://go.dev/blog/strings), including invalid
UTF-8 and distinct Unicode spellings. Never clean or consult a filesystem
during parsing. A `Name` is nonempty, unequal to `.` and `..`, with neither
slash nor NUL. A `Path` is `/` or slash-prefixed names with single separators
and no trailing slash. Colon and backslash are ordinary bytes.

| Input to `ParsePath` | Result |
| --- | --- |
| `/`, `/data/report.json` | Valid virtual paths |
| `data/report.json`, `/a//b`, `/a/`, `/a/../b` | `ErrInvalidPath` |
| `C:\work`, `//server/share`, `https://example.org/a` | `ErrInvalidPath` under the same grammar |
| `/a\b`, `/C:/work` | Valid virtual paths. A native backend may reject an unrepresentable component with `ErrInvalidName`. |

`ParsePath` and `ParseName` accept any string and return zero plus a wrapped
`ErrInvalidPath` or `ErrInvalidName` on failure. Use `MustPath` and `MustName`
only for proven valid inputs. Otherwise they panic with that error. `IsValid`
rejects zero values. Different spellings can name the same backend entry.
Reject lossy components even during enumeration (`ErrInvalidName`). Only
confirmed backend limits give `ErrNameTooLong`.

| Lexical operation | Result and boundary cases |
| --- | --- |
| `Base`, `Parent` | Root and zero have no base (zero name, false) and each is its own parent. Zero never becomes root and fails `IsRoot`. Backends reject zero with `ErrInvalidPath`. |
| `SplitExt`, `Ext` | Split at the last noninitial dot, retaining it in the extension. `.env` has none, `a.tar.gz` gives `.gz`, `a.` gives `.`. Zero yields empty strings. The stem may be `.` or `..`. |
| `Child`, `Join` | `Child` appends one name. `Join` appends any number in order, including none. Return zero with wrapped `ErrInvalidPath` for a zero receiver or oversized/unallocatable result, `ErrInvalidName` for a zero name on a valid receiver. |
| `Components` | Return independent root-first names, `nil, nil` at root. Invalid paths and excessive slice storage give nil and `ErrInvalidPath`. |
| `HasPrefix`, `RelativeTo` | Compare whole components including equality. `RelativeTo` returns an independent suffix for `base.Join`. Equality gives `nil, true, nil`, mismatch `nil, false, nil`. Zero operands give `nil, false, ErrInvalidPath`. Excessive slice storage gives `nil, true, ErrInvalidPath` after a match. |
| `InParentView`, `InSubview`, `Translate` | Prefix or strip the subroot, mapping `Root()` to that root and back. With roots in a common view, translate by prefixing the source and stripping the destination without allocating the intermediate. Outside gives zero, false, nil. Zero operands or unallocatable results give zero, false where applicable and `ErrInvalidPath`. Recorded roots can go stale after moves. |

**Encoding.** `String` preserves input bytes. `Display` on names and paths
uses [`strconv.Quote`](https://pkg.go.dev/strconv#Quote) for UTF-8
diagnostics. Byte FF becomes `"\xff"` (four bytes inside quotes), distinct
from `"\\xff"`. Unquote before parsing. If quoted parser diagnostics cannot
fit, retain the sentinel with a short marker.

`ASCII` uses `url.PathEscape` per component with literal slashes.
`MarshalText` returns those bytes independently for [JSON values and
keys](https://pkg.go.dev/encoding/json#Marshal). FF becomes `%FF`, literal
`%FF` becomes `%25FF`. Decode once (`url.PathUnescape` for recovery). Require
canonical text and the value grammar. Reject escaped separators, malformed,
lowercase or unnecessary escapes and raw non-ASCII.

`NewLinkTarget` accepts arbitrary bytes including empty (zero). Preserve every
slash and dot, e.g. `.././%FF/` encodes as `.././%25FF/`.
[Storage](#creating-links-for-use-in-subviews) and
[traversal](#resolution-order) impose separate rules.

Invalid values, encodings or oversized/unallocatable renderings give the
corresponding `ErrInvalidName`, `ErrInvalidPath` or `ErrInvalidLink` and an
empty string or nil slice on output. Unmarshal borrows input only for the
call, needs exclusive destination access and commits only on success. Decode
JSON as a string first. Reject `null` into a value. An [optional
pointer](https://pkg.go.dev/encoding/json#Unmarshal) becomes nil.

### Public proof contracts

- Validate required contexts, views (including mount roots), files, readers,
  visitors and replay sources before use or acquisition. Nil interfaces and
  [typed nils](https://go.dev/doc/faq#nil_error) give `ErrInvalidOptions`.
  Only genuine nil `WalkOptions.OnSkip` selects strict traversal. Nil mounts
  mean no children. Nil buffers are valid. Test pointer and value
  implementations at the Go boundary, guarding
  [`IsNil`](https://pkg.go.dev/reflect#Value.IsNil) by kind. Callers provide
  real receivers (including closed ones for `ErrClosed`) and external behavior
  meeting its contracts.
- Constructors, `Open`, `OpenDir` and `Sub` borrow inputs. Success transfers
  one usable independent object with promised rights and a close obligation.
  Failure returns genuine nil, releases acquisitions and reports cleanup and
  prior effects. Mount inputs may repeat. `NewView` borrows its view
  throughout.
- [Stream and positioned I/O](https://pkg.go.dev/io#Reader) always return
  `0 <= n && n <= len(p)`, even on error. Return all buffer permissions and
  retain no slice. Reads need exclusive access, may use scratch space and
  deliver only `p[:n]`. Writes borrow read access, allow concurrent readers
  subject to handle rules, preserve bytes, copy buffered data and report every
  short write. `File` spells out standard methods for individual contracts.
- Serialize each [directory cursor](#directory-enumeration). Release internal
  locks before callbacks and return visitor/source permissions on every exit.
  `WriteAtomic` borrows its reader. Replay owns and closes every acquired
  stream, even on early refusal. Successful replays must agree byte for byte.
- [Single-writer](#operations-with-a-single-writer) and private-cursor callers
  supply actual control over names, aliases, contents or position for the
  specified interval. Model authority in memory and establish it externally on
  shared trees.

Gobra checks the path and name parsers against independent byte grammars. Go
tests cover wrapped codes and quoted errors or panics.

```gobra
ensures (err == nil) == canonicalPath(s)
ensures err == nil ==> p.value == s
ensures err != nil ==> p.value == ""
func ParsePath(s string) (p Path, err error)

requires canonicalPath(s)
ensures p.value == s
func MustPath(s string) (p Path)
```

Sketch of a serial writer borrowing a positive permission fraction `q`. Add
handle state, rights and error/effect conditions to the full interface.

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

Use [ghost
predicates](https://github.com/viperproject/gobra/blob/master/docs/tutorial.md)
for usable and closed receivers, a shared tree invariant and short-lived
operation references for concurrent `FS` calls. A visitor doubling as skip
reporter uses the same state sequentially.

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

Failed `Lstat` returns zero metadata. Success and directory entries always
have a concrete kind (`KindOther` includes FIFOs). Use the kind checks even
when `ModeKnown` is false. Zero mode passes `Mode.IsRegular()`. Presence bits
are independent. `SizeKnown` means reported size only. Even `/proc/version`
can report zero yet produce data. Read to EOF and enforce limits on actual
bytes. [File.Size](#v1-operation-contracts) has stronger semantics.

Every backend implements all core methods. Call them directly with canonical
`Path` operands (quoted examples imply parsing). Neither rename operand nor
any other core path follows links. In parents, links give `ErrSymlink`,
absence `ErrNotExist` and other non-directories `ErrNotDir`. Operation tables
assume valid, live, authorized and supported calls subject to
[precedence](#dispatch-and-error-precedence).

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

`CreateSecurity{}` selects backend defaults. `WithMode` and `WithPrincipal`
copy values and set presence, including `WithMode(0)` for `0000`. `Validate`
and `Equal` ignore absent payloads. Producers and JSON emit zero payloads when
absent. Copy known ordinary permissions with `WithMode(info.Mode.Perm())`.
Leave unknown modes absent unless deliberately setting policy.

Validate all options before opening or changing anything, including
nonexclusive opens of existing files (which retain their security). Unknown
access, bits outside `0777`, group/other bits with `OwnerOnly`, or an empty
principal field give `ErrInvalidOptions`. Compare all three fields and
explicitly map across authorities. An explicit policy (nondefault access or
any present field) requires `Create` on open.

Principals accept arbitrary bytes in memory. JSON keeps `Authority`, `Scheme`,
`ID`, `Set` and `Value`. Reject invalid UTF-8 on encode or decode and unpaired
surrogates on decode with `ErrInvalidOptions`, including nested principals.
Accept valid pairs and explicit U+FFFD. Ignore invalid absent payloads on
encode. Preserve omitted fields and commit the entire decoded value only on
success. Validate mode bits separately.

- Check credentials and policy of the receiving view, including parent and
  entry rights for each namespace operand. Assigning ownership requires
  authority. Denial gives `ErrPermission`. Report mode, owner and group as
  independent snapshots, never proof of access. Handle rights persist subject
  to documented revocation.
- Apply all settings together before each new entry becomes accessible,
  including links themselves. Unsupported principal, mode semantics or
  enforcement gives `ErrNotSupported` before creation. [Atomic
  replacement](#publishing-an-atomic-write) preserves existing ownership and
  access restrictions.
- `OwnerOnly` reserves file read/write/execute and directory listing,
  insertion, child removal and rename to the owner under ordinary checks.
  Default to `0600` for files and `0700` for directories subject to tighter
  policy. Native privileges, independent parent or child rights and backend
  traversal by known name still apply. Protect each entry separately. Reserve
  a private file with `OwnerOnly`, `Create` and `Exclusive`. A subsequent
  close failure must report the confirmed reservation (`EffectApplied`).

### Directory enumeration

`OpenDir` requires a directory (`ErrNotDir` for a regular file). Serialize
reads and close once, including early exit. Each cursor is independent.
Returned entries survive reads and close. Enumerate immediate children
literally, excluding `.` and `..`, exactly once on a stable tree. Concurrent
changes may add, omit or repeat names. Core promises neither order nor
snapshot.

| `ReadDir(ctx, n)` | Positive `n` | Nonpositive `n` |
| --- | --- | --- |
| Progress | 1 to `n` entries with nil error. Short batches can precede more. Errors return no entries. | Collect the remainder in cursor order, possibly using proportional memory. Return any completed prefix with failure. |
| Exhaustion, including repeated reads | Zero entries and exact `io.EOF` | Nil error and non-nil slice, empty if already exhausted |
| Cancellation after progress | Deliver a short success | Deliver entries with cancellation |
| Terminal failure | After delivering completed entries, report on next read. Without progress fail immediately. | Report with collected prefix |

Cancellation before progress returns the context error and any custom cause
without advancing. Preserve pending names/pages for resumption with a fresh
context and any limit. Document unrecoverable positions
such as lost replies. Latch those and backend failures until close. Never skip
or restart by path. EOF and latched errors precede fresh cancellation. After
close valid calls give `ErrClosed`.

`gofs.ReadDir` drains, closes and sorts by ascending raw name bytes (also
memory's cursor order). Return nil on acquisition failure, non-nil empty (`[]`
in JSON) on empty success. Return sorted entries even on cancellation, read or
close failure, retaining both causes. Treat any failure as incomplete for
deletion. [Directory precedents](#directory-api-precedents)

### Opening, writing, and closing

- `Read` is implicit without `Write`, including `Create` alone. `Exclusive`
  requires `Create`. `Truncate` and `Append` each require `Write`. Invalid
  combinations give `ErrInvalidOptions`. Denied write access fails at open.
  Read-only views also deny `Create`.
- Create only the leaf. `Exclusive` tests and reserves atomically before
  returning, even for buffered writes. Any occupant gives `ErrExist` before
  kind checks. Otherwise directories give `ErrIsDir`.
- `RegularOnly`, `Truncate` and `Coherent` require the selected object to be
  regular. Prior `Lstat` cannot prove this. Special files give
  `ErrNotSupported` under these flags. Other opens may offer special streams
  (the built-in backends decline). A [native race](#native-regular-file-opens) may
  briefly acquire a substituted special file. Never return it or read, write
  or truncate through it.
- `Coherent` requires [live visibility](#cross-handle-visibility) throughout
  any access mode. Refuse unsupported combinations before creating or
  truncating. Check later `File.Truncate` separately.
- Each regular open starts a shared read/write cursor at zero. Without
  truncation, writes or resize, contents stay intact. `Truncate + Append`
  empties once at open without excluding peers. Append always writes at the
  current end regardless of seeks or peer writes. A nonempty successful append
  leaves the cursor just past those bytes (EOF until more data arrives).
  Truncation preserves peer offsets. Non-append writes beyond shortened EOF
  leave a zero-filled gap on memory and Linux.
- Check close even after successful writes. Remote commit may occur then and a
  lost reply can leave it uncertain. See [alternative
  procedures](#copying-opening-and-overwriting-regular-files).

| Granted mode | `Read` while open | `Write` while open | Positioned I/O interfaces |
| --- | --- | --- | --- |
| Read only | Normal `io.Reader` semantics | `(0, ErrPermission)` | `ReadAt` if supported, omit `io.WriterAt` |
| Write only | `(0, ErrPermission)` | Normal `io.Writer` semantics | omit `io.ReaderAt`, `WriteAt` if supported and append is off |
| Read and write | Normal `io.Reader` semantics | Normal `io.Writer` semantics | Advertise each supported direction. Omit `WriteAt` in append mode. |

After validation, `ErrClosed` precedes mode checks. A denied direction gives
`ErrPermission / EffectNone` matching `errors.Is`, with zero bytes and
unchanged buffer, contents and position, even at EOF or for empty buffers.
Read-only handles can still seek if supported.

### Rename

Move one existing literal entry with its metadata. Only
[Move](#moving-an-entry-across-mounts) offers opt-in copy/delete. Check root,
mount, traversal, lifetime and authority even for identical paths. Enforce
default vacancy at rename itself. Prior `Lstat` cannot suffice. Return
`ErrNotSupported` before changing either entry if unenforceable. A confirmed
collision preserves both. Keep denials and uncertain outcomes distinct.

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

Initial roots and independently closable `Sub` views retain directory
identity. Rights can narrow. Moving a directory may be blocked or leave the
view bound to it without granting access to its new ancestors. Refuse `Sub`
with `ErrNotSupported` if identity cannot be maintained. A reusable URL or
separate ID check before unguarded use is insufficient.

Apply the first matching rule during concurrent renames.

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

A move completed before a fresh call leaves only the replacement or a failure
at the old path. Never reuse an intermediate handle across calls. Wrappers and
recursive helpers keep virtual component stacks and use the caller's view for
each operand and lookup. Only explicit child binding changes that boundary.

### Errors, concurrency, and lifetime

Check success and exact EOF conventions first.
[`Classify`](#classifying-a-returned-error) separates a public reason from
this call's effect. Use `errors.Is` and `errors.As` on the original error for
causes.

#### Portable error values

`ErrNotExist`, `ErrExist`, `ErrPermission` and `ErrClosed` equal the [io/fs
sentinels](https://pkg.go.dev/io/fs#pkg-variables). `ErrNotSupported` equals
[`errors.ErrUnsupported`](https://pkg.go.dev/errors#ErrUnsupported). Other
core codes are distinct.

| Code | Established condition |
| --- | --- |
| `ErrInvalidPath`, `ErrInvalidName`, `ErrNameTooLong` | Invalid path (including final dot on a slot or move below self), invalid or lossy component (including listing), or confirmed backend length limit, respectively |
| `ErrInvalidLink`, `ErrInvalidOptions` | Unstorable or disallowed/malformed target (dangling alone is valid), or invalid flags, enums, security or numeric arguments |
| `ErrNotExist`, `ErrExist` | Confirmed missing required virtual entry in a live view, or occupied slot at the decisive vacancy check |
| `ErrNotDir`, `ErrIsDir`, `ErrNotEmpty`, `ErrNotSymlink` | Required directory, non-directory, empty directory or link condition failed at selection or mutation |
| `ErrSameFile` | Copy proved live handles alias in one domain. Incomparable domains give `ErrNotSupported` before truncation. |
| `ErrSymlink`, `ErrSymlinkLoop`, `ErrEscape` | Forbidden link traversal or atomic publication at link, exhausted hop budget (even acyclic), or above-root step/confirmed scope breach |
| `ErrPermission`, `ErrNotSupported` | Credentials, mode, policy or protection denies access, or an authorized primitive cannot supply the guarantee without changing semantics |
| `ErrCrossDevice` | Ordinary or atomic rename across distinct mount instances |
| `ErrConflict`, `ErrLocked` | Confirmed defeated guard without a more specific code (including exhausted insertion races), or definite lock contention including reacquisition (original lock remains held) |
| `ErrClosed` | Local closure observed on a view, cursor or implemented file method |

#### Other values a caller can receive

- Consume positive counts before errors, including exact
  [`io.EOF`](https://pkg.go.dev/io#EOF). Wrapped EOF is failure. For nonempty
  helper reads, check cancellation between attempts, reset on progress and
  stop after 100 consecutive `(0, nil)` on one stream with
  [`io.ErrNoProgress`](https://pkg.go.dev/io#ErrNoProgress) as cause and nil
  code. Close owned handles and account for prior changes. Raw stream loops
  belong to callers.
- Contexts govern individual calls. Cancellation gives nil code, preserves
  `ctx.Err()` and custom cause, and reports the effect at interruption. Honor
  definitive success at handoff. `Read`, `Write` and `Close` lack context.
  Interrupting blocked calls needs backend support.
- [Archive format and limit codes](#reads-rights-and-failure) require
  `OpError`. Native, protocol and I/O failures may have nil code with known
  effect. Accepted bytes alone prove neither public commit nor a safe remote
  restart offset.

#### Classifying a returned error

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

`Classify(err error) (code error, effect Effect)` follows single unwraps and
one-child joins. The first `*OpError` owns both results. Use a documented,
stable, comparable sentinel or nil. Exact bare core sentinels give
`EffectNone`. Nil input, a typed-nil boundary, invalid effect, uncomparable
code, zero/multiple children, custom [`Is`](https://pkg.go.dev/errors#Is)
matches alone and unfamiliar leaves give `(nil, EffectUnknown)`. Check dynamic
comparability at the Go boundary. Arbitrary causes, including slice-valued
`go/scanner.ErrorList`, remain available via `errors.As`.

`Error` handles nil with a fixed diagnostic, quotes virtual operands, prints
identical code/cause text once and retains extra context. JSON always includes
numeric `Effect`, plus nonempty `Op`, `Stage`, `Code` and `Err` text
separately and valid virtual paths in ASCII. Omit zero paths (direct zero
marshaling still fails). Other wrappers keep their encodings. Diagnostic text
cannot reconstruct identities or chains.

#### Choosing a code and effect

1. Apply [precedence](#dispatch-and-error-precedence). Record caller-ordered
   virtual operands, failing prefix if known, original cause and last
   confirmed remote stage. Omit credentials and tokens.
2. A lone confirmed effect-free refusal may be a bare core sentinel. Use
   `OpError` for native causes, adapter codes or effects. Tracing may add
   `%w`. Establish a new boundary when meaning or effect changes. Keep a code
   only if it describes the public failure. Incidental, ambiguous and multiple
   independent failures get nil code. Preserve operation and cleanup failures
   with `errors.Join` inside `Err`, even for matching codes.
3. Count all public namespace, contents, metadata and ownership changes,
   including both rename slots and all helper steps. Track input consumed,
   output, positions, local release and private cleanup separately.

| Effect | Evidence needed | Example on an error return |
| --- | --- | --- |
| `EffectNone` | The public target experienced no change from this call. Another actor may have changed it. | A reader fails during private atomic staging. The reader can have advanced. |
| `EffectPartial` | A proper subset of the requested public changes occurred and the remaining disposition is known. | A recursive remove with `CrossMounts` deleted a child before the mount point refused removal. |
| `EffectApplied` | The requested public change occurred and a subsequent step failed. | The manifest binding was published, then directory sync failed. Its durability is unconfirmed. |
| `EffectUnknown` | The evidence leaves at least one potentially effective change unresolved. The zero value preserves that uncertainty. | A first chunk is confirmed and the next chunk's acknowledgement is lost. Report the confirmed prefix as well. |

A reader's `ErrNotSupported` during private staging gives nil code even with
`EffectNone`. Only the atomic primitive's own clean refusal can authorize
fallback. `RemoveAll` may report `ErrPermission / EffectPartial` after
deleting a sibling.

#### Handling a failed call

Classify the exact operation. Cancellation via `context.WithCancelCause` with
`ErrNotExist` can match both absence and `context.Canceled` yet classify as
`nil / EffectNone`. Never infer retry, absence or permission to weaken a
guarantee from a nested match or diagnostic. Even `EffectNone` can advance a
cursor.

| Decision | Required evidence | Action |
| --- | --- | --- |
| Create at a missing name | The lookup at the intended final name reports `ErrNotExist / EffectNone`, the parent has been resolved, and creation is requested. | Pass the intended slot to a create primitive that enforces its guard at insertion. A missing ancestor or an internal reopen failure cannot establish vacancy at that leaf. |
| Choose another name | This exclusive create reports `ErrExist / EffectNone` and the collision policy allows another name. | Check the context and retry limit before the next exclusive create. |
| Skip a walk error | The descendant lookup, open or enumeration reports `ErrNotExist` or `ErrPermission` with `EffectNone`, cleanup succeeded, and `OnSkip` is set. | Notify the caller of the omitted path. Propagate root, visitor and close failures. |
| Use the ordinary-write fallback | The attempted atomic primitive reports `ErrNotSupported / EffectNone` under `WriteFilePreferAtomic`. | Check the context and write the original bytes from the beginning. A strict atomic writer returns the refusal. |
| Handle partial, applied or uncertain effects | `Classify` returns `EffectPartial`, `EffectApplied` or `EffectUnknown`. | Preserve confirmed progress. After partial change, recover the incomplete work. After an applied change, handle the failed remaining step. If a mutation could have occurred, reconcile an unknown result before submitting a dependent mutation. |
| Any other non-nil error | No rule for this operation matches, including a nil code or an unfamiliar extension code. | Return the original error with its causes. |

#### Mapping backend failures

Translate at the failing step. Retain native causes, statuses and rejected
bytes. A later lookup can select a replacement. Mounts translate both operands
back to caller paths. If absence could concern either parent, source or
destination, propagate it unless the failed operand is established.

| Observation | Classification |
| --- | --- |
| Linux `EXDEV` | Scoped escape → `ErrEscape`, cross-mount rename → `ErrCrossDevice` |
| Darwin `EINVAL` | Confirmed non-link → `ErrNotSymlink`, move below self → `ErrInvalidPath`, ambiguous → nil |
| Windows | ACL denial → `ErrPermission`, sharing violation → nil, definite lock contention → `ErrLocked` |
| Bad input or data | Malformed path → `ErrInvalidPath`, unrepresentable entry → `ErrInvalidName`, invalid archive member spelling → `fsarchive.ErrFormat` |
| WebDAV absence | Required child in live view → `ErrNotExist`, optional property → unknown field, lost revision → nil |
| Remote guard or lost reply | Vacancy collision → `ErrExist`, revision conflict → `ErrConflict`, both effect-free if confirmed. Possible delivery unresolved → `nil / EffectUnknown`. Preserve confirmed partial changes. |

#### Concurrency and lifetime

`FS` methods run concurrently. One `Close` retires a view and receives its
release result. Others give `ErrClosed`. Never retry release. In-flight calls
with live references may finish under original rights or report closure and
any effects. Retire without waiting for a visitor, reporter or reader that may
itself close the view. Release operation references at completion.

Acquisition must secure its independent reference before competing close
releases the original. Closure preventing handoff before effects gives nil and
`ErrClosed / EffectNone`. Account for creation or truncation even on failed
handoff. Parent, sibling, child (including `Sub("/")`), file and cursor
lifetimes are independent of each other and later cancellation.

Close files and cursors once. Failure still ends local use, including
previously obtained optional interfaces. Lost buffered-commit replies give
`nil / EffectUnknown`. A helper also records earlier confirmed reservation.
Fail if an object becomes unavailable. Never redirect a handle or commit to a
reused name.

Document stream concurrency. [`io.ReaderAt`](https://pkg.go.dev/io#ReaderAt)
permits parallel reads and [`io.WriterAt`](https://pkg.go.dev/io#WriterAt)
parallel disjoint writes. Both preserve position.

## 3. Core methods and extensions

### Direct helpers in package gofs

```go
// FileID identifies the opened object while the issuing handle remains open.
type FileID struct{ Domain, Object string }
```

[Dispatch signatures](#direct-dispatch-and-single-call-checks) match receiver
methods with the receiver argument removed. Use canonical literal paths. Offer
`io.Seeker`, `io.ReaderAt` and `io.WriterAt` only for supported operations in
the granted mode. See [portable alternatives](#fallback-coverage-by-feature).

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

1. Validate all syntax and option combinations, including both rename
   operands, before lookup even on direct calls. Any applicable validation
   error may win. `ErrInvalidOptions` covers a nil reader, negative truncate
   size or positioned offset, unknown seek origin or negative `io.SeekStart`
   offset. Relative offsets may be negative. Reject a negative resulting
   regular-file position without moving.
2. Check known local closure, then receiver policy before lookup. Thus valid
   creation on a closed read-only view gives `ErrClosed`, on a live one
   `ErrPermission` even at a missing name.
3. Apply root, traversal, leaf and capability rules as established. After root
   checks a backend may refuse an unsupported method or path shape without
   probing occupancy. Only missing extensions use these dispatch probes.

| Receiver | Dispatch rule |
| --- | --- |
| View or file implements the operation | Call it once. The receiver checks lifetime, authority and operation-specific conditions. It can refuse a guarantee for this object or mount. An implemented method on a closed receiver returns `ErrClosed` for a syntactically valid request. |
| View lacks `WriteAtomic` or `RenameAtomic` | For an operand at `/`, probe the root with `Lstat` and apply any unconditional [root refusal](#core-interfaces) before inspecting the other operand. For a non-root operand, inspect each required parent with `Lstat`, source first for rename. A symlink at the parent gives `ErrSymlink`, a different non-directory gives `ErrNotDir`, and a missing parent gives `ErrNotExist`. Check the final entry with `Lstat` for operations that require an existing operand, including a rename source. A destination slot may be vacant. Propagate lookup errors, including `ErrClosed`. Once these checks pass, return the dispatcher's own `ErrNotSupported` refusal. |
| View lacks the directory sync pair | Probe `Lstat(Root())` on that view. Propagate its error or return `ErrNotSupported`. |
| File lacks an optional method | Return `ErrNotSupported`. Dispatch never calls `Size` to infer lifetime. Previously obtained interfaces on a closed file still return `ErrClosed` when invoked. |

A failed probe preserves required absence, traversal errors, closure or
denial. Incidental unsupported metadata gives nil code. Probes establish no
later authority. Enforce outer denials explicitly before probes can disclose
locations.

### When to check support in advance

Use interface assertions before selecting random-access algorithms. Before
starting a durable manifest, bind the directory and use `CheckDirSync`. It
observes support on the same root, mount and policy without syncing or
mutating. Recognize it and `SyncDir` only as a pair. Report unavailability,
closure, denial, cancellation or operational errors. Always check the actual
barrier after publication. Call it directly when no advance decision depends
on support.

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

`Size` returns zero on error. Validate `Chown` principals as at creation. On
unsupported link metadata changes leave link and target intact.

### Wrapping optional operations

Dispatch once at the outermost receiver. Forward only reviewed methods.
Embedding a concrete backend or even `FS` or `File` may silently expose new
methods. Wrap returned handles and subviews, preserve coherence through caches
and [route both rename operands](#6-mounts-and-composite-namespaces).

Read-only wrappers explicitly deny prohibited mutations including `Truncate`,
both sync operations, directory preflight and locking with `ErrPermission`.
They may expose read-at and seek, never write-at. Recheck policy at invocation
and route close to the lock owner even after policy changes. Enforce
direction, lifetime, byte counts and errors on [`io.Copy` fast
paths](https://pkg.go.dev/io#Copy) (`WriteTo`, `ReadFrom`) as well.

## 4. Helper resolution

Require canonical `cwd` even for absolute input, which ignores its location
and spends no hops there. Only [host
converters](../README.md#converting-host-paths) use process CWD.
`ResolveLexically` processes dot components as text without lookup, even of
`cwd`. Above root gives `ErrEscape`.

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

Validate every operand and option before mutation. Negative limits and unknown
modes give `ErrInvalidOptions`. Reject empty input, NUL or repeated separators
with `ErrInvalidPath`. `/` always has its operation's root rules.

| Syntax | Interpretation |
| --- | --- |
| One trailing slash on `Resolve`, `Stat`, `Lstat`, `Lookup`, `ReadlinkAt` | Like final `/.`. Require a directory, traversing a preceding link under policy. Missing gives `ErrNotExist` subject to `Lookup`, regular file `ErrNotDir`, reading directory link text `ErrNotSymlink`. |
| One trailing slash on `OpenDir`, `ReadDir`, `Sub`, `MkdirAt`, `MkdirAll` | Accept without changing link or occupancy rules. `MkdirAt("/reports/")` can create. |
| Other trailing slashes | Invalid, including `ResolveLexically`, streams, writes, removal and rename. Stored targets follow the rules below. |
| Final `.` or `..` | `ErrInvalidPath` for literal mutations (`MkdirAt`, `CreateSymlinkAt`, `RemoveAt`, `RemoveAll`, either `RenameAt` operand, exclusive create, strict/preferred atomic write). Otherwise process in order and require a directory, even for `Lstat`. Reading `Open(".")` gives `ErrIsDir`. |

### Resolution order

1. For [literal entries](#the-final-component), set aside the original leaf
   and resolve its parent. Otherwise process the whole expression. Start at
   the view root. Resolve relative input's CWD first as an existing directory
   under the same policy and budget.
2. Keep a virtual stack and pending components. Require a directory before
   each step. Stay for `.`, pop for `..` (`ErrEscape` above root). Never
   pre-clean. If `/link` stores `/a/b`, `/link/../x` requires `/a/b` to be a
   directory before reaching `/a/x`.
3. `Lstat` ordinary names and push non-links. Only operations that allow
   creation may proceed on confirmed absence. For a single entry, establish
   the parent, accept only a missing final slot and let the primitive enforce
   insertion. Ambiguous full-path absence is insufficient.
4. The default `RejectSymlinks` gives `ErrSymlink` on required traversal. With
   `FollowSymlinks`, allow 40 expansions unless a positive limit overrides it.
   If exhausted, give `ErrSymlinkLoop`. Otherwise read once via `FS.Readlink`,
   propagate failures and charge one hop.
5. Prepend target components before the pending suffix. Start at the link's
   parent for relative text. Absolute targets reset to the current view root,
   or give `ErrInvalidLink` under `RejectAbsoluteTargets`. Apply expression
   grammar including ordered dots. Invalid syntax gives `ErrInvalidLink`. A
   single trailing slash requires a directory before the suffix, even across
   further links. A target `reports/` naming a file gives `ErrNotDir`. If
   missing, file creation through it gives `ErrNotExist`. `MkdirAll` may
   create target directories.

[Milestone 12](#work-carried-into-later-milestones) must decide whether
following promises native authorization or virtual expansion. Never ask the
kernel to expand raw targets, host absolute paths or native `..`. A resolved
canonical path can go stale. Reissue literal calls through the original view,
including child paths from listings. Replacement links cannot redirect core
traversal, but entry operations can act on replacements. Bound retries and
respect [submission evidence](#interpreting-failure).

#### Internal partial resolution

Milestone 12 shares the walk with recursive creation. Retain prefix, suffix,
directory requirements, remaining hops and failing step privately across
expansions. Distinguish missing CWD, absent component, non-directory and
failed link read. Never clean the remainder or reset the budget.

For example, let `/a` store `b/c`, `/b/c` store `../d`, and `/d` store
`e/../missing/leaf`. With `/e` a directory and `/missing` absent, following
`/a/..` encounters the missing component before it can pop `leaf`.
With explicit following, `MkdirAll("/a")` can create both missing levels.
If `/e` is a file the walk stops there with `ErrNotDir`. Keep this state
private. Each core call still starts at the receiving view.

Test [chained targets](#chained-links-and-recursive-changes).

### Creating links for use in subviews

Resolve only the new location. Forward `SymlinkOptions` and opaque target
unchanged through mounts. Permit dangling links. Unstorable text gives
`ErrInvalidLink` with a vacant slot. Absolute-target policy applies only on
traversal. `Security` protects the link. `Directory` selects native kind
without probing and is ignored on single-kind backends. `SymlinkOrCopyFile`
offers separate target validation.

Prefer relative targets. For a link at `/srv/app/releases/current` storing
`/shared/config`, [Unix host
resolution](https://man7.org/linux/man-pages/man7/path_resolution.7.html) can
reach outside the application. Each view may find different contents or a
dangling link.

| Reader of the same link | Host path looked up for `/shared/config` |
| --- | --- |
| Host process rooted at `/` | `/shared/config` |
| Helper in a view rooted at `/srv/app` | `/srv/app/shared/config` |
| Helper in that view’s `Sub("/releases")` | `/srv/app/releases/shared/config` |

Storing `shared/config` instead starts at the link's parent in all three
layouts. `..` still cannot escape a view.

### The final component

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

`Stat` returns the last observation satisfying policy. Reapply policy with
remaining hops on any repeated lookup. Default `Stat` cannot return
`KindSymlink`, unlike `Lstat`.

### Common helpers

The [index](#public-helper-index) lists expression helpers (including `At`
variants) and a proposed [configured
view](#reusing-a-working-directory-and-traversal-policy). Transfer successful
open handles. Close internal handles exactly once on every exit.
[Join](https://pkg.go.dev/errors#Join) simultaneous failures inside `OpError`
with nil code and whole-call effect. Distinguish cleanup from lookup.

- `ReadFile` and `ReadFileLimit` require `Read + RegularOnly`, exact EOF and
  successful close. Any error, even late validation, discards all bytes (nil).
  Use streams for partial data. [Directory collection](#directory-enumeration)
  retains completed entries.
- Writers forward destination security. `WriteFile` uses
  `Write + Create + Truncate + RegularOnly`.
- `MkdirAll` applies security immediately to each new directory, including
  followed targets. Never relax permissions or alter existing directories.
  Only its own `Mkdir` collision (`ErrExist / EffectNone`) permits
  re-resolution under policy, continuing only at a directory. Keep earlier
  creations and count them on failure. `MkdirAll("/a/../b")` creates both on
  an empty tree, but an existing file at `/a` gives `ErrNotDir`. Mode `0400`
  can prevent descent after creating `/a`, giving
  `ErrPermission / EffectPartial`.

#### Creating and binding a subview

Proposed `MkdirAllSub` continues that walk with literal `Sub` on the result
through the original view. Keep budget, restrictions and policy. A replacement
directory may win before binding. Return an independently closable view or nil
with whole-call effect. If only binding fails, report `EffectApplied` for
completed creation, `EffectNone` if everything existed. Test parent close,
reuse on both sides of acquisition, partial creation and failed handoff.

### Recursive removal

```go
type RemoveAllOptions struct {
    Resolution  Options
    CrossMounts bool
}
```

1. Resolve the parent. Refuse root before deletion (`ErrPermission`). Inspect
   each entry literally through the original view. Remove links as leaves even
   after directory substitution. Targets survive.
2. Unless crossing is enabled, check `Info.MountProtected` before listing or
   removing and refuse protected entries (`ErrPermission`), including required
   ancestors. `CrossMounts` permits descending and deleting writable contents,
   never removing protected entries. Name an ordinary subtree directly to
   limit deletion. Native mount layout remains the caller's responsibility.
3. Collect and close each listing before using any children. Stop on either
   error. A late insertion can cause final `ErrNotEmpty`.
4. Accept `ErrNotExist / EffectNone` only from lookup or single removal
   proving the entry or parent already absent, including vanished children.
   Propagate missing CWD, listing and cleanup failures. Earlier removals stand
   and count toward the effect.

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

Call `visitor.Visit` once at the root and then depth-first before opening each
directory. Sibling order is unspecified. Report paths as reached, retaining
link names and their own metadata. Borrow visitor and reporter synchronously,
serially and outside locks. Allow reentry and retention of snapshots.

- Recognize only exact [`Visit`
  controls](https://pkg.go.dev/io/fs#WalkDirFunc). `fs.SkipDir` skips a
  directory before open or the remaining siblings of a non-directory
  (including links) without expansion. At root it ends the walk. `fs.SkipAll`
  ends anywhere. Both succeed without reporting skips, subject to cleanup.
  Wrapped, joined or filesystem controls remain errors.
- Links including root are leaves unless `FollowDirectoryLinks` and
  `FollowSymlinks` are set together. Reject contradictory options and invalid
  callbacks before traversal. Visit each link once then resolve, descend only
  into directories and report dangling targets at the link path. Charge hops
  per branch, inherit parent cost and restore it for siblings. Ordinary
  descent is free.
- Strict by default. Only `OnSkip` permits continuing past descendant lookup,
  open or enumeration reporting `ErrNotExist` or `ErrPermission` with
  `EffectNone` after successful cleanup. Close a failed listing first. Call
  `OnSkip.Skipped` with the affected path (the incomplete directory for late
  errors) and actual cause. Keep prior visits, recheck cancellation and
  continue with reachable siblings. Silent omissions from concurrent changes
  remain possible.
- Stop on root failures, cancellation, mixed or other errors. Visitor failures
  get nil code. Visitor mutations are independent. Close all cursors. Joint
  traversal and cleanup failure preserves both with `nil / EffectNone`.

### Writing with preferred atomic visibility

`WriteFilePreferAtomic` attempts `WriteAtomic` over the supplied bytes. Only
its own `ErrNotSupported / EffectNone` permits one ordinary `WriteFile`-mode
open on the same canonical literal path with original security. Check context
first (expiry gives context error with `EffectNone`). Replay from byte zero
and check close. No further fallback. Parent replacement may change the
selected slot. In-place updates can affect open readers and hard links.

For this helper, `WriteStreamPreferAtomic` and `CopyFilePreferAtomic`,
`atomic` means confirmed atomic publication, even on `EffectApplied` or later
cleanup failure. Return false before publication, on uncertainty or for any
ordinary attempt. Check the error and whole-call effect either way.

### Single-file copy

`Copy` takes absolute paths in their respective views and an [exact
destination
filename](https://www.gnu.org/software/coreutils/manual/html_node/cp-invocation.html).
Default to regular files without link traversal. Create a vacant destination
or overwrite in place, updating its hard-link aliases. Directories give
`ErrIsDir`, special files `ErrNotSupported` subject to vacancy checks.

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

Validate both paths and options first (unknown enums give
`ErrInvalidOptions`). Resolve source first. Missing or followed dangling
sources give `ErrNotExist`. For preservation, pass `Readlink` bytes to
`CreateSymlink` with destination security and
`Directory: opts.DestinationLinkDirectory`. Windows defaults to file links.
Never infer kind or probe the target. Map principals explicitly across
authorities.

Hold a regular source open with `Read + RegularOnly`. Resolve the destination
parent under traversal policy, then apply final-link policy.

| Destination and policy | Operation | Result if the namespace changes |
| --- | --- | --- |
| Any literal final name, `NoClobber` | Open that name with `Write + Create + Exclusive + RegularOnly`. Apply `Security` at insertion. | An occupied slot gives `ErrExist`. Leave its occupant intact. |
| Vacant literal final name, overwrite allowed | Use the same exclusive open. A new object is distinct from the live source by construction. | On a confirmed collision at this insertion, re-resolve the destination within the retry budget. |
| Existing regular file, including a target selected under a permitted final-link policy | Open the resolved file with `Write + RegularOnly`, then compare the live handles as described below. | A missing target at open gives `ErrNotExist`. A replacement file must pass the same identity check. |
| Dangling final link, explicit following enabled | For a vacant file target under an existing parent, default to exclusive creation with `Security`. A target requiring a missing directory gives `ErrNotExist`. `FollowExistingTarget` gives `ErrNotExist`. | A confirmed collision on the permitted create goes through bounded re-resolution. The literal link stays in place. |

Only overwrite mode and the helper's own exclusive `ErrExist / EffectNone`
permit bounded re-resolution. Check context, keep the source and return the
last collision on exhaustion if cleanup succeeds. Backend nonexclusive
creation has a separate budget ending in `ErrConflict`.

For existing destinations leave create, append and truncate flags clear.
Obtain `Identity` on both live handles. Propagate errors. Equal IDs in one
domain give `ErrSameFile`, different domains `ErrNotSupported`. Neither paths
nor mount labels establish distinctness. Only after proving distinct objects
call `dst.Truncate(ctx, 0)` and write through that same zero-positioned
handle. Refusal preserves contents. Exclusive creation needs neither identity
nor resize. Buffering cannot protect a source alias from partial overwrite.
[CopyFilePreferAtomic](#copying-opening-and-overwriting-regular-files) is a
separate choice.

Write each positive read prefix before handling its error. Record actual
counts. Only exact EOF completes input, regardless of reported size. A short
nil-error write gives `io.ErrShortWrite`. Retain simultaneous failures. Close
destination then source on every exit, including source close after failed
destination acquisition. Success copies the observed sequence without
snapshot, atomicity or rollback. Failure can leave partial or uncertain
contents. Separate source deletion risks name reuse. See
[Move](#moving-an-entry-across-mounts).

## 5. Backend implementations

[Memory](#in-memory-reference) · [Archives](#read-only-archive-images) ·
[Native binding](#native-construction-and-traversal) ·
[Linux](#linux-support-at-a-glance) ·
[macOS](#macos-support-at-a-glance) · [Windows](#windows-support-at-a-glance) ·
[Remote adapters](#remote-adapters)

### In-memory reference

Directories map names to nodes, files hold shared synchronized data, links
store raw targets. Views and handles retain nodes across rename/unlink. Each
file handle owns mode and offset. Creation grants requested access even with
mode `0000`. Reopens check stored owner bits including implicit read.

A shared `sync.RWMutex` suffices initially. Hold exclusive access through
namespace checks and publication. `OpenDir` snapshots all children and
metadata under read lock, then sorts by raw bytes. Cost scales with directory
size regardless of batch limit. Transfer the whole array on an unsplit read.
After splitting, copy even the final batch so draining or closing releases the
snapshot.

Support links, seek and atomic replacement directly. Validate options,
lifetime, policy and root before reading. Buffer privately outside the tree
lock to allow reentry. Lock, recheck the destination and security, then
install the complete node. Old handles keep the old node. Volatile memory
omits persistence. Test backends can model barriers and failures explicitly.

### Read-only archive images

#### Binding the image

The [`fsarchive` subpackage](../fsarchive/archive.go) accepts three explicit
formats, `Tar`, `TarGzip` and `ZIP`. See the [archive profile](../ARCHITECTURE.md#archive-images)
for supported dialects and default limits.

```go
func Open(ctx context.Context, src io.Reader, format Format, limits Limits) (gofs.FS, error)
```

Borrow `src` only during construction. Pin the received bytes in bounded
private storage (anonymous or private spools), or retain privately owned
immutable backing. An open descriptor, length or `io.ReaderAt` alone cannot
prevent changes. Callers supply any required revision and may immediately
reuse or close input.

| Input profile | Work before returning the root | Independent regular-file opens |
| --- | --- | --- |
| Uncompressed tar | Scan headers and padding to the end of the image. Record each admitted regular member’s payload offset and logical length in the pinned tar bytes. | Give each handle its own bounded section and position. |
| gzip-compressed tar | Inflate one gzip member to a private tar spool and validate the gzip trailer. Apply the same tar index to the inflated bytes. | Read sections of the retained tar spool. Offsets refer to the decompressed tar. |
| Single-disk ZIP, Store or Deflate | Index the central directory. Reconcile each entry with its local header, payload range and any trailing data descriptor. Keep the original ZIP bytes pinned. | A stored member can use a bounded section after a CRC check. Each deflated open gets its own decoder. |

- [Tar](https://manpages.debian.org/bookworm/libarchive-dev/tar.5.en.html) —
  Check header sums, extents, padding and two zero end blocks. Allow
  additional zeros. Reject garbage as malformed, recognizable concatenations
  or extra gzip members as unsupported. Consume the [gzip
  trailer](https://pkg.go.dev/compress/gzip#Reader.Close) even after tar ends.
- [ZIP](https://pkware.cachefly.net/webdocs/casestudies/APPNOTE.TXT) — Check
  central bounds and count, all ZIP64 sizes/counts/offsets, matching names,
  methods and relevant flags. Reconcile local CRC/sizes directly or accept
  specified placeholders and verify an unambiguous data descriptor, with or
  without its signature, against central values. Require in-bounds disjoint
  extents outside the central directory.

Publish only after checking the entire namespace, links, ranges and features.
Discard index and backing on failure. Use names solely as keys. Share the
index, binding subviews to nodes. Synchronize close with acquisition and
retain backing through the last dependent view, cursor or file. Independent
cursors can finish after view close. [Go
tar](https://pkg.go.dev/archive/tar#Reader) · [Go
ZIP](https://pkg.go.dev/archive/zip#NewReader)

#### Building the namespace

- [Tar](https://pkg.go.dev/archive/tar#Header) — Assemble ustar prefixes,
  consume GNU long names/links and apply member PAX `path`, `linkpath` and
  `size` before validation. Reject conflicting extensions. Decline global PAX
  and unsupported name, kind or layout semantics. Hide control records.
- [ZIP](https://go.dev/src/archive/zip/reader.go) — Use central name bytes
  directly, independently of host and Go path settings. With bit 11 set,
  require UTF-8 in the name and member comment. Otherwise preserve raw name
  bytes. Ignore Unicode path alternatives and avoid `zip.Reader.Open` cleaning.

| Member records | Image rule |
| --- | --- |
| Relative member name | Split on literal slash and validate each component as a core `Name`. Reject empty names, leading slash, NUL, repeated separators and interior `.` or any `..` component. Preserve case and Unicode spelling. In tar, backslash and colon are ordinary bytes. In ZIP, reject backslash and an initial ASCII drive-letter prefix. |
| Directory markers | Accept a final slash only on a directory and remove exactly that marker. For tar, accept one leading `./` on a member and either `.` or `./` as an explicit root directory. Test absolute and empty spellings before removing markers. Validate every remaining component, including an empty component left by an extra slash. An empty archive with valid framing exposes an empty root. |
| Missing parent records | Intern one directory per prefix. A single explicit directory record may supply metadata for that node before or after its children. It keeps its children and appears once in its parent. |
| Repeated name or incompatible kind | Reject the whole image on a second explicit record at the same canonical path, including two explicit root or directory records, or tar `x` and `./x`. Reject a non-directory at a required prefix in either record order, including a symlink with children. |

Updated tar histories need a separate overlay policy.

#### Member kinds and metadata

| Record kind | Visible result |
| --- | --- |
| Regular file or directory | `Lstat` and the parent’s listing agree on kind and metadata. Report stored mode bits only when the producer’s encoding defines them, even if they include write permission. The image grants read access independently. Report a timestamp at its recorded precision when its time basis is known. Synthetic directories carry unknown size, time, mode and principals. |
| Tar symlink or recognized Unix ZIP symlink | Return `KindSymlink`. Store the effective tar link text, or fully decode and CRC-check the ZIP link payload under the target-length limit at admission. `Readlink` returns those exact bytes, including dangling, relative and absolute targets. Core traversal yields `ErrSymlink`. Only the helper interprets target syntax and hop limits. |
| Tar hard link | Resolve the effective link name as a member name from the **archive root**. After all names are indexed, bind each link, including a forward reference, to its final regular-file object. Follow only hard-link records in this pass. Reject absent targets, cycles, symlink or directory targets, and hard-link records carrying data. Every alias reports the referent’s metadata and reads its bytes, including from a subview that contains only the alias. |
| Known FIFO or device record | List as `KindOther`. Opening it for reading returns `ErrNotSupported`. Keep all access inside the image. |
| Unsupported feature | Decline the image with `ErrNotSupported` for recognized features outside this profile, including sparse tar, encrypted or multi-disk ZIP, or an unsupported compression method. A solid archive such as 7z can use a bounded spool of the decoded block and member ranges. Qualify that layout separately before offering independent opens. [7z format](https://www.7-zip.org/7z.html) |

Tar `unix-uid` and `unix-gid` in an image-specific authority require explicit
mapping elsewhere. For ZIP interpret type and mode only under recognized
creator conventions. Directory markers must agree with explicit type bits.
Without type metadata infer files or slash-marked directories with unknown
mode. Directories have zero payload (verify decoded length and CRC even for
Deflate). Copy pointer-backed metadata independently.

#### Reads, rights and failure

| Read operation | Guarantee in this profile |
| --- | --- |
| `Open(Read)`, `RegularOnly`, `Coherent` | Admit regular files at any depth. Grant `Read + Coherent` on admitted regular files because every handle sees one immutable revision. On a read open, a directory gives `ErrIsDir`, a final symlink gives `ErrSymlink`, and unsupported special-file access gives `ErrNotSupported`. Each file has an independent stream offset. Callers serialize operations that share the stream cursor. |
| Tar, inflated tar, or ZIP Store | Report the checked logical size. Offer `Size`, `io.ReaderAt` and `io.Seeker` over the member only. For Store, first check equality of compressed and logical sizes and verify the complete member CRC before returning a handle, even for empty files. Cache successful verification against the immutable member. An overlong `ReadAt` returns the bytes available and `io.EOF` without crossing into padding or the next member. It preserves the stream cursor. |
| ZIP Deflate | Stream with a fresh decoder. Reject excess output before delivering it beyond the declared length. Verify the final compressed extent, decoded length and CRC through EOF. An early close releases the decoder without draining or certifying the unread suffix. The central directory supplies a declared size. The baseline reserves known size for checked lengths, so it reports `SizeKnown=false` for these files and returns `ErrNotSupported` from `Size`. It omits `io.ReaderAt` and `io.Seeker`. A separately qualified implementation can support all three after acquiring a bounded, verified decoded copy. |
| Mutations | For valid requests on a live image, deny `Open` with `Write` or `Create` (including `Read + Create`) with `ErrPermission` before lookup. On the view, implement policy denial for namespace and metadata mutations and for `CheckDirSync` and `SyncDir`. On the file, deny `Truncate`, `Sync` and `TryLockExclusive` with `ErrPermission`. A denied `WriteAtomic` consumes no input. Open files reject `Write` with zero bytes and `ErrPermission`, and omit `io.WriterAt`. Apply the existing validation, closure and absent-method rules. |

Use one identity domain per capture and one ID per regular node across all
aliases and views. [Copy](#single-file-copy) allows exclusive creation but
refuses cross-domain overwrite. ZIP EOF certifies length and CRC. Preserve
decoded counts and report terminal corruption immediately or on the next read.
Whole-file reads discard data, streaming copies may already have written it.
[CRC](https://go.dev/src/archive/zip/reader.go) catches accidental corruption.
Tar checks only headers.

`Limits{}` selects documented finite defaults. Before allocation or library
calls check arithmetic (including padding, offsets and `int64` conversions),
input and retained spool bytes, records including controls, nodes including
synthetic parents, name and metadata bytes, depth, link length and
per-member/total logical bytes. Enforce declarations and actual output. Count
each payload once but each alias as a node and name. Track visited hard links
and reuse resolved bindings.

Share live spool and concurrent decoder budgets across views. Failed
reservation gives `ErrLimit` without disrupting peers. Release on completion,
cancellation or close. Check context between chunks of both compressed input
and decoded output. Blocked caller reads may have to unblock first.

Record phase, member, budget and cause (including validation, checksum or
`io.ErrUnexpectedEOF`). `fsarchive.ErrFormat` covers malformed framing,
spellings, collisions, bad hard links, truncation and integrity errors.
`fsarchive.ErrLimit` covers budgets. Invalid options give
`gofs.ErrInvalidOptions`. Non-EOF source failure gives `nil / EffectNone` even
for archive sentinels. Preserve cancellation. Only absence in an admitted tree
gives `ErrNotExist`.

### Native construction and traversal

Share `LocalOptions` across OS-specific Go files. `OpenLocal` maps `""` to
`"/"` only at construction (process root on Linux/macOS, [drive
tree](#windows-virtual-root) on Windows). Otherwise require an absolute host
directory. Allow one final native separator, preserve volume roots and reject
redundant separators without cleaning. Document initial link handling and
anchor all later calls on the acquired handle.

Accept any filesystem exposed through the required interfaces. Document
assumptions, check API availability and handle failures per operation. Never
gate on filesystem names, magic values, tested deployments or unrelated
capabilities. No probes for filesystem honesty. [Go 1.24
`os.Root`](https://pkg.go.dev/os#Root) models binding but [permits in-root
relative links](https://go.dev/blog/osroot). Every native port, including
other Unix systems, must enforce no-follow through final use with scoped or
descriptor-relative primitives. Refuse unavailable guarantees.

#### Binding an open directory

Borrow the caller's directory authority even after moves. Never resolve
`dir.Name()`, reopen by host path, change CWD, read, seek or close the input.
Coordinate with close against descriptor reuse. Check kind and the same scoped
facilities as `OpenLocal`. Acquire an independent inheritance-protected
reference and fresh enumeration positions.

Nil gives `ErrInvalidOptions`, as does a zero `os.File` on Linux and macOS.
A supported backend returns `ErrClosed` for a closed file and `ErrNotDir` for
a non-directory. Unsupported modes give `ErrNotSupported`. Release references
on failure, preserving cleanup errors with a nil view and `EffectNone`.

Linux and macOS duplicate the live descriptor with close-on-exec and open
`.` relative to the duplicate. Linux uses scoped lookup and also supports
`O_PATH` directories. Test ordinary directories, regular and literal link
descriptors, close races, both close orders, independent cursors and original
markers across moves and name reuse before and after binding. Include
`O_PATH` where supported.

### Native regular-file opens

For `RegularOnly`, `Truncate` and `Coherent` (including helper use), prefer
kernel type enforcement or access to the inspected object. Otherwise on shared
trees use the following sequence.

1. Inspect literally. Reject links, directories and special files before
   stream access.
2. Open existing without following, creating or truncating. Preserve access
   and append. Use nonblocking and suppress controlling-terminal acquisition
   where possible.
3. Verify actual kind, restore blocking without disturbing other flags and
   check requested coherence. Close on any failure. Only return, read, write
   or truncate the verified regular handle.

A replacement regular file can win. A substituted FIFO can acquire a peer and
devices may react or block even on incidental open. `EffectNone` concerns
public changes only. Exclude special files or concurrent substitution if this
matters. Never weaken rights or traversal after denial, I/O error or
ambiguity. Only confirmed virtual absence permits exclusive insertion (no
second type lookup needed).

### Nested paths on macOS and Windows

Support nested paths wherever direct children work. Preserve rights, kinds,
no-follow, creation, atomicity and storage rules. Lack of a move guard alone
never warrants refusal.

Start each attempt at the bound root. Prefer one scoped operation, otherwise
walk literal directories, retaining parents through relative use and releasing
all temporaries. Guard against moves where possible and minimize exposure. A
detected pre-effect move permits bounded restart or `ErrConflict`. Never
replay an uncertain change.

Before selection a replacement can win. Afterwards a displaced ancestor can
carry lookup, binding, either rename operand, staging or cleanup outside the
tree, even to children added after the move. Document protection and exposure
intervals by operation. Strict callers must prevent competing moves. Use `Sub`
to follow the selected directory wherever it goes.

### Linux support at a glance

Assume other processes can rename entries, change rights and hold handles.
Scope existing selections and regular-file creation from the root. Hold both
parents for rename. Check [admission](#regular-file-admission), [syscall
availability](#linux-errors-and-capability-checks) and [storage
guarantees](#linux-file-handles-and-storage-guarantees) independently, even
within one view.

### Linux path resolution

Validate canonical host bytes including non-UTF-8. Bootstrap `/` with
`O_PATH | O_DIRECTORY | O_CLOEXEC`. Bind other roots like `Sub`. Reject
constructor links (`ErrSymlink`), verify the resolver even at `/` and release
bootstrap references unless transferred.

Use [`openat2`](https://man7.org/linux/man-pages/man2/openat2.2.html) with the
entire relative path and zero-initialized `open_how` (leave `mode` zero for
existing opens), `O_CLOEXEC` and `RESOLVE_BENEATH | RESOLVE_NO_SYMLINKS`
throughout retries. Reject magic-link traversal. Preserve length errors.
Splitting oversized operands changes authority.

| Request | Selection and result |
| --- | --- |
| `Sub` | Use `O_PATH \| O_DIRECTORY` on the full path. For `Sub("/")`, use an independent close-on-exec fd reference to the current directory. Search and read permission are checked as required by later operations. |
| `OpenDir` | Open a fresh `O_RDONLY \| O_DIRECTORY` description. At the root, open the literal internal name `.` relative to the bound fd. Duplicating a readable fd would share its directory offset. |
| `ReadDir` | Consume the selected cursor. Omit dot entries, copy raw name bytes and buffer unused records. For `DT_UNKNOWN` or additional fields, use `fstatat(cursorFD, basename, …, AT_SYMLINK_NOFOLLOW)`. Build one entry from one metadata observation. Skip a child that disappeared before inspection and keep reading to fill a batch or reach EOF. Retain uninspected names on cancellation. Latch other failures under the [cursor contract](#directory-enumeration). [Linux directory entries](https://man7.org/linux/man-pages/man3/readdir.3.html) |
| `Lstat`, `Readlink` | Select with `O_PATH \| O_NOFOLLOW`. This combination returns a descriptor for a final link itself. Inspect the fd with `statx` and `AT_EMPTY_PATH` or an equivalent descriptor stat. For a link, use `readlinkat(fd, "", …)`. Grow a full buffer and use the returned byte count. At the root, stat the bound fd directly. `Readlink("/")` gives `ErrNotSymlink`. [Reading a link](https://man7.org/linux/man-pages/man2/readlink.2.html) |
| `Chmod`, `Chown`, `SetModTime` | Select as for `Lstat`. Use a supported fd operation on that object. Use empty-path operations where supported. Examples are `fchmodat2` with `AT_EMPTY_PATH`, `fchownat` with `AT_EMPTY_PATH \| AT_SYMLINK_NOFOLLOW` and native `-1` for an omitted principal, and `utimensat` with the corresponding literal-entry flags and `UTIME_OMIT` for access time. Ordinary Linux symlink permissions are fixed. Check kernel support for each flag combination. [Mode](https://man7.org/linux/man-pages/man2/fchmodat.2.html) · [Owner](https://man7.org/linux/man-pages/man2/fchownat.2.html) · [Times](https://man7.org/linux/man-pages/man2/utimensat.2.html) |

Under the lifetime lock acquire independent references (`F_DUPFD_CLOEXEC`).
Detach once on close. Release locks before callbacks and report cleanup. Each
file owns a fresh description. Stop new calls, settle active I/O under
documented policy and release description-owned locks before successful close.
Acquire close-on-exec atomically. Hide raw fds and embedded `*os.File`. [Never
retry close](https://man7.org/linux/man-pages/man2/close.2.html) on a
potentially recycled fd.

### Opening a Linux file

Retain the validated root. Select `O_RDONLY`, `O_WRONLY` or `O_RDWR` with
`O_CLOEXEC`, `O_NOCTTY` and requested `O_APPEND` on supporting storage.

| Requested open | First action | When the call may change the file or its name |
| --- | --- | --- |
| Existing only | Select the full path from the receiving root. Linux applies the regular-file checks below to every stream. | Omit `O_TRUNC` during acquisition. Once the selected fd satisfies the requested guarantees, apply `ftruncate(fd, 0)` on that same writable fd if requested. |
| `Create + Exclusive` | Check the parent and the creation policy. Pass the full relative path to scoped `openat2` from the view root with `O_CREAT` and `O_EXCL`. | The insertion claims the slot and creates a regular file with its initial access policy. A confirmed occupied slot gives `ErrExist`, including a dangling link. |
| `Create` without `Exclusive` | Try the existing-file branch first. Valid creation settings have no effect there. | Only `ErrNotExist` from **virtual entry selection** permits an insertion attempt. Resolve the parent from the original root. Apply the exclusive branch under the slot rules. On a confirmed collision, return to existing-file selection within the call’s retry budget. |

Transfer one description. Account for insertion or truncation on later
failure. Never unlink a possibly reused spelling to compensate.

### Regular-file admission

Apply [native checks](#native-regular-file-opens) to every stream in this
order. Require `S_IFREG` via descriptor stat. Go zero type bits alone are
insufficient.

| Mechanism | Selection and access |
| --- | --- |
| Kernel type check | Prefer scoped `openat2` with `OPENAT2_REGULAR` in the 64-bit `how.flags`. A successful open grants the requested access. On `EFTYPE`, a fresh scoped literal selection can identify an observed directory or special file. If it selects a regular file, retry the type-checked acquisition within the same budget. [openat2(2)](https://man7.org/linux/man-pages/man2/openat2.2.html) |
| Reopen a pinned regular file | Select the full virtual path once with scoped `O_PATH` and `O_NOFOLLOW`. Check the type on the pinned fd. For a regular file, hold the fd live through a trusted reopen that obtains a fresh description of **that object** with the requested access. Omit create, exclusive and truncate flags. Apply any requested truncation on the resulting description. A rename or unlink after selection leaves the pin valid. [Linux reopen helper](../native/local_reopen_linux.go) |
| Check before and after opening | When pinned reopening is unavailable, use the regular-file observation on the pin as the preliminary check. Open the full name again with `O_NONBLOCK`, `O_NOFOLLOW` and `O_NOCTTY`, omitting creation and truncation. Check the type on the resulting fd. Clear only `O_NONBLOCK` on an accepted regular file. [Linux open(2)](https://man7.org/linux/man-pages/man2/open.2.html) |

For [procfs reopen](https://man7.org/linux/man-pages/man5/proc_pid_fd.5.html),
verify the calling task's descriptor directory and protect the numbered entry
against substitution. If detached cloning fails, the host must prevent mount
changes there through open. Pass only a live regular fd and internal flags.
Recheck caller access. Plain `dup` lacks stream access. Comparing device/inode
across reopen can reject legitimate copy-up. Only confirmed facility absence
permits fallback. Propagate denials, unexpected validation and I/O errors.
Unsupported file operations do not prove procfs absence. [Go
precedent](https://pkg.go.dev/github.com/cyphar/filepath-securejoin/pathrs-lite#Reopen)

### Linux namespace mutations

For exclusive and nonexclusive creation, check the parent for traversal
errors, close that descriptor and submit the entire relative operand from the
original root. Prior moves may select a replacement or fail. During the
syscall a parent can move outside before insertion, even on error. Later
ancestry checks cannot undo exposure.

Support nested changes wherever direct operations work. Prefer scoped whole
paths, otherwise hold each
[parent](https://man7.org/linux/man-pages/man2/open.2.html) selected via
scoped `openat2` with `O_PATH | O_DIRECTORY` through relative use. Reuse a
common parent, release all references, guard moves where possible and minimize
the interval. Apply the [nested move and retry
rules](#nested-paths-on-macos-and-windows) including staging and cleanup. Held
parents resist replacement at the old spelling but can themselves move.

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

### Linux errors and capability checks

Read without search may admit `OpenDir` yet fail child inspection. Latch
`ErrPermission` on single denial. Keep original directory `Path` and child
`Component` when representable even with concurrent moves or enumeration
error. Restore access and retry on a fresh cursor.

Probe baseline scoped `.` without effects (Linux 5.6). Missing syscall or
required resolver flag gives `ErrNotSupported` at construction. Probe
[`OPENAT2_REGULAR`](https://man7.org/linux/man-pages/man2/openat2.2.html)
(documented from 7.2) separately on known regular or directory mismatch. Scope
results to the execution environment including syscall filters. Check storage
assumptions and authority independently.

| Where the error arose | Portable interpretation |
| --- | --- |
| Scoped traversal | `ELOOP` from no-symlink resolution gives `ErrSymlink`. `EXDEV` from the scope check gives `ErrEscape`. Map a path operation’s `ENAMETOOLONG` to `ErrNameTooLong` and preserve the native cause. |
| Create, remove or rename | A confirmed `EEXIST` gives `ErrExist` for exclusive create or no-replace rename. For nonempty directory removal or replacement, the applicable `ENOTEMPTY` or equivalent means `ErrNotEmpty`. |
| Rename between mounts | Native rename `EXDEV` gives `ErrCrossDevice`, including between distinct mount points backed by the same filesystem. |
| Denial or failure | Map an access denial (`EACCES`, `EPERM`, or a read-only mount rejecting a write) to `ErrPermission` and preserve the native cause. Resource exhaustion, I/O failure and ambiguous `EINVAL` retain their cause. Interpret `EINVAL` as unavailable functionality only for a validated, otherwise unambiguous request. A directory move below itself is an invalid path. |
| Retry or cancellation | Use one finite retry budget for a public open, shared by lookup, type classification and confirmed nonexclusive-create collisions. Check cancellation between attempts and preserve the resolver flags on every new selection. On exhaustion, return the last classified cause. Repeated confirmed insert collisions on a nonexclusive open give `ErrConflict`. Only a confirmed pre-effect outcome permits retry. After a committed syscall, return its result. An uncertain remote-mounted mutation, including an NFS rename, ends the call without replay. [Linux rename failures](https://man7.org/linux/man-pages/man2/rename.2.html) |

Preserve exhausted `EAGAIN`. Only virtual absence permits creation. For
`ENOENT`, missing reopen support permits checked name access, missing internal
fd is operational failure. Confirm subsequent stream-open absence with a
scoped literal lookup before insertion.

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

Require scoped literal lookup, accurate kinds, stable descriptors, independent
offsets, complete unchanged listings and restorable fallback flags. Require
atomic exclusive insertion even for nonexclusive creation. Inode stability
across time is unnecessary for streams. Simulated network append may lose
writes. Layered copy-up may strand readers on lower objects. Track access,
append, closure and lock state per description. Match concrete method sets to
granted rights.

| API | Linux implementation and condition for offering it |
| --- | --- |
| Stream, seek and positioned I/O | Use ordinary reads/writes, `lseek` where meaningful, and `pread` / `pwrite` for independently positioned I/O. Keep any transferred byte count when returning an error. Return EOF for a nonempty read at end of file and a non-nil error on a short write. Omit `io.WriterAt` for append handles. Linux `pwrite` on an `O_APPEND` description can append even when given offset zero. Require a mount with correct concurrent append semantics before offering append. [Positioned I/O](https://man7.org/linux/man-pages/man2/pread.2.html) · [Append](https://man7.org/linux/man-pages/man2/open.2.html) |
| `Size`, `Truncate`, `Coherent` | Use `fstat` for logical length on storage with an authoritative `st_size`. Use `ftruncate` on the selected writable descriptor for open-time truncation, including in append mode. Use the same descriptor for later resizing, preserving the offset and any `O_APPEND` setting. Grant coherent opens only when participating handles, including independent clients, observe completed writes and length changes under the [visibility contract](#cross-handle-visibility). A pseudo-file can report regular-file type without a meaningful length. |
| `Identity` | On a qualified local filesystem, encode the device and inode from `fstat` in a domain shared by views that can compare those identifiers. Compare while both handles are live. A per-view token breaks alias detection. OverlayFS inode behavior depends on its layers and configuration. If copy-up or aliases break the required equality, decline identity there and preserve any copy destination. [Inodes](https://man7.org/linux/man-pages/man7/inode.7.html) · [OverlayFS inode properties](https://docs.kernel.org/filesystems/overlayfs.html) |
| `TryLockExclusive` | On a qualified local filesystem, use `flock(fd, LOCK_EX \| LOCK_NB)` on the dedicated writable regular file. Serialize acquisition and close for that handle. Record ownership after success and return `ErrLocked` on reacquisition by the same handle. Native `flock` accepts that reacquisition. Map contention on another description to `ErrLocked`. Closing the final reference releases the lock. Keep private duplicates from outliving the owner. NFS and SMB mount settings can change the exclusion domain. [Linux flock](https://man7.org/linux/man-pages/man2/flock.2.html) |
| `Sync` | Use `fsync` on the opened writable regular file where the documented store honors the persistence contract. Retain a reported writeback failure, such as delayed `EIO` or `ENOSPC`, for this handle. A subsequent sync on the same handle must still report that failure if it could cover lost data. [Linux file sync](https://man7.org/linux/man-pages/man2/fsync.2.html) |
| `CheckDirSync`, `SyncDir` | On a qualified persistent store, acquire an independent readable directory description for `.` on the bound fd **before returning a sync-capable view**. Hold it for the view’s lifetime. Preflight checks rights, support and any recorded writeback error. It issues no barrier. Serialize barriers on this description, call `fsync`, and retain any reported writeback failure for the view. A search-only directory view can still serve authorized path calls and reports the applicable denial on sync. An `O_PATH` descriptor cannot issue the barrier. [Directory sync](https://man7.org/linux/man-pages/man2/fsync.2.html) · [Linux writeback errors](https://docs.kernel.org/filesystems/vfs.html#handling-errors-during-writeback) |

Serialize sync with recording writeback errors. [Error
cursors](https://docs.kernel.org/filesystems/vfs.html#handling-errors-during-writeback)
can advance on report, are shared by duplicates and cannot be reconstructed by
fresh descriptions. Require coverage through the view lifetime. Volatile
storage may support coherence and locks despite no persistence even on
successful `fsync`. Record mount options, clients, durability boundary and
identity across rebinding. [SSHFS](#direct-sftp-and-mounted-sshfs) especially
needs evidence that aliases share a number and distinct live objects differ.

### macOS support at a glance

Use bound descriptors for direct and [nested
paths](#nested-paths-on-macos-and-windows), [verified
handles](#opening-a-macos-file) for overwrites and copy sources, and
[volume-specific checks](#macos-publication-and-storage) for no-replace,
publication and persistence.

### macOS root and handle lifetime

Validate canonical host bytes as on Linux. Bootstrap the host root
close-on-exec. Select other roots relative to it with
`O_DIRECTORY | O_NOFOLLOW_ANY | O_CLOEXEC`, or walk single directory
components with `O_NOFOLLOW`. Reject even system alias links (`ErrSymlink`).
Refuse if neither works. Transfer or close the bootstrap reference and discard
host spelling.

Prefer qualified `O_SEARCH` anchors. Document any extra bind-time read
permission for `O_RDONLY`. `Sub("/")` may use `F_DUPFD_CLOEXEC`. Open `.`
readably for independent root scans. Acquire private references under the
lifetime lock. Release the lock before callbacks. Detach references on close,
finish active file operations before successful close and report cleanup
failures with caller paths.
[Darwin open(2)](https://keith.github.io/xcode-man-pages/open.2.html) ·
[Darwin fcntl(2)](https://keith.github.io/xcode-man-pages/fcntl.2.html)

Prefer `O_NOFOLLOW_ANY` with `O_RESOLVE_BENEATH` where supported. Otherwise
walk directory-only `openat` basenames with `O_NOFOLLOW | O_CLOEXEC`. Use read
snapshots or guard both chains where possible. Late `F_GETPATH` cannot
establish earlier scope. Walk individually if necessary to reject
`/report/..namedfork/rsrc` below a file (`ErrNotDir`) while allowing real
`..namedfork` directories.
[XNU pathname lookup](https://github.com/apple/darwin-xnu/blob/main/bsd/vfs/vfs_cache.c)
·
[Darwin open(2)](https://keith.github.io/xcode-man-pages/open.2.html) ·
[XNU open implementation](https://github.com/apple-oss-distributions/xnu/blob/main/bsd/vfs/vfs_vnops.c)

### macOS operations

`d` is a live parent (or root), `n` one validated basename. Hold the source
parent while selecting destination from the original root and retain both
through rename.

| Request | Darwin operation and result |
| --- | --- |
| `Lstat`, `Readlink` | At the root use `fstat(d)` or return `ErrNotSymlink` for link reading. For a child use `fstatat(d, n, …, AT_SYMLINK_NOFOLLOW)` or `readlinkat(d, n, …)`. Grow a full link buffer and repeat the literal read. Return exactly the bytes from the final call. A disappeared entry gives `ErrNotExist` and a non-link gives `ErrNotSymlink`. [Darwin stat(2)](https://keith.github.io/xcode-man-pages/stat.2.html) · [Darwin readlink(2)](https://keith.github.io/xcode-man-pages/readlink.2.html) |
| `Sub`, `OpenDir` | Open a child with a directory-only, no-follow operation. A selected link gives `ErrSymlink` and a regular file gives `ErrNotDir`. Use a fresh readable description per cursor. If a whole-path open has been qualified, choose `O_NOFOLLOW_ANY` as its symlink policy. XNU rejects that flag combined with `O_NOFOLLOW`. [XNU open implementation](https://github.com/apple-oss-distributions/xnu/blob/main/bsd/vfs/vfs_vnops.c) |
| `Dir.ReadDir` | Consume native entries in batches. Skip dot entries and copy the names. For child metadata use a single literal status observation relative to the cursor fd. If the child disappears during inspection, continue. Returned `Info` owns its values. Retain uninspected records across cancellation. A terminal read error follows any already-delivered entries under the [cursor contract](#directory-enumeration). A Go `DirEntry.Info` that lazily stats a saved pathname would inspect a different parent after a move. [Go Unix directory entry implementation](https://go.dev/src/os/file_unix.go) |
| `Mkdir`, `CreateSymlink` | Use `mkdirat(d, n, mode)` or `symlinkat(target, d, n)` after qualifying the creation settings. An occupied slot gives `ErrExist`. Keep the link target's original bytes, including any leading slash or `..`. |
| `Remove` | Use `unlinkat(d, n, 0)` for a non-directory or `unlinkat` with `AT_REMOVEDIR` for a directory. The kernel checks emptiness. A literal kind observation can choose the form. On a confirmed type mismatch, reselect within the retry budget. Preserve a real denial. A final link is removed as an entry. [Darwin unlink(2)](https://keith.github.io/xcode-man-pages/unlink.2.html) |
| `Rename` | Handle exact-path no-ops first. Use `renameatx_np` with `RENAME_EXCL` for no-replace on a qualified volume, and `renameat` for replacement where the [rename table](#rename) holds. Supply one live parent descriptor and basename per operand. Move a source link literally. A destination link occupies its slot. See the [name-equivalence rules](#macos-names-and-creation-security) before enabling either form. [Darwin rename(2)](https://keith.github.io/xcode-man-pages/rename.2.html) |
| `Chmod`, `Chown`, `SetModTime` | Apply the change to the bound root or the literal child. Use a qualified `fchmodat` or `fchownat` with `AT_SYMLINK_NOFOLLOW`. For `Chown` use one call and native `-1` for an omitted field. Where supported, `setattrlistat` with `FSOPT_NOFOLLOW` and only `ATTR_CMN_MODTIME` preserves the access time. If the volume cannot update the link's own metadata, decline before changing either object. [Darwin symlink(7)](https://man.freebsd.org/cgi/man.cgi?manpath=macOS+26.7&query=symlink&sektion=7) · [Darwin setattrlist(2)](https://keith.github.io/xcode-man-pages/setattrlist.2.html) |

Qualify flags per call. `AT_SYMLINK_NOFOLLOW_ANY` can allow literal final
links with `fstatat`. `readlinkat` has no flags. Whole-path rename must
preserve both literal leaves while rejecting intermediate links. Beneath
checks cover only the suffix below their starting descriptor.

### Opening a macOS file

Hold the anchor. Choose one access mode, `O_NOFOLLOW` for basename or
`O_NOFOLLOW_ANY` for whole path, `O_CLOEXEC`, `O_NOCTTY` and requested
`O_APPEND`. Document ordinary special-file support and blocking.

| Requested open | Selection | First allowed effect |
| --- | --- | --- |
| Existing, ordinary stream | Use `openat(d, n, flags)` without create or truncate. Reject a final link. If a readable open selects a directory, close the fd and return `ErrIsDir`. | Return the selected description with its granted access and append mode. |
| Existing with `RegularOnly`, `Truncate` or `Coherent` | Prefer a native type check or pinned acquisition. Otherwise inspect the literal entry with `fstatat` and `AT_SYMLINK_NOFOLLOW`. For a regular entry, use the no-follow open above with `O_NONBLOCK`, without create or truncate. | Verify the selected fd with `fstat`, clear `O_NONBLOCK` and check any requested coherence. For open-time truncation, call `ftruncate(fd, 0)` only on this writable description. |
| `Create + Exclusive` | For a possible insertion, establish creation security, requested append/coherence semantics and other required guarantees from the parent and store first. Use one `openat` with `O_CREAT` and `O_EXCL`. An occupied slot gives `ErrExist`, including a dangling link. | A successful insertion creates a known regular file and returns its open description, without a second lookup. |
| `Create` without `Exclusive` | Try existing selection first. Valid creation settings are ignored on this branch. Only absence at the virtual leaf permits exclusive insertion. On a confirmed insertion collision, repeat existing selection. | Existing-file changes and new insertion follow their respective rows. A capability error, permission denial or failed post-open check never authorizes insertion. |

Apply [native admission](#native-regular-file-opens) even with stable parents.
Clear only `O_NONBLOCK` using `F_GETFL` and `F_SETFL`. Share a finite retry
budget, checking cancellation between attempts. Exhausted insertion collisions
give `ErrConflict`. Honor completed mutations despite late cancellation.
Preserve native failures and effects, close descriptors without unlinking by
old name and never replay uncertain provider results.

### macOS names and creation security

[APFS](https://developer.apple.com/library/archive/documentation/FileManagement/Conceptual/APFS_Guide/FAQ/FAQ.html)
requires valid UTF-8 for creation and preserves spelling. Case sensitivity
varies. Even sensitive volumes can alias composed and decomposed forms.
Preserve actual enumeration bytes and distinguish unrepresentability from
length limits.

Validate identical paths without native rename. Preserve stored spelling on
alias replacement and both hard-link bindings. No-replace at an alias gives
`ErrExist`. Require volume-correct parent equivalence or decline ambiguous
spelling changes before submission. Neither unguarded stats nor case flags or
`strings.EqualFold` suffice for rename, mount routing, shadowing, enumeration
or protection.

Request `0666`/`0777` by default and honor explicit `0000` without changing
umask. File and directory ACL inheritance can differ. Volumes can ignore
ownership. Require complete security at first exposure, beyond a one-time
mutable ACL check. Distinguish ACL, immutable, append-only and read-only
denials from unsupported guarantees.
[Apple filesystem permissions](https://developer.apple.com/library/archive/documentation/FileManagement/Conceptual/FileSystemProgrammingGuide/FileSystemDetails/FileSystemDetails.html)
·
[Apple ownership checks](https://developer.apple.com/library/archive/documentation/Security/Conceptual/AuthenticationAndAuthorizationGuide/Permissions/Permissions.html)

Map kinds and modes explicitly. Copy decimal UID/GID under the proper
authority and scheme. Validate domain, native range and reserved unchanged
values. Unmappable gives `ErrNotSupported`, denied assignment `ErrPermission`.

### macOS publication and storage

Qualify runtime and both volumes. With `ATTR_VOL_CAPABILITIES`, require both
`valid` and `capabilities` for `VOL_CAP_INT_RENAME_EXCL` at
`VOL_CAPABILITIES_INTERFACES`. Honor actual collisions, `EXDEV`
(`ErrCrossDevice`) and I/O errors.
[Darwin rename(2)](https://keith.github.io/xcode-man-pages/rename.2.html) ·
[Apple volume capabilities](https://developer.apple.com/library/archive/documentation/System/Conceptual/ManPages_iPhoneOS/man2/getattrlist.2.html)

Require a single destination transition for `RenameAtomic`. `RENAME_SWAP`
leaves the old destination at source. For vacant `WriteAtomic` stage privately
on-volume with requested security and publish no-replace. Qualify
[replacement](#publishing-an-atomic-write) separately because ordinary rename
carries source security.

| Open-file or directory operation | Darwin implementation and evidence required |
| --- | --- |
| Stream, `Seek`, `ReadAt`, `WriteAt` | Each independent open owns a fresh file description. Use `lseek` where supported and `pread` or `pwrite` for positioned I/O. The Go method set follows [granted access](#opening-writing-and-closing). Omit `io.WriterAt` on read-only and append handles. Preserve counts on partial transfers and report a short write as an error. |
| `Size`, `Truncate`, `Coherent` | Use `fstat` for an authoritative regular-file length and `ftruncate` on the selected writable handle, including in append mode. Preserve the stream position and append setting. Grant coherent opens only where independent participating clients observe completed data and length changes, including append at a reader's former EOF. |
| `Identity` | On a qualified local store, derive the object key from `fstat` on the live fd, using the full device and inode values in a common identity domain. All views comparing the same backing objects need that domain. Hard links compare equal and independently mutable APFS clones compare distinct. Keep comparisons within the issuing handles' lifetimes. [Darwin stat(2)](https://keith.github.io/xcode-man-pages/stat.2.html) · [Darwin clonefile(2)](https://keith.github.io/xcode-man-pages/clonefile.2.html) |
| `TryLockExclusive` | On a qualified writable regular file, use `flock` with `LOCK_EX` and `LOCK_NB`. Serialize acquisition and close. Map contention (`EWOULDBLOCK`) and reacquisition on an already-owning handle to `ErrLocked`. Account for duplicated and fork-inherited references when qualifying last-close and owner-death release. Keep the locked description private to the owner. Qualify same-process, cross-process and, for shared storage, cross-client exclusion. [Apple flock(2)](https://developer.apple.com/library/archive/documentation/System/Conceptual/ManPages_iPhoneOS/man2/flock.2.html) · [Apple close(2)](https://developer.apple.com/library/archive/documentation/System/Conceptual/ManPages_iPhoneOS/man2/close.2.html) |
| `Sync` | On qualified storage, use the documented stable-storage barrier for the selected file, including `F_FULLFSYNC` where required. `F_BARRIERFSYNC` orders writes and does not establish that earlier data is durable at return. Propagate a failed full flush. A weaker retry cannot turn it into successful power-loss durability. [Darwin fsync(2)](https://keith.github.io/xcode-man-pages/fsync.2.html) · [Darwin fcntl(2)](https://keith.github.io/xcode-man-pages/fcntl.2.html) |
| `CheckDirSync`, `SyncDir` | Qualify the pair independently on the bound directory. Preflight is side-effect-free. The barrier must cover immediate entry changes, including those made through other handles since this view was acquired. An available file flush or a successful directory syscall alone cannot establish that scope. Without a documented barrier and failure model, decline the pair. [Directory barrier contract](#syncing-file-contents-and-directory-entries) |

Qualify per selected store (APFS, removable, SMB), runtime flags and rights
separately. Test each no-follow flag on links and ordinary entries and retain
constraints across retries. No-follow `ELOOP` gives `ErrSymlink`, confirmed
beneath `ENOTCAPABLE` gives `ErrEscape`. Interpret `EINVAL` by operation.
`EACCES`, `EPERM` and write `EROFS` give `ErrPermission`. Preserve native
cancellation, resource, length and I/O causes.

### Windows support at a glance

`C:\data\report` appears as `/diskC/data/report`, `/data/report` after
`Sub("/diskC")`, or `/report` after binding `C:\data`. [Nested
calls](#nested-paths-on-macos-and-windows) can continue through moved
ancestors. Qualify [reparse
handling](#windows-roots-names-and-reparse-points), [file
opens](#opening-a-windows-file) and other [provider
capabilities](#windows-release-cases) independently.

### Windows virtual root

Capture visible letters including mapped drives and bind their roots at
construction. Fail on enumeration error. Keep unavailable drives visible,
returning the recorded binding error on descent or drive acquisition. Never
reopen on reassignment. Refresh only via new construction.

Match exactly `disk` plus uppercase ASCII letter at the first component.
`/diskc`, `/diskC-old` and absent drives give `ErrNotExist`. Neither
`/C:/work` nor `/C:\work` selects a drive. No current-drive fallback. Nested
`diskD` is ordinary on C.

Report root as `KindDirectory` with unknown optional metadata. Independent
cursors list each drive once as a directory agreeing with `Lstat`. `Sub("/")`
independently retains the table. Drive subviews rebase one root. Release
handles at last reference.

Apply [root rules](#core-interfaces), deny root metadata changes and reject
all immediate slot changes after validation and lifetime checks
(`ErrPermission / EffectNone`), including create opens, either rename operand
even if identical, and atomic operations before staging or input. Report
drives as `Info.MountProtected` in listings, lookups and rebased views.
Default recursive removal stops before descent. Native rules govern drive
contents. Cross-drive rename gives `ErrCrossDevice` without changes.

### Windows roots, names and reparse points

For canonical `C:\` or `C:\work` (one optional trailing backslash), bind the
drive first. Resolve the remainder without reparse traversal, in one call or a
literal walk. Reject constructor links and junctions (`ErrSymlink`), relative
and drive-relative paths, dots, redundant separators, raw devices and NT
prefixes (`ErrInvalidPath`), UNC (`ErrNotSupported`). Include mapped drives.
Release bootstrap handles.
[Windows namespaces](https://learn.microsoft.com/en-us/windows/win32/fileio/naming-a-file)
·
[Go's Windows relative opens](https://go.dev/src/internal/syscall/windows/at_windows.go)

Encode UTF-8 scalars as counted UTF-16 without case or Unicode changes. Apply
the same checks to listings. `ErrInvalidName` covers invalid UTF-8, unpaired
surrogates, backslash, colon/alternate streams, `<`, `>`, `"`, `|`, `?`, `*`,
U+0001–U+001F, trailing space/period and case-insensitive DOS devices
including extensions (`NUL.txt`, `COM¹.log`, `CONIN$`, `CONOUT$`). Check
provider limits in UTF-16 units. Preserve length causes.
[Windows naming rules](https://learn.microsoft.com/en-us/windows/win32/fileio/naming-a-file)

Use `NtCreateFile` with `OBJECT_ATTRIBUTES.RootDirectory` and one validated
relative name. Inspect via `FILE_OPEN_REPARSE_POINT` and
`FileAttributeTagInfo`. Qualify `OBJ_DONT_REPARSE` per disposition and
provider for data opens and construction. Clarify ambiguous rejection by
side-effect-free literal selection in scope. Preserve constraints on retries.
Leaf flags alone cannot guard ancestors. Never rebuild host paths.

| Object selected literally | Metadata and traversal |
| --- | --- |
| Untagged disk file or directory | Return `KindFile` or `KindDirectory` once the handle and provider establish that kind. An ordinary file in a parent position gives `ErrNotDir`. |
| `IO_REPARSE_TAG_SYMLINK` or `IO_REPARSE_TAG_MOUNT_POINT` (junction or mounted folder) | Treat as `KindSymlink` for stat and enumeration, including when the directory attribute is set. Stream open, directory open, subview acquisition and traversal through it give `ErrSymlink`. Exclusive creation at its name gives `ErrExist`. |
| Other tag, including a cloud placeholder or an unrecognized tag | Report `KindOther`. A classified non-directory in a parent position gives `ErrNotDir`. A request for its data gives `ErrNotSupported`. Read metadata without resolving the entry or hydrating its contents. If even literal inspection is unavailable, propagate the refusal. |

Read literal reparse data, validate lengths, offsets and relative flag and use
the substitute name. Map `../assets/logo` reversibly through native UTF-16
separators, retaining trailing separators and components. Reject literal
backslashes, invalid UTF-8, NUL, drive/device prefixes and absolute forms
lacking lossless view interpretation. Never translate absolute targets by
drive table. Unrepresentable targets give `ErrInvalidLink` on creation. On
read, junctions, unpaired surrogates and other unsupported representations
give `ErrNotSupported`. Confirmed non-links give `ErrNotSymlink`.

Use a relative native operation or private reparse staging and no-replace
publication. Expose only a complete secured link. Default to file, honor
`Directory` even dangling, never probe. Expand only through the receiving
view. Distinguish privilege denial, collision and missing primitive.
[Windows reparse data](https://learn.microsoft.com/en-us/windows-hardware/drivers/ddi/ntifs/ns-ntifs-_reparse_data_buffer)
·
[Windows reparse tags](https://learn.microsoft.com/en-us/windows/win32/fileio/reparse-point-tags)
·
[Symbolic link data](https://learn.microsoft.com/en-us/openspecs/windows_protocols/ms-fscc/b41f1cbf-10df-4a47-98d4-1c52a833d913)

Use backing lookup rules throughout. List each long name once. Support
case-sensitive and insensitive directories and 8.3 aliases. Refuse mounts
unable to route, shadow and protect aliases through policy and short-name
changes. Folding or initial enumeration cannot suffice.
[Per-directory case sensitivity](https://learn.microsoft.com/en-us/windows/wsl/case-sensitivity)
·
[Windows long and short names](https://learn.microsoft.com/en-us/windows/win32/fileio/naming-a-file)

### Windows handles and directory cursors

Use noninheritable anchors with traversal and attribute rights. Distinguish
`FILE_TRAVERSE` from `FILE_LIST_DIRECTORY`. Request listing for cursors and
document any bind-time requirement. Retain before unlocking, detach once,
settle or safely transfer outstanding work and balance references. Hold
buffers, events and `OVERLAPPED` through completion even after cancellation.

Query root metadata directly. Use fresh handle-based scans (e.g.
`NtQueryDirectoryFile` with `ReparsePointTag`). Duplicates share position. If
independent reopen is unavailable, serialize restarted scans on a listable
anchor and snapshot per cursor. Never glob the old name.
[Directory queries](https://learn.microsoft.com/en-us/windows-hardware/drivers/ddi/ntifs/nf-ntifs-ntquerydirectoryfile)
·
[Extended directory records](https://learn.microsoft.com/en-us/windows/win32/api/winbase/ns-winbase-file_id_extd_dir_info)
·
[DuplicateHandle](https://learn.microsoft.com/en-us/windows/desktop/api/handleapi/nf-handleapi-duplicatehandle)

Decode complete records by byte length and offsets. Handle undersized buffers
without truncation or skipping. Omit dots, copy names and metadata before
reuse, retain surplus through cancellation and latch decode/native errors per
[cursor rules](#directory-enumeration). Leave unavailable fields unknown. For
missing tags inspect literally relative to the cursor even after moves, using
one consistent observation. Skip vanished children.

Prefer one qualified root-relative `NtCreateFile`. Otherwise inspect every
directory tag before descent. Never traverse unknown tags. Where effective
hold both chains with traverse access and omit `FILE_SHARE_DELETE` through
native completion even on cancellation. Test preexisting handles, replacement,
reparse changes and provider checks (attributes-only handles may be exempt).
Preserve ACL and sharing failures. Document remaining move exposure.
[Windows share-access checks](https://learn.microsoft.com/en-us/openspecs/windows_protocols/ms-fsa/8c0e3f4f-0729-49f4-a14d-7f7add593819)

### Opening a Windows file

Check ACL and
[sharing](https://learn.microsoft.com/en-us/windows/win32/api/fileapi/nf-fileapi-createfilew)
separately on each acquisition. Allow compatible readers, writers and deleters
unless guarding. Sharing grants no I/O rights.

| Request | Native decision |
| --- | --- |
| Existing file | Select with `FILE_OPEN` and no overwrite, supersede or delete disposition. Grant the requested data access on the selected object. A link gives `ErrSymlink`, a directory gives `ErrIsDir`. An ordinary write starts at zero and preserves the old tail until a write or explicit resize changes it. |
| `RegularOnly`, `Coherent` or `Truncate` | Prefer native type enforcement or a metadata handle with data access to that same object. Otherwise inspect the literal child first, then request data access with a no-reparse `FILE_OPEN` relative to the bound parent. Verify the opened handle identifies a regular file and its ordinary unnamed data stream. Check all requested guarantees before truncating **that handle**. |
| `Create + Exclusive` or `Mkdir` | Issue one relative `FILE_CREATE` for a new non-directory file or directory as appropriate, with the complete creation descriptor. Request the file handle's final access rights in that operation, including for `Read + Create`. The parent authorizes insertion. The new handle exposes only the granted Go access directions. A confirmed occupied slot, even a dangling link or directory, gives `ErrExist`. Qualify the requested flags on the parent before insertion. |
| Nonexclusive `Create` | First try the nondestructive existing-file path. Valid creation settings have no effect on an existing entry. After confirmed absence, preflight the creation guarantees and issue `FILE_CREATE`. Retry selection only after confirmed insertion collision, within a bounded budget and the live context. Exhausted collision retries give `ErrConflict`. |
| `Append` | Use native append placement for each write on the selected regular file, e.g. `FILE_APPEND_DATA` without `FILE_WRITE_DATA` on qualified local storage. Preserve requested read access. Combine with open-time truncation only if both can be enforced on the selected file, otherwise refuse the combination before mutation. Omit `io.WriterAt`. On a read/write handle the next read must start just after this handle's append. A later size query can include peer appends and skip unread bytes. Apply the [handle resize rules](#windows-file-io-and-storage-guarantees) to later truncation. Seeking to EOF before each write leaves a race between appenders. |

`FILE_NON_DIRECTORY_FILE` admits devices and volumes. Apply [native
checks](#native-regular-file-opens) and all name, stream and reparse
restrictions on both selections. Close unverified handles. Refuse unavailable
checks. After insertion or truncation preserve operational and cleanup errors
and effects without unlinking the old name.
[NtCreateFile dispositions and options](https://learn.microsoft.com/en-us/windows/win32/api/winternl/nf-winternl-ntcreatefile)
·
[Windows data-access rights](https://learn.microsoft.com/en-us/windows/win32/fileio/file-access-rights-constants)

### Windows creation security and metadata

Default to effective token and inheritance. Resolve the actual creation owner
under the same token used for creation, keeping impersonation on its OS
thread. For `OwnerOnly` install a present protected DACL granting permitted
data or directory rights only to that user SID at insertion. Null DACL grants
unrestricted access. Exclude others from listing, adding and deleting
children. Decline group owners granting others access. Test broad inheritable
parent grants.
[Windows file security](https://learn.microsoft.com/en-us/windows/win32/fileio/file-security-and-access-rights)
·
[Default owner](https://learn.microsoft.com/en-us/windows-hardware/drivers/ddi/ntifs/ns-ntifs-_token_owner)
·
[ACE inheritance](https://learn.microsoft.com/en-us/windows/win32/secauthz/automatic-propagation-of-inheritable-aces)

Report independent owner and primary group snapshots as `windows-sid` in
documented authority, unknown when unreadable. Baseline `ModeKnown=false`.
`os.Chmod` maps owner-write to read-only attribute and `os.Chown` fails.
Decline explicit `Perm` including zero and unsupported `Chmod`. Distinguish
defaults from `OwnerOnly`, unmappable (`ErrNotSupported`) from unauthorized
(`ErrPermission`).

On literal handles use one qualified `SetSecurityInfo` for supplied fields and
`SetFileTime` with only last-write time at provider precision. Links
themselves must change. Traversal bypass allows known-name access to
independently accessible children. Protect children separately.
[SetSecurityInfo](https://learn.microsoft.com/en-us/windows/win32/api/aclapi/nf-aclapi-setsecurityinfo)
·
[SetFileTime](https://learn.microsoft.com/en-us/windows/win32/api/fileapi/nf-fileapi-setfiletime)
·
[Windows traversal policy](https://learn.microsoft.com/en-us/previous-versions/windows/it-pro/windows-10/security/threat-protection/security-policy-settings/bypass-traverse-checking)

### Windows removal, rename and publication

Protect [root](#windows-virtual-root) first. For direct and nested operations
select literal source with delete access. Prefer parent-relative name
operation or exclude conflicting moves, else check binding near submission.
Confirmed pre-effect change permits `ErrConflict` or bounded restart.

A handle may follow the source outside even for direct children. Strict
callers prevent source and both parent moves through completion. Never clean
up by reopening the old name. Check preexisting handles and POSIX replacement.
Preserve sharing failures and vacancy checks. Never replay uncertain
disposition or rename.

| Operation | Native implementation and limits |
| --- | --- |
| `Remove` | Prefer a dedicated noninheritable handle that excludes competing deleters through disposition **and native close**. Use a qualified `FileDispositionInformationEx` with `FILE_DISPOSITION_DELETE` and `FILE_DISPOSITION_POSIX_SEMANTICS`. Complete the deleting close before reporting success. On success the removed name is available for reuse, subject to concurrent claims. Compatible existing handles retain their object. The filesystem checks directory emptiness at deletion. Use classic delete-pending only if the name will be reusable on success. Otherwise decline that request before disposition. |
| `Rename` to a vacant name | Use the source selection above and retain both parent handles through native completion. One mapping is `FileRenameInformation` on that source handle with a validated destination basename relative to the bound destination directory and `ReplaceIfExists=FALSE`. Handle exact names and known aliases as described below. A destination lookup can detect occupancy but only the native mutation can claim vacancy. A cross-volume move gives `ErrCrossDevice`. |
| `Rename` with replacement | For a move between distinct objects, the old source name disappears and the new binding carries the source object's security. Honor the [type and alias outcomes](#rename), including empty-directory replacement and moves below self. Windows can reject replacement of an existing directory. Decline a shape whose required semantics the provider cannot deliver. A delete of the destination followed by rename would expose a gap and could destroy the old entry on failure. |
| `RenameAtomic`, `WriteAtomic` | Offer atomic rename where the native operation publishes the destination in one transition. Atomic write additionally needs private staging and enforcement of destination kind, ownership and access restrictions at publication. Check the [publication rules](#publishing-an-atomic-write) for each case. `ReplaceFileW` has distinct metadata-merge and failure behavior. |

[Disposition and deletion visibility](https://learn.microsoft.com/en-us/windows-hardware/drivers/ddi/ntddk/ns-ntddk-_file_disposition_information_ex)
·
[Native rename](https://learn.microsoft.com/en-us/windows-hardware/drivers/ddi/ntifs/ns-ntifs-_file_rename_information)
·
[ReplaceFileW](https://learn.microsoft.com/en-us/windows/win32/api/winbase/nf-winbase-replacefilew)

After source validation and authorization, identical paths succeed without
submission. Check case, 8.3 and hard-link aliases via parent semantics and
live identity. Confirmed aliases give `ErrExist` for no-replace and preserve
spelling on replacement. Request actual policy at mutation. Guard and document
newly created alias races causing native no-op or spelling change.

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

Keep NTSTATUS/Win32 error and virtual operands. Apply [core
codes](#portable-error-values) only on confirmed evidence, including literal
reparse classification. Keep sharing, delete-pending, mapped-file, disk-full
and I/O errors operational. Reconcile submitted requests after cancellation or
disconnect, releasing resources once without replay.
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

Apply [validated no-ops](#rename) first. Qualify occupancy including aliases
and protect both parents under the [move
rules](#subview-lifetime-and-confinement).

| OS | Operation for `RenameOptions{}` |
| --- | --- |
| Linux | `renameat2` with `RENAME_NOREPLACE`. The kernel and mounted filesystem must support the flag. [Linux rename(2)](https://man7.org/linux/man-pages/man2/rename.2.html) |
| macOS | Use the [Darwin rename mapping](#macos-operations) and qualify `renameatx_np` with `RENAME_EXCL` on the selected volume. Darwin reports this capability with `VOL_CAP_INT_RENAME_EXCL`. [macOS rename(2)](https://keith.github.io/xcode-man-pages/rename.2.html) |
| Windows | Qualify the [handle-relative rename and alias rules](#windows-removal-rename-and-publication). A no-replace flag can protect a vacant slot, but Windows has distinct behavior when the destination identifies the source. [Native rename algorithm](https://learn.microsoft.com/en-us/openspecs/windows_protocols/ms-fsa/87f86c9b-6c2a-4803-84b7-131a74a434fa) |

### Scope of confinement

Trust the host, filesystem and mount layout. Enforce [view
scope](#subview-lifetime-and-confinement) and document rename races. Faulty or
malicious storage can expose outside objects. Native bind mounts can import
trees and hard links can share changes across the boundary. Native views allow
mount crossings without inspecting link counts or isolating mount namespaces.
Callers needing isolation control both namespace and storage. Configured
virtual mounts follow the rules below.

## 6. Mounts and composite namespaces

Bind the base at `/`. Empty tables still produce independent views. Reject
zero `Mount.At` (`ErrInvalidPath`), nil views, root and duplicate/equivalent
mounts (`ErrInvalidOptions`). Acquire [independent
references](#acquiring-the-first-view) even for repeated inputs. Build
shallowest first. Route by longest whole-component prefix. `/cache/index` maps
to `/index` in the child while `/cache-old` bypasses it.

| Visible entry | Lookup and enumeration | Changes through the composite |
| --- | --- | --- |
| Mount point | An exact match selects the child root. Its parent lists it once and filters any shadowed backing entry, including accepted aliases. | Removing, moving or replacing the mount point gives `ErrPermission`. Ordinary entries within it use the child's rules. |
| Synthetic ancestor | A fixed virtual directory supplies a missing prefix. It appears once in its parent. A backing entry shadowed at that prefix stays hidden. | Protect the directory from removal, relocation or replacement. |
| Backing directory used as a mount ancestor | Traverse it under the core rules. For a mount at `/a/b`, lookup of `/a/b/x` requires a traversable `/a`. A missing `a`, a link, or another non-directory gives `ErrNotExist`, `ErrSymlink` or `ErrNotDir`, respectively. | Protect this ancestor through the composite. An independent backing-store writer can still change which routes are reachable. |
| Ordinary entry | Route to the deepest matching mount on a whole-component boundary. A cursor may stream backing entries while filtering the relevant mount names. The collecting helper sorts. | For unprotected entries in different mount instances, rename gives `ErrCrossDevice`, even if both mounts use the same backend. |

Classify proper prefixes within the nearest visible mount. Only confirmed
absence under an established parent creates a synthetic directory. Propagate
literal lookup errors. The mount itself shadows any backing kind. Synthetic
directories stay fixed and read-only (metadata and slots), report
`KindDirectory` with unknown optional metadata and expose only configured
children. Other lookups give `ErrNotExist`, prohibited changes
`ErrPermission`.

Use containing-directory equivalence for duplicate detection, routing,
enumeration, shadowing and protection. Refuse with `ErrNotSupported` if
unenforceable. Synthetic parents compare raw bytes. Merge equivalent synthetic
prefixes in backing parents and list the raw-byte smallest configured spelling
independent of input order.

Validate real ancestors afresh without following links, including both rename
routes. Propagate traversal failures. Hold guards where possible, otherwise
recheck immediately before dispatch. Proceed through the bound child even
without guards. A moved ancestor can hide the route during completion but
cannot redirect it via symlink. Never replay to repair a route. Continuous
visibility requires caller coordination.

Preserve `Info.MountProtected` for every mount, real or synthetic protected
ancestor, alias, child protection and [Windows drive](#windows-virtual-root)
in lookups, listings, wrappers and rebased views. Native layout is separate.
[Recursive removal](#recursive-removal) checks before descending.

`Sub` binds and rebases only visible descendants. Follow absolute targets from
the receiving root. `/bundle/current` storing `/config` may reach writable
composite data, while `Sub("/bundle")` selects its own `/config`. Both view
and child enforce rights. To exclude nested mounts use the original image or
its own subview.

### Routing core methods and extensions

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

`Rename` enforces replacement policy. `RenameAtomic` also switches the
destination once, without gap, partial copy or placeholder. Both names may
temporarily refer to the moved object. Remove the source by success except for
[no-ops](#rename). Coordinate observers for consistent two-name reads.
Contents can change concurrently. Exclusive creation reserves only the name.

### Cross-handle visibility

Ordinary opens may buffer, snapshot or publish at successful close. Document
publication and reader refresh. Absent intervening changes, a read/write
handle sees its own completed writes. Peers can still see old bytes or length.

Require `Coherent` on **every participating handle**. After successful
`Write`, `WriteAt`, append, resize or open-time truncation, later reads and
size queries on the same object observe changed bytes and length, including
past previous EOF, subject to intervening changes. Include aliases, subviews
and independent clients. Replacement leaves handles on their original objects.
Reopening may select another object. Helpers cannot force refresh. No extra
ordering for overlaps, page atomicity, durability or I/O methods.

### Syncing file contents and directory entries

Require recovery after abrupt process or storage-host restart including power
loss on functioning storage honoring documented barriers. Include
authoritative remote storage. Cache flush, queued writeback and upload
acknowledgment alone are insufficient.

| Operation | State covered by a successful call |
| --- | --- |
| File `Sync` | The effects of writes and resizes completed through this handle before the call began, including any open-time truncation and metadata needed to retrieve the bytes at the correct length. Later changes can supersede them. The caller may keep writing after sync. The file's name and unrelated attributes have separate persistence rules. |
| Directory `SyncDir` | The effects of creates, unlinks and rename bindings among immediate entries that completed after this view was acquired and before the barrier began. Changes through other views of the same directory are included. Acquire both parent views before a cross-parent rename and sync both afterwards. File contents and descendant directories require their own barriers. |

Preflight never resets coverage. Fresh `Sub("/")` starts a new interval.
Failed barriers leave prior successful barriers in force but give no new
evidence. Reestablish contents and bindings before acknowledging recovery.

**Durable manifest.** Assume a durably named directory, serialized publishers,
a controlled staging slot and supported atomic rename. Binding the directory
alone cannot prevent staging-name reuse.

| Step | Required result before proceeding |
| --- | --- |
| 1. Bind the directory | Obtain `dir` with `Sub` and call `gofs.CheckDirSync(ctx, dir)`. On error, stop before creating a staging file. Keep this view open through step 4. |
| 2. Prepare the file | In `dir`, exclusively create a fresh regular file with the owner and access policy intended for the published manifest. Write the complete contents, call `gofs.Sync(ctx, f)`, then close `f` and check the close error. A failure at any of these steps ends the update before rename. |
| 3. Publish the name | Call `gofs.RenameAtomic` once with both names in `dir`. For replacement of an existing manifest, pass `RenameOptions{Replace: true}`. A first publication that requires a vacant name uses the zero value. Rename carries the staging file's metadata into the destination. |
| 4. Make the binding durable | After a successful rename, call `gofs.SyncDir(ctx, dir)`. Acknowledge a durable update only after this barrier succeeds. If it fails, the new name can be visible while its crash outcome remains unknown. |

On Linux readers use the published name while staging may still exist during
rename. Sync the original directory even after moves. Clean up only
still-owned staging after confirmed pre-publication failure. Reconcile
uncertain rename first.
[Linux file and directory sync](https://man7.org/linux/man-pages/man2/fsync.2.html)
· [SQLite durable deletion](https://sqlite.org/c3ref/vfs.html)

### Exclusive ownership

Open a dedicated regular coordination file with `Write + Create + RegularOnly`
(no exclusive, append or truncation). Begin work only after `TryLockExclusive`
succeeds. Keep the handle through work and the name after release. Exclusive
creation alone leaves stale names after owner death.

Allow one owning handle per object across processes, clients, aliases,
subviews and mounts. Contention including reacquisition gives `ErrLocked`
without waiting for release, though transport may take time and honor
cancellation. Coordination applies to participants. Database access retains
its own rights.

Owner close or process death releases the lock. Unrelated close and later
cancellation do not. Allow reacquisition after successful close and reclaim
abandoned locks without deletion or overlapping ownership. Propagate uncertain
acquisition or release. Never work on uncertain acquisition. Close once even
then. Live exclusion must survive partitions. Expiring leases alone cannot
suffice.
[Pebble ownership locks](https://github.com/cockroachdb/pebble/blob/master/vfs/vfs.go)
·
[Windows lock lifetime](https://learn.microsoft.com/en-us/windows/win32/api/fileapi/nf-fileapi-lockfileex)

### Publishing an atomic write

Expose only a complete new object at one instant. Existing handles and hard
links keep the old object. The destination at commit determines the policy.

| Destination at publication | Required result |
| --- | --- |
| Vacant slot | Publish the complete file with the requested creation settings. |
| Regular file | Publish the complete contents with the destination’s ownership and access restrictions at commit. Valid creation settings have no effect on replacement. |
| Symlink, directory, or other kind | Leave the entry untouched. Return `ErrSymlink`, `ErrIsDir`, or `ErrNotSupported`, respectively. |

- Keep staging private to writer and trusted components. Support vacancy
  independently of replacement, with correct destination inheritance and a
  native vacancy check. Preserve competing claims. On collision apply the
  table to the observed occupant or give `ErrConflict` if the observation is
  unstable. Never replay the reader or switch to unconditional replacement.
  Release resources on every exit and remove only controlled staging.
- Preserve owner, group and restrictions including concurrently tightened ACLs
  at commit. Honor native execution-privilege clearing. Modification time may
  change. Refuse replacement before alteration if unable to publish securely
  in one step. `RenameAtomic` alone cannot enforce this.
- Borrow `src` through exact EOF, consuming final bytes. Non-EOF reader or
  staging failure preserves destination. Record step and cause. At the
  publication boundary, reader errors always give nil code. Even refusal may
  consume input. Any allowed replay needs a replayable source starting at
  zero.

### Interpreting failure

Apply [whole-call effects](#choosing-a-code-and-effect) and
[operation-specific recovery](#handling-a-failed-call). A known prefix after
definitive copy failure gives `EffectPartial`. An unacknowledged chunk makes
the result `EffectUnknown`. Publication followed by operational directory-sync
failure gives `nil / EffectApplied` for the binding with persistence
unconfirmed. A final refusal never erases earlier changes. See [remote
retries](#disconnects-cancellation-and-retries).

### Remote adapters

Keep protocol dependencies in direct adapters. Use `native.OpenLocal` for
mounted SSHFS, v9fs and NFS under native rules. Require direct and nested
stat/read, a complete stable listing and a child usable after parent close.

| Deployment | Candidate workload | Condition for offering it |
| --- | --- | --- |
| Immutable WebDAV export | Bind an export revision as `/`, use `Sub("/releases")`, list its children and read a manifest. | One revision pins the entire namespace and its contents. The service exposes a literal tree of collections and regular files, with a lossless spelling for each visible member. Close the parent and keep using the child. Use a read-only view that returns `ErrPermission` on writes. |
| Mutable WebDAV service | Read a selected representation. Offer writable opens or namespace changes individually. | The service must bind the initial root, use literal lookups from that root, and enforce the operation-specific conditions below. A GET response bound to the selected file can back an ordinary sequential reader. Later URL requests need their own binding evidence. |
| Direct SFTP client | Read an open file or enumerate an open directory over one session. | The deployment must support literal no-follow selection from a bound root. The returned server handle then serves file I/O or enumeration. An immutable, link-free export is one possible starting configuration. |
| Native adapter over SSHFS | Perform a native workload on a particular mounted export. | Qualify the kernel, SSHFS build and options, SFTP server, credentials and backing filesystem together. A local-volume result does not qualify the mount. |
| Direct 9P client | Bind an attach root, open a child directory as a view, then list and read its direct children. | Qualify the negotiated dialect and export. The server must preserve directory references, resolve names literally and report file kinds and required errors faithfully. Exercise nested operations and [moves during a walk](#direct-9p-and-mounted-v9fs). |
| Linux v9fs mount, including virtio-9p | Run a native workload against a named mount and export. | Record the kernel client, server, negotiated dialect, transport, identity mapping and cache mode. Exercise changes from outside the mount. Results from the direct 9P adapter qualify a different access path. |

Refuse unbindable roots with `ErrNotSupported`. Preserve missing export,
credentials and connection errors. Read-only credentials cannot constrain
other writers. Mutable services need object-bound literal operations or guards
covering all relevant writers. Immutable selectors cannot be reassigned. After
retirement serve only still-bound data under original rights or fail. Internal
binding need not expose `Identity`.

For direct adapters support nested forms of each direct operation. Prefer
server scope, stable revision or move guards. Otherwise use fresh literal
references from the bound root per call, minimize selection-to-use time and
recheck where practical. Apply [move
limits](#subview-lifetime-and-confinement) to reads, `Sub`, mutations, both
rename parents, staging and cleanup. Document exposure. Strict callers prevent
moves. Missing ancestor guards alone cannot justify refusal. Preserve binding
and all operation guarantees. Separate checks on reusable URLs cannot enforce
vacancy.

Decouple wire pages from cursor limits. Reuse listing properties, fetching
only required kinds. Cache immutable ancestors within revision and authority.
Never rely on cached mutable ancestry for scope. Measure requests, transferred
bytes and peak buffering for full and one-entry scans.

#### WebDAV paths and directory reads

Fix scheme, host, effective port and export root. Encode one name per segment.
Validate absolute URI or absolute-path `DAV:href` before normalization. Split
on literal slashes and decode once, preserving plus (`%2F` text travels as
`%252F`). Compare decoded root and parent by whole components. Allow final
collection slash. Reject malformed escapes, userinfo, query, fragment, dots,
decoded separators, NUL and ambiguous aliases. Apply to `MOVE` operands and
returned locations. Disable redirects. Derive names from validated hrefs,
never display names. Lossy names give `ErrInvalidName`, malformed or
out-of-scope references protocol errors.
[WebDAV URL handling](https://www.rfc-editor.org/rfc/rfc4918.html#section-8.3) ·
[URI encoding](https://www.rfc-editor.org/rfc/rfc3986.html#section-2.4)

Use depth-zero `PROPFIND` for metadata and depth one for collections. Parse
XML by expanded names and check resource and property results in
`207 Multi-Status`. Check then omit self. Require immediate children with
known literal `DAV:resourcetype`. Optional property `404` leaves that field
unknown. Failed members, missing required kinds and truncated XML fail scans.
Map explicit empty type to file only on proven files-and-collections services.
Bind kind and GET to the same selection (collections may have bodies). Require
finite topology or tree projection. Collection loops consume no link hops.
[WebDAV PROPFIND](https://www.rfc-editor.org/rfc/rfc4918.html#section-9.1) ·
[Multi-Status](https://www.rfc-editor.org/rfc/rfc4918.html#section-13)
·
[WebDAV collection binding loops](https://www.rfc-editor.org/rfc/rfc5842.html#section-2.1.1)

Bind and establish directory kind at acquisition. Require both requests on one
pinned revision or selected collection. A bound streamed snapshot works.
Deferred reusable URLs can select replacements. Bound batches, buffers and
spools. Release on resource error or early exit. Keep tokens private to
collection, revision and credentials. Continue through empty pages with
continuation. Expired or stalled tokens are terminal. Preserve delivered
batches. Short batches and truncation never establish EOF.

`ReadAt` needs private snapshot or range requests bound to object and, for
snapshots, exact representation and verified content coding (e.g. identity).
Use immutable URI or service binding plus strong validator. Weak ETags cannot
prove equality. For a single-range `206`, verify `Content-Range`, offset and
body length. Slice `200` only after verifying selection. `416` means EOF only
with proven bound length at or below offset. Premature short transfer gives
I/O error. Otherwise omit positioned access.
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

`If-Match` with strong ETag guards representation but replacements may share
it. Require object addressing or identity enforcement in the mutation even
with `DAV:resource-id`. For uploads based on prior bytes guard revision too or
serialize. Stop on confirmed conflict. Caller conditional writes remain
deferred.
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

Use `SSH_FXP_NAME` structured `filename` and `attrs` presence flags, including
known zero, never parse `longname`. Obtain missing kinds by confined literal
selection or fail. Unless order and gaps are recoverable, keep one outstanding
read, consume each batch before the next and finish on `SSH_FX_EOF`. Lost
`READDIR` may have advanced. Require exact batch recovery or terminal failure.
[SFTP directory reads](https://datatracker.ietf.org/doc/html/draft-ietf-secsh-filexfer-02#section-6.7)
·
[SFTP name replies](https://datatracker.ietf.org/doc/html/draft-ietf-secsh-filexfer-02#section-7)

SSHFS `workaround=fstat` can use a reusable path, invalidating size and
identity. Qualify `workaround=truncate` whole-file transfer under path
replacement and competing writes. With `allow_other` record kernel checks and
shared SSH authority. Test private creation from both sides.
[SSHFS permissions, ID mapping and workarounds](https://man7.org/linux/man-pages/man1/sshfs.1.html)

Scope positive and negative caches to export, principal, policy and
binding/revision. TTL cannot establish selection, vacancy, ancestry or
distinctness. Recheck negotiated capabilities on reconnect/remount. Refresh
credentials only under identical authority, restrictions and binding. Fail on
lost binding. Later I/O failure cannot retroactively ensure exclusion.
[SFTP v3 operations](https://datatracker.ietf.org/doc/html/draft-ietf-secsh-filexfer-02#section-6)
·
[OpenSSH extensions](https://github.com/openssh/openssh-portable/blob/master/PROTOCOL)
·
[SSHFS options and limitations](https://man7.org/linux/man-pages/man1/sshfs.1.html)

#### Direct 9P and mounted v9fs

Negotiate maximum message size (`msize`) and use the returned dialect,
remapping operations on downgrade from 9P2000.L to 9P2000.u or classic. Attach
under view authority. Keep an unopened walking fid (session selection) per
view. Clone by empty `Twalk` for `Sub("/")`. Opening disables walking, so give
streams and cursors separate fids. Retain session for each.
[9P walk](https://9fans.github.io/plan9port/man/man9/walk.html) ·
[9P version negotiation](https://9fans.github.io/plan9port/man/man9/version.html)

Require literal identity-preserving walks. Create on a private parent clone
because classic `Tcreate` changes it to the open file. Even a multi-component
message cannot alone guarantee ancestry. A moved parent can carry insertion
outside between walk and create. Apply fresh walk and guard rules to deep
reads and both rename parents too.
[9P create](https://9fans.github.io/plan9port/man/man9/open.html) ·
[Subview confinement](#subview-lifetime-and-confinement)

| Operation | Adapter rule |
| --- | --- |
| `Lstat`, `Sub`, `Open` | Accept a walk to a fresh fid only if its returned qid count equals the number of requested components. A short successful `Rwalk` leaves the proposed fid unbound and supplies no cause for the failing component. Use individually guarded, diagnosable steps where the profile needs precise errors. Classic textual errors require a documented server mapping. Decode 9P2000.L `Rlerror` using Linux errno values. For `RegularOnly`, verify kind on the same fid used for open before any effect. Establish which entries on a synthetic export implement ordinary file semantics. A read from an event file, for example, may consume the next event. [9P control files](https://9fans.github.io/plan9port/man/man4/acme.html) |
| `OpenDir`, `ReadDir` | In classic 9P2000, `Tread` on an open directory returns whole stat records. Advance the wire offset by the bytes received. In 9P2000.L, `Treaddir` resumes with the offset in the last returned wire entry. Keep this opaque cookie private to that open cursor. Buffer complete records beyond the caller's entry limit and drain them before fetching again. Validate record lengths and names, omit dot entries, and use only valid attributes. Resolve an unknown kind under the same view and binding, or fail the scan. [Classic directory reads](https://9fans.github.io/plan9port/man/man9/read.html) · [9P2000.L readdir and getattr](https://github.com/chaos/diod/blob/master/protocol.md) |
| File I/O and identity | Keep the open fid for offset reads and writes. Size each request to fit negotiated framing and any smaller nonzero I/O unit. Advance by the actual returned count. A qid describes an object on the server. Use its path field for `gofs.Identity` only in a qualified identity domain with stable alias equality and no reuse across live handles. Its version can change on write and its type describes kind. Including either a mutable version or an ordinary session-local fid in the object ID breaks comparison across opens. [9P objects](https://9fans.github.io/plan9port/man/man9/intro.html) · [9P read and write](https://9fans.github.io/plan9port/man/man9/read.html) |
| Create, remove and rename | For 9P2000.L, evaluate `Tlcreate` with exclusive flags, `Tunlinkat` on the bound parent and `Trenameat` on both parent slots against the requested semantics. `Trenameat` has no no-replace flag. Decline the default rename unless the service guards vacancy at commit. Classic `Tremove` consumes its fid even on a reported failure. Use a disposable fid only where the server enforces the requested parent and name at removal. A moved-object removal can otherwise affect the wrong name. [9P2000.L operations](https://github.com/chaos/diod/blob/master/protocol.md) · [9P remove](https://9fans.github.io/plan9port/man/man9/remove.html) |
| Sync, locks and mounted access | 9P2000.L supplies `Tfsync` and a record-lock protocol. Qualify the covered file or directory, authoritative persistence and handle-owned lock lifetime independently. For native access through Linux v9fs, verify the actual dialect, cache and access options with a second client or a host-side writer. Virtio names the transport. Guest and server caches can still affect a result. [9P2000.L fsync and locking](https://github.com/chaos/diod/blob/master/protocol.md) · [Linux v9fs options](https://docs.kernel.org/filesystems/9p.html) |

Reset including successful `Tversion` discards fids. Invalidate cursors too.
Reattach as a new view unless recovery proves the same root, authority and
pending outcomes.
[9P session reset](https://9fans.github.io/plan9port/man/man9/version.html)

#### NFSv4.1 mounts

Fail stale handles unless lower layers prove original binding. Unstable
`WRITE` may require `COMMIT`. On restart verifier change recover unstable
bytes or fail the barrier. Session replay may recover a cached original reply.
Lost state or replies cannot be resolved by fresh application rename.
[NFS filehandle recovery](https://www.rfc-editor.org/rfc/rfc8881.html#section-4.4)
· [NFS COMMIT](https://www.rfc-editor.org/rfc/rfc8881.html#section-18.3) ·
[NFS session replay](https://www.rfc-editor.org/rfc/rfc8881.html#section-2.10.6)

#### Disconnects, cancellation and retries

A later collision after a lost exclusive-create reply describes only the later
attempt.

| Evidence available to the adapter | Result exposed to the caller |
| --- | --- |
| Cancellation or connection failure before any effective request could reach the server | Return the original cause with `EffectNone`. A bounded retry of a pre-effect failure may proceed while the context is live, using the same operands, authority and guards. |
| Definitive refusal of the only attempted mutation | Translate the operation-specific cause. A `412` caused solely by a failed vacancy condition gives `ErrExist`. A failed revision guard on the selected object gives `ErrConflict` if no more specific outcome applies. Map a confirmed access denial to `ErrPermission`. Keep an ordinary DAV resource lock distinguishable from contention on `TryLockExclusive`. |
| Generic SFTP `SSH_FX_FAILURE`, ambiguous HTTP `409` or an unexpected mutation `207` | Preserve the protocol error, virtual operands and any reported member outcomes. A partially applied request gives an operational error even if a member reports a refusal. A later stat cannot diagnose an earlier collision, missing parent or unsupported operation. A profile that cannot distinguish a contractually required refusal cannot advertise that operation. |
| Mutation possibly delivered, including cancellation while awaiting its reply | Report a nil portable code and `EffectUnknown` with the transport, protocol or context cause. Identify the last confirmed stage in the diagnostic. Keep it ineligible for fallback. Submit no fresh create, append, truncate, rename, close-time upload or deletion to resolve it. A lookup can guide application recovery, but identical bytes at the same name cannot establish who published them. |
| Cancellation races a definitive reply | Honor the known result, including a committed mutation. If acquisition succeeded, hand the usable handle to the caller. If local setup fails before handoff, release the acquired handle and report the setup error with any confirmed effect. A later cancellation cannot turn a known creation into an effect-free refusal. |
| Accepted write followed by a failed flush or close | Report the failure even when every earlier write succeeded. End local handle ownership on close, release local resources once, and preserve any earlier I/O error alongside the close error. Clean up a remote staging entry only while its identity and the caller's right to remove it remain established. |

Record stage, virtual paths, status and request ID, omitting credentials, lock
tokens and signed parameters. Include lower-layer redirects and retries.
Retransmit only if the service recognizes the same operation and preserves
result, authority and preconditions. HTTP idempotence, replayable data and
request IDs alone cannot prove outcome. Retry reads within budget only at the
same position and valid binding. Consuming cursor or event requests need exact
result recovery.
[HTTP retries](https://www.rfc-editor.org/rfc/rfc9110.html#section-9.2.2) ·
[Go HTTP transport](https://pkg.go.dev/net/http#Transport) ·
[SFTP status replies](https://datatracker.ietf.org/doc/html/draft-ietf-secsh-filexfer-02#section-7)

Distinguish confirmed synchronous prefixes from accepted buffered bytes.
Preserve uncertain chunk errors through close and stop dependent submissions.
Counts cannot establish server restart offsets. Prior exclusive reservation
stands.
[Go writer contract](https://pkg.go.dev/io#Writer)

9P `Tflush` cancels one tag. Honor original replies before `Rflush` including
creates and allocated fids. Withhold tags until flush completes or session
ends. Lone `Rflush` after possible mutation leaves uncertainty without
rollback or persistence. `Tclunk` each live private fid once, accounting for
`Tremove`, resets and late replies before ID reuse.
[9P flush ordering](https://9fans.github.io/plan9port/man/man9/flush.html)

HTTP request contexts govern body reads. Transfer streaming opens into
handle-owned cancellation scopes, atomically detaching opening cancellation at
handoff. Honor `ReadDir` cancellation even during blocked page fetch. Release
canceled responses and keep buffered entries and recoverable tokens. Lost
position latches cancellation.

Document blocked stream and close timeouts. Bound in-flight bytes, requests
and staging per handle and session. Apply backpressure or resource errors.
Release capacity on cancellation, early close and failure. Account for late
SFTP replies and retain sibling connections.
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
| Nested link fixture | With `/a` pointing to `b/outer`, `/b` to `c` and `/c` to `d/inner`, resolve `/a/end`. Check the prefix `/d`, the failure at a missing `inner` and the pending suffix `outer/end`. A file at `inner` gives `ErrNotDir`. On the complete tree two hops give `ErrSymlinkLoop` and three reach `/d/inner/outer/end`. Repeat with an absolute target in a subview and verify the suffix survives the reset. |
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

Run these against the adapter for **each input profile claimed**. Use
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

Build memory and Linux first, then [maintain one shared
suite](#maintaining-the-conformance-suite). Missing archive or remote fixtures
leave that profile unqualified while portable work proceeds. From the first
`Name` validator run pinned Gobra in CI. Land [public
obligations](#public-proof-contracts) with declarations and loop, bounds and
state annotations with implementations. Keep proofs passing and track
unchecked properties per function under the [verification
plan](#verification-plan).

| Milestone | Deliver | Acceptance |
| --- | --- | --- |
| **1. Values and errors** | Byte-preserving names, paths, navigation, display, link targets, text/JSON, metadata, modes, principals, security, sentinels, `OpError`, effects and classification | Round-trip invalid UTF-8, check invalid codes and zero vs root, wrapped/joined errors. Prove parser bounds and break a guard as negative control. |
| **2. Core interfaces and memory** | `Open`, `Lstat`, `OpenDir`, `Sub`, close, streams and cursors on `mem.NewMemory`. Honor or refuse all open options. Seed directories and links in fixtures. | Gobra interface client parses, opens, reads, consumes `p[:n]` even on error and closes. Check independent opens, child survival, terminal EOF and competing exclusive creates. |
| **3. Linux core** | Same subset via `native.OpenLocal`, separating syscalls from validation and reference management. Include direct/nested creation. | Record kernel, filesystem and options. Test literal access, regular admission, external rename with live file/subview and parent replacement before create. |
| **4. Reusable conformance suite** | Extract shared cases with per-backend fixtures and a minimal implementation of the delivered subset. | One CI invocation per backend on memory and Linux. Catch a broken fixture such as shared offsets. Admit new fixtures without duplicating assertions. |
| **5. Complete core** | Memory and Linux `Mkdir`, `Remove`, `Rename`, then links, metadata changes, `Size` and `Truncate`. Extend minimal backend and suite in step. | Create directory and file, rename, remove both. Check security, nonempty directories, collisions, literal links, metadata, length and resize across reuse, unsupported and root refusals and final state. |
| **6. Windows** | Virtual drive tree, explicit views, reparse, sharing, cursors and creation security | Shared writable suite including namespace and representable link changes. Check drive protection, crossing, lifetimes, limitations and source moves. Exercise direct/nested NTFS paths, ancestor moves and live handles across name reuse. |
| **7. macOS** | Bound directory, literal selection, direct/nested access, independent views and regular admission | Shared suite including mutations and supported rename policies. Verify moved child binding, fallback walk and concurrent ancestor outcomes per volume. |
| **8. Tar and ZIP** | `fsarchive.Open` on bounded pinned backing, shared read-only namespace. Separate decoders for plain tar, then single-member tar.gz and single-disk ZIP. | Per format run read-only core, two opens and subview. Test traversal, conflicts, limits, truncation, integrity and denied writes. Record formats and limits. |
| **9. First remote backend — WebDAV** | Metadata, listings, reads and subviews on one immutable export. Controlled fault service plus named deployment. | Bind A, open file and child, switch current to B and close parent. Both read A while available, then pinned A or error. Check exact EOF, interrupted listing, early close and pre-submission write denial. |
| **10. Extensions and restricted views** | Read-only wrapper denying prohibited mutations, then [extension batches](#extension-batches-and-remaining-work). Update dispatch, profiles, wrapper and suite together. | Test each guarantee on implementing, minimal (absent) and restricted (denied) views. Verify outcomes for every existing backend. |
| **11. Mount filesystem** | `NewMountFS` ownership, longest component routing, protection, synthetic parents, rebasing and extension dispatch | Mixed profiles. Distinguish `/cache` and `/cache-old`, close originals and check shadowing, crossing, protection metadata and routing with and without guards. |
| **12. High-level helpers** | [Baseline index](#public-helper-index) in order of lexical and backend resolution, single operations, collectors, [walk](#walking-a-tree) and recursive removal, preferred atomic write and copy | Minimal, memory and applicable native/composite fixtures. Test short I/O, late close, final link and [uncertain mutations](#mutations-and-failure-outcomes). Only documented refusals permit weaker guarantees. |
| **13. Release qualification** | Reconcile every release and index item against implementation, named optional profile or explicit deferral. Qualify adopted additions. | Publish backend/operation/configuration matrix, suite results, proof scope, assumptions and outstanding work. Apply [baseline gates](#10-v1-release-scope) independently. |

An immutable WebDAV tree revision binds GET and depth-zero/one PROPFIND across
handles. A mutable URL or file ETag cannot. Direct 9P adds session fids, walk,
clunk and disconnects up front.
[WebDAV profile](#webdav-paths-and-directory-reads) ·
[RFC 4918 §9.1](https://www.rfc-editor.org/rfc/rfc4918.html#section-9.1) ·
[9P protocol](https://9p.io/magic/man2html/5/intro)

#### Work carried into later milestones

| Milestone | Work and acceptance |
| --- | --- |
| 7 | Supply a Darwin actor for the [shared move assertions](../native/local_race_test.go). Run the [deleted-directory case](../native/directory_lifetime_test.go) with cursors opened before and after removal. Verify isolation after name reuse or continued usability if deletion is blocked. Qualify [binding an open directory](#binding-an-open-directory) with both close orders and name reuse, or document the platform refusal. |
| 8 and 9 | Include the [valid-prefix NUL cases](#paths-handles-and-resolution) for effective archive names and decoded WebDAV names. Repeat at each later adapter boundary. |
| 10 | Evaluate optional read-only reopening alongside `ReadAt` and removal by kind alongside namespace mutations. Record adoption or deferral for each in the [extension batches](#extension-batches-and-remaining-work). Keep the required interfaces unchanged. |
| 10 | Add optional [atomic exchange](#proposed-namespace-extensions) alongside `RenameAtomic`. Swap a populated directory and a dangling link across parents in both orders. Verify markers, literal link text, children, live handles and a retained subview. Define and test the refusal when one operand is an ancestor of the other. Cover missing operands, unsupported dispatch and uncertain completion. Verify that read-only denial leaves both slots intact. |
| 11 | Exercise both exchange operands through mounts, aliases and rebased subviews. Repeat the mixed-kind exchange and check that protected and cross-route refusals leave both slots intact. Check routing and wrapper restrictions for each optional operation adopted in milestone 10. |
| 12 | Before implementing `FollowSymlinks`, specify whether it promises native enforcement or virtual expansion. Keep literal core lookup and default rejection. Native enforcement requires backend support to authorize and read the same link. Define the refusal when unavailable. Run the [Linux link policy cases](#chained-links-and-recursive-changes). |
| 12 | Implement [partial resolution](#internal-partial-resolution) with the helper walk. Run the [nested-link, interrupted creation and competing removal cases](#chained-links-and-recursive-changes) and string-boundary tests. Preserve `ErrEscape` above root and reject repeated separators. Add [`MkdirAllSub`](#creating-and-binding-a-subview) alongside `MkdirAll` as a separately qualified helper. |
| 13 | Evaluate [hard-link creation](#proposed-namespace-extensions), including wrapper and mount policy. Qualify remaining native directory-handle profiles, including Windows, and extend the [Linux observations](../ARCHITECTURE.md#linux-profiles-and-directory-races) to remaining architectures and kernel versions. Repeat unavailable admission, procfs clone and restricted-mount cases on each claimed configuration. Run the [remaining Linux capability cases](#linux-capability-and-failure-cases) on the target storage. Keep general-purpose procfs access outside the v1 API. |

#### Maintaining the conformance suite

Use fresh, independently seeded typed fixtures with cleanup, declared
workloads and exact name/target bytes. Share public assertions across direct,
restricted and rebased views including preloaded exports and encoded archives.
For native races supply platform actors, barriers and bounded stress with
deadlines. Pause mutations to check markers and allowed combinations of
object, code, effect and state. Report counts and skips per profile.

Keep ordinary CI, unprivileged permission controls and syscall traces even
with merged coverage. Compare split jobs' union with each configuration's
inventory and run leftovers.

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

Start with actual validators then the milestone 2 memory client through the
interface, closing on both read outcomes. Prove panic freedom for named Go
functions under public preconditions and declared external contracts. Check
nil dispatch/dereferences, slices, allocation, conversions and integer widths,
assertions, comparisons, map writes, division and explicit panic, including
malformed-input branches. Intentional `Must` panics outside contract,
termination, deadlock, process exhaustion, external bodies and persistence
need separate treatment.
[Go language specification](https://go.dev/ref/spec) ·
[Gobra tutorial](https://github.com/viperproject/gobra/blob/master/docs/tutorial.md)

Prove implementation bodies meet interface postconditions for every admissible
input without stronger assumptions. Named methods can share one receiver
predicate for visitor or source state. Annotate production Go with companion
ghost definitions. Justify correspondence of separate models.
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

Model only needed observations of context, time, identity, permissions, counts
and EOF. Validate untrusted counts before slicing. Impossible counts are
operational failures with nil code and all prior or uncertain effects. Buffer
access cannot establish progress. Isolate reflection, foreign unwrap,
syscalls, codecs and transport. Formatting and error methods are executable
dependencies. `Classify` termination needs safe, finite and stable unwrapping.

Record omitted and `trusted` bodies as assumptions. Give each assumed
primitive a named specification and [test](#8-conformance-and-failure-cases).
Identify native binding and atomic steps with rights and configuration, model
lost replies after effective remote mutations and state barrier assumptions.

Pin verifier, backend, solver, Go, widths and flags. Show that a client can
meet the preconditions. Test each obligation with a negative control, such as
removing a count bound to break `p[:n]` or skipping close on failure. Record
packages, methods, assumptions, timeouts and per-width results. Claim proof
only after implementation and clients pass.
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

Fuchsia directory handles and composed namespaces inform the view model.

| Reference | Relevant design idea |
| --- | --- |
| [Fuchsia filesystem architecture](https://fuchsia.dev/fuchsia-src/concepts/filesystems/filesystems) | Directory handles and namespace routing |
| [Afero](https://github.com/spf13/afero), [go-billy](https://github.com/go-git/go-billy) | Go filesystem interfaces, wrappers, and scoped views |
| [go-vfs](https://github.com/twpayne/go-vfs) | Declarative filesystem fixtures |
| [filepath-securejoin](https://github.com/cyphar/filepath-securejoin/tree/9e667cafd6b022fac5ae8711ace2204eeec95207/pathrs-lite) | Handle-returning directory creation, partial lookup fixtures and concurrent creators |
| [libpathrs](https://github.com/cyphar/libpathrs/tree/1d5d9b0da32a053dc071ccaa5ca0c73d926b3913) | Directory-handle construction, atomic exchange, race outcomes and missing-syscall CI profiles |
| [gost](https://github.com/usmanhalalit/gost), [c2fo/vfs](https://github.com/C2FO/vfs) | File and directory facades for storage backends |

### Directory API precedents

| Interface | Enumeration choice | Consequence for this design |
| --- | --- | --- |
| POSIX directory streams and Win32 file searches | Unix `readdir` advances a directory stream in filesystem-dependent order. Windows returns a search handle and the first match, then advances with `FindNextFile`. Win32 does no sorting. | A cursor can stream entries and release resources on early close. The [Windows adapter](#windows-handles-and-directory-cursors) enumerates the bound directory by handle. [readdir(3)](https://man7.org/linux/man-pages/man3/readdir.3.html) · [FindFirstFileW](https://learn.microsoft.com/en-us/windows/win32/api/fileapi/nf-fileapi-findfirstfilew) |
| Go `io/fs` and go-billy | Go’s `ReadDirFile.ReadDir(n)` supports batches in directory order. Its `iofs.ReadDir` helper collects entries sorted by filename. go-billy exposes a sorted whole-directory slice. | Keep the simple sorted call for callers who need it. A batch primitive also serves early-exit scans. [Go directory handles](https://pkg.go.dev/io/fs#ReadDirFile) · [Go collecting helper](https://pkg.go.dev/io/fs#ReadDir) · [go-billy](https://pkg.go.dev/github.com/go-git/go-billy/v5#Dir) |
| WebDAV | A depth-one `PROPFIND` can describe the collection and its immediate members in one multistatus response. Their order has no significance. | An adapter can parse the response incrementally, omit the collection itself, and return bounded batches without requiring server pagination. [RFC 4918 §9.1](https://www.rfc-editor.org/rfc/rfc4918.html#section-9.1) |
| Amazon S3 | `ListObjectsV2` returns pages with opaque continuation tokens. General-purpose buckets return keys in lexical order. Directory buckets provide no such order. | A directory handle can hold the token privately and buffer unused entries. A public offset or last-name cursor would promise semantics the provider need not support. [S3 ListObjectsV2](https://docs.aws.amazon.com/AmazonS3/latest/API/API_ListObjectsV2.html) |
| SQLite VFS | Neither `sqlite3_vfs` nor its per-file `sqlite3_io_methods` has a directory-listing method. The per-file table includes read, write, and close. `xOpen` reports actual read-only access through its output flags. | SQLite supplies a precedent for a combined file interface. Its database-specific API leaves directory ordering and pagination unspecified. Our `Open` has no output mode flags, so it must reject a requested write mode it cannot grant. [SQLite VFS](https://www.sqlite.org/c3ref/vfs.html) · [SQLite file methods](https://www.sqlite.org/c3ref/io_methods.html) |

## 10. V1 release scope

Qualify the root package, memory, native profiles, restricted views, fixed
mounts, conformance tools and [baseline helpers](#public-helper-index)
together. Adopt proposed additions individually. Name configuration,
operation, access mode and path shape. Creation claims require direct and
nested cases plus concurrent parent moves.

| Release target | What qualifies it | Qualification references and recorded observations |
| --- | --- | --- |
| Memory, helpers, restricted views and fixed mounts | Run the core suite and the advertised optional operations, including the same calls through wrappers and mounts. | [Reference behavior](#in-memory-reference) and [acceptance cases](#paths-handles-and-resolution) |
| Linux shared tree | Exercise scoped lookups, direct and nested creation, and the published limits on other nested changes. Identify how the backend admits an existing regular file before claiming overwrite support. | [Recorded ext4 syscall observations](#recorded-linux-observations) and [remaining capability cases](#linux-capability-and-failure-cases) |
| macOS shared tree | Exercise direct and nested workloads, ancestor moves and every enabled extension on its target volume. | [Confinement cases](#macos-confinement-cases) and [capability cases](#macos-capability-and-failure-cases) |
| Windows shared tree | Exercise direct and nested workloads, concurrent moves and independent handle lifetimes. Qualify source-link mutations, ACLs, storage guarantees and network shares individually. | [Baseline and extension cases](#windows-release-cases) |
| Optional archive and remote adapters | Qualify each archive format or named deployment on its own workload. A named remote service gates the core release only by release-owner decision. | [Archive fixtures and release cases](#archive-image-release-cases) and [remote release cases](#remote-release-cases) |

Writable native baselines must demonstrate `WriteFile` overwrite including
[admission fallbacks](#native-regular-file-tests). Overwrite copy also needs
comparable live identities and truncation. Strict publication qualifies
separately. See [alternatives](#fallback-coverage-by-feature).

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

Qualify plain tar, single-member tar.gz and single-disk ZIP separately with
the [archive cases](#archive-image-release-cases) under existing interfaces.
Publish dialects, finite defaults, integrity timing and handle capabilities
without changing baseline gates.

### Remote release decision

Start with a named immutable read-only WebDAV export passing [remote
cases](#remote-release-cases). Mutable services must prove stable binding
across replacement and qualify each write or mutation. Release owners may gate
v1 on a named service once configuration, workloads and results are available.
Qualify SFTP and direct 9P separately, including direct and nested fid-rooted
reads, mutations and moves. SSHFS, v9fs and NFS claims cover only tested
native mount configurations and operations.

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

[Proof contracts](#public-proof-contracts) apply throughout. **Specified in
the v1 design** marks baseline helpers. **Proposed additions** qualify
separately with their own acceptance cases and no required interface changes.
See [constructors](#acquiring-the-first-view), [core
methods](#core-interfaces), [extension
dispatch](#direct-helpers-in-package-gofs) and [advance
checks](#when-to-check-support-in-advance).

#### Path, name and error utilities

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

### Recommended helper contracts

Build [navigation](#building-and-looking-up-names) on
[`Path.Child`](#paths-and-names), then bounded reads, [write
helpers](#creating-appending-and-publishing-contents) and the configured view.

#### Building and looking up names

`OpenDir` and `Sub` use `Resolve` with shared CWD and budget. Require an
existing directory, then acquire literally on the supplied view with core
checks even after replacement. Transfer independent ownership even at root.

`Lookup` uses `Lstat` semantics, including dangling links and directory
requirements for trailing slash or dots. Resolve relative CWD first,
propagating errors. Only operand lookup's own `ErrNotExist / EffectNone`,
including a missing ancestor, gives `Info{}, false, nil`. Other failures
return zero, false and error. Enforce vacancy separately at insertion.

#### Reading a file with a byte limit

`ReadFileLimit` follows `ReadFile` including nil bytes on every failure.
Reject negative `maxBytes` before lookup (`ErrInvalidOptions`). Allocate
incrementally. Count actual bytes, allowing zero and
[`MaxInt64`](#a-checked-arithmetic-obligation-for-bounded-reads). At the limit
require exact EOF with the last bytes or probe one additional byte. Empty
successes remain pending under [progress
rules](#other-values-a-caller-can-receive).

First excess byte gives proposed `ErrReadLimit / EffectNone` in a helper
`OpError` for bounded reads, captures, scans and rewrites. Preserve non-EOF
errors even with final bytes. Combine independent read or close failures with
excess under nil code.

#### Creating, appending and publishing contents

| Proposed helper | What the caller asks for | Implementation and observable outcome |
| --- | --- | --- |
| `WriteFileExclusive` | Write these bytes only if this exact name is vacant. | Resolve the parent as for exclusive `Open`. Open the literal slot with `Write + Create + Exclusive + RegularOnly` and the supplied security. An occupied file, directory or link gives `ErrExist` at the vacancy check. An empty input still claims the name. |
| `AppendFile` | Add bytes at the end of a regular file, creating it if missing. | Use `Write + Create + Append + RegularOnly` with the supplied security and the nonexclusive `Open(Create)` link policy. Each write appends at the backend. Seeking to the end would race another writer. Concurrent appenders can interleave across writes. Empty input can create an empty file. |
| `WriteAtomicAt` | Publish a complete stream from a decoder or request body at a path expression. | Validate a non-nil reader interface and all options first. Use the literal final-slot and root rules of `WriteFileAtomic` and dispatch `WriteAtomic` once when the slot is admissible. Pass the original reader, which the caller owns. The backend may consume a prefix before refusing. Propagate its result without fallback, buffering for replay, or a second submission. |

Validate security first. Reject terminal dots on literal slots. At root
exclusive gives `ErrExist`, append and publication `ErrIsDir`. Preserve
existing append security. Treat short nil-error writes as `io.ErrShortWrite`,
close once and join independent failures. Ordinary creation may expose
incomplete contents. Account for reservation or appended prefix and never
replay or remove after uncertainty.

#### Reusing a working directory and traversal policy

`NewView` borrows `FS` and stores canonical CWD and copied `Options` without
I/O, context or `Close`. Reject nil FS or bad options with
`ErrInvalidOptions`, zero CWD with `ErrInvalidPath`. Zero `View` returns zero
results and `ErrInvalidOptions`. Delegate exactly once with supplied context
and preserve results, cancellation and ownership. Relative calls resolve CWD
afresh, absolute calls use the borrowed root. Use `Sub(ctx, ".")` for stable
binding. Closing the borrowed view gives `ErrClosed` on later valid calls.

### Best-effort helpers

Use only when both outcomes suffice. See [acceptance
cases](#best-effort-helper-acceptance-cases). Preserve rights, confinement,
final-link policy, security and collision rules. Unless explicitly stated,
weaker attempts require the **exact primitive's own
`ErrNotSupported / EffectNone`**, successful cleanup and live context. Denial,
collision, cancellation, path, mixed and uncertain failures stop. Never replay
uncertain changes. [Preferred atomic
writing](#writing-with-preferred-atomic-visibility) follows this rule. `Move`
also handles routing refusals.

#### Moving an entry across mounts

Validate both canonical literal paths, options and a private copy of any
`CopyDelete` security before dispatch. Failure leaves `MoveNotStarted`. Record
the last attempted method even on failure. Both renames keep the same view,
operands and replacement policy including aliases, links and protection.

| Result of the current step | Next action |
| --- | --- |
| `RenameAtomic` succeeds | Return `MoveAtomicRename`. The destination changed atomically and the move completed, subject to the existing no-op rules. |
| `RenameAtomic` returns `ErrNotSupported / EffectNone` | Try `Rename` once. Success returns `MoveRename` with ordinary rename visibility. |
| Either rename returns `ErrCrossDevice / EffectNone` | Go directly to the copy option. Both rename methods have the same mount boundary. |
| Ordinary `Rename` returns `ErrNotSupported / EffectNone` | Use the copy option if enabled. When it is disabled, return the refusal from the last attempted rename. The same rule applies after a cross-device refusal. |
| Any other rename error | Return the error with the attempted method. No copy or delete begins. |

A non-nil `CopyDelete` permits regular-file copy to a **vacant** destination
even with `Rename.Replace`. `&CreateSecurity{}` accepts destination defaults.
Require control of both names, parent routes and source writes through all
aliases and handles throughout. ID checks cannot prevent deletion of a
replacement. Otherwise leave copying disabled.

Set `Method` to `MoveCopyDelete` and call `Copy` through the same view with
`NoClobber`, `RejectSourceLink`, no following and supplied security. Occupied
destinations give `ErrExist`, source links `ErrSymlink`, directories
`ErrIsDir`, known special files `ErrNotSupported`. Both names and partial
contents may be visible. Metadata can differ and other hard links keep the
original. No method guarantees durability.

Only after exact EOF, successful writes and both closes set `CopyComplete`,
check cancellation and `Remove` the original source once. Require confirmed
removal for success. Leave the destination on error. Report both paths and
stage.

| Failure in the copy branch | What the caller knows |
| --- | --- |
| Copy fails or either close fails | `CopyComplete` is false. No source removal was submitted. Report the copy’s effect on the destination, translated to the whole move. A confirmed destination change with removal pending is partial. An unresolved destination change is unknown. |
| Copy succeeds, then the context expires before removal or removal definitively refuses | `CopyComplete` is true and the move has `EffectPartial`. The destination copy completed. This call left the source in place. |
| The removal request may have committed and its reply is lost | `CopyComplete` stays true and the move has `EffectUnknown`. Reconcile the source binding before attempting any cleanup. |
| Source removal is confirmed applied and a later error is reported | Preserve the error and report `EffectApplied` for the move. |

#### Writing with a preferred file barrier

`WriteFilePreferSync` follows `WriteFile` once, then `Sync` on the same handle
only after successful writes. Always check close. Eligible refusal with clean
close gives `false, nil`. `synced` records barrier success even if close
fails. Preserve cancellation, I/O, simultaneous failures and uncertain
close-time commit. Readers may see partial changes. Directory entries need
their own barrier.

#### Opening with preferred coherence

`OpenReadPreferCoherent` resolves once then applies
[`OpenPreferCoherent`](#copying-opening-and-overwriting-regular-files) to
`Read + RegularOnly`. Accept possible stale reads or a replacement on retry.
Request `Coherent` directly when required.

### Fallback coverage by feature

[Names and links](#names-links-and-temporary-files) · [Regular
files](#copying-opening-and-overwriting-regular-files) ·
[Offsets and identity](#offsets-file-lengths-and-identity) · [Metadata and
barriers](#advisory-metadata-durability-and-locking) ·
[Single-writer operations](#operations-with-a-single-writer) ·
[Polling](#directory-polling)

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

Apply alternatives within the same view. Never bypass adapter refusals by
changing mounts, unwrapping, lossy conversion or host access.

#### Rules shared by portable alternatives

Apply [best-effort rules](#best-effort-helpers). Missing optional I/O
interfaces permit algorithm choice before transfer. `EffectNone` says nothing
about position or bytes consumed. A failed close always stops retries. Never
retry after transferring payload. Only the replay contract permits a fresh
source after consuming input during private staging. Check cancellation
between chunks and release locks before external methods.

Default to canonical no-follow paths, literal slots and `RegularOnly` for
regular I/O. Validate paths, security, required interfaces, offsets and limits
before acquisition. Negative budgets give `ErrInvalidOptions`. Check
addressability and overflow. Use [bounded read
rules](#reading-a-file-with-a-byte-limit) including zero plus probe. Borrow
supplied handles. Own acquisitions until explicit handoff and include all
earlier effects and cleanup errors.

#### Names, links and temporary files

- **`RemoveIfExists`** — Call `Remove` once. Accept confirmed
  `ErrNotExist / EffectNone` for operand or parent. After eligible refusal,
  fresh `Lstat` may confirm absence. Propagate failed observation or return
  original refusal for a present entry. No descent.
- **`RemoveOrRenameAside`** — Require distinct non-root paths in one view.
  After an eligible unsupported removal try zero-option `Move` to spare, no
  copying. Return true only for confirmed rename including applied with
  cleanup failure. Nonempty, occupied, protected or uncertain outcomes stop.
  Caller disposes of retained entries, possibly whole directories.
- **`ReadlinkIfSupported`** — Return exact text and true. On refusal `Lstat`
  literally. Link means unknown text, another kind `ErrNotSymlink`. Propagate
  lookup errors. Replacement can win.
- **`SymlinkOrCopyFile`** — Validate options then normally create a link with
  original bytes and security without target lookup. Return true for confirmed
  link creation even dangling or with cleanup error, false for unconfirmed or
  copy. `RequireRegularTarget` checks before creation. Failure stops both
  attempts. Coordinate target and parents for stability.
- **Link fallback** — Only eligible `CreateSymlink` refusal permits copy.
  Check the target now unless already checked. Resolve [stored
  text](#resolution-order) from link parent or allowed view root under
  supplied options. Charge only actual links. Missing gives `ErrNotExist`,
  directory `ErrIsDir`, special `ErrNotSupported`. Use canonical result for
  fresh literal `Copy` with `NoClobber` and supplied security. Replacement may
  win. Missing source prevents creation. Copy may be partial and is
  independent thereafter.
- **`CreateTempFileIn`** — In the bound directory accept an empty prefix but
  reject slash/NUL. Copy and validate security before generation (nil →
  `OwnerOnly`, `&CreateSecurity{}` → backend defaults). Append hex of 16 fresh
  `crypto/rand` bytes each attempt. Use
  `Write + Read + Create + Exclusive + RegularOnly` without weakening. Retry
  only own confirmed collisions while live, at most 32 attempts. Propagate
  random failure, final collision or other error. Transfer direct-child name
  and independent file on success. Return nil file on error.

| Failure | Returned name |
| --- | --- |
| Before submitting a create, including validation, cancellation or random-source failure | Zero `Name`, even after earlier confirmed collisions. |
| The create had `EffectNone`, including a final collision | Zero `Name`. No slot was claimed by the helper. |
| The create had `EffectApplied`, `EffectPartial` or `EffectUnknown` | The attempted direct-child `Name`. Preserve its virtual path, the effect and the failure cause in the diagnostic. Stop without retry or automatic cleanup. |

Use the name for reconciliation only. Remove only after establishing current
ownership, even after successful creation.

#### Copying, opening and overwriting regular files

- **`OpenPreferCoherent`** — Validate flags, then add `Coherent` and
  `RegularOnly`. If coherence was optional and the open definitively refused
  unsupported without effects, retry once clearing only `Coherent`. Keep
  access, security, collision, append, truncation and creation settings. Fresh
  selection can see replacement. Possible creation or truncation stops retry.
  Return the owned file with the granted coherence flag, or `nil, false, err`.
- **`OpenWithCreationPolicies`** — Require `Create`. Validate all flags and
  complete policies first. Start at `open.Security` (index zero), then caller
  alternatives in order only after eligible refusal. Keep view, path and all
  other flags. Never synthesize defaults, alter principals or repair security
  later. Require private access in every policy if mandatory. Index records
  submission even on existing files. Failure returns nil and −1.
- **`WriteFilePortable`** — Try `Write + Create + Truncate + RegularOnly`. On
  refusal open existing `Write + RegularOnly` and `Truncate(0)`. If either
  refuses, close any handle cleanly and try existing-only truncating open.
  Only confirmed leaf absence under established parent permits exclusive
  creation with supplied security. Collision stops with `ErrExist`. Select
  afresh in the original view. Write only after truncation or creation, never
  leaving an old tail as success.
- **`WriteStreamPreferAtomic`** — Validate as literal `WriteFileAtomic`.
  Borrow `ReplaySource`, calling `Open` serially outside locks at most twice.
  Each success supplies an independent stream of identical immutable bytes at
  zero, failure genuine nil and error. Try `WriteAtomic` and close the stream.
  Only eligible publication refusal and clean close allow acquiring a fresh
  stream **before** destructive `WriteFilePortable` acquisition. Transfer
  once, close destination then source. Source and cleanup errors never trigger
  fallback. Report confirmed atomic publication even on later cleanup failure.
  For nonrepeatable input use strict `WriteAtomicAt` or bounded capture.
- **`CopyFilePreferAtomic`** — Capture one `Read + RegularOnly` source within
  `maxBytes` under `ReadFileLimit` rules. Check close before touching
  destination. Source failure gives `false, err`. Return
  `WriteFilePreferAtomic` results on the literal slot. Accept aliases or
  incomparable domains, including rewriting or severing hard links. Use strict
  `Copy` for same-file rejection, no-clobber, link preservation or in-place
  identity.

#### Offsets, file lengths and identity

**`OpenSeekableRead`** transfers a read-only wrapper if the opened regular
file offers both `io.ReaderAt` and `io.Seeker`. Otherwise capture from start
to exact EOF within `maxBufferBytes`, check close and return fixed private
bytes with `buffered=true`. Capture may observe concurrent changes. Both start
at zero, support independent positioned reads and enforce closure. Never
switch data mid-read.

**`ReadFileAt` and `WriteFileAt`** use a private existing regular handle with
appropriate direction, no creation, append or truncation. Empty `p` still
validates, opens and closes without scanning or writing.

1. Prefer positioned transfer. On absence or its own zero-count unsupported
   refusal, seek to `off` from start or use the fresh zero cursor at zero.
   Wrong successful position ends with nil code, `EffectNone`, no payload and
   checked close.
2. For absent or refused seek, establish cursor zero or close cleanly and
   reopen (possible replacement). Never reopen after payload. Discard exactly
   `off` bytes with bounded scratch. Sequential positive-offset writes require
   a private read/write handle for both prefix and write. Propagate denial.
3. Count only bytes in or from `p`. Fill sequential reads across short
   successes. Partial native transfers end the attempt.

| Result while consuming the prefix for a nonempty range | `ReadFileAt` | `WriteFileAt` |
| --- | --- | --- |
| Clean EOF before `off` | Return zero payload bytes and exact `io.EOF` after a clean close. | Return `ErrNotSupported / EffectNone`. The sequential cursor cannot place the write beyond EOF. |
| Last prefix bytes arrive with exact EOF at `off` | Return zero payload bytes and exact `io.EOF` after a clean close. | The cursor is at the requested offset. Write the payload there. |
| Any non-EOF read error, even with the last needed prefix byte | Return zero payload bytes and the failure. | Return zero payload bytes and the failure. Issue no write. |

Return short clean reads with exact EOF, full boundary reads with nil or exact
EOF. Preserve non-EOF failures even on final bytes. [`io.ReadFull` or
`io.CopyN`](https://go.dev/src/io/io.go) can mask those. Short writes require
errors. Retain counts and independent close errors. Close-only failure gives
nil code and supersedes orderly EOF.

**`MeasureFile`** opens `Read + RegularOnly`, tries `Size`, then
`Seek(0, io.SeekEnd)` on refusal, then counts through EOF within
`maxScanBytes` for absent/refused seek. Scan directly from known zero. If
uncertain, reset via `Seek(0, io.SeekStart)` requiring exact zero. Only
eligible reset refusal permits one fresh open after clean close before
consuming bytes. Scan directly, possibly measuring a replacement. Never mix
handles. Check close and zero results on failure. `scanned` means a successful
count over time.

**`SizeWithPrivateCursor`** borrows an exclusive cursor. After refused `Size`
use the same seekable handle (otherwise retain refusal). Save via
`Seek(0, io.SeekCurrent)`, seek to end and always attempt restoration after
successful save even on failure or cancellation. Failed save stops with
uncertain position. Failed or incorrect restoration also leaves uncertainty
and joins any measurement error. Prefer preserving offsets on failed seeks.
Use strict `Size` for undisturbed measurement.

**`SameFileIfKnown`** probes both live handles. Unsupported identity or
differing domains yield `known=false`. Propagate either terminal failure even
if the other probe refused. Only common-domain IDs establish equality or
difference.

#### Advisory metadata, durability and locking

**`ApplyMetadataIfSupported`** validates all present fields before mutation
(zero mode explicit, empty request `ErrInvalidOptions`). Apply literal `Chown`
once for the pair, then `Chmod`, then `SetModTime` as requested. Mark
successes `Applied` and eligible refusals `Unsupported`. At terminal error
stop with masks, stage and cumulative effect. Count the current field only if
fully confirmed even on cleanup failure. Partial pairs and uncertain fields
enter neither mask. Stabilize names or accept independent selections. Use
strict operations for required security.

**`SyncIfSupported`, `DirSyncSupported`, `SyncDirIfSupported`,
`TryLockIfSupported`** dispatch once, returning true on success, false without
error only on eligible refusal. Missing file extensions prove nothing about
lifetime. `CheckDirSync` only observes support. Use the original pre-bound
view for the barrier. `ErrLocked` including reentry remains an error. Only
true grants exclusion until caller close. On uncertainty avoid protected work
and close once. Otherwise omit the task or use coordination honored by every
participant.

#### Operations with a single writer

`SingleWriter` requires external serialization of every actor affecting names,
routes or contents including aliases and other views from first observation
through final close. Stay on the supplied view and stop on partial or
ambiguous changes.

| Helper | Preferred operation | Allowed procedure after a capability refusal |
| --- | --- | --- |
| `OpenRegularSingleWriter` | Request the supplied valid flags with `RegularOnly` set. | On refusal, inspect the literal name under the guard. A regular file can be opened with the admission flag cleared. A vacant slot permits the requested regular-file creation. Preserve `Exclusive`, `Coherent`, security, access directions and no-follow lookup. Apply occupied-slot precedence and the core kind errors. If any actor can rebind the entry, use the strict open. |
| `AppendFileSingleWriter` | Native regular-file append with the normal create settings. | Open the existing regular file without truncation. Position a private writable cursor at EOF with `Seek`, or use a private read/write cursor and drain it to exact EOF. Then write the payload once. An established vacant leaf can be created under the stated serialization and security. An open that already created a file contributes to the effect if positioning later fails. |
| `WriteFileExclusiveSingleWriter` | Exclusive creation of a regular file at the literal slot. | Establish the parent, then check the literal name with `Lstat`. Every occupied entry, including a dangling link, gives `ErrExist`. Only confirmed leaf absence permits ordinary `Write + Create + RegularOnly` with the same security while the guard holds. |
| `RenameNoReplaceSingleWriter` | `Move` with no replace and copying disabled. | On its own unsupported refusal, apply the identical-path rule below. For different paths establish both parents and confirm the literal destination is vacant. While both slots remain guarded invoke `Move` with `Replace: true` and copying disabled. Cross-device, collision and permission errors stay terminal. An occupied alias remains a collision. |
| `ResizeFileSingleWriter` | Open the existing regular file for writing and call handle `Truncate(size)`. | For zero length, try an existing-only truncating open. For growth, prefer extending the same handle with explicit zeros. Shrink or unavailable in-place resize can use the bounded rewrite below. |
| `ReplaceIfContentsMatchSingleWriter` | Compare the existing regular file’s bytes with `expected` while the caller holds the guard. | On an exact match, use `WriteFilePreferAtomic` to publish `data` to the same literal slot. Return `matched=false, nil` for an observed difference and `matched=true` if the comparison passed, including when publication later fails. |

- **Rename** — For identical paths after eligible refusal call `Move` with
  replacement and no copying, skipping vacancy only. Require backend
  validation of existing movable source and propagate further refusal. Aliases
  still need vacancy.
- **Append** — Prefer existing-only positioning. If seek is absent or refuses
  before writing, close cleanly and acquire fresh read/write access as needed.
  Under guard ordinary creation can substitute for unsupported exclusive
  creation with the same security. Check close. Never retry short writes or
  lost close replies.
- **Resize** — Validate `size` and `maxRewriteBytes` first. Known equality
  suffices. Grow from live EOF with exact zero chunks via positioned writes or
  private cursor. Stop after any effective prefix or uncertain submission.
  Native resize and truncating open need no buffer. Budget the entire rewrite
  including padding. Excess gives `ErrReadLimit / EffectNone` before mutation.
  Close prior handles cleanly, gather desired prefix through length or EOF,
  retain final-byte errors and check source close. Try existing-only
  truncating open on the guarded object. Only its eligible refusal permits
  `WriteAtomic` with commit-time security. `replaced` means confirmed
  replacement, leaving aliases on the old object. In-place changes affect
  aliases. Never switch after partial rewrite.
- **Conditional replacement** — Compare at most expected length plus one
  probe. Mismatch needs clean close, equality exact EOF. Preserve final-byte,
  close, absence and permission errors. Propagate publication failure with
  `matched=true`. No version history or token.

#### Directory polling

`PollDir` compares one complete sorted `ReadDir` with the last successful
listing under the same naming policy (nil means empty). Before I/O reject
invalid or duplicate previous raw names with `ErrInvalidOptions`. Duplicate
current names give `ErrConflict`. Return current listing and sorted union of
added, removed and changed names. Compare kind, `MountProtected`, presence and
known values only, full principal triples and time instants. Any failure
including close returns nil slices. Keep the last complete baseline. Caller
controls interval and cancellation. Transient entries and content-only changes
may disappear. Rename may appear as removal plus addition. Reliable events
need a qualified source.
