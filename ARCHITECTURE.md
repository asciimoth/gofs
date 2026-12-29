# Architecture

## Implemented

The `gofs` package contains the public contracts and conformance runner.
The `mem` and `native` packages implement those contracts independently.
`native` also provides host path conversion and user directory helpers.
Internal packages share allocation, diagnostics, and snapshot cursor code.

The root package defines byte-preserving virtual names and paths, metadata,
open and creation policies, and portable errors. Its core API provides
rooted filesystem views with independently closable files, directory cursors,
and subviews. Core lookup never follows symbolic links. Zero metadata has
`KindUnknown`. Every successfully observed entry has a concrete kind,
including `KindOther` for special files. `Info.IsRegular`, `IsDir` and
`IsSymlink` compare the kind directly, even when mode bits are unavailable.
Only copy a known mode into a creation policy with `WithMode(info.Mode.Perm())`.

[View path translation](path_view.go) is lexical. Callers record each
view's root as a `Path` in a common enclosing view. `InParentView` prefixes
the root and `InSubview` strips it at a component boundary. `Translate`
strips the destination prefix when descending and prepends only the source
suffix when ascending. This avoids allocating a path in the enclosing view
that could exceed the string limit even when the result fits. Disjoint
roots have no shared paths. The recorded roots can go stale after a rename.

`Classify` describes the public operation. A cancellation cause can match
a filesystem sentinel through `errors.Is` while the operation has a nil code.
[OpError JSON](op_error_json.go) records available virtual paths with their
ASCII codec, the numeric effect and diagnostic text for the code and cause.
It omits zero paths and leaves the original error chain intact.
The text formatter suppresses repeated code and cause text. JSON retains
both fields.

[Principal JSON](principal_json.go) preserves the standard field names.
The decoder uses a temporary copy for partial updates and checks the original
bytes for invalid UTF-8 and unpaired surrogates before committing the result.
For both `OptionalMode` and `OptionalPrincipal`, a failed decode preserves
the presence flag and its payload. Omitted fields keep their prior values.
Marshaling checks principal strings for valid UTF-8 and writes zero payloads
for absent mode and principal fields.

`Open` defaults to read access when `Write` is false, including with
`Create`. When `Write` is true, `Read` requests additional read access.
`WithMode` and `WithPrincipal` mark creation fields as present, including
mode `0000`. Validation still runs on the complete policy. Creation
permissions govern subsequent opens. The creating handle retains
its requested access. With `Write`, `Truncate` and `Append` together, the
backend truncates the selected file once at open. Each write still uses
the current end of the file. All regular-file cursors start at zero.
An append advances the shared read/write cursor past the appended bytes.
Truncation preserves peer offsets. A non-append write from an offset
beyond the shortened file fills the gap with zeros.
All three backends refuse special-file streams even with `RegularOnly` clear.

For positive limits, `ReadDir` returns a nonempty batch or an error, with
exact `io.EOF` at exhaustion. A nonpositive limit collects the remaining
entries and returns the completed prefix with any failure. Exhaustion
succeeds with a non-nil empty slice in this mode, even on a repeated call.

`mem.NewMemory` creates an independent in-memory filesystem. Handles on the same
file share its contents and maintain independent offsets. Directory cursors
enumerate snapshots in raw name byte order. Memory use at `OpenDir` scales
with the entire listing regardless of batch size. Cancellation of `ReadDir`
leaves the unread snapshot intact. A single read of the whole snapshot transfers
its backing array. Once a cursor splits the snapshot, it copies each
returned batch, including the final remainder. Draining or closing that
cursor releases its snapshot even when the caller retains a batch.

`OpenDir` sorts indexes into the captured records after releasing the locks.
Above 16 children the directory caches the sorted names, sharing the name
bytes with its map. Subsequent scans look up those names under the namespace
lock and capture fresh metadata. Each change detaches the cache under the write
lock, so a scan that finishes sorting later can only publish to the old
cache. Small directories use stack scratch space and retain no order.

Sequential writes that outgrow the buffer can repeatedly copy the entire
file. For appends no larger than the current capacity that bring the file
above 4 KiB and up to 1 MiB, the new capacity rounds up to a power of two.
This leaves less than 512 KiB of spare capacity. Other growth uses Go's
append policy. Truncation to zero drops the backing array.

`Open` validates the full options and passes only the access, creation and
truncation fields needed for memory selection through lookup and retry.
It uses the shared namespace lock for existing files. For an allowed
creation at a vacant slot, it takes the exclusive lock and repeats lookup
before insertion. Creating a file copies just the final name so a small
directory entry does not retain the full path. If the runtime rejects the
reservation, `Open` returns `ErrNameTooLong` before publishing a node.

### Memory namespace and file length

[Entry changes](mem/memory_mutation.go) hold the tree write lock from lookup
through publication. All views act as one owner. Search checks the execute
bit on each parent, enumeration checks read access and namespace mutations
check write access on the affected parents. A directory defaults to `0700`.
A link holds its exact target and defaults to `0777` or `0700` with
`OwnerOnly`. Memory accepts explicit low-nine-bit permissions on all three
kinds. It has no principal namespace and refuses assignment. `SetModTime`
stores the supplied time, including zero, separately from its presence bit.
Other changes leave that explicit value alone.

A rename checks both slots, both parents, replacement compatibility and
directory emptiness before editing a map. With no hard links or followed
symlinks, a component prefix detects a move below the source. The operation
copies the destination leaf before attaching the source and removing its
old binding. Open handles and subviews keep their original nodes.

[Size and Truncate](mem/memory_length.go) use the held file node and its data
lock. Shrinking keeps the prefix. Growth uses the same checked reservation
and gap clearing as a write beyond EOF. Neither changes any handle's offset
or append flag. The caller serializes operations on each handle.

### Host paths

[Host path conversion](native/host_path.go) sits outside the filesystem interfaces.
The caller supplies the full local view when using the result. Conversion
uses the process working directory for relative host input and cleans dot
components lexically. On Linux, reading the working directory directly
avoids a symlink alias in `PWD`. If that read fails, an
`os.SyscallError` identifies `getwd` and preserves the underlying error.
Virtual paths and core lookups remain independent of the working directory.
Conversion checks no entries and captures no bindings.

[Windows conversion](native/win_host_path.go) rejects empty input, NUL, device
paths and the NT prefix `\??\` before cleaning. It validates the drive so `..`
stops at the drive root. Only names left after cleaning need to pass
the backend's name checks. Neither direction consults the captured drive
table. Drive-relative input on a different drive gives `ErrNotSupported`.
Working directories, user directory settings and Known Folders must
provide an absolute path with a valid drive before cleaning. Only caller
input can inherit the current drive.

[Expansion](native/host_expand.go) rejects empty input and NUL before reading
the environment. On Windows it rejects malformed UTF-8 and variable names
longer than 32,767 UTF-16 code units before lookup. This prevents a lossy
or truncated key from selecting another variable.
The first scan caches each distinct variable spelling
and checks the combined length. The second copies literals and cached
values into a single buffer. Repeated references require no additional
storage beyond the result. An expansion too large for a Go string
gives `ErrInvalidPath`. The literal converter cleans the result without
further expansion. [User directory helpers](native/host_dirs.go) also pass
home-relative paths to the converter before cleaning, so a later `..`
cannot hide an invalid prefix.

On macOS these helpers work independently of the proposed local backend.
They derive paths from `HOME`, with configuration, data and state in
`Library/Application Support`, caches in `Library/Caches` and Desktop,
Documents and Downloads directly under home. No XDG settings are read.

On XDG systems, Desktop, Documents and Downloads use an absolute
environment override in preference to the last valid
assignment in [user-dirs.dirs](native/host_dirs_xdg.go). The host lookup follows
symlinks. [Unix open flags](native/host_dirs_unix.go) prevent waiting for a FIFO
writer. The reader rejects non-regular files and files reporting more than
1 MiB before reading. A separate read limit of 1 MiB plus one byte detects
growth past the limit. EOF before the reported size gives
`io.ErrUnexpectedEOF` wrapped in an `*os.PathError`. This check detects
short reads but cannot guarantee a snapshot during concurrent edits.
After a successful read the parser scans lines backwards and decodes
quoted bytes in place until it finds a valid assignment. A close error
discards the result and preserves any earlier error.

On [Windows](native/host_dirs_windows.go), `KF_FLAG_DONT_VERIFY` requests the
current Known Folder path without checking its existence. A failed query
selects the home-relative default. A conversion error after a successful
query propagates to the caller.

### Linux core

On Linux, `native.OpenLocal` maps an empty root to the process root `/` before
validating the canonical absolute host path. It accepts a single trailing
slash. Both rules apply only to the constructor. Platforms without a native
backend return a nil view and `ErrNotSupported`. Each Linux path call takes
a close-on-exec reference under the view lock. Scoped lookups pass the full
relative path to `openat2` with `RESOLVE_BENEATH | RESOLVE_NO_SYMLINKS`.
Stream opens check the full relative operand against `PATH_MAX` before
selecting a parent, including for exclusive creation. A path or component
length refusal maps to `ErrNameTooLong` and retains `ENAMETOOLONG`.
Native descriptors use a fixed label so that an `os.PathError` cannot repeat
raw filename bytes after the quoted virtual path in `OpError`.

[`native.OpenLocalFromFile`](native/local_constructor_linux.go) borrows a
Linux directory only during construction. `SyscallConn.Control` holds the
caller's file live through `fstat` and `F_DUPFD_CLOEXEC`, so concurrent close cannot
redirect the duplicate to a recycled descriptor number. Checking the kind
before duplication avoids releasing POSIX record locks on a rejected file.
For an ordinary directory, releasing the duplicate can still drop
process-owned locks on the directory itself.

Both constructors pass an owned bootstrap descriptor to
[the binding helper](native/native_linux.go), which closes it on every return.
For a supplied file, the scoped `O_PATH | O_DIRECTORY` probe of `.` becomes
the root. It requires search permission and gives the view an independent
file description. Both constructors establish the directory type before
the probe. A contradictory `ENOTDIR` at this stage keeps its native cause
and has no portable code. Cleanup failure retires any pending view descriptor.
The caller keeps the original file and its directory position.

The [constructor tests](native/local_from_file_linux_test.go) exercise ordinary
and `O_PATH` inputs, moves and name reuse before and after binding, both
close orders, a close race, and refusal of closed files, regular files and
literal symlink descriptors. Rejecting a pipe preserves its status flags.
Binding a nonblocking directory partway through a listing preserves the
caller's flags, kernel offset and remaining entries. The tests inspect
the offset through `SyscallConn.Control` because `File.Seek` would discard
buffered entries. A view cursor opened at that point reads the whole
directory even after the view closes. The same check runs on all six
[mount fixtures](native/local_mount_linux_test.go).
An `F_OFD_GETLK` query confirms that a rejected regular file keeps its
process-owned lock. After a search denial, restoring search permission
through the same file permits binding and lookup. A fresh cursor still
needs read permission. A subprocess exhausts the descriptor table
at duplication and again at the probe. With two free slots, binding succeeds
and releases the temporary duplicate in time for a root subview.

The shared Linux conformance suite also runs on a view bound to an
`O_PATH` directory that the caller opened through a symlink. The caller
closes the file before each case. Only the caller resolves the link.
The view still applies literal lookup to every virtual path.

Nil gives `ErrInvalidOptions` on all platforms. Linux also rejects
a zero-value `os.File` with `ErrInvalidOptions` before entering
`RawConn.Control`. Other platforms reject non-nil inputs with
`ErrNotSupported`.

#### Directories and metadata

Files, subviews and directory cursors own independent descriptors.
Cursors cap each positive batch at 128 entries. A nonpositive request
reserves space in the result slice for each chunk of names and writes
completed entries directly into that space. A vanished child consumes
no result slot. Cancellation or failure returns the completed prefix.

The cursor inspects each child relative to the open directory with
`AT_SYMLINK_NOFOLLOW`. A directory read can return buffered names alongside
an enumeration error. If growing the result slice or inspecting a child
also fails, the cursor retains both causes. A positive read delivers
completed entries before the terminal error. A nonpositive read delivers
them alongside the error.
Inspection requires directory search permission even after a successful
open. On failure, `Component` records the child's virtual path relative
to the directory's original spelling when possible. A native child name
length refusal gives `ErrNameTooLong` and preserves `ENAMETOOLONG`.
Restoring access allows a fresh scan. The failed cursor retains its
terminal error.

`ReadDir` retains up to 128 names fetched by `Readdirnames` until it can
inspect them. On cancellation a positive request returns completed entries
as a short success, or the context error if none are ready. A fresh context
resumes with the first uninspected name, even with a smaller batch limit.
Any enumeration error still follows the buffered names. Closing the cursor
discards the buffer.

Directory listings, `Lstat` and stream type checks share a `statx` adapter.
It preserves 64-bit modification times on 32-bit Linux. If a syscall
filter disables `statx`, the backend uses `fstatat` for both directory
entries and pinned files. This preserves nanoseconds under s390x emulation,
where `fstat` returned whole seconds.
If `fstatat` is also unavailable, a pinned file can still use `fstat`.
On a 32-bit legacy ABI the backend leaves the modification time unknown.
A file size or timestamp outside its Go field's range is also unknown.
`SizeKnown` records an available size observation. A pseudo-file can
report zero bytes and produce data on read. The adapter trusts the report
and performs no filesystem-specific checks. Numeric
principals use the current boot and user namespace as their authority when
procfs supplies both identifiers. Each directory batch samples the authority
once and inspects its children on the same OS thread. The cursor reuses
the decimal spellings of the last UID and GID when their numbers match.
It samples the authority again for each batch, including after cancellation.

#### Opening a stream

The stream backend accepts regular files. It checks whether
`OPENAT2_REGULAR` produces the documented type mismatch on a directory
before using it on a caller-selected name. The probe and open run on the
same OS thread because syscall filters can be thread-specific. Early kernels
can silently ignore the flag. On Linux 5.6 and newer with baseline scoped
lookup, the fallback pins the entry with `O_PATH | O_NOFOLLOW` and checks
its type. Reopening that descriptor through procfs gives the caller a fresh
file description with the requested access, even after a rename or unlink.
Neither path needs persistent device or inode numbers for the selected file.

The [Linux reopen helper](native/local_reopen_linux.go) opens `/proc` without
following symlinks. It requires a procfs directory with root inode 1.
The goroutine stays on the OS thread that selected the file so
`thread-self/fd` refers to the same descriptor table. The `openat2`
lookup allows the relative `thread-self` symlink but rejects magic
links and mount crossings.

Where permitted, the helper clones just the descriptor directory into
a detached mount without submounts. Locked mounts elsewhere in `/proc`
do not prevent this clone. If cloning is denied or unsupported, the
helper uses the verified directory on the original mount. In either
case it checks the numbered entry without following it or crossing
mounts. Only the final `openat` follows the magic link. On `EINTR` the
helper retries that call in the same directory with the pin still live.
Without mount isolation, the host must keep mounts at that entry stable
from the check until the open finishes.

The helper releases the procfs root before cloning and the entry before
opening the stream, so it needs at most two free descriptors beyond the
pin. A failed handoff closes the new descriptor and preserves any release
errors. An invalid procfs root, a missing internal entry, a file access
denial, an I/O error or multiple independent failures stop the open.
The final `openat` can return `ENOSYS` or `EOPNOTSUPP` from the selected
filesystem. The helper records the numbered path in an `os.PathError` so
these errors cannot trigger a retry by name. For a path error to permit
a retry, it must come directly from opening `/proc`.

If the reopen mechanism is unavailable, for example because `/proc` is
missing, gofs can try one more scoped open from the bound root. The pin has
already passed the type check. This open adds `O_NONBLOCK`, `O_NOFOLLOW` and
`O_NOCTTY`, omits creation and truncation, and can select a replacement.
Both descriptor checks require an explicit native regular-file type
(`S_IFREG`). A Go `FileMode` can look regular when Linux returned no type
bits. After checking the opened descriptor, the backend clears
`O_NONBLOCK` while preserving append mode. It closes on either failure.
Only the verified writable descriptor can be truncated. A FIFO or device
substituted during lookup can briefly open and cause side effects before
rejection. The backend never performs stream I/O on it.

Opening a stream or directory by name can report a path error after
resolution. The backend checks those errors with a scoped lookup before
assigning a portable code. When the two failures conflict, the error retains
both causes.
If the lookup succeeds, the entry may have changed. For example, a directory
found after an `ENOENT` cannot explain the stream failure. In that case
`Classify` returns a nil code and `EffectNone`, and the caller can still
inspect the original errno.

Nonexclusive creation requires an observed absence of the requested virtual
entry. A confirmed insertion collision returns to scoped selection within
a bounded retry budget. If a fallback lookup fails and releasing the pin
also fails, the call stops before creation or truncation. Both errors
remain available with `EffectNone`, including when a file or symlink has
replaced a parent directory.

The insertion syscall can publish the name before a stream-open failure.
If the syscall result leaves publication uncertain, the adapter returns
`EffectUnknown` and leaves the slot alone.

For nested creation, the backend checks the existing parent to report
traversal errors before insertion, then closes that descriptor. It passes
the full relative path to scoped `openat2` with `O_CREAT | O_EXCL` from
the view root. This avoids creating through a stale parent descriptor.
A replacement directory can receive the file. A rename during the kernel
call can still move an ancestor outside the view before insertion. Callers
that require confinement at insertion must prevent those moves. A subview
deliberately targets its bound directory even after a move.

#### Linux entry changes

[Namespace changes](native/local_mutation_linux.go) retain a root reference and
use scoped `openat2` to select each distinct parent. Each native call
receives just one basename per operand. A same-directory rename uses one
parent descriptor. Moves of the selected parents can carry a change outside
the tree. Replacing their old names cannot redirect that change. A later
call selects again from the original root.

`mkdirat` applies requested bits at insertion. `symlinkat` has no mode
argument, so the backend requires default security and rejects empty,
NUL-containing and oversized text. `unlinkat` switches to directory removal
only after a confirmed directory mismatch. A distinct destination requires
`renameat2(RENAME_NOREPLACE)` unless replacement is allowed. A rename with
identical paths or replacement enabled uses `faccessat2` to check write and
search access on each selected parent using effective credentials. This
covers the native same-inode no-op, including distinct hard links. If the
kernel lacks `faccessat2`, the call returns `ErrNotSupported`. For identical
paths the backend also looks up the literal source with `RESOLVE_NO_XDEV`.
An `EXDEV` from that check means the source is a protected mount point.
For ordinary scoped lookups, `EXDEV` means escape. A native rename's `EXDEV`
means a cross-mount change. Linux can reject replacement of an ancestor
with `ENOTEMPTY` before checking the source type. A literal lookup under
the pinned source parent distinguishes a non-directory source
(`ErrIsDir`) from a directory (`ErrNotEmpty`). This lookup only refines
the diagnostic. The backend never retries the rename. The public error
retains both paths, the failed stage and the native cause. Cleanup failures
retain the operation's effect, including `EffectNone` after an identical-path
no-op.

[Link and metadata operations](native/local_entry_linux.go) select the literal
object with the same flags as `Lstat`. Metadata changes recheck cancellation
after selection. Empty-path calls never re-resolve the old name. A full
`readlinkat` buffer triggers another read on the pin.
`Chmod` translates Go's special bits explicitly and needs `fchmodat2`.
`Chown` matches canonical decimal IDs to the current authority on one OS
thread. A single `fchownat` applies both fields with omitted IDs encoded
as -1. `SetModTime` uses `UTIME_OMIT` for the access time.

#### Linux storage assumptions

The backend trusts the kernel, filesystem and host namespace. It validates
its operands, selects a supported kernel interface and handles native errors.
It does not probe a mount for compliance. [File.Size](native/local_length_linux.go)
checks the filesystem type to reject known pseudo-filesystems, including
procfs and sysfs. Other mounts must supply an authoritative logical length.
Each requirement applies only to the operations that use it.

- **Lookup and handles.** The host must honor descriptor-relative lookup,
  no-follow flags, entry kinds, permissions and open handle lifetimes.
  Directory scans need complete enumeration of an unchanged directory.
  Bind mounts under the root are traversable. Hard links can expose the same
  file under names inside and outside the tree. There is no isolation from
  a host or filesystem that violates these assumptions.
- **Ordinary streams.** Independent opens need independent offsets and
  normal regular-file reads and writes. Only pinned reopening requires
  procfs for stream access. Truncation requires `ftruncate` on the selected
  file.
- **Creation.** Every new regular file is claimed with `O_CREAT | O_EXCL`, including
  the insertion step of nonexclusive creation. The mount must reserve a
  vacant name atomically, report a collision without changing the occupant
  and return a descriptor for the new file. It must enforce requested mode
  restrictions on first exposure, subject to umask or default ACL filtering.
  Explicit owner or group assignment still gives `ErrNotSupported` on a
  vacant name.
- **Append.** Each native `O_APPEND` write must select EOF and write as one
  operation relative to competing writers. A client that simulates append
  with separate seeks can lose concurrent writes. See the
  [Linux open manual](https://man7.org/linux/man-pages/man2/open.2.html).
- **Coherent I/O.** Participating handles on the same file need live byte
  and length updates after each completed write or truncation. Visibility
  only after reopening a file is insufficient. On a layered mount, account
  for readers that may retain the lower file when a writer triggers
  [copy-up](https://docs.kernel.org/filesystems/overlayfs.html). For
  example, open the writer before the readers when this puts the file in
  the writable layer. Ordinary streams need no cross-handle coherence.

Stream access requires neither durable storage nor a public file identity.
An operation that the adapter cannot implement retains its documented
refusal. A mount that silently ignores a flag can break the corresponding
guarantee without producing an error.

#### Linux test coverage

The Linux core workloads ran on x86-64 Linux 7.3.7 on Btrfs
(`rw,noatime,compress=zstd:3,ssd,discard=async,space_cache=v2`) and tmpfs
(`rw,nosuid,nodev`). They cover original-object lifetime across rename and
name reuse, regular-only FIFO refusal, independent offsets, coherent append,
nested creation and exclusive creation races. Earlier versions of the suite
also ran as an unprivileged user on tmpfs with procfs in x86-64 VMs running Linux
5.6.0-050600-generic and 6.19.11. The 5.6 VM also ran the 32-bit Go 1.22
test binary. A syscall trace on Linux 7.3.7 confirmed that
`OPENAT2_REGULAR` opened a regular file and refused a FIFO. Controlled tests
check that procfs reopen keeps independent offsets and truncates only the
pinned file after name reuse. For regular-file creation, moving a parent
after the parent lookup leaves the moved directory untouched. Creation
succeeds in a replacement directory and fails for a replacement symlink.

The [procfs tests](native/local_procfs_linux_test.go) check that an invalid
root or a failed clone with `EIO` releases the pin and leaves the file
intact. A subprocess with at most two free descriptor slots checks cleanup
after failed and repeated successful reopens. Where `statx` reports mount
IDs, the tests distinguish a detached mount from reuse of the original
directory. On Linux 7.3.7 the unprivileged run reused the procfs mount.
Running the same test binary under `unshare -Urnm` produced a distinct
mount ID and passed the pinned reopen and descriptor limit tests.

`just test-mounts` checks direct and nested creation under umask `0027` on
ext4, XFS, Btrfs, tmpfs, ramfs and OverlayFS in a private mount namespace.
The [shared tests](conformance.go) exercise all 256 combinations of
open flags on vacant and occupied names in memory and on a Linux host
directory. They check the reported code and effect after a refusal and
verify the original contents or vacancy.

Each mount fixture runs the same suite. It covers cursor independence,
overwriting part of a file, truncation and regrowth, denied I/O, empty
writes in append mode and concurrent append. Directory cases check
resumption after cancellation, parent close and raw names across batches.
A separate OverlayFS case requires a pinned reopen. It checks that an
append updates the upper layer and the overlay while preserving the
lower-layer file. A tmpfs fixture with the same root inode number and
directory layout as procfs checks filesystem validation.
The entry check rejects a bind mount at a numbered slot in that fixture.
The ext4 fixture uses 1 KiB blocks to check that a target rejected by the
filesystem's symlink limit gives `ErrInvalidLink` and leaves the slot vacant.
Another case writes through a bind mount and observes the change through
a hard link outside the view. With either rename policy, a mount point
refuses an identical-path rename. A cross-mount rename preserves the source
and leaves the destination vacant.

#### Linux profiles and directory races

The [syscall runner](scripts/test-syscalls.sh) builds one binary per
architecture. Each profile runs in two fresh processes, first as a control
and then with `strace` injecting `ENOSYS`. The counts below come from one run
on x86-64 Linux 7.3.7 with Go 1.27.5, Btrfs and `strace` 7.3. All selected
tests passed without skips. The syscall profiles also passed with
`strace` 6.18, 6.19 and 7.0 through 7.2.

| Missing call | amd64 | 386 | Observed result |
| --- | --- | --- | --- |
| `openat2` | 3 | 3 | Paths and the supplied directory gave `ENOSYS`. |
| `statx` | 2 | 2 | Both kept kind and size. Only amd64 kept the timestamp. |
| `open_tree` | 5 | — | The verified fd directory kept its mount ID. |
| `fchmodat2` | 1 | — | Mode stayed at 0600. |
| `faccessat2` | 2 | — | Both rename refusals preserved both files. |
| `renameat2` | 1 | — | The source survived and the destination stayed vacant. |

The runner requires a minimum injection count and a passing result for
each named test. It also checks the operands and flags in the trace.

- For `openat2`, only the two bootstrap opens of `/` may use an unscoped
  lookup. The supplied file uses a close-on-exec duplicate. Each scoped
  probe must use the descriptor just acquired.
- For `statx`, the parent stored and verified `2040-01-02T03:04:05.123456789Z`
  before tracing either ABI. The runner matches the empty-path request
  to the file pin and the named request to the directory cursor. Both
  must request literal metadata with `AT_SYMLINK_NOFOLLOW`.
- For mutations, the mode change must target the pinned descriptor.
  The two parent checks must request effective write and search access.
  The no-replace rename must use the expected names and `RENAME_NOREPLACE`.

Both constructors and all three mutation profiles returned
`ErrNotSupported` with `EffectNone` when the required syscall was absent.
Trial runs rejected missing tests, skipped subtests, an extra unscoped open
and altered traces with the wrong descriptor, rights or rename flags.

The [stream table](native/local_stream_cases_linux_test.go) opens two streams
per access mode through automatic selection, kernel admission, pinned
reopen and checked lookup by name. It covers read-only, write-only,
read/write and both writable append modes. The tests check the selected
route, `O_ACCMODE`, `O_APPEND`, cleared `O_NONBLOCK` and `FD_CLOEXEC`.
They verify bytes after each write, `EBADF` for disallowed I/O, independent
offsets and release of temporary and returned descriptors. After name
reuse, the pinned stream kept the original file and the checked
nonblocking open selected the replacement.

All four routes were available on Linux 7.3.7. Automatic selection used
kernel admission. An ordinary user (UID 1001) got `ErrPermission` with
`EffectNone` on all four attempts to truncate a mode-0400 file. Its bytes
survived. The table also passed with `TMPDIR` on each of the six mount
fixtures. Separate amd64 runs injected `ENOSYS` for `open_tree` and
`statx` in the stream, deleted-directory and unlinked-file tests.
Both passed without skips.

The [public `open_tree` case](native/local_profiles_linux_test.go) pins its thread.
To force two `FS.Open` calls through procfs, the runner also returns
`EINVAL` for the regular-file probes at `openat2` calls 2 and 6. Changes
to the lookup sequence may require updating those call numbers.
For each open, the trace must show a close-on-exec clone request and the
same procfs directory descriptor at the failed clone, entry check and
stream open. The numbered entry must match the metadata pin.
Both handles read the original file after name reuse with independent
offsets. A separate process accounts for three more injections during the
[reopens after unlink](native/local_reopen_linux_test.go) and
[mount ID check](native/local_procfs_linux_test.go).

All six mount fixtures ran. The [procfs cases](native/local_mount_reopen_linux_test.go)
ran on the original mount, a detached clone in a user namespace, read-only
procfs, `subset=pid` and procfs with `/proc/sys` hidden. The mount ID
changed only for the detached clone in the two identity checks. The runner
rejects skipped tests and subtests except for the identity check on
kernels without mount IDs. Each procfs process reopened the marker
and retained the same descriptor count after 32 failed setups.
Both restricted layouts left principals unknown. Restoring
`/proc/sys` restored principals on the same view. Detached cloning and
`subset=pid` depend on host support. The runner reports unavailable cases.

The [shared assertions](native/local_race_test.go) check entry types, contents
and live handles in both trees after each exchange. A refusal must identify
the public method and full virtual path, even if selecting a parent failed.
The [Linux fixture](native/local_race_linux_test.go) supplies the
`RENAME_EXCHANGE` actor and the allowed outcomes for each operation.
The caller yields to the scheduler on alternate iterations
after requesting an exchange. The short race suite runs eight concurrent
exchanges per operation and replacement type. `just test-moves` runs
1,000 per combination with a two-minute deadline. Each run also checks
26 coordinated orderings.

After parent selection, `Mkdir` changed the moved directory. Ordinary and
exclusive file creation used the replacement directory or refused the
link. A link encountered at submission yielded `ELOOP` with unknown effect
and both trees intact. Ten long runs on tmpfs exercised 100,000 concurrent
exchanges. A scoped stream open could fail with `EXDEV` before a second
lookup found a regular file or a symlink. A vacant entry could also give
way to a link before confirmation. Those disagreements kept the native
causes with a nil portable code, `EffectNone` and unchanged trees.
Logs give frequencies for each ordering and operation.

`just test-min`, `just check`, `just check-nix`, `just test-mounts`,
`just test-syscalls` and `just test-moves` passed locally.
Gobra verified both integer widths and rejected all 73 negative controls
at each width. The hosted CI job still needs a run on its own runner.

`just coverage-linux` retains independent Go counters and verbose logs
beside a merged report. It requires counters and a readable report for
each active profile. Go 1.22.12 and 1.27.5 each collected 25 profiles
including ordinary tests, both syscall modes and the mount processes.
The three ordinary skips were 32-bit-only cases, exercised in the full
386 run. Both merged reports showed 97.8% statement coverage, with no
numeric gate.

The portable refusal test passed on Go's js/wasm target. Windows amd64
and Darwin arm64 test binaries were cross-compiled only. Under QEMU
11.1.2, the Linux arm64 binary passed the directory-handle constructor
tests, conformance suite for that constructor and short move cases.
The stream table skipped the unavailable kernel admission route there.
Automatic selection used pinned reopening for regular files.

These local runs cover one Linux kernel and a limited set of filesystems.
Injection cannot qualify older kernels, other architectures or
production mount layouts. See
[milestone 13](docs/filesystem-abstraction-design.md#work-carried-into-later-milestones)
for outstanding configurations.

### Windows core

[native.OpenLocal](native/local_constructor_windows.go) binds either a drive-qualified
directory or a synthetic root for `""` and `"/"`. The [view](native/local_view_windows.go)
captures the logical drive mask once and retains a noninheritable handle or
the binding error for each letter. The virtual root has no native handle.
Only an exact first component such as `diskC` routes into a drive.
`Open` resolves the drive before checking stream capabilities. Even an
unavailable drive is a directory, and opening a path below it reports
the saved binding error. The virtual root lists drives with the memory
snapshot cursor. Drive entries remain protected in rebased views.
For an explicit host path, the constructor
validates the suffix before binding the drive. It scans the suffix again to
open each component and releases each bootstrap handle as it goes. Neither
pass needs a slice of all the components.

Path operations retain the view under a mutex, then release the mutex
before consulting the caller's context or walking the tree. A context
callback can close the view. Close retires it immediately. The last
active call releases the anchors after its own guards and reports any
cleanup failure. A root subview duplicates each owned handle. A child
subview owns its selected directory. A [native cursor](native/local_cursor_windows.go)
opens a fresh file object, using an empty relative name at the bound root. A new
file object has independent scan state. It retains unprocessed records
from `NtQueryDirectoryFile` across short batches and cancellation. Each
child is inspected literally relative to that cursor. A child lookup can
establish that a name vanished and skip it. A failed query on the directory
handle cannot establish that a child is missing. Conversion and I/O
failures latch after any completed prefix.
`OpError.Component` records the child when its name can be expressed as
a virtual path. A malformed UTF-16 name appears as hexadecimal bytes in
the diagnostic. A missing or unavailable drive identifies the first
component. An intermediate directory failure includes the entire prefix
through that directory. A later cleanup failure preserves this prefix.

[Name and link codecs](native/win_codec.go) reject lossy UTF-16 conversions.
Lookup preserves case and uses the backing directory's native alias rules.
After drive binding each [native open](native/native_windows.go) receives at most
one validated component and uses `FILE_OPEN_REPARSE_POINT`. Each directory
is checked before descent. Symlinks and junctions have `KindSymlink`.
Other reparse tags have `KindOther`. [Stream opens](native/local_open_windows.go)
inspect existing entries before requesting data access, check the actual
disk handle again and only then truncate. A concurrent substitution can
cause a brief open of another kind. Exclusive file creation and `Mkdir`
check occupancy before evaluating a nondefault creation policy. The
native `FILE_CREATE` still enforces vacancy at insertion. Only a confirmed
collision allows a nonexclusive open to retry after a missing entry.

Ordinary handles share read, write and delete. Directory anchors outside
local Windows NTFS omit delete sharing because a moved directory on Wine
could no longer serve relative renames and link publication. Intermediate handles
normally omit delete sharing. The destination walk of a rename allows
delete sharing so it can detect moves below the already selected source.
[Remove and Rename](native/local_mutation_windows.go) retain a dedicated delete
handle without delete sharing through close. The bound volume's
[`FILE_SUPPORTS_POSIX_UNLINK_RENAME` flag](https://learn.microsoft.com/en-us/windows/win32/api/fileapi/nf-fileapi-getvolumeinformationw)
selects the information classes on local NTFS before either mutation.
Removal normally uses POSIX disposition. Older local NTFS without the
flag uses `FileDispositionInformation` for removal and staged link cleanup.
Classic removal opens with zero sharing to exclude data handles. An
attribute-only handle can still delay deletion, so after close the adapter
checks vacancy relative to the held parent. A pending deletion, a new
occupant or an inconclusive lookup gives `EffectUnknown`. The adapter
never deletes by name during verification.

A failed deleting close leaves the removal outcome unknown. After
confirmed removal, a failure releasing a parent reports `EffectApplied`.
Rename compares live 128-bit file IDs and volume serials within the same
drive to detect aliases. It passes the requested replacement flag to the
kernel. For replacement on local NTFS with the flag, `FileRenameInformationEx`
requests POSIX semantics so readers can retain the previous destination.
Older NTFS and other providers use `FileRenameInformation` and can refuse
an open destination.
Neither path retries a submitted rename. A new alias after inspection
can still cause a spelling change or native no-op. Replacement of an
existing empty directory is declined.

Sharing conflicts and pending deletions keep a nil portable code. The
adapter classifies the NT status directly because its Win32 projection can
also mean access denied. Both remain available to `errors.Is`. Only a
lookup that reports the leaf itself missing establishes vacancy. A missing
parent path also gives `ErrNotExist`, but cannot authorize creation, confirm
classic deletion or let a scan skip a record. If a type query on a selected
handle reports a missing file, `Open` stops before creation and `ReadDir`
returns the failure after any completed entries.
A missing-name status from a submitted deletion or rename leaves its
outcome unknown. Only a lookup of the caller's name can establish its
absence. This also applies to the rename that publishes a staged link.
A concurrent move can carry a selected source or parent outside the view.
Prevent such moves when a fixed location is essential.

[Security](native/local_security_windows.go) passes a protected owner-only DACL
at insertion on ACL-capable volumes when the effective token's owner is
its user. Selection of that SID and creation run on one OS thread. Other
creations use ordinary inheritance. Readable principals use authority
`windows`, scheme `windows-sid` and the textual SID. Directory anchors and
named metadata lookups request `READ_CONTROL` so `Lstat` can report the
same principals after `Sub`. If access is denied, the adapter retries
without that optional right. Mode stays unknown.
[Symlink creation](native/local_link_windows.go) checks the bound volume for
reparse support before creating a temporary name. An unknown capability
declines creation. Wine's NTFS emulation supports relative links even
when the handle query omits the reparse flag. The adapter stages a file
or directory with the requested security under a random sibling name
without sharing.
Other directory scans can observe the temporary name. Publication renames
the complete reparse point with no replacement. A second occupancy check
catches names claimed during staging. Native vacancy enforcement remains
essential. Wine can give a reparse entry and an ordinary file separate
native spellings, so it cannot qualify this guarantee. On definite failure the
held handle selects the object to discard. An uncertain publication can
leave staging behind. Link operations never query the target.

[File I/O](native/local_stream_windows.go) uses synchronous handles and a shared
native read/write cursor. Each transfer checks the native count against
the requested slice before converting it to a Go integer.
Close retires the handle even when the native close fails. A writable
handle can report delayed I/O failure, so its close error carries
`EffectUnknown`. A read-only close failure carries `EffectNone`.
Resize sets absolute EOF on the same handle. Append uses the native
[write-to-end offset](https://learn.microsoft.com/en-us/windows-hardware/drivers/ddi/wdm/nf-wdm-zwwritefile)
on local Windows NTFS. The adapter declines append on Wine, where
concurrent EOF writes lost data during testing. Coherence, explicit modes,
principal assignment, chmod and chown are unsupported. Other providers
must honor the native semantics used by each operation. Wine results
exercise the adapter and cannot establish NTFS, ACL or network guarantees.

### Backend conformance

[`RunConformance`](conformance.go) accepts a Go test, a workload profile
and a fresh-view factory. Its type parameter lets callers use `*testing.T`
without adding a dependency on `testing` to applications. The suite uses
only public filesystem interfaces. Each subtest owns one fixture and
registers cleanup as it acquires handles. Early closes share the same
cleanup action. A failed acquisition must return a genuine nil interface.

The [memory fixture](mem/memory_fixture_test.go) builds nodes directly and
the [Linux fixture](native/native_linux_test.go) creates a private host tree.
Both require namespace changes, exact length, resizing and link timestamp
changes. Memory requires link chmod and Linux requires reassignment of
reported principals.
The [minimal implementation](conformance_minimal_test.go)
uses memory storage, exposes only core methods and checks view policy
before lookup. It also exercises unknown sizes, short batches and final
bytes returned with EOF. The [registration example](README.md#testing-a-backend)
describes the tree and the factory's cleanup responsibilities.

[View cases](conformance_view.go) check literal traversal, validation,
cancellation, handle lifetime and read-only policy on subviews. The root
remains an occupied directory even when coherent streams are unavailable.
Directory scans keep the original batches and compare them with saved
copies after the cursor closes. This catches reuse of a later batch even
when the first batch stays intact.
[Stream cases](conformance_stream.go)
check open flags, I/O bounds, offsets, contents and refusal effects.
[Write cases](conformance_write.go) exercise byte names, racing exclusive
creates through two views, append ordering and preservation of each
writer's input buffer.
With coherent appenders and known sizes, lengths must never decrease
across alternating calls to `Lstat` and fresh directory scans.
[Namespace cases](conformance_mutation.go) cover both rename policies,
collisions, creation security, links, metadata, traversal and root refusals.
After a timestamp update on a file or link, the suite checks the requested
time and compares mode, owner and group when known on both observations.
[Handle cases](conformance_length.go) check exact sizes, zero on failure,
zero-filled growth and the opened object across name reuse after rename
and unlink. The suite checks the unread suffix and reopened contents
after a refused resize. Coherent peers check the length and contents
before the writer closes.
The [optional scenarios](conformance_scenarios.go) combine core calls into
Git ref updates, database rollback and commit, directory mirroring and log
rotation. The memory and Linux profiles enable all four. Each runs on its
own fixture with the [declared prerequisites](README.md#optional-application-scenarios).
The database case reaches the second page through the shared stream cursor,
replays a saved page after reopening the file and verifies the journal
again before committing the next transaction. Milestone 10
adds [storage barriers](docs/filesystem-abstraction-design.md#extension-batches-and-remaining-work).

The [Windows fixture](native/native_windows_test.go) runs the writable suite with
specific refusals for modes, replacement of empty directories and absolute
link targets. Unsupported creation policies must leave a vacant name
untouched and allow opening an existing file with its metadata intact.
Link cases check the parent listing for leaked staging entries after
success and refusal. The runner checks each listed child and its literal
lookup against the fixture's expected kind and file size. It compares
mount protection and metadata known to both calls. Even without seeded
links, it checks that stream, directory and subview opens reject the
new link. Refused directory
replacement preserves both directory listings, their metadata and the
source file contents.

The fixture runs the database, Git and rsync scenarios. Git holds a reader
open across ref replacement on native NTFS with POSIX rename support.
With classic rename or Wine, it checks that replacement fails without
changing the ref or lock file. It then reads the original ref through
the held reader, closes it and retries. Rsync checks timestamps and file
contents. The log rotation scenario requires coherent streams.

When an open writer blocks removal, the suite checks the unchanged file,
writes through the held handle, verifies the new contents by name after
close and retries removal.
Forced classic operation tests exercise sharing refusals, immediate name
reuse and a simulated concurrent claim after deleting close. Wine can admit
two concurrent exclusive creates with different case spellings even when
sequential lookup treats the names as aliases. The sequential case checks
the stored spelling on both hosts. The concurrent case requires native
Windows. Where the volume assigns an 8.3 alias, both rename policies must
preserve the long name. The fixture checks host sharing, a second process
moving a selected entry, private creation under an inheritable ACL, and
open handles across name reuse. It also checks close from a context callback
and a destination claimed just before rename.
[Controlled drive fixtures](native/local_view_windows_test.go)
exercise failed bindings, reassignment, both rename operands and cursor
errors. A synthetic user SID lets the descriptor test inspect the owner,
protected DACL and exact grant even under a group-owner token.
Native races and injected syscall faults stay in backend tests.
The runner itself is outside the Gobra proof set.

The Windows race suite passed on GitHub-hosted `windows-latest` runners
for commit `4ff5572` with both
[Go 1.22](https://github.com/asciimoth/gofs/actions/runs/49627038378/job/152837565889)
and
[stable Go](https://github.com/asciimoth/gofs/actions/runs/49627038378/job/152837565830).
The [CI workflow](.github/workflows/ci.yml) sets `GOFS_REQUIRE_NTFS=true`
so a missing native NTFS fixture or a failed junction setup fails the job.
Verbose logs include the Windows build, volume flags, conformance profile
and skipped cases.
The [NTFS tests](native/local_ntfs_windows_test.go) create an alternate data
stream, a filename with an unpaired UTF-16 surrogate and a sparse file
for an append above 4 GiB. They also distinguish a denied write from a
pending deletion and check name reuse after the last reader closes.
The junction test replaces a previously visited directory and checks
both rename operands. Where link creation is available, a competing file
claims the destination after the final vacancy check.

`FuzzConformance` varies the profile and read chunk size.
`FuzzConformanceFileSize` checks that the runner accepts missing sizes
only when the profile allows them and rejects incorrect reported sizes.
[`FuzzConformanceModes`](conformance_mutation_test.go) varies the permissions
reported after creation and checks that a successful chmod makes the
requested permissions observable.
[`FuzzConformanceFaults`](conformance_test.go) exercises negative controls
including shared offsets, impossible counts, false lengths, skipped
resizes, late failures and silent data corruption in each scenario.
Each control requires the diagnostic for the injected fault.
The [handle tests](conformance_length_test.go) simulate a size lookup
through a reused name and stale coherent reads after rename and unlink.
[`FuzzConformanceDatabase`](conformance_scenarios_test.go) corrupts a byte
in one write at a time and checks which transaction step reports it.
[`FuzzMemoryWriteGrowth`](mem/memory_fixture_test.go) compares overwrites and
extensions against a fresh zero-filled buffer, including when a gap
overlaps stale bytes in spare capacity.
[Linux fuzz tests](native/core_mutation_linux_test.go) also run
core cases on moved subviews and compare mutation sequences against
memory after each step.
[`FuzzOpenLocalFromFile`](native/local_from_file_linux_test.go) varies the names,
entry count, starting position and directory open flags. It checks that
the caller and the view each see every name exactly once.

[`just mutate`](README.md#mutation-testing) uses gomu to run the package
tests against one source change at a time through Go build overlays.
The directory checks exercise a canceled read immediately after draining
the cursor. An intervening read with a live context could set the EOF flag
and hide a backend that forgot to record exhaustion during collection.

#### Directory lifetime after removal

The [shared test](native/directory_lifetime_test.go) retains a subview and an
unread cursor on an empty directory. After removal it reuses the name
and writes a marker in the replacement. The old root still reports a
directory and opens a second cursor. Neither cursor sees the marker.
The replacement keeps its original bytes and never acquires `new`.

| Old view | `Lstat("/marker")` | Both cursors | `Mkdir("/new")` |
| --- | --- | --- | --- |
| Memory | `ErrNotExist` | Empty | Succeeds only in the detached tree |
| [Linux](native/directory_lifetime_linux_test.go) | `ErrNotExist` from `ENOENT` | `ENOENT`, nil code | `ErrNotExist` from `ENOENT` |
| [Windows NTFS](native/directory_lifetime_windows_test.go) with POSIX removal | `STATUS_DELETE_PENDING`, nil code | Empty | `STATUS_DELETE_PENDING`, nil code |

All failures above carry `EffectNone`. Repeated bounded and unbounded reads
preserve the same terminal error on Linux. An empty successful scan gives
EOF on the next bounded read and an empty slice on the next unbounded read.

Memory and Linux matched the [original observations](docs/securejoin-libpathrs-review.md#a-deleted-directory-is-different-from-a-moved-directory).
Linux tested both a `Sub` bound before removal and a directory file opened
before removal and passed to `native.OpenLocalFromFile` after name reuse. Both
passed on ext4, XFS, Btrfs, tmpfs, ramfs and OverlayFS.
[Unlinked regular files](native/local_reopen_linux_test.go) remained readable
and writable through pinned reopens.

The Windows fixture ran on amd64 Windows PE build 20348 with Go 1.22.12
and 1.27.5. A temporary test wrapper supplied a separate local NTFS volume
with flags `0x3e706ff` alongside the default PE temporary directory.
An extra handle denying delete sharing on NTFS made removal fail with
`STATUS_SHARING_VIOLATION`, nil code and `EffectNone`. The default PE
directory and Wine 11.0 also blocked ordinary removal. In every refusal
case the parent saw the directory created through the retained subview.

On Linux 7.3.7, `just test-min` (Go 1.22.12) and `just test-race`
(Go 1.27.5) passed. Full amd64 and 386 runs with both versions on Btrfs
skipped only three 32-bit cases on amd64 and two 64-bit cases on 386.
Each passed on its intended architecture. `just test-mounts`,
`just test-syscalls` and `just test-moves` passed without skips, including
the detached and restricted procfs layouts, syscall trace checks and
10,000 concurrent exchanges plus 26 ordered cases.

## Proposed macOS backend

The [macOS design](docs/filesystem-abstraction-design.md#nested-paths-on-macos-and-windows)
also requires direct and nested literal operations on a bound directory.
A concurrent move can carry a selected parent outside the view. Each
fresh lookup begins at the bound root.

## Verification

The [CI workflow](.github/workflows/ci.yml) runs `just verify` on Linux.
The runner stages the annotated Go source in one temporary package so the
proofs can share ghost predicates across package boundaries. It preserves
source line numbers and specializes the generic error walk to `*gofs.OpError`.
Go builds and tests exercise the actual package boundaries and build tags.
The runner uses Gobra with Silicon and overflow checking for 64-bit and
32-bit integers. It also checks injectivity when acquiring quantified
permissions, so distinct indices must identify distinct locations.
[verification/check.sh](verification/check.sh) lists the source files
for each run. The classifier runs separately so its proof can
require read access to a stable error chain. Declarations without bodies in
the companion files and stubs are assumptions. The checks cover partial
correctness. A separate [memory lock proof](#memory-lock-cycles) rules
out cycles in a model of blocked acquisitions. Termination remains open.

### Windows proof boundary

Gobra checks the public constructor's dispatch, root shape, nil result on
failure and view handoff against [binding assumptions](verification/windows.gobra).
The [Windows policy proofs](native/win_policy.go) cover exact virtual drive spelling,
drive-letter normalization, preservation of the host path suffix and
classification of reparse tags. Only an untagged directory qualifies for
descent. The [record bounds proofs](native/win_bounds.go)
check that valid field ranges succeed and accepted records advance past
the complete name within the supplied buffer without integer overflow.

The [codec proofs](native/win_codec.go) follow the suffix and component loops,
the UTF-16 decoder, directory record consumption and the two counted names
in a relative symlink. Each binary load or store requires the full field
width within the slice length. Native directory offsets and lengths are
checked before conversion to `int`. The link encoder reserves both names
and checks each write. The [conversion adapter](native/win_codec_adapter.go)
assumes that UTF-16 encoding produces at most one unit per UTF-8 byte.
Tests check the actual Unicode spellings and the native record layout.

The [Windows adapter](native/native_windows.go) aligns [native buffers](native/win_buffer.go)
on 8-byte boundaries for file identity queries, directory scans, renames,
resizes and append offsets. Alignment padding stays outside the slice
passed to Windows.

The [directory query](native/local_query_windows.go) accepts an arbitrary native
count and must return a nonempty prefix on success. The [cursor proof](native/local_cursor_windows.go)
tracks the unread part of that buffer across calls, checks each entry
write and verifies the public `Dir` batch and close contracts. It starts
with a [cursor state](verification/windows_dir.gobra) supplied by acquisition.
The proof assumes the allocator returns a slice with the requested length
and capacity. [Buffer tests](native/win_codec_test.go) check those bounds and all
eight possible starting offsets on both integer widths. Native inspection,
status translation and the actual syscall are assumptions.

Gobra checks all five [Windows file methods](native/local_stream_windows.go) for
access direction, lifetime, buffer permissions and result bounds. The
write loop preserves the input bytes and advances by a bounded count.
The [native interface assumptions](verification/windows_stream.gobra)
give synchronous calls a temporary borrow of the requested bytes.
The same run checks the [non-Linux implementation](native/local_from_file_unsupported.go)
of `native.OpenLocalFromFile`. It returns a nil view with `ErrInvalidOptions` for
a nil input and `ErrNotSupported` for every other input.

The Windows proofs do not cover the complete view implementation. In
particular, handle acquisition, path routing, locking, mutation callbacks,
ACL behavior and unsafe native layouts rely on review and platform tests.

### Linux and shared diagnostics

Gobra checks the Go source for path handling, policy validation, and selected
memory backend operations. For Linux it checks the constructor and public handle
handoffs, root retention and retirement under the mutex, root binding, scoped
metadata and directory selection, and error handling during intermediate
descriptor cleanup. The [file model](verification/stubs/os/os.gobra)
distinguishes a nil pointer, a zero wrapper and an initialized wrapper.
Initialization survives close. The root mutex protects the guarantee
that any stored root is initialized. Binding, retaining a root, scoped
opens and handing off a subview preserve this guarantee.

The [Linux constructor](native/local_constructor_linux.go) checks nil and zero
inputs before borrowing the file. Gobra checks the `SyscallConn` error
path, the descriptor conversion in both directions, and the directory
kind check before duplication. The [Control adapter](native/local_sys_linux.go)
is trusted to invoke `duplicateLocalDir` with a live descriptor that fits
a Go `int` and forward its results, or report a failed acquisition.
The native calls and synchronization with the caller's close remain
assumptions. The constructor needs only read access to the outer wrapper.

Gobra checks that a failed intermediate `Close` in `finishLocal` leaves an
error and that failed binding returns no pending root. Descriptor lifetime
and exactly-once native release remain outside the model. The Go tests
also check that a release failure retains a preceding probe failure.
Gobra checks the bounded stream-open retry loop, creation policy,
existing-file selection, reopen and truncation paths. The native callback
may return any combination of descriptor and error. Each non-nil descriptor
from the scoped open callback must be initialized. Gobra checks that
`checkedLocalFD` succeeds exactly when it receives a non-nil descriptor and
no error, returns that descriptor on success and returns nil on failure.

The `FS` proofs check restoration of view permissions. Successful path
operations require a nonempty path and a non-nil context. `Open` checks
flags and creation policy. Directory and link creation exclude the root,
as do removal and both operands of rename. A failed `Lstat` returns zero
metadata, even when cleanup fails after a successful stat. Success gives
a concrete kind. Both backends report sizes only for regular files, and
each reported size is nonnegative.

Successful size and resize calls require a live handle and a non-nil
context. A resize also requires write access and a nonnegative length.
Failed link reads return zero text. The proof checks buffer growth and
slicing even for arbitrary link read counts. For Linux link creation,
`linuxLinkText` accepts exactly the nonempty, NUL-free targets shorter
than `PATH_MAX`, using the byte search contract for `strings.IndexByte`.
The Linux and memory proofs check the supported mode masks on successful
`Chmod` calls.

The adapters in [local_change_sys_linux.go](native/local_change_sys_linux.go)
supply the kernel and identity operations and extract the stage and cause
for rename diagnostics. Their semantics, including descriptor binding and
the atomic vacancy check, are tested outside Gobra.

The Linux proof allows arbitrary native read and write counts. The stream
methods return a bounded count even on failure, so callers can slice the
buffer before inspecting the error. An impossible write count carries
`EffectUnknown`. Directory enumeration checks the native batch size before
allocating entries. Gobra checks the syscall operand length including room
for the terminating NUL on open and stat. It also checks directory batch
ownership and the closed state after a failed handle close. The proof
uses Go's guarantee that `make([]Entry, 0)` is non-nil through the small
trusted `emptyEntries` constructor. Both backends test this case.

For metadata, Gobra checks that `localInfo` rejects a statx record with no
type and returns zero `Info` on failure. It checks how `localMode` maps type
bits to file kinds and when the converter reports mode, owner and group.
Reported principals carry the sampled authority and the UID or GID scheme.
`SizeKnown` requires a regular file, the size mask and a size that fits in
`int64`. Whenever those conditions hold, the converter reports the exact
size, including zero and `MaxInt64`. Reported modification times require
the time mask and a valid nanosecond field. The proof uses the Go language
guarantee that bitwise AND and OR of two unsigned 32-bit values fit in 32 bits.

The shared cancellation path checks dynamic error comparability before
comparing causes. Gobra checks each field write in `OpError.Error`,
including when all seven fields are present. The formatter checks that their
combined length, including separators, fits in a Go string. If the length
overflows or the runtime rejects the allocation, the formatter returns a
short diagnostic. Gobra also checks the size guard for quoting operands in
parser and operation errors, using the byte lengths of the standard library's
UTF-8 decoding and Go quoting operations. An unrepresentable operand uses a
short diagnostic marker. A rejected allocation in the final parser error
formatter also yields that marker and preserves the wrapped sentinel.

Gobra checks the source of `Classify` and its single-cause traversal on a
stable error chain. A nil input yields `(nil, EffectUnknown)`. The loop
checks the child count before indexing a join.
The classifier handles a typed-nil `*OpError` before reading its fields.
Every returned non-nil code is comparable and every returned effect is in
range. For a direct `*OpError`, a nil pointer or invalid effect gives
`(nil, EffectUnknown)`. A valid boundary with a nil code retains its effect.
For a non-nil code, the reflection contract allows conservative rejection.
An accepted code preserves its dynamic type and the boundary's effect.
The type switch that detects the two forms of `Unwrap`, their external
method bodies and the reflection check are trusted. The proof allows
arbitrary children, including empty joins. Linux operations use the
classifier's comparability and effect bounds for native error chains.

### Proof assumptions and the memory backend

The proof relies on the runtime, standard library and OS contracts. The raw
syscall adapters, flag construction, procfs reopen helper, metadata
sampling, reflection (including typed-nil context detection), and external
error formatting remain outside the source proof. Gobra checks Linux diagnostic
construction, including the pointer check after a successful `errors.As`,
and the nil-receiver paths in `OpError.Is` and `OpError.Unwrap`. It assumes
sufficient resources for representable allocations and contract-compliant
external methods. File and directory callers serialize operations on each handle.

### Memory filesystem

Gobra checks [namespace operations](mem/memory_namespace.go) from validation
through lookup, selection, subview construction and close. Lookup starts at
a live root. Each step either rejects a missing or non-directory intermediate
node, or follows a child map protected by the namespace lock. A successful
lookup with no final node supplies a non-nil parent. The retry for a vacant
slot rechecks that the view is live and the context is active. Only the
exclusive pass owns enough of the map to insert. The proof checks the map
initialization, the fallible reservation and exact copying of the leaf name,
and the new file's byte invariant. Opening an existing file for truncation
takes the file lock before examining or replacing its contents.

The memory mutation proof checks lookup membership, map permissions and
cache invalidation. Before giving up the map, insertion checks the selected
child and removal checks the absence of the key. The contract for Go's
`delete` models removal from the key set and membership of the surviving
children. Memory refuses ownership changes and explicit principals on
directory and link creation. Exact tree shape, rename atomicity and the
semantic effects of individual permission bits remain test obligations.

For `resizeMemory`, Gobra verifies the resulting length, preservation of
the common prefix, zero extension and unchanged contents on allocation
refusal. Shrinking or keeping the length always succeeds in this helper.
`Truncate` checks these bytes again on the shared node before unlocking
and propagates allocation refusal. Both `Size` and `Truncate` preserve the
node, cursor and append mode.

For [directory snapshots](mem/memory_snapshot.go), the read lock pins the
child map and the directory lock serializes captures. The loop counts
visited names to bound the index into either the stack buffer or a larger
allocation. The cached path checks the name count and looks up every name
in the locked map. Separate loop invariants relate each stored name to
its cache slot and each node to the map entry for that name. A captured
file carries the read permission needed to unlock it. Other entries drop
their node pointer immediately. Cancellation stops acquisition and the
release loop visits only the captured prefix. The conversion loop uses the
sorted indexes or the existing order to transfer each entry to the cursor.
Atomic publication and the ordering of cached names are outside the proof.

The source proofs check which lock mode each operation uses and the
permissions required by each unlock. The model assumes that `startRegion`
and `registerSub` associate root slots with the shared mutex. Under that
mutex, `takeTree` and `giveTree` model access to the current root and
the set of nodes, including the exclusive holder's access to all child
maps. The `scanAccess` predicate splits the two ways to acquire the scan
share. A reader needs the directory mutex. A writer holds the share
directly and has no permission to acquire it again from the mutex.
`registerScan` models a fresh non-file node's idle mutex. The transition
between lock modes belongs to the trusted namespace model.
The proof also relies on typed-nil detection, channel polling, sorting,
allocation adapters and Go's length bounds.

The interface clients in [verification/memory.gobra](verification/memory.gobra)
check metadata, root refusals, a denied resize on a read-only handle and
a size query after close. The file client opens the same path twice.
When both opens succeed, it reads and closes the first handle, closes
the view, then reads and closes the second handle. The client checks
ownership across these calls, including on read errors.

Selection supplies access to the selected node's RWMutex. Gobra checks the
read and write critical sections in `memory_data.go`. Concurrent readers
borrow a fraction of the protected slice, and a writer holds it exclusively
while choosing the append offset and reserving space. Gobra checks that the
deferred unlock returns the protected slice on every exit. Reads and writes
preserve the handle's node and append mode. A memory read leaves the bytes
in `p[n:]` unchanged. Reads and non-append writes advance the cursor by the
returned count. Before releasing the lock after a nonempty successful write,
`writeAt` checks the shared node's length and payload. In append mode it
also checks that the cursor equals the new EOF. A refused extension
preserves the previous length, contents and cursor position.

For a successful `writeMemory`, Gobra checks the exact resulting length and
the payload at the selected offset. Old bytes outside the write stay intact
and any gap past EOF contains zeros. The loop clears the gap in reused storage.
For new storage the proof relies on `growMemory` to zero the extension or
`appendMemory` to copy the prefix and payload directly. The Go allocation
adapters translate rejected backing sizes into operation errors for writes and
directory snapshots. Linux and Windows use a [shared buffer helper](native/local_dir.go)
for directory reads. If a result exceeds Go's allocation limit, both cursors
return the accumulated prefix and make the error terminal. Gobra checks
the shared reservation arithmetic, reslicing and permission to fill the
new slots. The [allocation adapter](native/local_dir_alloc.go) limits recovery
to `slices.Grow`. Its [contract](verification/local_dir.gobra) allows
failure even when the element count fits in `int`. The Linux proof models
the wrapper that adds operation and pending enumeration diagnostics.
The remaining assumptions are recorded
in [verification/local.gobra](verification/local.gobra),
[verification/memory.gobra](verification/memory.gobra),
[verification/classify.gobra](verification/classify.gobra), and the verification
stubs. Go tests and race tests exercise these paths.

### Paths and allocation limits

The source proofs cover the virtual path constructors and methods of
`Name` and `Path`. Host path conversion, expansion and user directory
lookup are outside the proof set. The virtual path parsers accept
arbitrary byte strings as input. Only `MustName`
and `MustPath` require a spelling accepted by the corresponding parser.
Their explicit panics are unreachable under those preconditions. The
[proof clients](verification/client.gobra) use successful parses to establish
them. The length bounds on input strings and slices are Go's `int` limit.
Value methods accept zero values. Decoding borrows the input for reading
and needs exclusive access to a non-nil destination. A nil destination
returns the corresponding invalid-value error.

The runtime's maximum single allocation can be smaller than the largest
positive `int`. Reusing a name many times in `Path.Join` can exceed that
allocation limit while the input occupies little memory. After checking the
arithmetic, `Join`, `Child` and `InParentView` return `ErrInvalidPath` if
the runtime refuses the reservation. Gobra checks that the writes consume
exactly the reserved bytes, including separators. A successful `Join` preserves
each name's bytes in caller order, with a single initial slash at root.
Joining no names to a valid path returns that path.

For view translation, Gobra checks the result bytes in both directions,
including equality at a view root. It distinguishes a disjoint pair of
roots from a zero operand. [Go tests](path_view_test.go) compare the
translation with a component-by-component round trip through the enclosing
view and exercise a rename with nested subviews open.

The allocation limit also applies to `[]Name`. Only the root has a successful empty
`Components` result. The zero-value path gives `ErrInvalidPath` in
`Components` and on either side of `RelativeTo`. A valid prefix mismatch
returns a false match with no error.

On 32-bit Go a 1 GiB path of repeated `/a`
components needs 4 GiB for its component slice. `Components` and `RelativeTo`
return a nil slice and an error matching `ErrInvalidPath` when the runtime
rejects that allocation. `RelativeTo` preserves the successful prefix match.
Go tests exercise the allocation boundaries. Gobra models both outcomes of
component allocation and checks the public methods' error propagation and
slice accesses. The [component model](verification/components.gobra) assumes
the slash count and first separator supplied by the Go string helpers.
The [diagnostic model](verification/diagnostics.gobra) assumes the byte
escape table, rendering adapters, and initialized error sentinels.

The exact-output methods `Display` and `ASCII` reject zero values and return
an error when a valid operand expands beyond the target string limit.
`ASCII` returns the input directly when every byte can be copied unchanged.
Otherwise it reserves a string builder and writes the unchanged spans and
percent escapes into it. Gobra checks that `asciiSize` succeeds exactly
when the encoded length fits the limit, including an exact fit. A suffix
that exceeds the limit proves the entire spelling is too long. After a
successful reservation the writes consume exactly the reserved byte count.
The escape table uses Go's URL path-segment spelling and preserves slashes.
The proof models both builder reservation and standard-library quoting as
fallible.

The codecs in [path_text.go](path_text.go) and [link_target_text.go](link_target_text.go)
share the ASCII size check and byte spellings with the string encoder.
They write directly into an owned byte slice. Decoding checks literal bytes
and uppercase escapes against the same table without re-encoding the result,
then applies the grammar for a name or path before updating the receiver.
`LinkTarget` preserves arbitrary bytes without path validation. Its distinct
struct field prevents direct conversion to `Path` or `Name` and the struct
representation enables text encoding of JSON map keys. JSON strings without
backslashes can go straight to the ASCII decoder because the canonical
alphabet excludes literal quotes and control bytes. JSON escapes still go
through `encoding/json`. All three values reject JSON `null`.

Gobra checks the output indices and slice permissions in `marshalASCII`.
For decoding, the [text model](verification/text.gobra) counts one output
byte per literal or complete escape. A truncated escape makes the modeled
count exceed the input length. The sizing pass establishes the exact count
on success, so the second pass can read both hex digits and fill the
reservation exactly. Gobra also checks JSON slicing, the grammar of a
successful `Name` or `Path` update and preservation of all three receivers
on error. A successful `LinkTarget` update stores the decoder's exact
result, including empty text.

The proof assumes the library byte search and the contracts of the
[text adapters](path_text_adapter.go) for copying, allocation and JSON
unquoting. The JSON decoder can expand invalid UTF-8 in its temporary buffer
before the ASCII check runs. The adapters convert recoverable allocation
failures into a failed decode or encode. Go tests and fuzzing check exact
byte spellings, JSON semantics and independence from mutable input.

### Memory lock cycles

The [wait model](verification/memory_locks.gobra) considers one memory
tree, including all its subviews and retained handles. Each row describes
an operation **while waiting** for a lock. The rank belongs to the wait,
so the same file mutex can appear at ranks 2 and 3.

| Rank | Requested lock | Already held | Source |
| --- | --- | --- | --- |
| 0 | Namespace | None | `lockTree`, including close and retry |
| 1 | Directory | Namespace read | `directorySnapshot` |
| 2 | One file | None | `readAt`, `writeAt`, `Size`, `Truncate` |
| 2 | One file | Namespace | `statLocked`, `selectExisting` |
| 3 | Next file | Namespace read, directory, prior files | `captureMemoryInfo` |

The review maps the Go call paths to these rows. `Open` drops the read
lock before retrying with the write lock. No single-file operation waits
for another lock while holding the file. Context methods run outside
critical sections. Inside them, cancellation checks only poll a previously
obtained channel without blocking. Directory cursors use no mutex.

The model includes dependencies on every current holder of the requested
lock. This covers a reader blocked behind a queued writer that needs the
current readers to leave. In particular, a second read lock on the same
file could deadlock a scan. Gobra checks in [the Go loops](mem/memory_snapshot.go)
that both map iteration and cached lookup prepare distinct nodes and that
each requested file is absent from the captured prefix. The proof assumes
distinct cached names and distinct children for distinct map keys.

The exclusive directory mutex serializes captures of the same directory,
even through different views. Concurrent captures of different directories
use disjoint file sets. Creation inserts fresh nodes, links are never
followed, and rename removes the old binding before releasing the namespace
write lock. Sorting permutes the keys of a single map and a mutation
detaches its cache. These namespace and cache properties are reviewed
assumptions, exercised by [lock tests](mem/memory_locks_test.go).

Under those conditions, Gobra proves that each dependency between blocked
operations strictly increases rank. By induction, no nonempty chain can
return to its starting wait. The argument assumes normal lock release,
Go's mutex semantics and caller serialization of each individual handle.
It does not establish scheduler fairness, bounded waits, or progress of
caller-supplied context methods. Adding hard links or a new nested lock
would require revisiting the model.

### Negative controls

`just verify` groups independent changes to function bodies in a single run and
tests a weakened public read contract separately. The runner checks that
each source marker identifies one line before starting Gobra. Each negative
control must produce exactly one diagnostic at the expected file and line
with the expected reason. The runner checks the verifier's exit status
and requires a single matching summary for both positive and negative runs.

The controls cover several kinds of mistakes.

- **Paths** — swapping a name with its separator, reversing the order of
  a view prefix and a file path, refusing an exact fit, or discarding a
  rendering or suffix allocation error. Codec controls overrun an output
  slice, treat a lone quote as a JSON string, dereference a nil name, clear
  a path on error or accept a failed link decode as empty text.
- **Memory** — corrupting a payload or the tail of a read buffer, storing
  an empty slice after a successful write or resize, exposing nonzero
  bytes on growth, or mishandling the cursor on a read or refused write.
  Namespace controls admit a closed root, skip child map initialization,
  pair a read lock with a write unlock, acquire the scan share twice,
  keep a stale name order, discard a name-copy failure or write past the
  last snapshot record. Lock controls repeat a cached name and allow a
  capture to request a file it already holds. Other controls silently
  accept a refused resize or an unsupported metadata update.
- **Native directories** — overflowing the combined entry count before
  checking it, writing one slot past a Windows batch or returning the
  wrong error for a non-nil file on an unsupported platform.
- **Windows** — letting a record point into its own name, accepting a
  truncated directory or link header, reading past an unmatched surrogate,
  overrunning a link buffer, treating spare capacity as returned bytes,
  or accepting an oversized native read count.
- **Linux** — accepting a nil descriptor as success, passing an absolute
  operand for virtual root, admitting a full `PATH_MAX` operand, overrunning
  a directory batch, dropping a `MaxInt64` size, or returning an impossible
  native read count. Link controls admit a NUL or slice with a negative
  count. Constructor controls pass a zero file to `linuxBorrow`, ignore
  a failed `SyscallConn`, duplicate a non-directory or substitute an
  uninitialized root. Cleanup controls ignore a close error, return
  sampled metadata or retain a pending descriptor after a close error.
- **Errors** — comparing unchecked errors, following the first child of an
  empty join, dereferencing a typed-nil operation error or nil `errors.As`
  match, replacing a boundary's effect, undersizing the field array, or
  omitting separator bytes.

## Planned v1 interfaces

The [roadmap](docs/filesystem-abstraction-design.md#implementation-sequence)
is at milestone 7, the native macOS backend. Its fixture will supply the
Darwin actor for the shared move assertions. Extensions cover
atomic publication, stable identity, durability, locking and Go's optional
seeking and positioned I/O interfaces. Append handles omit `io.WriterAt`.

The proposed `CopyOptions.DestinationLinkDirectory` forwards the native
link kind hint when copying a link with `PreserveSourceLink`.

The [remote proposals](docs/filesystem-abstraction-design.md#remote-adapters)
allow nested operations from a bound root. Prefer server-side scope or
guards against moves. A selected parent can otherwise move outside the
tree during a call, including between a 9P walk and create. Start fresh
calls at the bound root. Literal lookup and operation-specific guarantees
such as atomic vacancy checks still apply.

[Composite mounts](docs/filesystem-abstraction-design.md#6-mounts-and-composite-namespaces)
check mutable ancestors before dispatch and guard moves where possible.
An ancestor change can hide the route while an operation finishes in the
bound child. `Info.MountProtected` marks configured mounts and protected
ancestors. By default `RemoveAll` refuses before descending there.
`CrossMounts` permits deleting writable children. The mount remains protected.
Native bind mounts remain part of the host layout.

The planned sorted `gofs.ReadDir` returns collected entries with any read
or close failure. Whole-file reads request regular files and discard
the bytes on any failure, including late validation errors. `Walk` accepts
`fs.SkipDir` and `fs.SkipAll` from its visitor. Directory helpers accept
a single trailing slash. For metadata lookups, resolution and stored link
targets a trailing slash requires a directory, like a final `/.`.
With explicit following, `MkdirAll` can create
missing directories in the target.
`MkdirAll` processes dot components in order, so `/a/../b` can create
both directories. It applies the requested permissions at each creation.
If those permissions prevent descent, the earlier directories remain.
The proposed `CreateTempFileIn` defaults to owner-only
access when no policy is supplied. If creation may have occurred before
an error, it returns the attempted name for reconciliation and a nil file.
`OpenPreferCoherent` can retry an ordinary open only when the caller left
`Coherent` false and the first open definitively refused without effects.

`MeasureFile` prefers a single handle. If a refused seek leaves the
position uncertain and a reset is unavailable, a fresh open for the
bounded scan can select a replacement. `SizeWithPrivateCursor` stays
on the borrowed handle. A failed initial position query can leave that
cursor uncertain. After a successful query the helper always attempts
restoration. `SymlinkOrCopyFile` allows dangling links by
default. Its proposed `RequireRegularTarget` option checks the target
before creating a link. The target can change after the check.
`SymlinkOrCopyFile` and `RemoveOrRenameAside` report confirmed link creation
or rename even when cleanup fails. Check the error to distinguish a
fallback success from an unknown outcome. The sequential `WriteFileAt`
fallback needs read access to reach a positive offset and refuses a start
past EOF.

After validation, renaming an entry to its identical path succeeds without
changing it. The `RenameNoReplaceSingleWriter` fallback uses the same
backend validation on identical paths and checks vacancy for distinct
paths. `RenameAtomic` guarantees an atomic switch at the destination.
Both names can briefly refer to the source. `WriteAtomic` can publish a
vacant name independently of support for preserving ownership and access
restrictions during replacement. In-place `Copy` still requires proof that
an existing destination is distinct from the source before truncating it.
`WriteFilePreferAtomic`, `WriteStreamPreferAtomic` and `CopyFilePreferAtomic`
return a flag for confirmed atomic publication. An ordinary fallback can
update hard-link aliases. Check the error and effect even when the flag is true.
With explicit symlink following, both `Copy` and `WriteFile` can create a
dangling destination's missing target under an existing parent. Set
`CopyOptions.DestinationLink` to `FollowExistingTarget` to require an
existing link target. The proposed `Move` allows replacement on rename
while keeping opt-in copy/delete restricted to a vacant destination.

## Where to start

- Core API and usage contracts in [core.go](core.go).
- Memory backend entry point in [memory_tree.go](mem/memory_tree.go) and usage
  examples in [memory_test.go](mem/memory_test.go).
- Linux backend entry point in [local_constructor_linux.go](native/local_constructor_linux.go)
  and scoped syscall helpers in [local_sys_linux.go](native/local_sys_linux.go).
- Windows view routing in [local_view_windows.go](native/local_view_windows.go)
  and handle operations in [native_windows.go](native/native_windows.go).
- Gobra models, proof clients, and verification script in
  [verification/](verification/).
- Development commands in the [README](README.md#development).
- Proposed v1 contracts, conformance cases, and implementation roadmap in
  the [filesystem design](docs/filesystem-abstraction-design.md).
