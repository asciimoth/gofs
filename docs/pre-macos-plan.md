# Work before the native macOS backend

<!-- markdownlint-configure-file { "MD013": { "tables": false } } -->

This temporary plan fits between milestones 6 and 7 of the
[implementation sequence](filesystem-abstraction-design.md#implementation-sequence).
Use the existing Linux backend to check the test infrastructure and the
directory-handle constructor before applying them to Darwin. Each step can
land separately. The checkboxes track implementation work.

## 1. Exercise missing Linux syscalls in CI

- [ ] Build the Go test binary once per architecture. Run selected public
  tests normally and in fresh processes with one syscall returning `ENOSYS`.
  For example, use `strace -f -e inject=statx:error=ENOSYS` for metadata.
  Record the affected call count. Fail a claimed profile if it saw no
  injection or skipped its assertions. Keep deterministic tests for error
  combinations and cleanup.
- [ ] Add a Linux CI job and a matching local recipe. Start with amd64 and
  repeat the constructor and timestamp cases on 386. Record the kernel,
  architecture, filesystem, Go version, selected cases and skips.

| Missing syscall | Check through the public API |
| --- | --- |
| `openat2` | For both `/` and an ordinary directory, require a nil view, `ErrNotSupported / EffectNone` and the native cause. No unscoped retry. |
| `statx` | Compare `Lstat` and `ReadDir` on the same file. Preserve kind and size. Expect the stored timestamp on amd64 and unknown modification time on the legacy 386 path. |
| `open_tree` | Force pinned reopening. Verify the original file and independent offsets after name reuse with the verified procfs directory on its original mount. |
| `fchmodat2` | Refuse the selected file's mode change with `ErrNotSupported / EffectNone`. Verify the old mode. |
| `faccessat2` | Refuse identical-path and replacement renames with `ErrNotSupported / EffectNone`. Check both entries and their contents. |
| `renameat2` | Refuse a distinct no-replace rename to a vacant slot with `ErrNotSupported / EffectNone`. Verify unchanged source and vacancy. |

For the timestamp test, have an unaffected parent set and verify a 2040
timestamp with fractional seconds before launching the child. The current
[`TestLocalPost2038ModTime`](../native_linux_test.go) uses `statx` to qualify
its own fixture and skips every case when that call is disabled. A separate
fixture check distinguishes loss of precision on disk from a fallback error.

## 2. Reuse stream cases and extend procfs fixtures

- [ ] Run one table of existing-file cases through automatic selection,
  kernel regular-file admission where supported, pinned reopening and
  checked nonblocking open by name. Use the existing function arguments in
  [stream selection](../local_stream_linux.go) to force and observe each
  path. Keep public conformance runs on automatic selection. Fail a forced
  case if a different path supplied the result.
- [ ] Check independent offsets, append, truncation, permission denial,
  symlinks, directories, FIFO deadlines and descriptor release. Check the
  selected object after name reuse. Pinned reopening retains the original.
  A checked open by name can select a replacement regular file. Verify
  that rejected objects receive no stream I/O or truncation.
- [ ] Extend the [mount fixtures](../scripts/test-mounts.sh) in a private
  namespace. Exercise ordinary and detached descriptor directories,
  read-only procfs and `subset=pid` where available. In a fresh process
  without a cached boot ID, check that unavailable global metadata leaves
  principals unknown while a usable fd directory still permits reopening.
  Check recovery after access returns and descriptor counts after repeated
  setup failures. Record which configurations actually ran.

## 3. Share a bounded filesystem race test

- [ ] Prepare two directories with distinct marker bytes. Coordinate a
  second actor moving or exchanging them with `Open`, `Sub` and nested
  creation. Repeat with a symlink at the reused name. Use barriers for
  known orderings and a bounded stress run for additional interleavings.
  Keep the actor and native operations in the platform fixture.
- [ ] List allowed outcomes per operation and ordering before starting.
  Pause the actor for inspection. Check handle contents, both directory
  trees, error code, effect and cleanup. A previously bound subview keeps
  its marker. A fresh lookup starts at the receiving root. Apply the
  [moved-parent rules](filesystem-abstraction-design.md#linux-confinement-cases)
  for mutations. Report iteration counts and outcome frequencies. Require
  the coordinated cases to execute, without depending on a rare schedule
  in stress runs.
- [ ] Run the short cases under `just test-race`. Give longer repetitions a
  separate invocation with a deadline and guaranteed actor shutdown. Reuse
  the assertions with a Darwin actor in milestone 7.

## 4. Bind a Linux view to a supplied directory

- [ ] Add [`OpenLocalFromFile`](filesystem-abstraction-design.md#binding-an-open-directory)
  with the Linux implementation and a portable unsupported result elsewhere.
  Share the bound-view implementation with `OpenLocal`. Document the
  ownership contract, add a public example and cover acquisition and cleanup
  in the Gobra contracts and tests.
- [ ] Check both close orders, rename and name reuse, independent directory
  positions, failed acquisition, descriptor exhaustion and the missing
  `openat2` profile from step 1. Verify the caller's file remains usable
  after a failed construction with a live input.

## 5. Collect results and start milestone 7

- [ ] Add a combined Linux coverage recipe using Go coverage data from
  ordinary tests, missing-syscall runs and mount fixtures. Keep the
  per-profile results and skips beside the merged report. Preserve the
  existing `just coverage` workflow and its lack of a numeric threshold.
- [ ] Run the relevant profiles, `just test-min`, `just check` and
  `just test-mounts`. Record observed support, assumptions and any missing
  evidence in [ARCHITECTURE.md](../ARCHITECTURE.md). Move outstanding
  qualification cases into milestone 13. Retire this checklist and its
  incoming links when milestone 7 starts.
