# Architecture

`gofs` defines a filesystem as a view rooted at a directory. The same
[core interfaces](core.go) serve an in-memory tree and native directories
on Linux and Windows. A view binds to a directory object. Renaming it or
reusing its old name leaves the view attached to the original object.

| Package | Responsibilities and entry points |
| --- | --- |
| [`gofs`](core.go) | Values, policies, errors, `FS`, `File`, `Dir` and [`RunConformance`](conformance.go) |
| [`mem`](mem/memory_tree.go) | `NewMemory` creates an independent, empty, volatile tree |
| [`native`](native/) | `OpenLocal` binds a host directory. Linux also accepts an open directory via `OpenLocalFromFile` |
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
  `Write`, request `Read` explicitly for both directions. All three backends
  open only regular files as streams. Each open starts at zero with one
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
  an error. Callers own returned entries. All three backends resume after
  cancellation with a fresh context. Terminal failures repeat until close.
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
These helpers work on macOS while `OpenLocal` returns `ErrNotSupported`.

### Native confinement

Each path call starts at a bound root. Native cursors inspect children
without following links, relative to an independent directory handle.
They skip names confirmed missing and retain unread records on cancellation.

**Prevent concurrent moves if a change must stay beneath the root.** A move
can carry a selected parent or source outside the view during a call.
Mounts and hard links can expose objects elsewhere on the host. The
[confinement guarantees][scope] depend on the kernel and filesystem.

### Linux core

[Linux constructors](native/local_constructor_linux.go) require Linux 5.6+
with scoped `openat2`. `OpenLocal` accepts a canonical absolute path without
symlinks and allows one trailing slash. An empty root selects `/`.
`OpenLocalFromFile` borrows a searchable directory, including `O_PATH`,
under `SyscallConn.Control` and binds an independent descriptor. The caller
keeps the file and its position. Closing the temporary duplicate can release
process-owned POSIX locks on that directory. Other platforms return
`ErrNotSupported` for non-nil files. Nil always gives `ErrInvalidOptions`.

Each call retains a close-on-exec root reference under the view lock.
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
is unsupported. [`File.Size`](native/local_length_linux.go) refuses known
pseudo-filesystems such as procfs and sysfs. Other mounts must supply an
authoritative length. `Coherent` needs live visibility across handles.
OverlayFS copy-up can leave earlier readers attached to a lower file.
The adapter does not probe these guarantees or promise durability.

### Windows core

[`OpenLocal`](native/local_constructor_windows.go) accepts a drive-qualified
directory or captures a [virtual drive root](native/local_view_windows.go)
for `""` or `"/"`. Each protected entry such as `/diskC` retains its handle
or binding error. Each call retains the view during traversal. Close retires
the view immediately and the last active call releases its anchors.

[Native opens](native/native_windows.go) use one validated component per
handle with `FILE_OPEN_REPARSE_POINT`. [Codecs](native/win_codec.go) reject
lossy UTF-16 conversion. Native case and alias rules apply. Symlinks and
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
database rollback and commit, mirroring and log rotation. Memory and Linux
run all four. Windows omits log rotation because it requires coherence.

### Directory lifetime after removal

The [shared test](native/directory_lifetime_test.go) reuses a removed
directory's name. The old subview and cursors opened before and after
removal never see the replacement's marker. All failures below have
`EffectNone`. On NTFS, `STATUS_DELETE_PENDING` has a nil portable code.
Windows sharing rules can also prevent removal entirely.

| Old view | Marker lookup | Both cursors | Create directory |
| --- | --- | --- | --- |
| Memory | `ErrNotExist` | Empty | Succeeds in detached tree |
| Linux | `ErrNotExist` | `ENOENT`, nil code | `ErrNotExist` |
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
64-bit integers. The runner stages selected annotated sources in one
package. Negative controls must fail at the expected line for the expected
reason. The [models and proof clients](verification/) cover these areas.

- **Shared code** covers path grammar, translation, codecs, allocation
  bounds, policy validation, diagnostics and classification on stable
  error chains.
- **Memory** covers lock and map access, lookup and creation, snapshot
  bounds, file contents, offsets, zero-filled growth and refused resizes.
- **Linux** covers root binding and retention, descriptor handoff, cleanup
  errors, scoped operands, open retries, metadata and I/O bounds.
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

The [roadmap][roadmap] is at milestone 7. The next backend is macOS, with
bound directories, literal nested lookup and a Darwin actor for the shared
move tests. Later milestones cover the following work.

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
