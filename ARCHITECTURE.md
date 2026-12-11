# Architecture

## Implemented

The root package defines byte-preserving virtual names and paths, metadata,
open and creation policies, and portable errors. Its core API provides
rooted filesystem views with independently closable files, directory cursors,
and subviews. Core lookup never follows symbolic links.

`NewMemory` creates an independent in-memory filesystem. Handles on the same
file share its contents and maintain independent offsets. Directory cursors
enumerate snapshots in raw name byte order.

## Verification

Gobra checks contracts on the Go source for path handling, policy validation,
and selected memory operations, including handle ownership and I/O bounds.
`just verify` checks 32-bit and 64-bit arithmetic and confirms that deliberate
regressions fail verification. The proofs assume the behavior of synchronized
operations at their boundaries. Go tests, race tests, and fuzzing exercise
those operations and the public API.

## Where to start

- Core API and usage contracts in [core.go](core.go).
- Memory backend entry point in [memory_tree.go](memory_tree.go) and usage
  examples in [memory_test.go](memory_test.go).
- Gobra models, proof clients, and verification script in
  [verification/](verification/).
- Development commands in the [README](README.md#development).
- Proposed v1 contracts, conformance cases, and implementation roadmap in
  the [filesystem design](docs/filesystem-abstraction-design.md).
