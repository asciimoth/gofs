# gofs

The last file system abstraction for Go.

An [in-memory tree](#in-memory-files) and host directories on
[Linux](#local-files-on-linux) and [Windows](#local-files-on-windows)
share the same [`gofs.FS`](core.go) interface. Each view has its own root.
Paths preserve the original filename bytes, and `FS` lookups never follow
symlinks. The module requires Go 1.22 or newer.

Import `github.com/asciimoth/gofs` for the interface and value types.
Import `github.com/asciimoth/gofs/mem` for an empty tree with
`mem.NewMemory()`, or `github.com/asciimoth/gofs/native` to open host files.
To read a host file,
pass its parent directory to `native.OpenLocal`. For example, opening
`/srv/data` on Linux or `C:\work` on Windows lets the same function read
`message.txt` from that directory.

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

See the [runnable write and read example](mem/example_test.go), the
[architecture overview](ARCHITECTURE.md) for current support, and
the [v1 design](docs/filesystem-abstraction-design.md) for planned APIs.

## Paths and metadata

Use `gofs.ParsePath` for virtual paths and `gofs.MustPath` for known valid paths.
Virtual paths start at `/`. The parser rejects relative paths, repeated
or trailing separators, dot components, and NUL bytes. Use
`gofs.Root()` for the root and `path.Child(name)` to append a parsed name.
See [Converting host paths](#converting-host-paths) for native filenames
and [Paths and names](docs/filesystem-abstraction-design.md#paths-and-names)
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

### Translating paths between views

Suppose you opened a subview with `parent.Sub(ctx, docs)`, where
`docs` is `gofs.MustPath("/docs")`. Use that same path to translate
filenames in either direction.

| Call | Result |
| --- | --- |
| `gofs.MustPath("/docs/todo").InSubview(docs)` | `/todo`, `true`, `nil` |
| `gofs.MustPath("/todo").InParentView(docs)` | `/docs/todo`, `nil` |
| `docs.InSubview(docs)` | `/`, `true`, `nil` |
| `gofs.MustPath("/docs-old").InSubview(docs)` | zero path, `false`, `nil` |

For a tree of views, keep one `Path` alongside each `FS`. Start with
`gofs.Root()` for the top view. When opening a child with
`parent.Sub(ctx, dir)`, compute `childRoot, err := dir.InParentView(parentRoot)`.
Then use `q, ok, err := p.Translate(fromRoot, toRoot)` to convert between
any two recorded views. Check `err` first, then `ok`. A zero-value operand
gives an error matching `gofs.ErrInvalidPath`. Disjoint views give
`ok == false` with no error. See [ExamplePath_Translate](example_test.go).

These helpers compare exact path bytes without accessing the filesystem.
If a directory moves, its open view stays bound to it. Update the recorded
roots of that view and its descendants before translating paths again.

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
All three backends only open regular files as streams, even when
`RegularOnly` is false.

Truncation shortens the file and leaves other open handles at their
current offsets. If one handle writes `"abc"`, another opens with
`Truncate`, and the first resumes by writing `"d"`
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
Memory and Linux ignore the directory hint. Windows uses it to select
the native link kind. Removing or renaming a link operates on the link
itself. The same rule holds for `Chmod`, `Chown` and `SetModTime`.
An unavailable operation returns `ErrNotSupported`.

### Creation permissions and ownership

Set `Create: true` when supplying a creation policy in `OpenOptions.Security`.
For owner-only access, use `gofs.CreateSecurity{Access: gofs.OwnerOnly}`.
To request a mode, use `gofs.CreateSecurity{Perm: gofs.WithMode(0400)}`.
`WithMode(0)` explicitly requests mode `0000`. Use `gofs.WithPrincipal(id)`
for an explicit owner or group where supported. Both helpers set `Set: true`.
If you write `OptionalMode{Value: 0400}` directly, the missing `Set` flag
leaves the mode at the backend default. All three backends reject explicit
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
by their original bytes. Linux and Windows use the host directory's
enumeration order. The Windows virtual root lists drives alphabetically.
See [ExampleDir_ReadDir](example_test.go) for a complete batch loop.

- For `n > 0`, keep reading until `err == io.EOF`. A short batch can have
  more entries after it.
- For `n <= 0`, one call collects all remaining entries. A successful empty
  result is a non-nil slice and encodes as `[]` in JSON. On failure or
  cancellation, process any returned entries before handling the error.

Use a positive batch size in a loop. With a nonpositive limit, repeated
calls after exhaustion succeed with empty slices.

On all three backends, resume a canceled read with a fresh context.
The next call starts at the first undelivered entry. A terminal error
repeats until close. Close the cursor when you finish or abandon the scan.

## In-memory files

`mem.NewMemory()` creates an independent tree on each call. Views share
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

## Converting host paths

Use `native.FromHostPath` to convert a literal native filename to a
`gofs.Path`. On Linux and Windows, use the result with the full local
view opened by `native.OpenLocal("", native.LocalOptions{})`.
A path carries no record of its view. The same path can refer to a
different file in a subview, an explicitly rooted directory or memory.
If you know the subview's root in the full local view, use
[`InSubview`](#translating-paths-between-views) to translate the path.
Conversion never checks whether a file exists. The view still refuses
to traverse a symlink in the converted path, even if the host would
follow it.

```go
import (
    "context"
    "errors"

    "github.com/asciimoth/gofs"
    "github.com/asciimoth/gofs/native"
)

func lstatHostFile(ctx context.Context, filename string) (gofs.Info, error) {
    p, err := native.FromHostPath(filename)
    if err != nil {
        return gofs.Info{}, err
    }
    view, err := native.OpenLocal("", native.LocalOptions{})
    if err != nil {
        return gofs.Info{}, err
    }
    info, err := view.Lstat(ctx, p)
    return info, errors.Join(err, view.Close())
}
```

`native.FromHostPath("./reports/../message.txt")` selects `message.txt` in the
process working directory, even if `reports` is missing or a symlink.
Conversion cleans `.`, `..` and repeated separators before lookup. A `..`
at the filesystem root stays there.
A trailing slash imposes no directory check. Empty input and embedded
NUL bytes give `gofs.ErrInvalidPath`.
`native.ToHostPath(p)` returns the absolute native spelling. See the
[runnable conversion example](native/example_test.go).

On macOS, path conversion, expansion and user directory lookup work
independently of `native.OpenLocal`, which still returns `gofs.ErrNotSupported`.
Use `native.ToHostPath` to pass a converted path to the Go `os` package.
On Linux and macOS, conversion preserves each remaining name's exact
bytes, including its Unicode spelling. Only `/` separates components.

On Linux, relative paths use the kernel's working directory even when
`PWD` names it through a symlink. If the working directory has been
removed, conversion of a relative path fails with an `*os.SyscallError`
for `getwd`. Absolute paths still work.

On Windows, `C:\work` converts to `/diskC/work` and back. Both separators
work on input. A single leading separator uses the current drive.
`C:work` is relative to the working directory when C is current and
gives `gofs.ErrNotSupported` otherwise. Cleaning `..` stops at the drive
root. With C current, `native.FromHostPath("/")` returns `/diskC`.
`native.OpenLocal("/", native.LocalOptions{})` opens the virtual root
above all drives. Calling `native.ToHostPath(gofs.Root())` gives
`gofs.ErrNotSupported` because the synthetic root has no native spelling.
UNC paths give `gofs.ErrNotSupported`. Device paths and the NT prefix
`\??\` give `gofs.ErrInvalidPath` even if followed by `..`. Conversion
applies the [Windows name rules](#local-files-on-windows) to the cleaned
path. For example, `C:\NUL.txt` gives `gofs.ErrInvalidName`, but
`C:\NUL.txt\..\ok` converts to `/diskC/ok`. Conversion checks neither drive
availability nor volume-specific length limits.

### Expanding host paths

Use `native.ExpandHostPath` for input like `~/notes`. It also expands
`$HOME/notes` and `${HOME}/notes` on Linux and macOS or `%APPDATA%\notes`
on Windows.
Expansion runs once, before cleaning. A tilde expands only as the first
complete component, so `~user` stays literal. With `HOME=/tmp/$PROJECT`
and `PROJECT=notes` on Linux, `~/$PROJECT` expands to `/tmp/$PROJECT/notes`.

An unset variable gives `gofs.ErrInvalidPath`. An empty value contributes
no bytes. An empty result or one too large for a Go string also gives
`gofs.ErrInvalidPath`.

On Linux and macOS, `$NAME` starts with an ASCII letter or underscore after the
dollar sign. Subsequent characters can also be digits. For example,
`$5` stays literal. Braces allow other characters in a name, as in
`${PROJECT-DIR}`. Empty or unclosed braces give `gofs.ErrInvalidPath`.

On Windows, both percent signs in `%NAME%` must appear in the same
component. Unmatched percent signs and `%%` stay literal. A variable name
that contains invalid UTF-8 or exceeds 32,767 UTF-16 code units gives
`gofs.ErrInvalidPath`.

Only expand input you trust to read the process environment. Use
`native.FromHostPath` for literal filenames, including the output of `native.ToHostPath`,
so variable names in a filename survive a round trip.

### User directories

These functions return `(gofs.Path, error)`. Here `~` denotes the home
directory. Linux ignores empty or relative XDG variables. The last three
The functions are in `native`. Windows entries are fallbacks when the
Known Folder query fails.

| Function | Linux variable | Linux default | Windows |
| --- | --- | --- | --- |
| `UserHomeDir` | `HOME` | Required | `%USERPROFILE%` |
| `UserConfigDir` | `XDG_CONFIG_HOME` | `~/.config` | `%APPDATA%` |
| `UserDataDir` | `XDG_DATA_HOME` | `~/.local/share` | `%LOCALAPPDATA%` |
| `UserStateDir` | `XDG_STATE_HOME` | `~/.local/state` | `%LOCALAPPDATA%` |
| `UserCacheDir` | `XDG_CACHE_HOME` | `~/.cache` | `%LOCALAPPDATA%` |
| `UserDesktopDir` | `XDG_DESKTOP_DIR` | `~/Desktop` | `~\Desktop` |
| `UserDocumentsDir` | `XDG_DOCUMENTS_DIR` | `~/Documents` | `~\Documents` |
| `UserDownloadsDir` | `XDG_DOWNLOAD_DIR` | `~/Downloads` | `~\Downloads` |

On macOS, all eight helpers use `HOME` and ignore XDG settings.
Configuration, data and state share `~/Library/Application Support`.
The cache uses `~/Library/Caches`. Desktop, Documents and Downloads
use `~/Desktop`, `~/Documents` and `~/Downloads` directly.

When a lookup needs the home directory, a missing or relative home
gives `gofs.ErrInvalidPath`. On Windows, `USERPROFILE`, `APPDATA` and
`LOCALAPPDATA` must supply a drive and an absolute path when used.
A path such as `\work` is valid input to `native.FromHostPath` but cannot serve
as a user directory because it depends on the current drive.

On Linux, Desktop, Documents and Downloads honor custom locations.
Without an absolute environment override, each call reads
[`user-dirs.dirs`](https://man.archlinux.org/man/user-dirs.dirs.5.en)
in `native.UserConfigDir()` (normally `~/.config`). This host lookup follows
symlinks to regular configuration files. The last valid assignment wins.
Values must be double-quoted absolute paths or home-relative paths like
`"$HOME/Bureau"`. A backslash quotes the next byte. Only a leading
`$HOME` component expands. For example, `"/archive/$HOME"` keeps its
last component literal. Setting a folder to `"$HOME/"` selects home itself.

Missing files or entries use the defaults above. Special files and files
larger than 1 MiB return errors. A read or close failure discards all
settings from that file and returns an error. If the reader gets fewer
bytes than the file reported, the error wraps `io.ErrUnexpectedEOF`.
These helpers open the configuration file directly, outside the
restrictions of any `gofs.FS` view.

On Windows, the current Known Folder takes precedence. If the query
fails, gofs uses the home-relative fallback. A successful query that
returns an unsupported path, such as a UNC share, gives a conversion error.

The selected folder need not exist. None of the helpers create it.
`native.FromHostPath`, `native.ExpandHostPath` and `native.ToHostPath`
remain lexical and never read configuration files.

## Local files on Linux

On Linux, `native.OpenLocal("", native.LocalOptions{})` selects the same
filesystem root as passing `"/"`.
For a specific directory, pass a canonical absolute host path without
symlinks. One trailing slash is allowed, so `/srv/data` and `/srv/data/`
select the same directory.
Linux 5.6 or newer with scoped `openat2` is required. Platforms other than
Linux and Windows currently return `gofs.ErrNotSupported`.

### Binding an open directory

If you already have a directory open as an `*os.File`, use
`native.OpenLocalFromFile(dir, native.LocalOptions{})`. Linux accepts both
ordinary and `O_PATH` directory handles. The constructor never looks up
`dir.Name()`, so renaming the directory and reusing its old name cannot
redirect the view. If you followed a symlink to open `dir`, the view
starts at the directory you reached. Lookups inside the view still
refuse to follow symlinks.

You keep ownership of `dir` on success and failure. Close the file and
the view in either order. The [runnable example](native/local_from_file_linux_test.go)
closes `dir` before using the view. If a concurrent `dir.Close()` runs
before the constructor acquires the descriptor, construction returns
`gofs.ErrClosed`.

Binding requires search permission. You can then look up a known name
without read permission on the directory. Each `OpenDir` checks read
access again and starts a fresh cursor at the beginning. The caller's
directory position stays unchanged.

A nil file gives `gofs.ErrInvalidOptions` on all platforms. On Linux, a
zero-value file gives the same error, a closed file gives `gofs.ErrClosed`,
and a non-directory gives `gofs.ErrNotDir`. Other platforms currently
return `gofs.ErrNotSupported` for this constructor with a non-nil file.

When the constructor closes its temporary duplicate of an ordinary
directory, it can release your process's POSIX record locks on that
directory, even if binding fails. Open file description locks are unaffected.

### Directory access and metadata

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

Both Linux constructors accept any filesystem type. Each operation relies
on the underlying mount to honor the Linux semantics it uses. gofs does
not probe the mount for correctness.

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

When opening an existing file on Linux, gofs asks the kernel to accept
only regular files. If that check is unavailable, gofs holds a descriptor
to the file, checks its type and reopens it through procfs. This keeps the
same file selected across a rename or unlink. If gofs cannot isolate the
descriptor directory in a private mount, the host must keep mounts under
`/proc/thread-self/fd` stable during the reopen. An invalid procfs root or
a file access denial stops the open.

If reopening is also unavailable, for example because `/proc` is missing,
gofs can look up the name again and check the resulting descriptor. This can
select a replacement regular file. A substituted FIFO or device can briefly
open and cause side effects before gofs closes it without reading, writing
or truncating it. Prevent such substitutions if the open itself would be
unacceptable.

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

## Local files on Windows

Pass a drive-qualified directory to work in a single tree. For example,
this function uses [`readMessage`](#gofs) to read `C:\work\message.txt`.

```go
func readLocalMessage(ctx context.Context) ([]byte, error) {
    view, err := native.OpenLocal(`C:\work`, native.LocalOptions{})
    if err != nil {
        return nil, err
    }
    data, err := readMessage(ctx, view)
    return data, errors.Join(err, view.Close())
}
```

The constructor accepts one trailing backslash and rejects links,
junctions, relative paths, dot components and device paths. Direct UNC
roots are unsupported.

Passing `""` or `"/"` captures the visible drive letters, including mapped
drives. The path to the same host file depends on the view.

| View root | Path to `C:\work\message.txt` |
| --- | --- |
| Virtual root | `/diskC/work/message.txt` |
| `Sub` at `/diskC` or an explicit `C:\` | `/work/message.txt` |
| `Sub` at `/diskC/work` or an explicit `C:\work` | `/message.txt` |

Drive names such as `diskC` are case sensitive. Below each drive, the
host directory determines case sensitivity. The virtual root is read-only.
Creating, removing or renaming an immediate child of `/` gives
`ErrPermission`, even at an unused name. The same rule applies to
`Open` with `Create` and to either path of a rename. Inside a drive,
host permissions apply.

Drive entries have `Info.MountProtected` set, including at the root of a
drive subview or an explicit drive such as `C:\`. Ordinary directories
below the drive do not inherit this flag. An inaccessible drive stays listed.
Opening its contents or acquiring a subview returns the original binding
error. Open a new view to refresh the drive table. Cross-drive rename
returns `ErrCrossDevice`.

Use UTF-8 names and slash separators. Backslashes, stream names, reserved
devices such as `NUL.txt`, and trailing spaces or periods give
`ErrInvalidName`. The same rules apply when listing. Create links with
relative targets and slash separators. An absolute target gives
`ErrInvalidLink`. Relative symlinks preserve dot components and trailing
separators. Set `SymlinkOptions.Directory` for a directory link.
Creation requires reparse-point support and can require a native privilege.
During creation, a directory scan can briefly see a temporary sibling
whose name starts with `.gofs-`. The requested name appears only when
the link is complete.
On an unsupported volume, `CreateSymlink` returns `ErrNotSupported` before
staging a link at a vacant name. `Lstat` reports junctions as
`KindSymlink`. Calling `Readlink` on a junction or a native symlink with
an absolute target gives `ErrNotSupported`.

The writable profile targets local NTFS. Default creation uses host
inheritance. `OwnerOnly` requires persistent ACLs and an effective token
whose default owner is its user. `Lstat` reports readable owner and group
SIDs, including at the root of a directory subview. `ModeKnown` is false.
Explicit modes, principal assignment, `Chmod`, `Chown`, `Coherent` and
replacing an existing empty directory return `ErrNotSupported`. Append
requires native local NTFS.

On local NTFS with POSIX deletion and rename support, compatible readers
can keep using a file after removal or replacement. On older Windows 10
installations where local NTFS lacks this capability, gofs uses the
classic Windows operations. Close readers and writers before removing
a file or replacing it with `Rename`. A sharing denial retains its native
error. If deletion is pending or someone reclaims the name before gofs
can confirm removal, `Remove` reports `EffectUnknown`.

Other providers need POSIX deletion support for `Remove` and can refuse
replacement or block moves of an open directory.

The Windows race tests passed on GitHub-hosted `windows-latest` runners
with Go 1.22 and stable Go, with native NTFS required. See the
[conformance notes](ARCHITECTURE.md#backend-conformance) for the job results.

Wine is useful for testing the adapter. Avoid relying on it for concurrent
creation under case aliases, replacement of open files or append. These
operations require native filesystem guarantees.

A concurrent rename can move a selected source or parent outside the view
during an operation. Prevent such moves if the location must remain fixed. See
[Windows implementation and limits](ARCHITECTURE.md#windows-core) for
handle lifetime, link staging and provider assumptions.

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

The [Windows fixture](native/native_windows_test.go) uses `NoExplicitMode`,
`NoDirectoryReplace` and `RelativeLinksOnly` to test specific refusals.
`NoOpenRemove` checks that an open writer blocks classic deletion,
can still update the file and allows removal after close.
`NoOwnerOnly` and `SymlinkPermissionDenied` cover token-dependent limits.
Each case also checks that a refused change leaves the original state intact.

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
  version. With `NoOpenReplace`, the scenario expects a refusal, verifies
  both files and retries after closing the reader.
  Requires `Exclusive`, `Mkdir`, `Rename` and `Remove`.
- `Database` journals a 4 KiB page, interrupts an update, restores the
  original page and length, then commits another update. Requires
  `Exclusive`, `Size`, `Resize` and `Remove`.
- `Rsync` scans two directories, stages changed files, preserves timestamps,
  skips matching data and prunes stale entries. It also preserves executable
  permissions if the profile enables `Chmod`.
  Requires `Exclusive`, `Rename`, `Remove` and `SetModTime`.
- `LogRotation` keeps a tailer and writer on a rotated log while a new
  writer reuses the active name. Requires `Append`, `Coherent` and `Rename`.

Run `just test -run 'Test(Memory|Local)Conformance/scenario'` to exercise
the scenarios enabled by each fixture. Memory and Linux run all four.
Windows runs Git, Database and Rsync. Log rotation requires `Coherent`,
which Windows currently declines.
The scenarios use synthetic data and check visible state after each
sequence. Storage durability scenarios are planned for
[milestone 10](docs/filesystem-abstraction-design.md#extension-batches-and-remaining-work).

## Development

| Command | Purpose |
| --- | --- |
| `just test` | Run the Go tests |
| `just test-min` | Run the tests with Go 1.22 |
| `just test-mounts` | Test Linux filesystems and procfs layouts using sudo |
| `just test-syscalls` | Inject missing Linux syscalls on amd64 and 386 |
| `just test-moves` | Run longer Linux directory races with a deadline |
| `just coverage` | Report ordinary test coverage by function |
| `just coverage-linux` | Merge ordinary, syscall and mount coverage |
| `just fuzz` | Fuzz each Go target for 5 seconds. Try `just fuzz 30s` |
| `just mutate memory_dir.go` | Run mutation tests for one file |
| `just check` | Run hooks, race tests, fuzzing, Gobra, and `govulncheck` |
| `just verify` | Check Gobra proofs and negative controls |
| `just govulncheck` | Scan Go packages using the Go vulnerability database |
| `just check-nix` | Run both Go versions and hooks in the Nix sandbox |
| `just lint` | Run the lint and configuration checks on tracked files |
| `just fmt` | Format Go, Nix, and Just files |
| `just typos` | Check spelling |
| `just commit` | Create a Conventional Commit with Commitizen |

The mount tests require Linux loop devices, OverlayFS, ramfs, tmpfs and the
ext4, XFS and Btrfs formatting tools. The Nix development shell supplies
the formatters and `strace`. The syscall tests need an amd64 Linux host
that can run 386 binaries, trace child processes and store a fractional
2040 timestamp. The control runs need working versions of the operations
under test. The combined recipe uses both sets of prerequisites. It prints
a fresh `coverage.linux.*` directory containing the test logs, profile
results and skips, merged `coverage.out` and per-function report.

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
