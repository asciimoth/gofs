# What gofs can borrow from filepath-securejoin and libpathrs

Reviewed gofs `d9829cd` against
[filepath-securejoin `9e667ca`](https://github.com/cyphar/filepath-securejoin/tree/9e667cafd6b022fac5ae8711ace2204eeec95207)
and [libpathrs `1d5d9b0`](https://github.com/cyphar/libpathrs/tree/1d5d9b0da32a053dc071ccaa5ca0c73d926b3913).
These are the revisions in the [design's prior art](filesystem-abstraction-design.md#prior-art).
I reviewed the upstream source and ran the deleted-directory experiment
and the ordinary gofs suite locally, including a run with the race detector.
The upstream suites and privileged mount profiles were outside this review.

**Start with the lifetime test below.** It exercises the current core.
Before implementing link following, decide which native link restrictions
the helper will honor. Both changes can proceed without adding a dependency.

## A deleted directory is different from a moved directory

[filepath-securejoin checks for deleted inodes](https://github.com/cyphar/filepath-securejoin/blob/9e667cafd6b022fac5ae8711ace2204eeec95207/pathrs-lite/internal/fd/fd_linux.go#L60-L78)
and [tests deletion at several depths](https://github.com/cyphar/filepath-securejoin/blob/9e667cafd6b022fac5ae8711ace2204eeec95207/pathrs-lite/mkdir_linux_test.go#L443-L505).
The [gofs constructor tests](../native/local_from_file_linux_test.go) already
exercise moves and name reuse. Deleting an empty directory while retaining
its subview exposes a second lifetime case.

I ran this sequence through the public API with Go 1.27.5 on Linux 7.3.7
amd64, using memory, Btrfs and tmpfs.

1. Create `/a` and keep `child = Sub("/a")`. Remove the empty `/a` through
   the parent, recreate it and add `/a/marker`.
2. In the child, inspect `/` and `/marker`, open and drain a new cursor on
   `/`, then try `Mkdir("/new")`. Inspect both trees.
3. On Linux, repeat with an ordinary directory file opened before removal
   and passed to `native.OpenLocalFromFile` **after** removal and name reuse.

| Old view | Memory | Linux on both filesystems |
| --- | --- | --- |
| `Lstat("/")` and `OpenDir("/")` | Success | Success, including late binding |
| `Lstat("/marker")` | `ErrNotExist` | `ErrNotExist` |
| `ReadDir(ctx, -1)` | Empty success | `ENOENT`, nil code, `EffectNone` |
| `Mkdir("/new")` | Success in old view only | `ErrNotExist`, `EffectNone` |

The replacement never acquired `new`. Make that isolation the common
assertion. Record whether each backend blocks deletion, retains a writable
detached tree or refuses writes. A listing error must reach the caller even
when its cause matches absence. In particular, `RemoveAll` must not turn it
into successful removal. Also test a cursor acquired **before** deletion and
check repeated reads after any terminal error.

Keep the existing [pinned regular file behavior](../native/local_reopen_linux_test.go).
An unlinked regular file can still serve a live handle. A blanket rejection
of zero link counts would lose that behavior.

## Features worth considering

### Removal constrained by entry kind

[libpathrs exposes separate file and directory removals](https://github.com/cyphar/libpathrs/blob/1d5d9b0da32a053dc071ccaa5ca0c73d926b3913/src/root.rs#L449-L486).
A cleanup routine might intend to remove an empty temporary directory and
want to preserve a file that has since taken its name. The current
[Linux `Remove`](../native/local_mutation_linux.go) accepts either kind.

Consider optional `RemoveDir` and `Unlink` operations if callers need this
distinction. The first accepts only an empty directory. The second accepts
any non-directory, including a literal symlink. Enforce the distinction at
the mutation itself, for example with the corresponding
[Linux `unlinkat` form](https://man7.org/linux/man-pages/man2/unlink.2.html)
or under the memory namespace lock. A separate `Lstat` followed by generic
`Remove` cannot guarantee it. This guards the kind only. A replacement of
the same kind can still be removed.

Test both directions of a kind change immediately before submission, plus
a symlink to a directory and a nonempty directory. On mismatch check
`EffectNone`, preservation of the replacement and zero attempts with the
other removal form. Keep these operations outside the required `FS` interface.

### Reopen the selected file with an independent cursor

[pathrs-lite's two-step open](https://github.com/cyphar/filepath-securejoin/blob/9e667cafd6b022fac5ae8711ace2204eeec95207/pathrs-lite/open.go#L20-L45)
and [libpathrs handle reopening](https://github.com/cyphar/libpathrs/blob/1d5d9b0da32a053dc071ccaa5ca0c73d926b3913/src/handle.rs#L195-L215)
separate object
selection from stream acquisition. The [Linux backend](../native/local_reopen_linux.go)
already uses this internally. If a consumer needs independent sequential
readers of one file, consider an optional read-only reopen on an
existing readable regular file. Keep any wrapper restrictions and require
fresh offsets, independent close and the same selected object after name
reuse. Refuse if those properties cannot be supplied. The object can still change
through another writer. Defer it if planned `ReadAt` support
meets the use case.

## Decisions and tests for planned features

### Explicit link following on Linux

The [proposed helper](filesystem-abstraction-design.md#resolution-order)
reads link text and issues new literal lookups. Linux applies restrictions
to following a link that can differ from permission to read its text.
The [libpathrs userspace resolver](https://github.com/cyphar/libpathrs/blob/1d5d9b0da32a053dc071ccaa5ca0c73d926b3913/src/resolvers/opath/imp.rs#L148-L218)
explicitly checks both
[`fs.protected_symlinks`](https://docs.kernel.org/admin-guide/sysctl/fs.html#protected-symlinks)
and [`MS_NOSYMFOLLOW`](https://man7.org/linux/man-pages/man2/mount.2.html).
Its [tests](https://github.com/cyphar/libpathrs/blob/1d5d9b0da32a053dc071ccaa5ca0c73d926b3913/src/tests/test_resolve.rs#L478-L533)
vary ownership and mount
policy separately.

Keep core lookup literal and default traversal disabled. Before shipping
`FollowSymlinks`, specify whether it promises native enforcement. For a
native guarantee, require backend support to authorize the selected link
and read that same link. Refuse unsupported guarantees. A portable helper
cannot infer them from separate metadata and text reads. Document any
purely virtual expansion explicitly.

Test literal `Readlink`, default refusal and explicit following separately.
Include a sticky world-writable directory with the link owned by the
caller, by the directory owner and by a third user. Vary group ownership
alone as a control. Include a mount that disallows following and a nested
mount with its own policy. Record the active settings. Check zero writes
through refused links.

### Recursive helpers

- **Nested expansions.** [Go's stack tests](https://github.com/cyphar/filepath-securejoin/blob/9e667cafd6b022fac5ae8711ace2204eeec95207/pathrs-lite/internal/gopathrs/lookup_linux_test.go#L777-L920)
  and [Rust's partial results](https://github.com/cyphar/libpathrs/blob/1d5d9b0da32a053dc071ccaa5ca0c73d926b3913/src/tests/test_resolve_partial.rs#L183-L219)
  suggest checking intermediate state as well as final paths. With following
  enabled, let `/a` point to `b/outer`, `/b` to `c`, and `/c` to `d/inner`.
  Resolving `/a/end` must consume `/d/inner/outer/end` in that order.
  With `/d` present and `inner` absent, record the failure at `inner` and the
  pending `outer/end`. With `inner` a file, require `ErrNotDir`.
  On a complete tree, two hops must give `ErrSymlinkLoop` and three must
  succeed. Add an absolute target in a subview and verify the suffix
  survives the reset.
- **Directory creation.** Both [Go](https://github.com/cyphar/filepath-securejoin/blob/9e667cafd6b022fac5ae8711ace2204eeec95207/pathrs-lite/internal/gopathrs/mkdir_linux.go#L125-L153)
  and [Rust](https://github.com/cyphar/libpathrs/blob/1d5d9b0da32a053dc071ccaa5ca0c73d926b3913/src/root.rs#L1124-L1170)
  reject a remaining `..` after a missing component. Preserve
  [ordered creation in gofs](filesystem-abstraction-design.md#4-helper-resolution).
  On a fresh tree `MkdirAll("/a/../b")` creates both directories.
  Also exercise a parent where the caller can search and create but cannot
  list. Verify `MkdirAllSub` can bind without requiring enumeration. Use the
  [Go race cases](https://github.com/cyphar/filepath-securejoin/blob/9e667cafd6b022fac5ae8711ace2204eeec95207/pathrs-lite/mkdir_linux_test.go#L443-L535)
  to vary removal of the top directory, deepest existing prefix and
  newly made child. Check reported effects against confirmed creations.
- **Competing removers.** Start two `RemoveAll` calls together on the same
  [deep, branching tree](https://github.com/cyphar/libpathrs/blob/1d5d9b0da32a053dc071ccaa5ca0c73d926b3913/src/tests/common/root.rs#L257-L275),
  then on overlapping subtrees. Include a link to a marker outside the
  deleted tree.
  Rebuild the fixture for each round so later calls still encounter entries.
  [libpathrs runs concurrent removers](https://github.com/cyphar/libpathrs/blob/1d5d9b0da32a053dc071ccaa5ca0c73d926b3913/src/tests/test_root_ops.rs#L1596-L1633)
  and [rescans to account for changing directory entries](https://github.com/cyphar/libpathrs/blob/1d5d9b0da32a053dc071ccaa5ca0c73d926b3913/src/utils/dir.rs#L89-L173).
  Keep the [gofs collect-and-close rule](filesystem-abstraction-design.md#recursive-removal).
  Count live cursors, bound completion, check marker survival and distinguish
  a vanished child from a failed listing. Insert a new entry just before final
  removal and expect `ErrNotEmpty` with the whole call's effect.

### Atomic exchange

The [existing Linux race actor](../native/local_race_linux_test.go) already swaps
a directory and a symlink. Use that pair as a public
[`Exchange` case](filesystem-abstraction-design.md#proposed-namespace-extensions)
alongside the [libpathrs mixed-kind cases](https://github.com/cyphar/libpathrs/blob/1d5d9b0da32a053dc071ccaa5ca0c73d926b3913/src/tests/test_root_ops.rs#L831-L849).
Use a populated directory and a dangling link in different parents.
Verify the literal link text, child contents and a retained subview.
Try both operand orders, then an ancestor and its descendant. Define the
refusal for a cycle before implementation and verify both slots survive.
[Linux permits different kinds in an exchange](https://man7.org/linux/man-pages/man2/rename.2.html).

## Test infrastructure

1. **Check the access mode across every stream route.**
   [filepath-securejoin](https://github.com/cyphar/filepath-securejoin/blob/9e667cafd6b022fac5ae8711ace2204eeec95207/pathrs-lite/open_linux_test.go#L98-L105)
   and [libpathrs](https://github.com/cyphar/libpathrs/blob/1d5d9b0da32a053dc071ccaa5ca0c73d926b3913/src/tests/common/handle.rs#L133-L181)
   inspect status flags
   separately from descriptor flags. Extend the existing
   [four-route table](../native/local_stream_cases_linux_test.go) with successful
   read/write and read/write append cases. Assert `O_ACCMODE` alongside
   append, blocking state and close-on-exec. Reuse the expectations from
   the [pinned reopen tests](../native/local_reopen_linux_test.go). A successful
   write alone cannot distinguish write-only from read/write access.
2. **Reuse a small fixture across entry points.**
   [libpathrs repeats each operation across root forms and resolvers](https://github.com/cyphar/libpathrs/blob/1d5d9b0da32a053dc071ccaa5ca0c73d926b3913/src/tests/test_root_ops.rs#L47-L114).
   Run the same helper rows through direct, restricted and rebased views.
   Build fixtures independently of the operation being tested. Use typed Go
   data for names and link bytes so whitespace and invalid UTF-8 survive.
   Keep setup and backend-specific expectations separate from shared
   assertions, as in the [existing move tests](../native/local_race_test.go).
3. **Keep every CI test accounted for.**
   The [libpathrs matrix](https://github.com/cyphar/libpathrs/blob/1d5d9b0da32a053dc071ccaa5ca0c73d926b3913/.github/workflows/rust.yml#L493-L518)
   varies credentials and syscall availability. Its [partition script](https://github.com/cyphar/libpathrs/blob/1d5d9b0da32a053dc071ccaa5ca0c73d926b3913/hack/ci-compute-test-partition.jq)
   computes a catch-all from the named groups. Keep the full ordinary gofs
   job. If it is split, compare `go test -list` under each build configuration
   with the union of the groups, and run leftovers. For privileged fixtures,
   require a matching unprivileged control where denial matters. Preserve the
   [trace checks](../scripts/test-syscalls.sh) and per-profile skips even
   when merging coverage.

## Boundaries to retain

The [legacy `IsNotExist` helper](https://github.com/cyphar/filepath-securejoin/blob/9e667cafd6b022fac5ae8711ace2204eeec95207/join.go#L20-L28)
groups a non-directory with absence. Keep `ErrNotDir`, confirmed absence
and an internal lookup failure distinct. Use the [upstream path cases](https://github.com/cyphar/libpathrs/blob/1d5d9b0da32a053dc071ccaa5ca0c73d926b3913/src/tests/test_resolve_partial.rs#L183-L202)
as inputs with gofs expectations. An above-root step gives `ErrEscape` and
duplicate separators are invalid. A resolved string describes a path at
one point in time. Use `Sub` when the caller needs a stable directory binding.
