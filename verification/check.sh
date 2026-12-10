#!/bin/sh
# Run from the repository root via just verify.
set -eu

scratch=$(mktemp -d)
trap 'rm -rf "$scratch"' EXIT

expect_failure() {
    location=$1
    diagnostic=$2
    shift 2
    if gobra "$@" > "$scratch/log" 2>&1; then
        echo "Gobra accepted the negative control at $location ($width-bit)" >&2
        exit 1
    fi
    if ! awk -v location="$location" -v diagnostic="$diagnostic" '
        /Error at:/ {
            errors++
            if (index($0, location) && index($0, diagnostic)) expected++
        }
        END { exit !(errors == 1 && expected == 1) }
    ' "$scratch/log"; then
        cat "$scratch/log" >&2
        exit 1
    fi
    echo "Gobra rejected the negative control at $location ($width-bit) $diagnostic"
}

# Removing the lower bound lets the Name scanner read s[-1].
sed '/^func validName(/,/^}/s/i > 0; i--/i >= 0; i--/' grammar.go > "$scratch/grammar.go"
if cmp -s grammar.go "$scratch/grammar.go"; then
    echo "Could not weaken the Name scanner loop guard" >&2
    exit 1
fi
bounds_line=$(awk '/if s\[i-1\] == 0/ {print NR}' grammar.go)

# Adding the lengths in the guard can overflow before the comparison.
sed 's/prefix >= maxPathLen-name/prefix + 1 + name > maxPathLen/' path_length.go > "$scratch/path_length.go"
if cmp -s path_length.go "$scratch/path_length.go"; then
    echo "Could not replace the path length guard" >&2
    exit 1
fi
overflow_line=$(awk '/prefix >= maxPathLen-name/ {print NR}' path_length.go)

mkdir "$scratch/math"
for width in 64 32; do
    set -- --backend SILICON --overflow --include "$scratch"
    max_int=9223372036854775807
    if [ "$width" = 32 ]; then
        set -- "$@" --int32
        max_int=2147483647
    fi
    # Gobra has no bundled specification for the standard math package.
    printf 'package math\nconst MaxInt = %s\n' "$max_int" > "$scratch/math/math.gobra"
    gobra "$@" -i security.go verification/security_types.gobra
    gobra "$@" -i grammar.go path.go path_length.go verification/diagnostics.gobra \
        verification/components.gobra verification/client.gobra
    expect_failure "grammar.go:$bounds_line:" "Precondition of call might not hold." \
        "$@" -i "$scratch/grammar.go" path_length.go
    expect_failure "path_length.go:$overflow_line:" "Expression may cause integer overflow." \
        "$@" -i "$scratch/path_length.go"
done
