# Architecture

`gofs` defines a filesystem as a view rooted at a directory. The same
[core interfaces](core.go) serve an in-memory tree and native directories
on Linux, macOS and Windows. A view binds to a directory object. Renaming it or
reusing its old name leaves the view attached to the original object.

| Package | Responsibilities and entry points |
| --- | --- |
| [`gofs`](core.go) | Values, policies, errors, `FS`, `File`, `Dir` and [`RunConformance`](conformance.go) |
| [`mem`](mem/memory_tree.go) | `NewMemory` creates an independent, empty, volatile tree |
| [`native`](native/) | `OpenLocal` binds a host directory. Linux and macOS also accept an open directory via `OpenLocalFromFile` |
| [`internal/*`](internal/) | Shared allocation, diagnostics, snapshot cursors and test helpers |

The backends implement the public interfaces independently. See the
[README](README.md) for usage and [development commands](README.md#development).
The [v1 design](docs/filesystem-abstraction-design.md) describes the full
contracts and planned extensions.

## Core contracts

### Paths and metadata

`Name` and `Path` preserve bytes, including invalid UTF-8. Paths are absolute
within a view. Only `/` is root. The zero path, empty components, `.`, `..`
and NUL are invalid. Core lookup never follows symlinks. `LinkTarget`
preserves arbitrary bytes, subject to backend restrictions at creation.
[Text and JSON codecs](path_text.go) use canonical ASCII percent escapes,
preserve separators and update values only on successful decoding.
Path construction, rendering and component extraction check both integer
overflow and allocation limits.

[View translation](path_view.go) is lexical. `InParentView` adds a root
prefix and `InSubview` removes it at a component boundary. `Translate` uses
roots recorded in a common view without building the intermediate path.
Those roots can go stale after a move even while the views remain usable.

[`Lstat` and directory entries](metadata.go) report a concrete kind, including
`KindOther` for special files. Failed lookup returns zero `Info` with
`KindUnknown`. Check availability separately for mode, size, time and
principals. A reported size can differ from the bytes a generated file
returns. [Creation policy](security.go) distinguishes an omitted mode from
explicit `0000`. Copy only known permissions with `WithMode(info.Mode.Perm())`.

### Handles and mutations

Views support concurrent calls. `Open`, `OpenDir` and `Sub` return independently
closable handles or nil on failure. Closing the parent or canceling the
acquisition context leaves acquired handles usable. Serialize calls on each
file or cursor and check every close error.

- [`Open`](open_options.go) defaults to reading, even with `Create`. With
  `Write`, request `Read` explicitly for both directions. The built-in
  backends open only regular files as streams. Each open starts at zero with one
  cursor for reads and writes. `Append` places each nonempty write at the
  current end and advances the cursor past it. Open-time `Truncate` runs
  once, even with `Append`.
- `File.Size` reports the exact logical length when supported. `Truncate`
  preserves the common prefix and zero-fills growth. Both operate on the
  opened object without moving offsets. `Coherent` requires participating
  handles to see completed writes and resizes.
- Reads and writes return counts within the supplied buffer, even on error.
  Consume `p[:n]` before handling a read error. Writes leave the input intact.
- `ReadDir(ctx, n)` with positive `n` returns a nonempty batch or an error,
  with exact `io.EOF` at exhaustion. For `n <= 0` it returns all remaining
  entries, a non-nil empty slice at exhaustion, or the completed prefix with
  an error. Callers own returned entries. Resume after cancellation with
  a fresh context. Terminal failures repeat until close.
- Creation needs an existing parent. Exclusive creation reserves a vacant
  name atomically. Security applies at insertion and the creating handle
  keeps its requested access. `Remove` refuses nonempty directories.
  `Rename` requires vacancy for distinct paths unless `Replace` is set.
  Identical paths still require validation. Neither operation can move or
  remove the root. Link and metadata operations act on the literal entry.

### Errors and effects

[`OpError`](op_error.go) records the public operation, paths, failing stage
and component, portable code, effect and underlying cause. Use
[`Classify`](classify.go) on failure. It follows single-cause wrappers to
the first operation boundary. `errors.Is` can also match a cancellation
cause when the public code is nil. Keep the original error for decisions
and use [JSON](op_error_json.go) for diagnostics.

`EffectNone` confirms no change, `EffectPartial` confirms some changes and
`EffectApplied` confirms the requested change despite a later failure.
With `EffectUnknown`, inspect the target before retrying. An open can fail
after publishing a name and a writable close can report delayed failure.

## Backends

### Memory namespace and file length

All views of a [memory tree](mem/memory_tree.go) share a namespace `RWMutex`.
`Open` looks up existing files under a read lock. Creation releases it and
rechecks the slot under the write lock. [Mutations](mem/memory_mutation.go)
hold that lock from lookup through publication. Before changing either map,
rename validates both parents, checks replacement rules and rejects moves
below the source. File handles and subviews retain their nodes.

All views act as one owner. Search, listing and mutation require the
directory's execute, read and write bits respectively. Files default to
`0600`, directories to `0700` and links to `0777` (`0700` with `OwnerOnly`).
Memory supports the nine permission bits and refuses principal assignment.
Modification times remain unknown until explicitly set.

A per-file lock protects [shared bytes](mem/memory_data.go), append placement
and [length changes](mem/memory_length.go). Writes are immediately visible.
Growth clears gaps even in reused storage. Truncating to zero releases the
buffer.

[`OpenDir`](mem/memory_snapshot.go) captures the whole directory, including
metadata, regardless of batch size. It locks the namespace for reading,
serializes captures per directory and takes read locks on distinct files.
Sorting by raw name bytes happens after unlocking. Large directories cache
name order until mutation. Each scan captures fresh metadata.

### Host paths

[Host conversion](native/host_path.go) is separate from lookup.
`FromHostPath` resolves relative input against the working directory and
cleans dot components lexically. `ToHostPath` reverses the mapping for the
full local view. Neither checks existence or binds entries. Windows maps
`C:\work` to `/diskC/work` independently of the captured drive table.

Use [`ExpandHostPath`](native/host_expand.go) for trusted input. It expands
a leading `~` component and environment variables once before cleaning.
[User directory helpers](native/host_dirs.go) use Windows Known Folders,
macOS home-relative conventions or XDG settings. XDG lookup can follow
host symlinks outside the view and limits `user-dirs.dirs` to 1 MiB.

### Native confinement

Each path call starts at a bound root. Native cursors inspect children
without following links, relative to an independent directory handle.
They skip names confirmed missing and retain unread records on cancellation.

**Prevent concurrent moves if a change must stay beneath the root.** A move
can carry a selected parent or source outside the view during a call.
Mounts and hard links can expose objects elsewhere on the host. The
[confinement guarantees][scope] depend on the kernel and filesystem.

### Unix constructors and handles

On Linux and macOS the [constructors](native/local_constructor_unix.go)
accept canonical absolute paths without symlinks. One trailing slash is
allowed. An empty root selects `/`. `OpenLocalFromFile` borrows a searchable
directory under `SyscallConn.Control` and binds an independent descriptor.
The caller keeps the file and its position. Closing the temporary duplicate
can release process-owned POSIX locks on that directory. Other platforms
return `ErrNotSupported` for non-nil files. Nil always gives `ErrInvalidOptions`.

Each call retains a close-on-exec root reference under the [view
lock](native/local_view_unix.go). The backends share [cursor
batching](native/local_handles_unix.go), [stream access and
truncation](native/local_stream_unix.go), metadata conversion and mutation
cleanup. [Truncation errors](native/local_length_unix.go) have the same
effect classification during `Open` and `File.Truncate`. If closing a
rejected stream also fails, the diagnostic retains both causes and
drops the portable code.

The [Unix adapters](native/local_sys_unix.go) share access and append
flags for new and existing files. Each platform adds its own lookup flags.
The [stream tests](native/local_stream_unix_test.go) read the descriptor
flags directly to check access, append, blocking and close-on-exec.
Both backends cache a successful boot ID lookup and retry after a failed
lookup. Linux still checks the calling thread's user namespace when
reporting principals or applying ownership changes.

### Linux core

Linux requires version 5.6+ with scoped `openat2` and accepts an `O_PATH`
directory for `OpenLocalFromFile`.
[Scoped lookup](native/local_sys_linux.go) uses `RESOLVE_BENEATH` and
`RESOLVE_NO_SYMLINKS`. Metadata uses `statx` with legacy fallbacks. Unreliable
timestamps remain unknown on 32-bit legacy ABIs. Numeric principals depend
on procfs supplying the current boot and user namespace identifiers.

#### Opening a stream

1. Probe `OPENAT2_REGULAR` on the same OS thread as the open. Use kernel
   type enforcement when the probe confirms it works.
2. Otherwise pin the literal entry with `O_PATH | O_NOFOLLOW`, check its
   native type and [reopen the pin](native/local_reopen_linux.go) through
   verified `/proc/thread-self/fd`. This preserves identity across unlink
   and name reuse. If the descriptor directory cannot be cloned privately,
   the host must keep mounts at the numbered entry stable during reopen.
3. Only when reopening is unavailable, retry by name from the root without
   creation or truncation. This nonblocking open can select a replacement.
   A substituted FIFO or device can briefly open and cause side effects.
   Recheck the descriptor before any stream I/O or truncation.

Creation uses scoped `O_CREAT | O_EXCL` on the full path from the root.
A replacement parent can receive the file. Nonexclusive creation requires
confirmed absence. Only a confirmed collision permits a bounded retry.
If publication is uncertain, the backend reports `EffectUnknown` and
leaves the slot alone.

#### Linux entry changes

[Namespace changes](native/local_mutation_linux.go) pin each distinct parent
and submit basenames. Replacing a parent's old name cannot redirect the
change. Distinct no-replace renames require `renameat2(RENAME_NOREPLACE)`.
Identical paths and replacement require `faccessat2` for parent permissions.
[`Readlink` and metadata changes](native/local_entry_linux.go) use the pinned
object. `CreateSymlink` supports only default creation security.
`Chmod` needs `fchmodat2` and `Chown` requires IDs from the current authority.

#### Linux storage assumptions

The adapter relies on each mount to honor literal lookup, handle lifetime,
independent offsets, atomic vacancy checks, permissions at insertion and
atomic `O_APPEND` placement. Explicit owner or group assignment at creation
is unsupported. [`File.Size`](native/local_length_unix.go) refuses known
pseudo-filesystems such as procfs and sysfs. Other mounts must supply an
authoritative length. `Coherent` needs live visibility across handles.
OverlayFS copy-up can leave earlier readers attached to a lower file.
The adapter does not probe these guarantees or promise durability.

### macOS core

The [Darwin walk](native/local_view_darwin.go) starts at `/` or a retained
directory. It passes one UTF-8 basename at a time to `openat`, requiring
`O_DIRECTORY | O_NOFOLLOW | O_CLOEXEC`. Search anchors use `O_SEARCH`.
If the kernel rejects that mode with `EINVAL`, binding also requires read
permission. The walk checks cancellation between components after releasing
the previous directory. Every cursor opens a fresh readable directory.
A file followed by `/..namedfork/rsrc` fails at the file, while an actual
directory named `..namedfork` works normally.
If a directory open returns `ENOTDIR`, a literal stat distinguishes a link
from another non-directory. A conflicting or failed stat leaves the
portable code unset and preserves the native errors.

A move can carry **the rest of a lookup** outside the original tree.
[Mutations](native/local_mutation_darwin.go) keep the chosen parent, or both
parents for rename. A new call starts again from the receiving view.
[Metadata](native/local_metadata_darwin.go) uses the bound root or a literal
child. Principals use the boot session UUID and decimal UID or GID.
The [syscall adapters](native/local_sys_darwin.go) check volume capabilities
on the selected descriptors before submitting changes. A failed check has
`EffectNone`, even if the provider returns an I/O error. `SetModTime` requests
only the modification time, preserving concurrent updates to the access time.

[Open](native/local_open_darwin.go) admits regular files only. It checks
the literal entry, opens it nonblocking without truncating, rechecks the
descriptor and clears nonblocking mode before any truncation or stream I/O.
A racing replacement can select another regular file or briefly open a
special file. Only confirmed absence permits exclusive insertion. A collision
can restart a nonexclusive open. A release failure stops retries and retains
the effect of any completed change.

#### macOS storage assumptions

- Use local storage with authoritative regular file sizes, atomic append
  and live visibility across independent opens. Append and coherent opens
  require `MNT_LOCAL`. The flag alone cannot establish those guarantees.
- Explicit permissions request POSIX mode bits subject to umask. Volumes
  ignoring ownership cannot enforce them. Private creation (`OwnerOnly`)
  and explicit creation principals are refused before insertion. Inherited
  ACLs can grant additional access.
- Distinct no-replace moves require valid and supported
  `VOL_CAP_INT_RENAME_EXCL` on both sides and use `RENAME_EXCL`. An alias
  or hard link occupies its slot. With replacement enabled, a confirmed
  alias or hard link to the source keeps both names unchanged. A release
  failure after this no-op reports `EffectNone`.
- To detect a move into a subtree through an alias, the longer walk
  records the device and inode of the selected directory at the shorter
  path's depth. This uses at most one extra descriptor stat and never
  resolves an ancestor again.
- The [name policy](native/mac_policy.go) assumes ordinary Unicode
  normalization and optional case folding. Within one directory it declines
  native moves involving non-ASCII or case-equivalent spellings when it
  cannot exclude aliasing. Directory listings preserve the returned UTF-8
  bytes. An invalid name ends the scan with `ErrInvalidName` after any
  completed entries.

### Windows core

[`OpenLocal`](native/local_constructor_windows.go) accepts a drive-qualified
directory or captures a [virtual drive root](native/local_view_windows.go)
for `""` or `"/"`. Each protected entry such as `/diskC` retains its handle
or binding error. Each call retains the view during traversal. Close retires
the view immediately and the last active call releases its anchors.

[Native opens](native/native_windows.go) use one validated component per
handle with `FILE_OPEN_REPARSE_POINT`. [Codecs](native/win_codec.go) reject
lossy UTF-16 conversion. The open adapter checks that the encoded name
and terminating NUL fit the 16-bit NT byte count before calling the kernel.
Native case and alias rules apply. Symlinks and
junctions have `KindSymlink`. Other reparse points have `KindOther`.
Only ordinary directories permit descent. [Stream opens][win-open] recheck
the handle before truncation. `FILE_CREATE` enforces vacancy.

- [`OwnerOnly`](native/local_security_windows.go) requires a protected DACL
  and an effective token whose user is its owner. Other creations inherit
  ordinary permissions. Principals use SIDs.
  Modes, principal assignment, `Chmod`, `Chown` and `Coherent` are unsupported.
  Append requires native local NTFS. Wine cannot establish NTFS guarantees.
- [Relative links](native/local_link_windows.go) are staged under a visible
  random sibling name and published by no-replace rename. Uncertain
  publication can leave the staging entry behind.
- [Remove and rename](native/local_mutation_windows.go) select POSIX or
  classic behavior from volume capabilities. Classic operations can fail
  while handles remain open. Classic removal checks vacancy after close
  and reports `EffectUnknown` if deletion remains uncertain. Sharing conflicts and
  pending deletions have no portable code. Windows refuses replacement of
  an existing empty directory.

## Backend conformance

[`RunConformance`](conformance.go) exercises public interfaces against a
[declared profile and fresh fixture](README.md#testing-a-backend) per case.
It checks validation, lifetime, literal traversal, open flags, offsets,
directory batches, namespace changes, metadata, size, resize and observable
state after refusal. The minimal backend exercises absent capabilities.
[Application scenarios](conformance_scenarios.go) cover Git ref updates,
database rollback and commit, mirroring and log rotation. Memory, Linux
and macOS run all four. Windows omits log rotation because it requires coherence.

### Directory lifetime after removal

The [shared test](native/directory_lifetime_test.go) reuses a removed
directory's name. The old subview and any cursors opened before or after
removal never see the replacement's marker. All failures below have
`EffectNone`. On NTFS, `STATUS_DELETE_PENDING` has a nil portable code.
Windows sharing rules can also prevent removal entirely.

| Old view | Marker lookup | Both cursors | Create directory |
| --- | --- | --- | --- |
| Memory | `ErrNotExist` | Empty | Succeeds in detached tree |
| Linux | `ErrNotExist` | `ENOENT`, nil code | `ErrNotExist` |
| macOS | `ErrNotExist` | [Native scan result](#macos-profiles-and-directory-races), reopening may give `ErrNotExist` | `ErrNotExist` |
| NTFS with POSIX removal | Delete pending | Empty | Delete pending |

### Linux profiles and directory races

Recorded x86-64 Linux 7.3.7 runs covered amd64 and 386. These observations
apply to the tested configurations. [Milestone 13][remaining] tracks
additional kernels, architectures and mount layouts.

- `just test-mounts` exercised ext4, XFS, Btrfs, tmpfs, ramfs and OverlayFS,
  including name reuse and directory lifetime. [Procfs tests][procfs] covered
  original, detached and restricted mounts.
- [`just test-syscalls`](scripts/test-syscalls.sh) injected `ENOSYS`.
  Missing `openat2` or required mutation calls caused `ErrNotSupported` with
  `EffectNone`. Without `statx` both widths kept kind and size, and only
  amd64 retained timestamps. Without `open_tree` reopening used the
  verified original mount.
- [`just test-moves`](native/local_race_test.go) exercised ordered and
  concurrent parent exchanges. After parent selection, `Mkdir` followed
  the moved parent. File creation used the replacement directory or
  refused a substituted link. Conflicting lookup evidence retained native
  causes with a nil portable code.

### macOS profiles and directory races

[macOS CI](.github/workflows/ci.yml) records the toolchain, OS and test
volume alongside the writable suite for both constructors. The [directory
lifetime test](native/directory_lifetime_darwin_test.go) compares scans
and reopening after deletion with native calls on a second directory on
the same volume. A denied removal must leave the original view usable.

The [shared Unix fuzz tests](native/local_namespace_unix_test.go) compare
entry kinds, sizes, file bytes and link targets with memory after each
mutation or refusal. They interrupt calls before submission and repeat
conformance cases through a moved subview. The [constructor
tests](native/local_from_file_unix_test.go) resume a partially read
directory after the view finishes its own scan.
A [rename test](native/local_race_unix_test.go) inserts a file or dangling
link just before submission and checks that both names survive the collision.

Darwin fuzz tests vary the depth of an aliased rename and the cancellation
point during a create or overwrite. They also check the contents of a reused
name after cleanup fails. CI reports ordinary test and fuzz seed coverage
separately.

The [exchange actor](native/local_race_darwin_test.go) swaps a directory
or a link into the path from another process. The tests inspect both
trees after reads, metadata changes and mutations, including moves during
either rename operand's walk. A concurrent lookup can see either directory
or reject a substituted link. After selection the operation stays with
the chosen directory. Release qualification requires native results for
each claimed volume and case policy.

### Windows profiles

[Windows CI](.github/workflows/ci.yml) requires native NTFS and junction
setup. [NTFS tests](native/local_ntfs_windows_test.go) cover pending deletion,
invalid names and append above 4 GiB. The [Windows fixture][windows-tests]
also exercises sharing, aliases and reparse points.
The race suite passed at `4ff5572` on [Go 1.22][win-min] and
[stable Go][win-stable]. Other providers require separate qualification.

## Verification

[CI](.github/workflows/ci.yml) runs Go builds, race tests and
[`just verify`](verification/check.sh). Local checks include `just fuzz`
and [mutation testing](README.md#mutation-testing). Fault injection checks
that the conformance suite detects violations such as shared offsets,
incorrect sizes and silent data corruption.

Gobra with Silicon checks partial correctness and overflow on 32-bit and
64-bit integers. The runner checks memory and native implementations in
separate groups against the same public interfaces and [handle
predicates](verification/handles.gobra). Negative controls must fail at
the expected line for the expected reason.
The [models and proof clients](verification/) cover these areas.

- **Shared code** covers path grammar, translation, codecs, allocation
  bounds, policy validation, diagnostics and classification on stable
  error chains.
- **Memory** covers lock and map access, lookup and creation, snapshot
  bounds, file contents, offsets, zero-filled growth and refused resizes.
- **Linux and macOS** cover root binding and retention, descriptor handoff,
  cleanup errors, open retries, metadata and I/O bounds. The Darwin proofs
  also check component bounds and UTF-8 validation, regular-file admission,
  the effect of successful exclusive creation and truncation, the rename
  ancestor depth counter and both required no-replace capability bits.
- **Windows** covers constructor dispatch, drive and reparse policy,
  UTF-16 and record bounds, directory batches and file methods.

Proofs assume runtime and library contracts, annotated adapters and
serialized use of each handle. Native syscall semantics, exact descriptor
lifetimes, Windows routing and ACLs, memory rename atomicity and cache
publication rely on review and tests.

### Memory lock cycles

The [wait model](verification/memory_locks.gobra) rules out cycles by
showing that dependencies between blocked operations increase in rank.
The ranks cover waits for the namespace, a directory, a single file and
the next file during snapshot capture, in that order. Captures of one
directory serialize. Different directories must have disjoint file sets
and cached names must be distinct. Adding hard links or nested locks
requires revisiting these assumptions.
Termination and scheduler fairness remain outside the proof.

## Planned v1 interfaces

The next [roadmap][roadmap] milestone is 8, covering tar and ZIP.
The remaining work includes these backends and extensions.

- Read-only tar and ZIP images and an immutable WebDAV export. Each
  [remote deployment][remote] needs independent binding and failure tests.
- Restricted views and optional seeking, positioned I/O, identity, atomic
  publication, durability and locking. Append handles omit `io.WriterAt`.
- [Composite mounts][mounts] with longest-component routing, protected
  ancestors and explicit permission to descend across mounts for removal.
- [Higher-level helpers][helpers] for resolution, walking, recursive
  changes, reading, writing and copying. Link following is explicit.
  Weaker fallbacks require a definitive refusal without effects. In-place
  copy must establish distinct identities before truncating a destination.

[scope]: docs/filesystem-abstraction-design.md#scope-of-confinement
[win-open]: native/local_open_windows.go
[remaining]: docs/filesystem-abstraction-design.md#work-carried-into-later-milestones
[procfs]: native/local_mount_reopen_linux_test.go
[windows-tests]: native/native_windows_test.go
[win-min]: https://github.com/asciimoth/gofs/actions/runs/49627038378/job/152837565889
[win-stable]: https://github.com/asciimoth/gofs/actions/runs/49627038378/job/152837565830
[roadmap]: docs/filesystem-abstraction-design.md#implementation-sequence
[remote]: docs/filesystem-abstraction-design.md#remote-adapters
[mounts]: docs/filesystem-abstraction-design.md#6-mounts-and-composite-namespaces
[helpers]: docs/filesystem-abstraction-design.md#public-helper-index
