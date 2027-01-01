# gofs

The last file system abstraction for Go.

Use the same [`gofs.FS`](core.go) interface for an in-memory tree,
read-only archives or local files on Linux, macOS and Windows. Each view has
its own root. Virtual paths preserve filename bytes, and lookups never
follow symlinks. Requires **Go 1.22 or newer**.

See [Architecture](ARCHITECTURE.md) for current support and verification,
and the [v1 design](docs/filesystem-abstraction-design.md) for contracts
and planned APIs.

## Quick start

Install with `go get github.com/asciimoth/gofs`. Choose a view from one
of the module's subpackages.

- `github.com/asciimoth/gofs/mem` provides `mem.NewMemory()` for an empty,
  independent tree. See the [write and read example](mem/example_test.go).
- [`github.com/asciimoth/gofs/fsarchive`](#read-only-archives) opens a
  tar, tar.gz or ZIP image from an `io.Reader`.
- `github.com/asciimoth/gofs/native` provides
  `native.OpenLocal(dir, native.LocalOptions{})`. With `/srv/data` on Linux
  or `C:\work` on Windows, the function below reads `message.txt` in that
  directory.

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

The caller closes `root`. Close each file, directory cursor and subview
separately and check every close error. Closing a parent leaves its handles
usable. Views support concurrent calls. Serialize operations on each file
or cursor, except for supported parallel [archive reads](#read-only-archives).

## Paths and metadata

Use `gofs.ParsePath` for input and `gofs.MustPath` for known valid paths.
Start at `/` (`gofs.Root()`) and use `path.Child(name)` to append a name.
Relative paths, repeated or trailing separators, `.`, `..` and NUL are invalid.

`Sub` binds a new view to a directory even if it later moves. For a subview
rooted at `/docs`, `InSubview` maps `/docs/todo` to `/todo` and
`InParentView` reverses the mapping. To [translate between views](example_test.go),
record their roots in a common tree and update them after moves.
`p.Translate(fromRoot, toRoot)` compares bytes without a lookup. Check the
error first, then `ok` to see whether the path lies in the destination.

Check the `Lstat` error before calling `IsRegular`, `IsDir` or `IsSymlink`.
Only copy permissions with `gofs.WithMode(info.Mode.Perm())` when
`info.ModeKnown` is true. Even with `SizeKnown`, generated files can report
zero bytes and still yield data. Read through EOF.

## Opening files

| `gofs.OpenOptions` | Result |
| --- | --- |
| `{}` | Read an existing file |
| `{Create: true}` | Read, creating the file if missing |
| `{Write: true}` | Write from byte zero, preserving any unwritten tail |
| `{Read: true, Write: true}` | Read and write with one shared cursor |
| `{Write: true, Create: true, Exclusive: true}` | Create a new file only |

On writable views, exclusive creation returns `ErrExist` and leaves an
occupied name untouched. Archives refuse creation before lookup.
The built-in backends open only regular files as streams. Each cursor starts
at byte zero. [`Append` and `Truncate`](open_options.go) require `Write`.
Together they empty the file once at open and place every write at the
current end. Set `Coherent` on each handle to see completed writes and
truncations from other participating handles.

`f.Size(ctx)` reports the exact length when supported. For example, a
streaming ZIP Deflate file returns `gofs.ErrNotSupported`.
`f.Truncate(ctx, size)` resizes a writable file, filling any growth with zeros.
Both preserve offsets and stay bound to the opened object across renames.

### Changing entries

- `Mkdir` and `Open` with `Create` need an existing parent. Set
  [`OpenOptions.Security`](security.go) with `Create` to request `OwnerOnly`
  or an explicit mode. Existing files keep their permissions and ownership.
- `Remove` deletes one entry and refuses nonempty directories. `Rename`
  requires a vacant destination for distinct paths unless you pass
  `gofs.RenameOptions{Replace: true}`. Both protect the view root.
- `CreateSymlink` and `Readlink` store and retrieve literal targets.
  `Chmod`, `Chown` and `SetModTime` act on the link itself. Unsupported
  operations return `gofs.ErrNotSupported`.

### Reading directories

Use `OpenDir` and [loop over `ReadDir(ctx, n)`](example_test.go) with
`n > 0` until `io.EOF`, even after a short batch. With `n <= 0`, call once
for all remaining entries and process any returned entries before handling
the error. Resume a canceled scan with a fresh context. Terminal errors
repeat until close.

## Errors and diagnostics

For a failed operation, use `code, effect := gofs.Classify(err)`.
`errors.Is` can also match a cancellation cause. An `ErrExist` code with
`EffectNone` confirms a collision. With `EffectUnknown`, inspect the state
before retrying. A failed open, write or close can leave a new file behind.
Keep the original error for classification and use
[`OpError` JSON](op_error_json.go) for logs.

## Backends

- **[Memory](ARCHITECTURE.md#memory-namespace-and-file-length)** uses one
  implicit owner. Directories default to `0700`, files to `0600` and links
  to `0777`. Writes are immediately visible. `OpenDir` snapshots the whole
  directory in raw byte order, regardless of batch size.
- **[Archives](#read-only-archives)** keep a private, read-only image.
  Each file has its own cursor. Subviews share the image and decoder limit.
- **[Linux](ARCHITECTURE.md#linux-core)** requires Linux 5.6+ with scoped
  `openat2`. Pass a canonical absolute path without symlinks or bind an
  [open directory](native/local_from_file_unix_test.go) with
  `native.OpenLocalFromFile`. You retain ownership of the original file.
  [Storage guarantees](ARCHITECTURE.md#linux-storage-assumptions) depend on
  the mount. If another process swaps in a device or FIFO, the
  [fallback open](ARCHITECTURE.md#opening-a-stream) can briefly open it
  and cause side effects.
- **[macOS](ARCHITECTURE.md#macos-core)** accepts a canonical absolute
  directory without symlinks. If a trusted path includes a symlink such as
  `/var`, you can open the directory yourself and pass the handle to
  `native.OpenLocalFromFile`. Use UTF-8 names. A move can carry the rest of
  a lookup outside the view. A racing substitution can briefly open a
  special file. See the [storage requirements](ARCHITECTURE.md#macos-storage-assumptions)
  for restrictions on `OwnerOnly`, append and rename.
- **[Windows](ARCHITECTURE.md#windows-core)** targets local NTFS. Pass a
  drive-qualified directory or use the read-only virtual root to list
  drives. Use UTF-8 names, slash separators and relative link targets.
  UNC roots, explicit modes, `Chmod`, `Chown` and `Coherent` are unsupported.
  Append requires native local NTFS. Older systems may require closing
  handles before removal or replacement.

**Native views trust the host filesystem.** Mounts and hard links can
expose files outside the tree. Prevent concurrent moves of selected
directories if changes must stay beneath the root. See the
[confinement limits](docs/filesystem-abstraction-design.md#scope-of-confinement).

### Converting host paths

Use [`native.FromHostPath`](native/example_test.go) for literal filenames
and `native.ToHostPath` for the reverse conversion. Relative input starts
at the working directory. Conversion cleans separators, `.` and `..`
without checking existence. Use the result with
`native.OpenLocal("", native.LocalOptions{})` or translate it into a subview.
The full view starts at `/` on Linux and macOS and above the drives on Windows,
where `C:\work` maps to `/diskC/work`.

Use `native.ExpandHostPath` only for trusted input. It expands a leading
`~` component and environment variables once before cleaning. The
[user directory helpers](native/host_dirs.go) locate folders without
creating them. On Linux they may read host configuration outside the view.

## Read-only archives

Pass a reader and an explicit format to [`fsarchive.Open`](fsarchive/archive.go).
It accepts plain tar, tar.gz with one gzip member, and single-disk ZIP
with Store or Deflate compression. A successful capture validates the
archive structure, every member name and all link records. Regular ZIP
files have separate integrity checks.

To read `message.txt` from a ZIP, add `github.com/asciimoth/gofs/fsarchive`
to the [quick start](#quick-start) imports and reuse `readMessage`.
The [runnable example](fsarchive/example_test.go) opens a ZIP from disk.

```go
func readZIPMessage(ctx context.Context, src io.Reader) ([]byte, error) {
    root, err := fsarchive.Open(ctx, src, fsarchive.ZIP, fsarchive.Limits{})
    if err != nil {
        return nil, err
    }
    data, err := readMessage(ctx, root)
    if err := errors.Join(err, root.Close()); err != nil {
        return nil, err
    }
    return data, nil
}
```

The caller owns `src` and can reuse or close it immediately after `Open`.
Successful capture reads through EOF. A ZIP must end at its declared
comment, without trailing padding. To detect an oversized image, `Open`
may read one byte past the input limit. Capture checks cancellation between
chunks, including during decompression. A blocked source read must return
before cancellation can take effect.

The image lives in private memory. Each zero field in [`Limits`](fsarchive/archive.go)
selects its default. `MaxInputBytes` defaults to 64 MiB and `MaxSpoolBytes`
to 256 MiB. For tar.gz, the spool holds the inflated tar and can coexist
with the compressed input during capture. For tar and ZIP, both limits
apply to the same bytes. Allow extra memory for the index, directory
snapshots, decoded ZIP link targets and decoders. Each ZIP link counts
toward `MaxTotalBytes` and has its own `MaxLinkBytes` limit. All views of
one image share `MaxDecoders`, which defaults to 64 simultaneous Deflate
readers.

| Format | Regular file integrity check | File capabilities |
| --- | --- | --- |
| `fsarchive.Tar` | Headers and framing only | Size, Seek, ReadAt |
| `fsarchive.TarGzip` | Gzip trailer, then tar framing | Size, Seek, ReadAt |
| `fsarchive.ZIP` with Store | CRC on first open | Size, Seek, ReadAt |
| `fsarchive.ZIP` with Deflate | CRC and lengths at EOF | Sequential reads |

Use type assertions to check for `io.Seeker` and `io.ReaderAt`. Parallel
`ReadAt` calls on one file leave its stream cursor unchanged. Each regular
file also implements `Identity(context.Context) (gofs.FileID, error)`.
Compare IDs only while both handles are open and their domains match.

For Deflate, `Info.SizeKnown` is false. **Read through EOF** to verify the
contents, even if you already received the expected number of bytes.
Closing early releases the decoder without checking the unread bytes.
If an open fails at the decoder limit, finish or close a Deflate reader
in the same image before retrying.

Archives reject mutations with `gofs.ErrPermission` before lookup, even when
the stored mode grants write access. The index fills in missing parent
directories. Duplicate names and non-directory parents reject the whole
image. Tar hard links share the original file's bytes and
[identity](ARCHITECTURE.md#archive-images). `Readlink` returns the stored
symbolic link text, even for dangling links and targets outside the view.

On failure, use `gofs.Classify` to distinguish `fsarchive.ErrFormat`,
`fsarchive.ErrLimit` and `gofs.ErrNotSupported`. Source errors retain their
cause and classify with a nil code and `gofs.EffectNone`. See the
[archive profile](ARCHITECTURE.md#archive-images) for accepted dialects.

## Testing a backend

Register each configuration with [`gofs.RunConformance`](conformance.go).
The zero profile expects a read-only view. Declare supported operations
and guarantees in `ConformanceProfile`.

```go
func TestImage(t *testing.T) {
    profile := gofs.ConformanceProfile{KnownSize: true, Coherent: true}
    gofs.RunConformance(t, profile, openTestImage)
}
```

Supply `openTestImage(t *testing.T) gofs.FS` with a fresh, disposable tree
built outside the API under test. Include only `/file` containing `abcde`,
`/dir/inner` containing `inside` (both without newlines) and an empty
`/empty` directory. With `Symlinks`, add `/link` pointing to `dir` and
`/dangling` pointing to `missing`. The runner closes views and handles.
Use the subtest's `t.Cleanup` for extra resources.

[Read-only wrappers](docs/filesystem-abstraction-design.md#wrapping-optional-operations)
must refuse mutations with `ErrPermission` on views, subviews and files.
Embedding an interface can silently forward new methods.

### Optional application scenarios

Set [`profile.Scenarios`](conformance_scenarios.go) to exercise application
workloads. Each requires `Writable` and the flags below.

| Scenario | Additional flags |
| --- | --- |
| `Git` | `Exclusive`, `Mkdir`, `Rename`, `Remove` |
| `Database` | `Exclusive`, `Size`, `Resize`, `Remove` |
| `Rsync` | `Exclusive`, `Rename`, `Remove`, `SetModTime` |
| `LogRotation` | `Append`, `Coherent`, `Rename` |

## Development

Run `just` to list all [recipes](justfile). Use `nix develop` for the
development tools.

| Command | Purpose |
| --- | --- |
| `just test` / `just test-min` | Test with the current Go version or Go 1.22 |
| `just test -run Conformance` | Run the built-in backend suites |
| `just fmt` / `just lint` / `just typos` | Format, lint and check spelling |
| `just test-moves` | Stress directory exchanges on Linux or macOS |
| `just coverage` | Report coverage by function |
| `just coverage-linux` | Include syscall and mount tests (requires sudo) |
| `just govulncheck` | Scan the host build and all native backends |
| `just verify` | Check 32-bit and 64-bit proofs with Z3 and Gobra |
| `just check` | Run hooks, race tests, fuzzing, proofs and `govulncheck` |
| `just check-nix` | Run checks with both Go versions in the Nix sandbox |

### Mutation testing

Preview with `just mutate mem/open_dir.go --dry-run`, then omit `--dry-run`
to run [gomu](https://github.com/sivchari/gomu). Review survivors in
`mutation-report.txt` before the next run overwrites it.
