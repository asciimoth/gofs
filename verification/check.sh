#!/bin/sh
# Run from the repository root via just verify.
set -eu

scratch=$(mktemp -d)
trap 'rm -rf "$scratch"' EXIT

# Removing the lower bound lets the Name scanner read s[-1].
sed '/^func validName(/,/^}/s/i > 0; i--/i >= 0; i--/' grammar.go > "$scratch/grammar.go"
if cmp -s grammar.go "$scratch/grammar.go"; then
    echo "Could not weaken the Name scanner loop guard" >&2
    exit 1
fi
line=$(awk '/if s\[i-1\] == 0/ {print NR}' grammar.go)

mkdir "$scratch/math"
for width in 64 32; do
    set -- --backend SILICON --include "$scratch"
    max_int=9223372036854775807
    if [ "$width" = 32 ]; then
        set -- "$@" --int32
        max_int=2147483647
    fi
    # Gobra has no bundled specification for the standard math package.
    printf 'package math\nconst MaxInt = %s\n' "$max_int" > "$scratch/math/math.gobra"
    gobra "$@" --overflow -i security.go verification/security_types.gobra path_length.go
    gobra "$@" --nooverflow -i grammar.go path.go path_length.go verification/diagnostics.gobra \
        verification/components.gobra verification/client.gobra
    if gobra "$@" --nooverflow -i "$scratch/grammar.go" > "$scratch/log" 2>&1; then
        echo "Gobra accepted the out-of-bounds Name scanner ($width-bit)" >&2
        exit 1
    fi
    if ! awk -v location="grammar.go:$line:" '
        /Error at:/ {
            errors++
            if (index($0, location) && /Precondition of call might not hold/) expected++
        }
        END { exit !(errors == 1 && expected == 1) }
    ' "$scratch/log"; then
        cat "$scratch/log" >&2
        exit 1
    fi
    echo "Gobra rejected the unguarded Name byte access ($width-bit)"
done
