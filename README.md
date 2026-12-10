# gofs

The last file system abstraction for Go.

The root package provides virtual paths, metadata and creation
policies, and portable filesystem errors.

## Development

| Command | Purpose |
| --- | --- |
| `just test` | Run the Go tests |
| `just test-min` | Run the tests with Go 1.22 |
| `just fuzz` | Fuzz each Go target for 5 seconds. Try `just fuzz 30s` |
| `just check` | Run hooks, race tests, fuzzing, Gobra, and `govulncheck` |
| `just verify` | Check value proofs and reject bounds and overflow mutations |
| `just govulncheck` | Scan Go packages using the Go vulnerability database |
| `just check-nix` | Run both Go versions and hooks in the Nix sandbox |
| `just lint` | Run the lint and configuration checks on tracked files |
| `just fmt` | Format Go, Nix, and Just files |
| `just typos` | Check spelling |
| `just commit` | Create a Conventional Commit with Commitizen |
