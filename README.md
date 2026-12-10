# gofs

The last file system abstraction for Go.

## Development

| Command | Purpose |
| --- | --- |
| `just test` | Run the Go tests |
| `just test-min` | Run the tests with Go 1.22 |
| `just fuzz` | Fuzz each Go target for 5 seconds. Try `just fuzz 30s` |
| `just check` | Run hooks, race tests, fuzzing, Gobra, and `govulncheck` |
| `just verify` | Prove that `gofs.Name()` returns `"gofs"` with Gobra |
| `just govulncheck` | Scan Go packages using the Go vulnerability database |
| `just check-nix` | Run both Go versions and hooks in the Nix sandbox |
| `just fmt` | Format Go, Nix, and Just files |
| `just typos` | Check spelling |
| `just commit` | Create a Conventional Commit with Commitizen |
