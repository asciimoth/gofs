default:
    @just --list

# Run all package tests. Extra arguments go to go test.
[positional-arguments]
test *args:
    go test "$@" ./...

# Run the tests with the minimum supported Go version.
test-min:
    nix develop path:.#go122 --command just test

test-race:
    go test -race -count=1 ./...

coverage:
    go test -coverprofile=coverage.out ./...
    go tool cover -func=coverage.out

# Scan all packages for known Go vulnerabilities.
govulncheck:
    govulncheck ./...

# Verify the contract on the Go stub.
verify:
    gobra -i gofs.go

check: hooks test-race verify govulncheck

check-nix:
    nix flake check path:.

lint:
    go vet ./...
    deadnix --fail flake.nix
    statix check .
    markdownlint README.md

typos:
    typos

fmt-check:
    @files="$(gofmt -l .)"; if [ -n "$files" ]; then printf '%s\n' "$files"; exit 1; fi
    nixfmt --check flake.nix
    just --fmt --check

fmt:
    go fmt ./...
    nixfmt flake.nix
    just --fmt

hooks:
    pre-commit run --all-files

commit:
    cz commit
