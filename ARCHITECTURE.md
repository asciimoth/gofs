# Architecture

`gofs` defines a filesystem as a view rooted at a directory. The same
[core interfaces](core.go) serve memory, archive images and native directories
on Linux, macOS and Windows. A view binds to a directory object. Renaming it or
reusing its old name leaves the view attached to the original object.

| Package | Responsibilities and entry points |
| --- | --- |
| [`gofs`](core.go) | Values, policies, errors, `FS`, `File`, `Dir` and [`RunConformance`](conformance.go) |
| [`fsarchive`](fsarchive/archive.go) | `Open` captures read-only tar, single-member tar.gz and single-disk ZIP images |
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
file or cursor and check every close error. Archive files that implement
`io.ReaderAt` also support concurrent positioned reads.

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

### Archive images

[`fsarchive.Open`](fsarchive/archive.go) borrows an `io.Reader` for one
[capture](fsarchive/capture.go). Each image has a private byte slice,
an identity domain and one decoder budget. Tar.gz capture temporarily
holds both compressed input and the inflated tar. Zero limit fields select
these defaults. The byte budgets count data, excluding allocation overhead,
temporary buffers and decoder workspaces.

| Resource | Default per image |
| --- | --- |
| Source and retained image | 64 MiB input, 256 MiB spool |
| Records | 100,000 including tar controls |
| Nodes | 200,000 including the root and implicit directories |
| Names | 16 MiB of effective names |
| Metadata | 64 MiB of tar headers and control bodies, or ZIP metadata |
| Paths and link text | 256 components per path, 64 KiB per link |
| Logical payloads | 256 MiB per member, 1 GiB total, counted once per payload |
| Live Deflate decoders | 64 across all views |

Capture checks cancellation after source reads and between 32 KiB chunks
of compressed input and decoded output. Empty Deflate blocks can consume
many chunks before returning any bytes. A byte reader keeps the decoder
from reading past a member into a trailer or another stream. For a
`bytes.Reader`, `bytes.Buffer` or `strings.Reader` within budget, capture
reads the remaining bytes directly into one private allocation and probes
for EOF. Other readers receive a separate scratch buffer.

#### Tar and gzip

[Tar admission](fsarchive/tar.go) checks physical records before
`archive/tar` merges ustar prefixes, GNU long names and links, or per-member
PAX overrides. Each control body is capped at 1 MiB. The reader checks GNU
and PAX name and link lengths before decoding. The index copies PAX text
so that keeping one name or link target doesn't retain unrelated comments
and extended attributes.

Fixed-width names, prefixes and link targets may fill their fields or end
in NUL padding. A hidden suffix after a NUL gives `ErrFormat`. This check
covers control records and fields that a GNU or PAX extension replaces.
Conflicting overrides and link target extensions on non-links also give
`ErrFormat`. Global PAX, sparse layouts and unrecognized PAX semantics
are unsupported.

Tar requires header checksums, zero padding and two end blocks. Extra
zero bytes are allowed. Tar has no payload checksum. Gzip capture rejects
reserved header flags and checks the trailer before indexing the inflated
bytes. A second valid gzip header gives `ErrNotSupported` without decoding
its payload. A truncated or malformed header gives `ErrFormat`.
Go's `compress/gzip` reader accepts
up to 511 bytes each for the optional original filename and comment.
Longer fields give `ErrFormat`.

Blank mode, time and principal fields stay unknown. A modification time
also stays unknown if its UTC year cannot fit a signed 32-bit integer.
This keeps calendar dates consistent across Go architectures. The member
type flag determines the kind. PAX and GNU principal IDs retain their width
even on 32-bit hosts. Malformed GNU and STAR timestamps give `ErrFormat`. This
prevents the Go tar reader from treating malformed GNU timestamps as a
path prefix under its compatibility rule for archives written before Go 1.8.

#### ZIP

[ZIP admission](fsarchive/zip_directory.go) checks single-disk central
directory and ZIP64 bounds. A validated ZIP64 end record can supply any
omitted disk numbers and counts. Each explicit legacy value must agree.
The end record and its declared comment must reach EOF. A binary comment
can itself contain an end signature. The reader checks each candidate's
extent, record count and first header signature before rejecting ambiguous
directory locations.

Each [local record](fsarchive/zip.go) must match the central name, method,
flags and payload declarations. All local ranges must be disjoint and
precede the directory. Headers, extras, comments and data descriptors
count toward the metadata limit. Only unencrypted Store and Deflate are
supported.

ZIP64 replaces both sizes together in a local header. The central directory
can replace each size independently. With bit 3 set, a data descriptor must
follow the payload and match the central CRC and sizes. Its signature is
optional. The reader accepts exactly one matching interpretation, even if
the CRC equals the signature. A ZIP64 size field selects 64-bit descriptor
sizes. With a ZIP64 end record, a version 4.5 local header with two zero
sizes also selects 64-bit sizes, as in bsdtar's forced ZIP64 mode.

Names use the central directory's bytes. When bit 11 is set, the name and
member comment must both be valid UTF-8. The archive comment can contain
arbitrary bytes. A recognized Unix or macOS type supplies the mode. Without
one, a trailing slash identifies a directory and mode stays unknown.
Only regular files and symbolic links may carry nonempty payloads.

The index reads Unix, Info-ZIP Unix, extended UTC and NTFS timestamps from
either header. It prefers NTFS precision and uses the central directory to
break ties between headers. DOS local timestamps alone leave the time unknown.
For extended timestamps with the high bit set, the reader accepts unsigned
Unix seconds through 2106 when the DOS date agrees within one calendar day.
Otherwise it interprets the value as signed seconds before 1970.

#### Namespace and handle lifetime

The [shared tree](fsarchive/tree.go) validates components without cleaning.
Tar accepts one leading `./` and an explicit root directory named `.` or
`./`. ZIP rejects backslashes and initial ASCII drive-letter prefixes.
Duplicate explicit entries, non-directory prefixes and bad hard links
reject the entire image. Tar hard links resolve iteratively from the archive
root. Aliases share the regular payload and its [`gofs.FileID`](file_id.go).
Each regular file implements `Identity(context.Context) (gofs.FileID, error)`.
Compare IDs only in one capture while both handles are open. Symbolic link
text stays literal. Synthetic directories have only a known kind. Stored
permissions and image-local tar principals confer no authority.

Once all ZIP names and ranges pass validation, the builder verifies every
non-regular payload through EOF. It reuses one Deflate decoder and scratch
buffer for this pass, resetting the compressed input, length and CRC for
each member. The decoder is private to capture. Each regular Deflate file
gets its own decoder on open.

[Views](fsarchive/view.go) acquire an immutable root with an atomic load.
Close clears the root. Subviews retain their own nodes. Each directory
cursor owns a metadata snapshot sorted by raw name bytes. For more than
16 children, the first complete sort publishes the order for all views.
Concurrent scans can build the same order independently. Callers can
modify their returned entries without affecting the index or other scans.

[Files](fsarchive/file.go) retain their payload and the shared pool.
Go can reclaim backing once the last dependent reference disappears.
Tar and verified Store handles support independent positioned reads.
The first successful Store CRC check covers all later opens of that member.
Deflate handles check compressed extent, output length and CRC at EOF.
Failures are terminal. Failure, EOF and close each release the decoder slot.
All four profiles support coherent reads and reject writes before lookup.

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

### Archive qualification

The [archive suite](fsarchive/archive_test.go) runs the shared read-only
cases separately on Go tar, tar.gz, ZIP Store and ZIP Deflate fixtures.
[Python fixtures](fsarchive/testdata/generate.py) cover empty images, PAX
timestamps, 40,000-byte files in both Store and Deflate, streaming ZIP64
descriptors and compressed empty directories. The tests check that live
handles keep their original contents after source reuse and parent close,
and that failed captures return no view. The [tar tests](fsarchive/tar_test.go)
also wrap malformed records in valid gzip streams and check for the same
failure codes. [Capture diagnostics](fsarchive/contract_test.go) retain
member names in the `OpError` cause, including empty spellings in JSON
logs. A failed tar header merge uses the PAX or GNU name when available
and otherwise includes the ustar prefix.

Manual checks with default limits covered these writers.

| Writer | Images opened |
| --- | --- |
| GNU tar 1.35 | ustar, GNU and PAX, each plain and gzipped |
| bsdtar 3.8.10 | Tar, ZIP Store, ZIP Deflate and forced ZIP64 |
| Info-ZIP 3.0 | Regular files to disk and streamed output |
| 7-Zip 26.06 and JDK 21 `jar` | ZIP with empty files and nested directories |
| Go 1.27.5 | ZIP with 65,536 files and tar with 65,535 forward hard links |

On Linux amd64 and 386, cursors on both large images listed 65,536
entries after view close. The first and last files had identical contents.
Their IDs matched in the tar and differed in the ZIP.

Piping bsdtar's forced ZIP64 output added zero padding after the end
record. Info-ZIP recorded piped standard input as a FIFO with data.
Both images failed at capture with `ErrFormat`. Redirecting Info-ZIP's
standard input from a regular file produced a readable entry.

| Fault injected | Observed result |
| --- | --- |
| Name collision or bad hard link | `ErrFormat` at capture |
| Missing tar end blocks or conflicting ZIP headers | `ErrFormat` at capture |
| Extra gzip member or sparse tar | `ErrNotSupported` at capture |
| Truncated second gzip header | `ErrFormat` with `io.ErrUnexpectedEOF` |
| Truncated ZIP comment | `ErrFormat` with `io.ErrUnexpectedEOF` |
| ZIP padded to 10 KiB | `ErrFormat` with `zip.ErrFormat` |
| Encrypted or multi-disk ZIP | `ErrNotSupported` at capture |
| Bad ZIP link CRC | `ErrFormat` at capture |
| Bad stored file CRC | `ErrFormat` on open |
| Bad Deflate file CRC | `ErrFormat` on terminal read |
| Exhausted [budgets](fsarchive/limits_test.go) | `ErrLimit` at capture |
| No free decoder | `ErrLimit` until close, failure or EOF |
| Source sentinel | Nil code, `EffectNone` and original cause |
| Source failure during cancellation | Read error and cancel cause retained |
| Canceled input limit probe | Nil code, `EffectNone` and cancel cause |
| Canceled gzip or ZIP decoding | Nil code, `EffectNone` and cancel cause |

The archive tests use the core interfaces directly. Mount routing,
link following, whole-file helpers and cross-domain copy remain in
their respective [later milestones][roadmap].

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
64-bit integers. The runner checks memory, archive and native code in
separate groups against the same public interfaces and [handle
predicates](verification/handles.gobra). Negative controls must fail at
the expected line for the expected reason.
The [models and proof clients](verification/) cover these areas.

- **Shared code** covers path grammar, translation, codecs, allocation
  bounds, policy validation, diagnostics and classification on stable
  error chains.
- **Memory** covers lock and map access, lookup and creation, snapshot
  bounds, file contents, offsets, zero-filled growth and refused resizes.
- **Archives** cover constructor validation, access after close, policy
  denial, budget and offset arithmetic, capture read sizes, tar alignment
  and member boundaries. The section read proof checks the exact count,
  returned bytes and preservation of the unused destination suffix.
  The [archive client](verification/archive.gobra) assumes the contracts
  for detecting nil readers and handing off an admitted view.
  `just verify` also runs [three bit-vector checks](verification/archive.smt2)
  of narrowing and padding with Z3 and requires three `unsat` results.
- **Linux and macOS** cover root binding and retention, descriptor handoff,
  cleanup errors, open retries, metadata and I/O bounds. The Darwin proofs
  also check component bounds and UTF-8 validation, regular-file admission,
  the effect of successful exclusive creation and truncation, the rename
  ancestor depth counter and both required no-replace capability bits.
- **Windows** covers constructor dispatch, drive and reparse policy,
  UTF-16 and record bounds, directory batches and file methods.

Proofs assume runtime and library contracts, annotated adapters and
serialized use of each handle. Archive parsing, codecs, checksums and
concurrent backing and decoder lifetimes rely on tests and review.
The same applies to native syscall semantics, exact descriptor lifetimes,
Windows routing and ACLs, memory rename atomicity and cache publication.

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

The next [roadmap][roadmap] milestone is 9, covering WebDAV.
The remaining work includes these backends and extensions.

- An immutable WebDAV export. Each [remote deployment][remote] needs
  independent binding and failure tests.
- Restricted views and wider backend support for seeking, positioned I/O,
  identity, atomic publication, durability and locking. Append handles
  omit `io.WriterAt`.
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
