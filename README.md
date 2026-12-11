# gofs

The last file system abstraction for Go.

The root package provides rooted filesystem views, virtual paths, stream and
directory handles, creation policies, and portable filesystem errors.
`gofs.NewMemory()` creates an independent in-memory tree on each call.
It enumerates directory snapshots in raw byte order and exposes completed
writes immediately across handles.

## Development

| Command | Purpose |
| --- | --- |
| `just test` | Run the Go tests |
| `just test-min` | Run the tests with Go 1.22 |
| `just fuzz` | Fuzz each Go target for 5 seconds. Try `just fuzz 30s` |
| `just check` | Run hooks, race tests, fuzzing, Gobra, and `govulncheck` |
| `just verify` | Check value and memory proofs and their negative controls |
| `just govulncheck` | Scan Go packages using the Go vulnerability database |
| `just check-nix` | Run both Go versions and hooks in the Nix sandbox |
| `just lint` | Run the lint and configuration checks on tracked files |
| `just fmt` | Format Go, Nix, and Just files |
| `just typos` | Check spelling |
| `just commit` | Create a Conventional Commit with Commitizen |
