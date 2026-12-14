# gofs

The last file system abstraction for Go.

An [in-memory tree](#in-memory-files) and a
[Linux directory](#local-files-on-linux) share the same [`gofs.FS`](core.go)
interface. Each view has its own root. Paths preserve the original filename
bytes, and lookups never follow symlinks. The package requires Go 1.22 or newer.

Start with `gofs.NewMemory()` for an empty tree. On Linux,
`gofs.OpenLocal("/srv/data", gofs.LocalOptions{})` makes the host file
`/srv/data/message.txt` available as `/message.txt`. The same function
can read from either view.

```go
import (
    "context"
    "errors"
    "io"

    "github.com/asciimoth/gofs"
)

func readMessage(ctx context.Context, root gofs.FS) ([]byte, error) {
    f, err := root.Open(ctx, gofs.MustPath("/message.txt"), gofs.OpenOptions{})
    if err != nil {
        return nil, err
    }
    data, err := io.ReadAll(f)
    if err := errors.Join(err, f.Close()); err != nil {
        return nil, err
    }
    return data, nil
}
```

The caller closes `root`. Close each file, directory cursor, and subview
separately and check the result of each `Close`. Closing the parent view
leaves its handles usable. Calls on a view can run concurrently. Serialize
operations on each file or cursor.

See the [runnable write and read example](example_test.go), the
[architecture overview](ARCHITECTURE.md) for current support, and
the [v1 design](docs/filesystem-abstraction-design.md) for planned APIs.

## Paths and metadata

Use `gofs.ParsePath` for input and `gofs.MustPath` for known valid paths.
Virtual paths start at `/`. The parser rejects relative paths, repeated
or trailing separators, dot components, and NUL bytes. Use
`gofs.Root()` for the root and `path.Child(name)` to append a parsed name.
See [Paths and names](docs/filesystem-abstraction-design.md#paths-and-names)
for text and JSON encoding.

Check the error before using `Lstat` metadata. A failed lookup returns
zero metadata with `KindUnknown`.

Use `info.IsRegular()`, `info.IsDir()` and `info.IsSymlink()` to check the
entry type. All three use `Kind` and return false for zero metadata.
The zero value of `info.Mode` passes `Mode.IsRegular()` even when the mode
is unknown. To copy permissions, check `info.ModeKnown` first, then use
`gofs.WithMode(info.Mode.Perm())`. A full directory mode includes type
bits that creation policies reject.

`SizeKnown` means the backend reported a size. A generated file such as
Linux `/proc/version` can report zero and still supply data. Read through
EOF to get all the bytes.

## Opening files

| `gofs.OpenOptions` | Result |
| --- | --- |
| `{}` | Read an existing file |
| `{Create: true}` | Open for reading, creating the file if missing |
| `{Write: true}` | Write from byte zero, preserving any unwritten tail |
| `{Read: true, Write: true}` | Read and write with one shared cursor |
| `{Write: true, Create: true, Exclusive: true}` | Require a new file |

`Append` and `Truncate` each require `Write`. Set both to empty the file
once at open and append each write at the current end, including after
another writer appends.
[Exclusive creation](#exclusive-creation) returns `ErrExist` if the name
is taken and leaves the existing entry untouched.

Every regular-file cursor starts at byte zero. On a read/write append
handle, you can read from the beginning and still append on every write.
Reads and writes share one cursor. After you append, the next read starts
just past the bytes you wrote. It returns EOF if nothing else was added.
Open a second handle to keep a separate read position.
Memory and Linux only open regular files as streams, even when
`RegularOnly` is false.

Truncation shortens the file and leaves other open handles at their
current offsets. In memory and on Linux, if one handle writes `"abc"`,
another opens with `Truncate`, and the first resumes by writing `"d"`
without append mode, the file contains three zero bytes followed by `d`.
Open a fresh handle to write from byte zero.

Use `f.Size(ctx)` for the logical length of the open file, including on
write-only handles. Use `f.Truncate(ctx, size)` to resize it. Growth adds
zero bytes. Both calls preserve the offset and keep operating on the opened
object after a rename, an unlink or reuse of the original name. On append
handles the next write still goes to the current end. Check the error
from `Size` before using the result. A failed call also returns zero.

### Changing entries

`Mkdir` creates one directory under an existing parent. `Remove` deletes
one entry and refuses nonempty directories. Neither `Remove` nor `Rename`
can move or delete the view root. By default, `Rename` requires a vacant
destination for distinct paths. To permit replacement, pass
`gofs.RenameOptions{Replace: true}`. Both paths refer to entries in the
same view. See [ExampleFS_Rename](example_test.go) for a move that keeps
an open handle usable.

`CreateSymlink` stores the bytes from `gofs.NewLinkTarget(text)`.
`Readlink` returns those bytes unchanged, even when the target is missing.
Both backends ignore the directory hint. Removing or renaming a link
operates on the link itself. The same rule holds for `Chmod`, `Chown`
and `SetModTime`. An unavailable operation returns `ErrNotSupported`.

### Creation permissions and ownership

Set `Create: true` when supplying a creation policy in `OpenOptions.Security`.
For owner-only access, use `gofs.CreateSecurity{Access: gofs.OwnerOnly}`.
To request a mode, use `gofs.CreateSecurity{Perm: gofs.WithMode(0400)}`.
`WithMode(0)` explicitly requests mode `0000`. Use `gofs.WithPrincipal(id)`
for an explicit owner or group where supported. Both helpers set `Set: true`.
If you write `OptionalMode{Value: 0400}` directly, the missing `Set` flag
leaves the mode at the backend default. Both backends reject explicit
owner or group assignment with `ErrNotSupported` on a vacant name.
On a nonexclusive open of an existing file, valid creation settings
leave its permissions and ownership unchanged.

`PrincipalID` accepts arbitrary bytes in memory. In JSON, `Authority`,
`Scheme` and `ID` must be valid Unicode. Both encoding and decoding reject
invalid UTF-8 with `gofs.ErrInvalidOptions`. Decoding also rejects unpaired
surrogates. An explicit U+FFFD is valid. A failed decode leaves the
principal unchanged.

When `Set` is false, `OptionalMode` and `OptionalPrincipal` encode a
zero `Value` in JSON. A present mode of `0000` has `Set: true`.
Decoding either optional value updates `Set` and `Value` together.
Omitted fields keep their previous values. If decoding fails, both
fields stay unchanged. Call `CreateSecurity.Validate` to check the
permissions and principals before use.

## Reading directories

`Dir.ReadDir(ctx, n)` returns entries in cursor order. Memory sorts names
by their original bytes. Linux uses the host directory's enumeration order.
See [ExampleDir_ReadDir](example_test.go) for a complete batch loop.

- For `n > 0`, keep reading until `err == io.EOF`. A short batch can have
  more entries after it.
- For `n <= 0`, one call collects all remaining entries. A successful empty
  result is a non-nil slice and encodes as `[]` in JSON. On failure or
  cancellation, process any returned entries before handling the error.

Use a positive batch size in a loop. With a nonpositive limit, repeated
calls after exhaustion succeed with empty slices.

In memory and on Linux, resume a canceled read with a fresh context.
The next call starts at the first undelivered entry. A terminal error
repeats until close. Close the cursor when you finish or abandon the scan.

## In-memory files

`gofs.NewMemory()` creates an independent tree on each call. Views share
one implicit owner. Directories default to `0700`, files to `0600` and links
to `0777`. Traversal needs the owner execute bit. Listing needs read access
and changing a directory's children also requires write access on the parent.
Memory stores arbitrary link bytes and supports setting the nine permission
bits on any entry. Modification times are unknown until explicitly set and
then retain the supplied value. Principal assignment is unsupported.

Completed writes are visible immediately across handles. `OpenDir` snapshots
the whole directory in raw byte order. Memory use is proportional to the
directory size even if you read only one entry. Retaining a partial batch
after closing the cursor keeps only that batch's entries alive.
If you create a file with mode `0000`, the creating handle keeps its
requested access. Subsequent opens in memory fail with `ErrPermission`.

## Local files on Linux

On Linux, `gofs.OpenLocal("", gofs.LocalOptions{})` selects the same
filesystem root as passing `"/"`.
For a specific directory, pass a canonical absolute host path without
symlinks. One trailing slash is allowed, so `/srv/data` and `/srv/data/`
select the same directory.
Linux 5.6 or newer with scoped `openat2` is required. Other platforms
currently return `gofs.ErrNotSupported`. The [proposed Windows backend][win]
would expose drives as directories such as `/diskC` under a read-only `/`.

[win]: docs/filesystem-abstraction-design.md#windows-virtual-root

On Linux, `OpenDir` can succeed on a readable directory even when you lack
search permission. `ReadDir` needs that permission to inspect each child.
If inspection fails, `OpError.Path` identifies the directory and
`OpError.Component` gives the child's virtual path when available.
After restoring access, open a new cursor. The old one repeats the error.

Linux changes metadata through a descriptor for the literal entry.
`Chmod` requires kernel support for `fchmodat2` with an empty path. Linux
symlink permissions are fixed, and link creation accepts only default
security settings. Empty targets, embedded NUL bytes and targets of
`PATH_MAX` bytes or more give `ErrInvalidLink`. The host filesystem can
impose a shorter target limit.

`Chown` accepts observed Unix UID and GID principals in the current
authority. `SetModTime` preserves access time and uses the filesystem's
timestamp precision. On Linux with 32-bit timestamp arguments, `Lstat`
can report a time outside the setter's range. Setting such a time gives
`ErrNotSupported` and preserves the previous timestamp.

### Host filesystem assumptions

**The view trusts the host filesystem.** It starts lookups at the bound
directory and rejects symlink traversal. A bind mount inside the view can
expose another directory. Writing through a hard link can change a file
also named outside the view. A faulty or malicious filesystem can defeat
these boundaries. Use a trusted host and mount layout for isolation.

`OpenLocal` accepts any filesystem type. Each operation relies on the
underlying mount to honor the Linux semantics it uses. gofs does not probe
the mount for correctness.

- Ordinary streams need regular files and independent offsets.
- `Size` needs an authoritative file length. It refuses known generated
  filesystems such as procfs and sysfs.
- Default rename between different paths needs `RENAME_NOREPLACE`.
- Rename with identical paths or replacement enabled uses `faccessat2`
  to check parent access. An identical-path rename also rejects an active
  mount point. A successful no-op gives no assurance that the kernel would
  allow moving the entry to a different name.
- Creating a new file needs an atomic name reservation and enforcement of
  the requested permissions from first exposure.
- `Append` needs writes placed at the current end of the file, including
  when other writers append concurrently.
- `Coherent` needs completed writes and truncations to be visible to other
  participating handles, including readers already at EOF.

Ordinary reads and writes do not require append or coherence support.
See [Linux storage assumptions](ARCHITECTURE.md#linux-storage-assumptions)
for details on layered and network mounts.

Linux prefers a kernel type check or reopening a pinned regular file through
procfs. When both are unavailable, gofs checks the type before opening and
again on the opened descriptor. A concurrent replacement can select a different
regular file. A substituted FIFO or device can briefly open and cause side
effects. gofs closes it without reading, writing or truncating it. Prevent
such substitutions if the open itself would be unacceptable.

For `Mkdir`, `CreateSymlink`, `Remove` and `Rename`, Linux holds the
selected parent directories through the change. A concurrent move can take
either parent outside the view. Prevent such moves when the change must
stay beneath the root. Reusing a parent's old name cannot redirect a call
that already holds its descriptor.

### Exclusive creation

Use `Open` with `Create` to create a file at any depth. The parent
directory must already exist. For example, if `/reports` exists,
this creates `/reports/today.txt` and fails if the name is taken.

```go
func writeReport(ctx context.Context, root gofs.FS, data []byte) error {
    path := gofs.MustPath("/reports/today.txt")
    f, err := root.Open(ctx, path, gofs.OpenOptions{
        Write: true, Create: true, Exclusive: true,
    })
    if err != nil {
        return err
    }
    _, err = f.Write(data)
    if err := errors.Join(err, f.Close()); err != nil {
        return &gofs.OpError{
            Op: "writeReport", Path: path, Stage: "after creation",
            Effect: gofs.EffectUnknown, Err: err,
        }
    }
    return nil
}
```

The caller owns `root`. Exclusive creation leaves an existing file untouched.
A late failure in `Open`, `Write`, or `Close` can leave a new file in place.

**Concurrent renames.** Linux resolves the full path from the view root
again when creating the file. If another process replaces `reports` before
that lookup, the file can land in the replacement directory. A symlink
replacement fails. If another process moves an ancestor outside the view
during the create syscall, the file may be created outside the view.
Prevent such moves if the file must stay inside the tree. Use `Sub` when
you intend to keep writing to a specific directory wherever it moves.

## Errors and diagnostics

Before retrying a failed `Open`, use `gofs.Classify(err)` on that call's
error. Check for success first. `Classify(nil)` returns `nil, EffectUnknown`.
For example, `ErrExist` with `EffectNone` confirms a collision.
With `EffectUnknown`, check what happened before retrying.

Use `Classify` for filesystem decisions. `errors.Is` also matches causes.
For example, canceling a lookup with `gofs.ErrNotExist` as the cause
can make `errors.Is(err, gofs.ErrNotExist)` true for an existing file.
`Classify` returns a nil code and `EffectNone` for that canceled lookup.

`OpError.Error()` prints identical code and cause text only once.
Both errors remain available through `errors.Is`. For JSON logs,
`json.Marshal` on a `gofs.OpError` includes the numeric
`Effect`, available paths in canonical ASCII, and diagnostic text for
`Code` and `Err`. Absent paths are omitted. Keep the original error for
classification. A bare sentinel such as `gofs.ErrNotExist` can encode as
`{}`. For a failed lookup that returns a bare error, supply the operation
and path when logging it.

```go
func lookupDiagnostic(path gofs.Path, err error) ([]byte, error) {
    if e, ok := err.(*gofs.OpError); ok {
        return json.Marshal(e)
    }
    code, effect := gofs.Classify(err)
    return json.Marshal(gofs.OpError{
        Op: "Lstat", Path: path, Code: code, Effect: effect, Err: err,
    })
}
```

## Testing a backend

**Updating a wrapper** — `FS` now includes namespace and metadata changes,
and `File` includes `Size` and `Truncate`. Embedding either interface can
forward new methods automatically. A read-only wrapper must deny mutations
with `ErrPermission`, including on returned subviews and files. See the
[wrapper contract](docs/filesystem-abstraction-design.md#wrapping-optional-operations).

Call [`gofs.RunConformance`](conformance.go) once per backend configuration.
For example, a read-only image with known file sizes and coherent reads
can register its fixture like this.

```go
func TestImage(t *testing.T) {
    profile := gofs.ConformanceProfile{KnownSize: true, Coherent: true}
    gofs.RunConformance(t, profile, openTestImage)
}
```

Supply `openTestImage(t *testing.T) gofs.FS` in your tests. Each call returns
a fresh view with exactly three root entries. The file `/file` contains
`abcde`, the directory `/dir` contains only `inner` with contents `inside`,
and `/empty` is an empty directory. Both files have no trailing newline.
With `Symlinks`, also supply `/link` pointing to `dir` and `/dangling`
pointing to `missing`. Prepare the tree outside the methods under test.
The runner closes the view and its handles. Register any extra cleanup
with the supplied subtest's `t.Cleanup`.

The zero profile expects a read-only view that refuses coherent opens.
Set `Writable` for creation and overwrite. Declare `Exclusive`, `Append`,
`Truncate` and `Coherent` individually. The suite checks all 256 flag
combinations on both vacant and occupied names, including the effects
of refusals. Declare each supported namespace and metadata mutation in
the profile. Use `LinkChmod` and `LinkSetModTime` when those changes also
apply to a link's own metadata. `Size` requires exact handle lengths
independently of the `KnownSize` metadata flag. `Resize` covers handle
truncation independently of open-time `Truncate`. Use disposable storage
for writable tests.

Run `just test -run Conformance` for the built-in fixtures. To isolate a
case, try `just test -run 'TestMemoryConformance/independent-reads'`.

### Optional application scenarios

Set `profile.Scenarios` before calling `RunConformance`. For example, a
writable backend with exclusive creation, exact lengths, resizing and
removal can exercise database rollback with this profile.

```go
profile := gofs.ConformanceProfile{
    Writable: true, Exclusive: true, Size: true, Resize: true, Remove: true,
    Scenarios: gofs.ConformanceScenarios{Database: true},
}
```

Each selected scenario gets a fresh fixture and requires `Writable`.
Missing prerequisites fail the selected subtest. The zero value adds
no scenarios.

- `Git` installs loose objects, retries a branch update after an abort,
  checks lock contention and replaces a ref while a reader holds the old
  version. Requires `Exclusive`, `Mkdir`, `Rename` and `Remove`.
- `Database` journals a 4 KiB page, interrupts an update, restores the
  original page and length, then commits another update. Requires
  `Exclusive`, `Size`, `Resize` and `Remove`.
- `Rsync` scans two directories, stages changed files, preserves executable
  permissions and timestamps, skips matching data and prunes stale entries.
  Requires `Exclusive`, `Rename`, `Remove`, `Chmod` and `SetModTime`.
- `LogRotation` keeps a tailer and writer on a rotated log while a new
  writer reuses the active name. Requires `Append`, `Coherent` and `Rename`.

Run `just test -run 'Test(Memory|Local)Conformance/scenario'` to exercise
all four. They use synthetic data and core gofs operations. They check
visible state after each sequence. Storage durability scenarios are
planned for [milestone 10](docs/filesystem-abstraction-design.md#extension-batches-and-remaining-work).

## Development

| Command | Purpose |
| --- | --- |
| `just test` | Run the Go tests |
| `just test-min` | Run the tests with Go 1.22 |
| `just test-mounts` | Test `OpenLocal` on fresh mounts using sudo |
| `just fuzz` | Fuzz each Go target for 5 seconds. Try `just fuzz 30s` |
| `just mutate memory_dir.go` | Run mutation tests for one file |
| `just check` | Run hooks, race tests, fuzzing, Gobra, and `govulncheck` |
| `just verify` | Check value, memory and Linux proofs and negative controls |
| `just govulncheck` | Scan Go packages using the Go vulnerability database |
| `just check-nix` | Run both Go versions and hooks in the Nix sandbox |
| `just lint` | Run the lint and configuration checks on tracked files |
| `just fmt` | Format Go, Nix, and Just files |
| `just typos` | Check spelling |
| `just commit` | Create a Conventional Commit with Commitizen |

The mount tests require Linux loop devices, OverlayFS, ramfs, tmpfs and the
ext4, XFS and Btrfs formatting tools. The Nix development shell supplies
the formatters.

### Mutation testing

The Nix shell provides [gomu](https://github.com/sivchari/gomu) with a
patch for single-file targets. Run `nix develop`, then try
`just mutate memory_dir.go --dry-run` to preview the mutations. Use
`just mutate . --dry-run` to estimate the size of a full run.

`just mutate memory_dir.go` checks the original suite first, then runs the
package tests for each mutation. Each run tests the selected source again,
even if only the tests changed. Review the surviving changes in
`mutation-report.txt` before the next run overwrites it. Some changes
preserve behavior, such as replacing `len(entries) == 0` with
`len(entries) <= 0`. Gomu counts timeouts as detections. Use
`--output=json` for individual outcomes in `mutation-report.json`.
