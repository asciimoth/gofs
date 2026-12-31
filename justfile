default:
    @just --list

# Run all package tests. Extra arguments go to go test.
[positional-arguments]
test *args:
    go test "$@" ./...

# Run the tests with the minimum supported Go version.
test-min:
    nix develop path:.#go122 --command just test

# Run control and ENOSYS processes on Linux amd64 and 386.
[linux]
test-syscalls:
    sh scripts/test-syscalls.sh

# Exercise OpenLocal on fresh Linux mounts in a private mount namespace.
[linux]
test-mounts:
    sh scripts/test-mounts.sh

test-race:
    go test -race -count=1 ./...

# Exercise longer directory exchanges with a hard process deadline.
[linux]
[macos]
test-moves:
    GOFS_LONG_MOVES=1 go test -race -count=1 -timeout=2m -v -run '^Test(LocalMoves|Darwin(MidWalkMove|RenameMovedParents|RemoveReselectsLink))$' ./native

# Fuzz every target for 5 seconds by default.
fuzz $fuzz_time="5s":
    #!/bin/sh -eu
    packages=$(go list ./...)
    for package in $packages; do
        listed=$(go test -list '^Fuzz' "$package")
        targets=$(printf '%s\n' "$listed" | sed -n '/^Fuzz/p')
        for target in $targets; do
            go test -run '^$' -fuzz "^${target}$" -fuzztime "$fuzz_time" "$package"
        done
    done

coverage:
    go test -coverpkg=./... -coverprofile=coverage.out ./...
    go tool cover -func=coverage.out

# Merge ordinary, syscall and private mount profiles. Requires sudo for mounts.
[linux]
coverage-linux:
    sh scripts/coverage-linux.sh

# Test mutations in a Go file or directory. Pass --dry-run to preview.
[positional-arguments]
mutate path *args:
    go test -count=1 ./...
    gomu run --incremental=false --output=text --timeout=15 "$@" -- -count=1 -failfast -timeout=20s

# Scan the host build and each native backend for known Go vulnerabilities.
govulncheck:
    #!/bin/sh -eu
    host=$(go env GOOS)
    echo "Scanning $host/$(go env GOARCH)"
    govulncheck ./...
    for target in linux darwin windows; do
        if [ "$target" != "$host" ]; then
            echo "Scanning $target/amd64"
            CGO_ENABLED=0 GOOS="$target" GOARCH=amd64 govulncheck ./...
        fi
    done

# Verify value, memory, Linux, macOS and Windows contracts and reject the negative controls.
verify:
    sh verification/check.sh

check: hooks test-race fuzz verify govulncheck

check-nix:
    nix flake check path:.

lint:
    #!/bin/sh -eu
    for hook in go-vet deadnix statix markdownlint check-toml check-json check-yaml yamllint shellcheck actionlint; do
        pre-commit run "$hook" --all-files
    done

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
