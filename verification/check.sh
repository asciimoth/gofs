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
        printf 'FAIL [%s-bit] Gobra accepted the deliberately broken variant at %s\n' \
            "$width" "${location%:}" >&2
        cat "$scratch/log" >&2
        exit 1
    fi
    if ! awk -v location="$location" -v diagnostic="$diagnostic" '
        /Error at:/ {
            errors++
            if (index($0, location) && index($0, diagnostic)) expected++
        }
        END { exit !(errors == 1 && expected == 1) }
    ' "$scratch/log"; then
        printf 'FAIL [%s-bit] Negative control at %s produced unexpected diagnostics\n' \
            "$width" "${location%:}" >&2
        printf 'Expected one error at that location containing "%s"\n' "$diagnostic" >&2
        cat "$scratch/log" >&2
        exit 1
    fi
    negative_controls_passed=$((negative_controls_passed + 1))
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

# Adding the write size before checking the limit can overflow the offset.
sed 's/size > maxMemoryLen-start/start + size > maxMemoryLen/' memory_range.go > "$scratch/memory_range.go"
write_end_line=$(awk '/if size > maxMemoryLen-start/ {print NR}' memory_range.go)

# Corrupting the payload with the correct count must still fail the read proof.
mkdir "$scratch/payload"
sed '/n = copy(p, remaining)/a\
    if n > 0 { p[0] = 0 }
' memory_range.go > "$scratch/payload/memory_range.go"
read_payload_line=$(awk '/assert forall i int :: 0 <= i .*p\[i\] == data\[off\+i\]/ {print NR}' \
    "$scratch/payload/memory_range.go")

# Confusing read access with write access must fail at the synchronized write.
sed 's/if !f.writable {/if !f.readable {/' memory_stream.go > "$scratch/memory_stream.go"
write_line=$(awk '/n, err = f.writeAt/ {print NR}' memory_stream.go)

# The client needs the public read-count bound to form the payload slice.
sed 's/ensures 0 <= n \&\& n <= len(p)$/ensures 0 <= n/' core.go > "$scratch/core.go"
payload_line=$(awk '/assert n <= len\(p\)/ {print NR}' verification/memory.gobra)

# Returning after a read error must still discharge the close obligation.
sed 's/_ = f.Close(true, false)/if readErr != nil { return }; _ = f.Close(true, false)/' \
    verification/memory.gobra > "$scratch/memory.gobra"
close_line=$(awk '/^ensures f.fileState\(false, false\)/ {print NR}' verification/memory.gobra)
close_call_line=$(awk '/_ = f.Close\(true, false\)/ {print NR}' verification/memory.gobra)

# Directory acquisition must hand off a cursor on success.
mkdir "$scratch/handoff"
sed '/^func (v \*memoryFS) OpenDir(/,/^}/s/return d, nil/return nil, nil/' \
    memory_dir.go > "$scratch/handoff/memory_dir.go"
handoff_bound_line=$(awk '/^\/\/ @ ensures err == nil ==> d != nil/ {print NR}' memory_dir.go)
handoff_line=$(awk '/return d, nil/ {print NR}' memory_dir.go)

# A two-index slice allows the caller to overwrite entries in the next batch.
sed 's/d.entries\[:n:n\]/d.entries[:n]/' memory_dir.go > "$scratch/memory_dir.go"
batch_bound_line=$(awk '/^\/\/ @ ensures cap\(entries\) == len\(entries\)/ {print NR}' memory_dir.go)
batch_line=$(awk '/batch := d.entries/ {print NR}' memory_dir.go)

# A batch can preserve every name while corrupting snapshot metadata.
mkdir "$scratch/entry"
sed '/batch := d.entries/a\
    // @ unfold ownedEntry(\&batch[0])\
    batch[0].Info.ModeKnown = false\
    // @ fold ownedEntry(\&batch[0])
' memory_dir.go > "$scratch/entry/memory_dir.go"
entry_bound_line=$(awk '/^\/\/ @ ensures unfolding entryBuffer\(entries\)/ {print NR}' memory_dir.go)
entry_line=$(awk '/batch\[0\]\.Info\.ModeKnown = false/ {print NR}' "$scratch/entry/memory_dir.go")

verify_memory_and_values() {
    set -- "$@" --include verification/stubs -i memory_tree.go \
        open_options.go metadata.go security.go verification/security_types.gobra \
        grammar.go path.go path_length.go verification/diagnostics.gobra \
        verification/components.gobra verification/client.gobra
    printf 'Checking source proofs (%s-bit)\n' "$width"
    gobra "$@" core.go memory_dir.go memory_range.go memory_stream.go verification/memory.gobra || {
        status=$?
        printf 'FAIL [%s-bit] Source proof verification failed\n' "$width" >&2
        exit "$status"
    }
    printf 'PASS [%s-bit] Source proofs verified\n' "$width"
    printf 'Checking deliberately broken variants (%s-bit)\n' "$width"
    expect_failure "memory_dir.go:$handoff_bound_line:" "Postcondition might not hold" \
        "$@" core.go memory_range.go memory_stream.go verification/memory.gobra "$scratch/handoff/memory_dir.go@$handoff_line"
    expect_failure "memory_dir.go:$batch_bound_line:" "Postcondition might not hold" \
        "$@" core.go memory_range.go memory_stream.go verification/memory.gobra "$scratch/memory_dir.go@$batch_line"
    expect_failure "memory_dir.go:$entry_bound_line:" "Postcondition might not hold" \
        "$@" core.go memory_range.go memory_stream.go verification/memory.gobra "$scratch/entry/memory_dir.go@$entry_line"
    set -- "$@" memory_dir.go
    expect_failure "memory_range.go:$write_end_line:" "Expression may cause integer overflow." \
        "$@" core.go memory_stream.go verification/memory.gobra "$scratch/memory_range.go@$write_end_line"
    expect_failure "memory_range.go:$read_payload_line:" "Assert might fail" \
        "$@" core.go memory_stream.go verification/memory.gobra "$scratch/payload/memory_range.go@$read_payload_line"
    set -- "$@" memory_range.go
    expect_failure "memory_stream.go:$write_line:" "Precondition of call f.writeAt" \
        "$@" core.go verification/memory.gobra "$scratch/memory_stream.go@$write_line"
    expect_failure "memory.gobra:$payload_line:" "Assert might fail" \
        "$@" "$scratch/core.go" memory_stream.go "verification/memory.gobra@$payload_line"
    expect_failure "memory.gobra:$close_line:" "Postcondition might not hold" \
        "$@" core.go memory_stream.go "$scratch/memory.gobra@$close_call_line"
}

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
    negative_controls_passed=0
    verify_memory_and_values "$@"
    expect_failure "grammar.go:$bounds_line:" "Precondition of call might not hold." \
        "$@" -i "$scratch/grammar.go" path_length.go
    expect_failure "path_length.go:$overflow_line:" "Expression may cause integer overflow." \
        "$@" -i "$scratch/path_length.go"
    printf 'PASS [%s-bit] All %s negative controls rejected as expected\n' \
        "$width" "$negative_controls_passed"
done
