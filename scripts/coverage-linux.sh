#!/bin/sh
set -eu

# covdata splits its input on commas, which can occur in the checkout
# path. Only the test processes need absolute paths across chdir.
out=$(mktemp -d coverage.linux.XXXXXX)
echo "Linux coverage results in $PWD/$out"
export GOFS_COVER_DIR="$PWD/$out/profiles"
mkdir "$GOFS_COVER_DIR" "$GOFS_COVER_DIR/ordinary-tests" "$out/merged"
run() {
    name=$1
    shift
    echo "Running $name"
    if ! "$@" > "$out/$name.log" 2>&1; then
        tail -100 "$out/$name.log" >&2
        exit 1
    fi
}

# Use identical counter modes. Keep each run's counters, diagnostics and
# capability skips available independently of the union.
run ordinary go test -count=1 -cover -coverpkg=./... -covermode=atomic -v ./... -args -test.gocoverdir="$GOFS_COVER_DIR/ordinary-tests"
run syscalls sh scripts/test-syscalls.sh
run mounts sh scripts/test-mounts.sh
grep -hE 'SKIP|injections=|^mount profile=|^kernel=|^arch=.*case=' "$out"/*.log > "$out/profiles.txt"
inputs=
for dir in "$out"/profiles/*; do
    set -- "$dir"/covcounters.*
    if [ ! -f "$1" ]; then
        if grep -q "^SKIP $(basename "$dir") " "$out/mounts.log"; then
            continue
        fi
        echo "Missing coverage counters in $dir" >&2
        exit 1
    fi
    # covdata can exit successfully with only a warning if the counters
    # have no matching metadata. Require a report for every active run.
    summary=$(go tool covdata percent -i="$dir")
    if [ -z "$summary" ]; then
        echo "No coverage report for $dir" >&2
        exit 1
    fi
    inputs="${inputs:+$inputs,}$dir"
    printf '%s\n' "${dir##*/}" "$summary" >> "$out/profiles.txt"
done
go tool covdata merge -i="$inputs" -o="$out/merged"
go tool covdata textfmt -i="$out/merged" -o="$out/coverage.out"
go tool cover -func="$out/coverage.out" > "$out/functions.txt"
cat "$out/profiles.txt"
tail -1 "$out/functions.txt"
