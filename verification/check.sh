#!/bin/sh
# Run from the repository root via just verify.
set -eu

scratch=$(mktemp -d)
trap 'rm -rf "$scratch"' EXIT

# Z3 exits successfully for sat and unknown too. Require a proof for each
# of the two integer widths and the tar padding calculation.
z3 verification/archive.smt2 > "$scratch/archive-results"
printf 'unsat\nunsat\nunsat\n' > "$scratch/archive-expected"
if ! diff -u "$scratch/archive-expected" "$scratch/archive-results"; then
    echo 'FAIL Archive extent and padding proofs' >&2
    exit 1
fi
echo 'PASS Archive extent and padding proofs'

# These proofs share ghost predicates across the public API and backend
# implementations. Stage their Go sources in one Gobra package. Keep line
# numbers and specialize the error walk to its only boundary type.
mkdir "$scratch/source"
for source in ./*.go fsarchive/archive.go fsarchive/archive_bounds.go mem/*.go native/*.go internal/backend/*.go internal/fssupport/*.go; do
    case "$source" in *_test.go|*/doc.go) continue ;; esac
    target="$scratch/source/${source##*/}"
    if [ -e "$target" ]; then
        printf 'Duplicate proof source basename: %s\n' "$source" >&2
        exit 1
    fi
    sed -E '
        /^package /s/.*/package gofs/
        /^(import )?[[:space:]]*"github\.com\/asciimoth\/gofs[^"]*"[[:space:]]*$/s/.*//
        s/\b(gofs|backend|fssupport)\.//g
        s/<nil *OpError>/<nil *gofs.OpError>/
        s/SingleCause\[(Boundary error|\*OpError)\]/SingleCause/g
        s/\.\(Boundary\)/.(*OpError)/g
    ' "$source" > "$target"
done
verification_dir="$PWD/verification"
ln -s "$verification_dir" "$scratch/source/verification"
cd "$scratch/source"

# Gobra selects members by source line. Fail before starting the verifier
# if an edit removed a marker or made it ambiguous.
line_of() {
    awk -v marker="$2" -v exact="${3:-}" '
        exact ? $0 == marker : index($0, marker) { line = NR; count++ }
        END {
            if (count != 1) {
                printf "Expected one occurrence of %s in %s, found %d\n", marker, FILENAME, count > "/dev/stderr"
                exit 1
            }
            print line
        }
    ' "$1"
}

# Select all functions and methods in a Go file for a platform-specific
# run without repeating proofs of the shared dependencies.
go_bodies() {
    awk '/^func / { lines = lines sep NR; sep = "," }
         END { if (!lines) exit 1; print FILENAME "@" lines }' "$1"
}

# Require a completed verification even if a wrapper returns success
# without running Gobra or writes only a partial log.
check_proofs() {
    if gobra "$@" > "$scratch/log" 2>&1; then
        cat "$scratch/log"
    else
        status=$?
        cat "$scratch/log" >&2
        printf 'FAIL [%s-bit] Gobra exited with status %s\n' "$width" "$status" >&2
        exit "$status"
    fi
    if ! awk '
        /Error at:/ { bad = 1 }
        /Gobra found [0-9]+ errors?\./ {
            if (!index($0, "Gobra found 0 errors.")) bad = 1
            summaries++
        }
        END { exit (bad || summaries != 1) }
    ' "$scratch/log"; then
        printf 'FAIL [%s-bit] Expected one successful Gobra summary\n' "$width" >&2
        exit 1
    fi
}

# Check independent mutations in one Gobra run. Each selected function
# must fail exactly once, at its expected source line, for the stated reason.
check_variants() {
    cat > "$scratch/expected"
    if gobra "$@" > "$scratch/log" 2>&1; then
        printf 'FAIL [%s-bit] Gobra accepted deliberately broken variants\n' "$width" >&2
        cat "$scratch/expected" "$scratch/log" >&2
        exit 1
    else
        status=$?
    fi
    if [ "$status" -ne 1 ]; then
        printf 'FAIL [%s-bit] Gobra exited with status %s\n' "$width" "$status" >&2
        cat "$scratch/log" >&2
        exit "$status"
    fi
    if ! awk -F: '
        FILENAME == ARGV[1] {
            location = $1 ":" $2
            if (NF != 3 || $2 !~ /^[0-9]+$/ || $3 == "" || location in expected) bad = 1
            expected[location] = $3
            total++
            next
        }
        /Error at:/ {
            # Gobra prints <path/to/file:line:column> before the diagnostic.
            file = $2
            sub(/^.*[<\/]/, "", file)
            location = file ":" $3
            reason = $4
            sub(/^[0-9]+> /, "", reason)
            if (!(location in expected) || index(reason, expected[location]) != 1) {
                bad = 1
                next
            }
            delete expected[location]
            matched++
        }
        # A partial log from an interrupted verifier is not a passing run.
        /Gobra found [0-9]+ errors?\./ {
            if (!index($0, "Gobra found " total (total == 1 ? " error." : " errors."))) bad = 1
            summaries++
        }
        END { exit (bad || !total || matched != total || summaries != 1) }
    ' "$scratch/expected" "$scratch/log"; then
        printf 'FAIL [%s-bit] Expected exactly these diagnostics\n' "$width" >&2
        cat "$scratch/expected" "$scratch/log" >&2
        exit 1
    fi
    count=$(wc -l < "$scratch/expected")
    negative_controls_passed=$((negative_controls_passed + count))
}

# Removing the lower bound lets the Name scanner read s[-1].
sed '/^func ValidName(/,/^}/s/i > 0; i--/i >= 0; i--/' grammar.go > "$scratch/grammar.go"
if cmp -s grammar.go "$scratch/grammar.go"; then
    echo "Could not weaken the Name scanner loop guard" >&2
    exit 1
fi
bounds_line=$(line_of grammar.go 'if s[i-1] == 0')

# A corrupted next offset must never point into the current name.
# Unused capacity cannot count as bytes returned by the OS. Give the
# mutant Go's int bound on capacity so it fails on the accepted count.
sed 's/next < end || //
     /requires 0 <= count/s/len(buf)/cap(buf)/
     s/count > uint64(len(buf))/count > uint64(cap(buf))/' win_bounds.go > "$scratch/win_bounds.go"
record_bound=$(line_of win_bounds.go 'ensures ok ==> 64 < end')
query_bound=$(line_of win_bounds.go 'ensures ok == (0 < count')

# Exercise the actual native consumers. Dropping the surrogate guard can
# read a second word past the end. A short link header cannot hold flags.
sed 's/len(data)-i < 2/len(data)-i < 0/
     s/len(data) < 20 ||/len(data) < 19 ||/
     s/len(data) < 64 ||/len(data) < 63 ||/
     s/20+2\*i:/20+n+2*i+1:/' win_codec.go > "$scratch/win_codec.go"
win_surrogate=$(line_of win_codec.go 'r = utf16.DecodeRune(')
win_flags=$(line_of win_codec.go 'le.Uint32(data[16:])')
win_header=$(line_of win_codec.go 'length := binary.LittleEndian.Uint32')
win_unit=$(line_of win_codec.go 'le.PutUint16(data[20+2*i:]')
sed 's/out\[len(out)-1\] = entry/out[len(out)] = entry/' local_cursor_windows.go > "$scratch/local_cursor_windows.go"
win_entry=$(line_of local_cursor_windows.go 'out[len(out)-1] = entry')
sed 's/chunk > math.MaxInt-len(prefix)/len(prefix)+chunk > math.MaxInt/' local_dir.go > "$scratch/local_dir.go"
local_growth=$(line_of local_dir.go 'chunk > math.MaxInt-len(prefix)')

# A read count must fit the actual slice, even for a small request.
sed 's/got > uint64(count)/got > uint64(winMaxTransfer)/' local_stream_windows.go > "$scratch/local_stream_windows.go"
win_read=$(line_of local_stream_windows.go 'func (f *winFile) Read(')
win_count=$(line_of local_stream_windows.go '// @ ensures 0 <= n && n <= len(p)' exact)

# Check the closed-root guard, matching unlock mode, child map initialization
# and propagation of a failed leaf reservation.
sed '/^func (v \*memoryFS) lockLiveTree(/,/^}/s/if v.root == nil {/if false {/
     s|v.mu.RUnlock( .*|v.mu.Unlock( /*@ region{v.mu} @*/ )|
     s/if parent.dir == nil {/if false {/
' memory_namespace.go > "$scratch/memory_namespace.go"
root_guard=$(line_of memory_namespace.go 'v.lockTree(write')
unlock_line=$(line_of memory_namespace.go 'v.mu.RUnlock(')
root_bound=$(line_of memory_namespace.go 'ensures err == nil ==> v.locked')
insert_line=$(line_of memory_namespace.go 'parent.dir.children[name] = node')
mkdir "$scratch/leaf"
sed 's/return Name{}, ErrNameTooLong/return Name{}, nil/' path.go > "$scratch/leaf/path.go"
leaf_line=$(line_of "$scratch/leaf/path.go" 'return Name{}, nil')
leaf_bound=$(line_of path.go 'ensures err == nil ==> result == name')

# Writers already own the scan share. Taking it again via the mutex
# would duplicate permission to the child map and the order cache.
# Also check that unsupported metadata requests cannot silently succeed.
sed '/unfold scanAccess(parent, true)/a\
    if parent.kind == KindDirectory { parent.mu.Lock( /*@ readScan{parent} @*/ ) }
s/err = ErrNotSupported/err = nil/
' memory_mutation.go > "$scratch/memory_mutation.go"
scan_line=$(line_of "$scratch/memory_mutation.go" 'parent.mu.Lock(')
metadata_line=$(line_of "$scratch/memory_mutation.go" 'err = nil')
metadata_bound=$(line_of "$scratch/memory_mutation.go" 'ensures err == nil ==> stamp.known')

# Inserting a child must invalidate the previous list of names.
mkdir "$scratch/cache"
sed 's/parent.dir.order = nil/parent.dir.order = parent.dir.order/' \
    memory_namespace.go > "$scratch/cache/memory_namespace.go"
cache_line=$(line_of "$scratch/cache/memory_namespace.go" 'order = parent.dir.order')
cache_bound=$(line_of memory_namespace.go 'assert parent.dir.children[name] == node')

# A directory with exactly enough space cannot accept an extra child.
sed 's/snapshot\[i\] = memoryDirEntry/snapshot[len(snapshot)] = memoryDirEntry/' memory_snapshot.go > "$scratch/memory_snapshot.go"
snapshot_line=$(line_of "$scratch/memory_snapshot.go" 'snapshot[len(snapshot)] = memoryDirEntry')

# Reusing the first cached name could recursively read-lock its file.
mkdir "$scratch/repeat"
sed 's/name := names\[i\]/name := names[0]/' memory_snapshot.go > "$scratch/repeat/memory_snapshot.go"
repeat_line=$(line_of "$scratch/repeat/memory_snapshot.go" 'name := names[0]')
repeat_bound=$(line_of memory_snapshot.go 'snapshot[j].name == names[j]')

# Allowing a capture to wait on a file it holds admits a self-edge when
# a writer queues between the two RLock calls.
sed 's/w.tree && !(w.target elem w.files)/w.tree/' verification/memory_locks.gobra > "$scratch/memory_locks.gobra"
wait_step=$(line_of "$scratch/memory_locks.gobra" 'func memoryWaitStep(')
wait_bound=$(line_of verification/memory_locks.gobra 'ensures waitRank(a) < waitRank(b)')

# A matching relative path must propagate failure to allocate the suffix.
sed 's/^	return names, true, err$/	return names, true, nil/' path.go > "$scratch/path.go"
suffix_line=$(line_of "$scratch/path.go" 'return names, true, nil')
suffix_bound=$(line_of path.go '// @ ensures (names == nil) == (!ok')

# Reversing the source suffix and the file path preserves the length
# but selects the wrong path in an enclosing view.
sed 's/p.InParentView(source)/source.InParentView(p)/' path_view.go > "$scratch/path_view.go"
translate_line=$(line_of "$scratch/path_view.go" 'source.InParentView(p)')
translate_bound=$(line_of path_view.go 'ensures !componentPrefix(toRoot.value, fromRoot.value)')

# Adding the lengths in the guard can overflow before the comparison.
sed 's/prefix >= maxPathLen-name/prefix + 1 + name > maxPathLen/' path_length.go > "$scratch/path_length.go"
if cmp -s path_length.go "$scratch/path_length.go"; then
    echo "Could not replace the path length guard" >&2
    exit 1
fi
overflow_line=$(line_of path_length.go 'prefix >= maxPathLen-name')

# Adding the write size before checking the limit can overflow the offset.
sed 's/size > maxMemoryLen-start/start + size > maxMemoryLen/' memory_range.go > "$scratch/memory_range.go"
write_end_line=$(line_of memory_range.go 'if size > maxMemoryLen-start')

# A correct count cannot excuse a corrupted read or write payload.
mkdir "$scratch/payload"
sed '/n = copy(p, remaining)/a\
    if n > 0 { p[0] = 0 }
/copy(dest, p)/a\
    if len(dest) > 0 { dest[0] = 0 }
' memory_range.go > "$scratch/payload/memory_range.go"
read_payload_line=$(line_of "$scratch/payload/memory_range.go" 'assert forall i int :: 0 <= i && i < n ==> p[i] == data[off+i]')
write_payload_line=$(line_of "$scratch/payload/memory_range.go" 'dest[i] == p[i]')

# A short read leaves its unused tail alone. A write past EOF must clear
# every byte exposed by reslicing. Mutate the two functions independently.
mkdir "$scratch/gap"
sed '/n = copy(p, remaining)/a\
    if n < len(p) { p[n] = 0 }
s/gap\[i\] = 0/gap[i] = 1/
' memory_range.go > "$scratch/gap/memory_range.go"
tail_line=$(line_of "$scratch/gap/memory_range.go" 'p[n] = 0')
tail_bound=$(line_of memory_range.go 'ensures unfolding buffer(p) in forall')
gap_line=$(line_of "$scratch/gap/memory_range.go" 'gap[i] = 1')
gap_bound=$(line_of "$scratch/gap/memory_range.go" 'j < cleared ==> gap[j] == 0')

# Refusing an extension cannot reset a nonzero cursor left past EOF by truncation.
sed '/^func (f \*memoryFile) writeAt(/,/^}/ { /if !ok {/a\
    f.offset = 0
}' memory_data.go > "$scratch/memory_data.go"
write_refusal_bound=$(line_of memory_data.go 'ensures err != nil ==> n == 0 && f.offset')
write_refusal_line=$(line_of "$scratch/memory_data.go" '    f.offset = 0')

# The updated slice must reach the shared node before the writer unlocks.
mkdir "$scratch/publish"
sed 's/node.data = data$/node.data = data[:0]/' memory_data.go > "$scratch/publish/memory_data.go"
publish_line=$(line_of "$scratch/publish/memory_data.go" 'node.data = data[:0]')
publish_bound=$(line_of memory_data.go 'assert len(node.data) == (end')

# Resize must publish the requested length and leave new bytes zeroed.
sed 's/node.data = data$/node.data = data[:0]/
     /result, _, ok = writeMemory/a\
    if ok { result[len(data)] = 1 }
' memory_length.go > "$scratch/memory_length.go"
resize_line=$(line_of "$scratch/memory_length.go" 'node.data = data[:0]')
resize_bound=$(line_of memory_length.go 'assert ok ==> len(node.data) == length')
zero_line=$(line_of "$scratch/memory_length.go" 'result[len(data)] = 1')
zero_bound=$(line_of memory_length.go 'len(data) <= i && i < len(result) ==> result[i] == 0')

# A refused allocation must not look like a completed resize.
mkdir "$scratch/refusal"
sed 's/err = &OpError{Op: "Truncate".*/err = nil/' memory_length.go > "$scratch/refusal/memory_length.go"
refusal_line=$(line_of "$scratch/refusal/memory_length.go" 'err = nil')
refusal_bound=$(line_of memory_length.go 'assert ok == (err == nil)')

# A read must advance by its count. A write needs write access.
sed 's/f.offset += n/f.offset += 0/
     s/if !f.writable {/if !f.readable {/' memory_stream.go > "$scratch/memory_stream.go"
cursor_line=$(line_of "$scratch/memory_stream.go" 'f.offset += 0')
cursor_bound=$(line_of memory_stream.go 'ensures (unfolding f.fileState(read, write) in f.offset)')
write_line=$(line_of memory_stream.go 'n, err = f.writeAt')

# The client needs the public read-count bound to form the payload slice.
sed 's/ensures 0 <= n \&\& n <= len(p)$/ensures 0 <= n/' core.go > "$scratch/core.go"
payload_line=$(line_of verification/memory.gobra 'assert n <= len(p)')

# Returning after a read error must still discharge the close obligation.
sed 's/_ = f.Close(true, false)/if readErr != nil { return }; _ = f.Close(true, false)/' \
    verification/memory.gobra > "$scratch/memory.gobra"
close_line=$(line_of verification/memory.gobra 'ensures f.fileState(false, false)')
close_call_line=$(line_of verification/memory.gobra '_ = f.Close(true, false)')

# Directory acquisition must hand off a cursor on success.
mkdir "$scratch/handoff"
sed '/^func (v \*memoryFS) OpenDir(/,/^}/s/return d, nil/return nil, nil/' \
    open_dir.go > "$scratch/handoff/open_dir.go"
handoff_bound_line=$(line_of open_dir.go '// @ ensures err == nil ==> d != nil')
handoff_line=$(line_of open_dir.go 'return d, nil')

# A two-index slice can transfer unused capacity with a whole snapshot.
sed 's/d.entries\[:n:n\]/d.entries[:n]/' snapshot_dir.go > "$scratch/snapshot_dir.go"
batch_bound_line=$(line_of snapshot_dir.go '// @ ensures cap(entries) == len(entries)')
batch_line=$(line_of snapshot_dir.go 'batch := d.entries')

# A batch can preserve every name while corrupting snapshot metadata.
mkdir "$scratch/entry"
sed '/batch := d.entries/a\
    if len(batch) > 0 {\
        // @ unfold ownedEntry(\&batch[0])\
        batch[0].Info.ModeKnown = false\
        // @ fold ownedEntry(\&batch[0])\
    }
' snapshot_dir.go > "$scratch/entry/snapshot_dir.go"
entry_bound_line=$(line_of snapshot_dir.go '// @ ensures unfolding entryBuffer(entries)')
entry_line=$(line_of "$scratch/entry/snapshot_dir.go" 'batch[0].Info.ModeKnown = false')

# A scoped root lookup needs the relative operand ".", even for virtual "/".
sed 's@return "\."@return "/"@' local_policy_linux.go > "$scratch/local_policy_linux.go"
local_root_bound_line=$(line_of local_policy_linux.go '// @ ensures p.value ==')
local_root_line=$(line_of local_policy_linux.go 'return "."')

# Skipping UTF-8 validation or trusting an unqualified volume capability
# must break the corresponding Darwin policy contract.
sed 's/ || !utf8.ValidString(name)//
     s/return valid.* && supported/return supported/' mac_policy.go > "$scratch/mac_policy.go"
mac_name_line=$(line_of mac_policy.go 'func darwinName(')
mac_name_bound=$(line_of mac_policy.go 'ensures (err == nil) == (0 < len(name)')
mac_excl_line=$(line_of mac_policy.go 'func darwinCanExclude(')
mac_excl_bound=$(line_of mac_policy.go 'ensures ok == (valid & darwinRenameExcl')

# An accepted chunk can fill the entire entries slice. Writing one slot
# beyond it must fail even when the caller supplies a large directory limit.
sed 's/entries\[n\] = entry/entries[len(entries)] = entry/' local_handles_unix.go > "$scratch/local_handles_unix.go"
local_index_line=$(line_of local_handles_unix.go 'entries[n] = entry')

# Interface equality can panic for two errors of the same uncomparable type.
sed 's/return ComparableError(a) \&\& ComparableError(b) \&\& a == b/return a == b/' error_identity.go > "$scratch/error_identity.go"
comparison_line=$(line_of "$scratch/error_identity.go" 'return a == b')

# Omitting a field slot must fail for an OpError with all seven fields present.
mkdir "$scratch/fields"
sed 's/make(\[\]string, 7)/make([]string, 6)/' op_error.go > "$scratch/fields/op_error.go"
field_line=$(line_of op_error.go 'parts[n] = fmt.Sprint(e.Err)')

# A custom As method can report success and leave its target nil.
sed 's/if pe != nil \&\& pe.Op/if pe.Op/' local_errors_linux.go > "$scratch/local_errors_linux.go"
as_line=$(line_of local_errors_linux.go 'if pe != nil')

# Ignoring separator bytes can overflow the final Join even when all fields fit.
mkdir "$scratch/diagnostic"
sed 's/separators := (len(parts) - 1) \* len(DiagnosticSeparator)/separators := 0/' op_error.go > "$scratch/diagnostic/op_error.go"
join_line=$(line_of op_error.go 'assert diagnosticBytes(parts, len(parts))')

# A callback can return a missing descriptor. A non-nil but uninitialized
# wrapper must never replace the probe on the way to the view's root.
sed 's/cause == nil \&\& fd == nil/false/' local_fd_unix.go > "$scratch/local_fd_unix.go"
sed 's/return probe, nil/return \&os.File{}, nil/' native_linux.go > "$scratch/native_linux.go"
missing_fd_line=$(line_of local_fd_unix.go 'if cause == nil && fd == nil')
missing_fd_contract=$(line_of local_fd_unix.go 'ensures (err == nil) == (result != nil)')
bind_line=$(line_of native_linux.go 'func bindLocalBase(')
bind_bound=$(line_of native_linux.go 'ensures err == nil ==> os.Initialized(result)')

# Control requires an initialized file and a successful SyscallConn.
# Never duplicate a non-directory, even temporarily.
sed 's/dir == nil || \*dir == (os.File{})/dir == nil/
     /conn, err := dir.SyscallConn()/ { n; s/if err != nil {/if false {/; }
     s/if st.Mode\&unix.S_IFMT != unix.S_IFDIR {/if false {/' \
    local_constructor_unix.go > "$scratch/local_constructor_unix.go"
borrow_line=$(line_of local_constructor_unix.go 'checkedLocalFD(localBorrow(dir))')
control_line=$(line_of local_constructor_unix.go 'controlLocalDir(conn)')
kind_line=$(line_of local_constructor_unix.go 'assert st.Mode&unix.S_IFMT == unix.S_IFDIR')

sed 's/return nil, ErrNotSupported/return nil, ErrInvalidOptions/' \
    local_from_file_unsupported.go > "$scratch/local_from_file_unsupported.go"
unsupported_line=$(line_of local_from_file_unsupported.go 'func OpenLocalFromFile(')
unsupported_bound=$(line_of local_from_file_unsupported.go 'ensures dir != nil ==> err == ErrNotSupported')

# A PATH_MAX-byte operand leaves no room for the terminating NUL.
mkdir "$scratch/operand"
sed 's/len(name) >= syscall.PathMax/len(name) > syscall.PathMax/' native_linux.go > "$scratch/operand/native_linux.go"
operand_line=$(line_of native_linux.go 'return rawLinuxOpenat2')

# A failed Read must also supply a count the caller can safely slice with.
sed '/^func (f \*localFile) Read(/,/^}/s/return 0, failure/return n, failure/' local_stream_unix.go > "$scratch/local_stream_unix.go"
read_count_line=$(line_of local_stream_unix.go 'func (f *localFile) Read(')
read_count_bound=$(line_of local_stream_unix.go '// @ ensures 0 <= n && n <= len(p)' exact)

# A failed exact rendering must reach the caller even for a valid Name.
sed '/^func (n Name) Display(/,/^}/ { /if !ok {/ { n; s/return "", ErrInvalidName/return "", nil/; }; }' \
    path_encoding.go > "$scratch/path_encoding.go"
display_bound=$(line_of path_encoding.go 'ensures err == nil ==> len(text) == strconv.ContentLen(n.component)')
display_line=$(line_of path_encoding.go 'func (n Name) Display(')

# An escape that exactly consumes the remaining budget still fits.
mkdir "$scratch/size"
sed 's/if width > limit-size/if width >= limit-size/' path_encoding.go > "$scratch/size/path_encoding.go"
ascii_line=$(line_of "$scratch/size/path_encoding.go" 'if width >= limit-size')
ascii_bound=$(line_of path_encoding.go 'ensures ok == (asciiSuffixLen')

# Check the last output byte, a lone JSON quote, a nil name receiver,
# and preservation of an existing path on a decoding failure.
sed 's/text\[j\] = s\[i\]/text[j+1] = s[i]/
     s/len(data) >= 2/len(data) >= 1/
     s/if n == nil || !ok/if !ok/
     /^func (p \*Path) setDecoded(/,/^}/ { /return ErrInvalidPath/i\
        if p != nil { *p = Path{} }
     }' path_text.go > "$scratch/path_text.go"
text_write_line=$(line_of "$scratch/path_text.go" 'text[j+1] = s[i]')
json_slice_line=$(line_of "$scratch/path_text.go" 'inner := data')
nil_name_line=$(line_of "$scratch/path_text.go" '*n = Name{raw}')
reset_line=$(line_of "$scratch/path_text.go" 'if p != nil { *p = Path{} }')
reset_bound=$(line_of path_text.go 'ensures err != nil && p != nil ==> *p == old(*p)')

# Empty text is a valid link target. A decode failure must still be refused.
sed 's/if t == nil || !ok {/if t == nil {/' link_target_text.go > "$scratch/link_target_text.go"
target_line=$(line_of "$scratch/link_target_text.go" 'if t == nil {')
target_bound=$(line_of link_target_text.go 'ensures (err == nil) == (t != nil && ok)')

# Link text passed to the kernel cannot contain NUL. A negative native
# readlink count cannot be used as a slice bound.
sed 's/ && strings.IndexByte(raw, 0) < 0//' local_mutation_unix.go > "$scratch/local_mutation_unix.go"
link_line=$(line_of local_mutation_unix.go 'return 0 < len(raw)')
link_bound=$(line_of local_mutation_unix.go 'ensures ok == (0 < len(raw)')
sed 's/n < 0 || n > size/n > size/' local_readlink_unix.go > "$scratch/local_readlink_unix.go"
link_count_line=$(line_of local_readlink_unix.go 'CopyText(buf[:n])')

# A late descriptor close error must discard sampled metadata and pending handles.
sed 's/return Info{}, localFailure("Lstat"/return info, localFailure("Lstat"/' local_view_linux.go > "$scratch/local_view_linux.go"
sed 's/\*result = nil$/*result = *result/' \
    local_view_unix.go > "$scratch/local_view_unix.go"
release_line=$(line_of local_view_unix.go 'func finishLocal(')
release_bound=$(line_of local_view_unix.go 'ensures *err != nil && (old(*err)')
mkdir "$scratch/release"
sed 's/if closeErr != nil {/if false {/' local_view_unix.go > "$scratch/release/local_view_unix.go"
close_bound=$(line_of local_view_unix.go 'assert closeErr == nil || *err != nil')
stat_result_line=$(line_of "$scratch/local_view_linux.go" 'return info, localFailure("Lstat"')
stat_result_bound=$(line_of local_view_linux.go 'ensures err != nil ==> result == Info{}')

# Metadata selection also needs one byte for the syscall's terminating NUL.
sed 's/len(name) >= syscall.PathMax/len(name) > syscall.PathMax/' \
    local_metadata_linux.go > "$scratch/local_metadata_linux.go"
stat_line=$(line_of local_metadata_linux.go 'st, err := localStat(')

# A reported regular-file size of MaxInt64 is still representable.
sed 's/st.Size <= math.MaxInt64 {/st.Size < math.MaxInt64 {/' local_metadata_linux.go > "$scratch/size/local_metadata_linux.go"
size_line=$(line_of "$scratch/size/local_metadata_linux.go" 'st.Size < math.MaxInt64 {')
size_bound=$(line_of local_metadata_linux.go 'ensures info.SizeKnown == (')

# The reservation is exhausted after writing the last name.
sed '/return Path{path.String()}, nil/i\
    path.WriteString("/")
' path_join.go > "$scratch/path_join.go"
extra_byte_line=$(line_of "$scratch/path_join.go" '    path.WriteString')

# Swapping a name and its separator uses exactly the reserved byte count.
mkdir "$scratch/spelling"
sed '/path.WriteByte/i\
    path.WriteString(name.component)
/path.WriteString(name.component)/d' path_join.go > "$scratch/spelling/path_join.go"
spelling_line=$(line_of "$scratch/spelling/path_join.go" 'path.WriteByte')
spelling_bound=$(line_of path_join.go 'invariant path.text ==')

# Classification must handle empty joins and typed-nil operation boundaries.
# Returning an in-range effect still fails if the boundary supplied a different one.
mkdir "$scratch/classify" "$scratch/unwrap"
sed 's/if len(causes) != 1/if len(causes) > 1/' error_walk.go > "$scratch/unwrap/error_walk.go"
sed 's/return e.Code, e.Effect/return e.Code, EffectNone/' classify.go > "$scratch/unwrap/classify.go"
effect_line=$(line_of "$scratch/unwrap/classify.go" 'return e.Code, EffectNone')
effect_bound=$(line_of classify.go 'ensures typeOf(err) == type[*OpError] ==> (unfolding')
unwrap_line=$(line_of error_walk.go 'err = causes[0]')
sed 's/if e == nil || e.Effect/if e.Effect/' classify.go > "$scratch/classify/classify.go"
nil_boundary_line=$(line_of classify.go 'if e == nil || e.Effect')

verify_classifier() {
    set -- "$@" --include verification/stubs -i grammar.go path_length.go path.go op_error.go \
        verification/components.gobra verification/diagnostics.gobra verification/classify.gobra quote.go error_identity.go
    printf 'Checking error classification (%s-bit)\n' "$width"
    check_proofs "$@" classify.go error_walk.go
    check_variants "$@" "$scratch/unwrap/classify.go@$effect_line" "$scratch/unwrap/error_walk.go@$unwrap_line" <<EOF
classify.go:$effect_bound:Postcondition might not hold
error_walk.go:$unwrap_line:Assignment might fail
EOF
    check_variants "$@" error_walk.go "$scratch/classify/classify.go@$nil_boundary_line" <<EOF
classify.go:$nil_boundary_line:Assignment might fail
EOF
}

# Reject off-by-one checks even when the rejected operation would have
# been safe. In particular, a full final read succeeds without EOF.
sed 's/if length > uint64(size)-start/if length >= uint64(size)-start/
     s/if cost > uint64(remaining)/if cost >= uint64(remaining)/
     s/if delta < -base/if delta <= -base/
     s/if n < len(p)/if n <= len(p)/
     s/data\[:length:length\]/data[:length]/
     s/return int(left + 1)/return int(left)/' archive_bounds.go > "$scratch/archive_bounds.go"
archive_cap=$(line_of archive_bounds.go 'ensures ok ==> uint64(len(body))')
archive_request=$(line_of archive_bounds.go 'ensures 0 < request')
archive_extent=$(line_of archive_bounds.go 'ensures ok == (start')
archive_cost=$(line_of archive_bounds.go 'ensures ok == (cost')
archive_pos=$(line_of archive_bounds.go 'ensures ok == (0 <= base')
archive_read=$(line_of archive_bounds.go 'ensures n == len(p)')
sed '/^func Open(/,/^}/s/format > ZIP || //
     s/if deny {/if false {/' archive.go > "$scratch/archive.go"
archive_policy=$(line_of archive.go 'ensures (err == nil) == (live')
archive_capture=$(line_of archive.go 'return capture(')

verify_archive() {
    printf 'Checking archive admission and bounds (%s-bit)\n' "$width"
    set -- "$@" path_join.go path_encoding.go path.go op_error.go error_identity.go core.go \
        "verification/archive.gobra@$(line_of verification/archive.gobra 'func archiveClient(')"
    check_proofs "$@" "$(go_bodies archive.go)" "$(go_bodies archive_bounds.go)"
    check_variants "$@" "$(go_bodies "$scratch/archive.go")" "$(go_bodies "$scratch/archive_bounds.go")" <<EOF
archive.go:$archive_policy:Postcondition might not hold
archive.go:$archive_capture:Precondition of call capture
archive_bounds.go:$archive_cap:Postcondition might not hold
archive_bounds.go:$archive_request:Postcondition might not hold
archive_bounds.go:$archive_extent:Postcondition might not hold
archive_bounds.go:$archive_cost:Postcondition might not hold
archive_bounds.go:$archive_pos:Postcondition might not hold
archive_bounds.go:$archive_read:Postcondition might not hold
EOF
}

verify_sources() {
    set -- "$@" --include verification/stubs -i verification/handles.gobra link_target.go file_length.go \
        open_options.go metadata.go security.go verification/security_types.gobra \
        grammar.go path_length.go verification/diagnostics.gobra \
        verification/components.gobra verification/client.gobra \
        quote.go context_error.go entries.go ownership.go
    # Keep the independent backends out of one another's proof inputs.
    # The combined syntax tree can exhaust Gobra's name resolution stack.
    verify_archive "$@"
    verify_memory "$@" memory_tree.go
    verify_native "$@" path_join.go path_encoding.go path.go op_error.go error_identity.go core.go
    printf 'PASS [%s-bit] Source proofs verified\n' "$width"
}

verify_memory() {
    printf 'Checking memory and value proofs (%s-bit)\n' "$width"
    check_proofs "$@" verification/memory_locks.gobra memory_mutation.go memory_length.go memory_namespace.go memory_snapshot.go memory_data.go \
        path_join.go path_view.go path_encoding.go path.go op_error.go error_identity.go \
        path_text.go link_target_text.go verification/text.gobra \
        core.go open_dir.go snapshot_dir.go memory_range.go memory_stream.go verification/memory.gobra
    printf 'Checking memory, value and Windows negative controls (%s-bit)\n' "$width"

    # Group body-only changes by file. Each function still relies on the
    # original contracts of the other functions, even in a shared run.
    check_variants "$@" core.go op_error.go snapshot_dir.go verification/memory.gobra "$scratch/memory_locks.gobra@$wait_step" \
        local.go "$scratch/local_from_file_unsupported.go@$unsupported_line" \
        verification/windows_stream.gobra "$scratch/local_stream_windows.go@$win_read" \
        verification/windows_dir.gobra local_query_windows.go "$scratch/local_cursor_windows.go@$win_entry" \
        verification/local_dir.gobra "$scratch/local_dir.go@$local_growth" \
        verification/windows.gobra win_bounds.go win_policy.go "$scratch/win_codec.go@$win_surrogate,$win_flags,$win_header,$win_unit" \
        "$scratch/memory_mutation.go@$scan_line,$metadata_line" \
        "$scratch/memory_length.go@$resize_line,$zero_line" \
        "$scratch/memory_namespace.go@$root_guard,$insert_line,$unlock_line" "$scratch/memory_snapshot.go@$snapshot_line" \
        "$scratch/memory_data.go@$write_refusal_line" "$scratch/path_join.go@$extra_byte_line" \
        "$scratch/path_view.go@$translate_line" \
        "$scratch/path_encoding.go@$display_line" "$scratch/path.go@$suffix_line" \
        "$scratch/error_identity.go@$comparison_line" "$scratch/handoff/open_dir.go@$handoff_line" \
        "$scratch/memory_range.go@$write_end_line" "$scratch/memory_stream.go@$cursor_line,$write_line" <<EOF
memory_locks.gobra:$wait_bound:Postcondition might not hold
local_from_file_unsupported.go:$unsupported_bound:Postcondition might not hold
local_stream_windows.go:$win_count:Postcondition might not hold
local_cursor_windows.go:$win_entry:Assignment might fail
local_dir.go:$local_growth:Expression may cause integer overflow.
win_codec.go:$win_surrogate:Precondition of call binary.LittleEndian.Uint16
win_codec.go:$win_flags:Precondition of call le.Uint32
win_codec.go:$win_header:Precondition of call binary.LittleEndian.Uint32
win_codec.go:$win_unit:Precondition of call le.PutUint16
memory_length.go:$resize_bound:Assert might fail
memory_length.go:$zero_bound:Postcondition might not hold
memory_mutation.go:$scan_line:Precondition of call parent.mu.Lock
memory_mutation.go:$metadata_bound:Postcondition might not hold
memory_namespace.go:$root_bound:Postcondition might not hold
memory_namespace.go:$insert_line:Assignment might fail
memory_namespace.go:$unlock_line:Precondition of call v.mu.Unlock
memory_snapshot.go:$snapshot_line:Assignment might fail
memory_data.go:$write_refusal_bound:Postcondition might not hold
path_join.go:$extra_byte_line:Precondition of call path.WriteString
path_view.go:$translate_bound:Postcondition might not hold
path_encoding.go:$display_bound:Postcondition might not hold
path.go:$suffix_bound:Postcondition might not hold
error_identity.go:$comparison_line:Comparison might panic
open_dir.go:$handoff_bound_line:Postcondition might not hold
memory_range.go:$write_end_line:Expression may cause integer overflow.
memory_stream.go:$cursor_bound:Postcondition might not hold
memory_stream.go:$write_line:Precondition of call f.writeAt
EOF

    set -- "$@" verification/memory_locks.gobra memory_mutation.go memory_stream.go error_identity.go
    check_variants "$@" core.go open_dir.go path.go "$scratch/repeat/memory_snapshot.go@$repeat_line" "$scratch/diagnostic/op_error.go@$join_line" \
        "$scratch/refusal/memory_length.go@$refusal_line" "$scratch/cache/memory_namespace.go@$cache_line" \
        "$scratch/snapshot_dir.go@$batch_line" "$scratch/payload/memory_range.go@$read_payload_line,$write_payload_line" \
        "$scratch/publish/memory_data.go@$publish_line" "$scratch/size/path_encoding.go@$ascii_line" \
        "$scratch/memory.gobra@$close_call_line" <<EOF
memory_snapshot.go:$repeat_bound:Loop invariant might not be preserved
memory_data.go:$publish_bound:Assert might fail
memory_length.go:$refusal_bound:Assert might fail
memory_namespace.go:$cache_bound:Assert might fail
path_encoding.go:$ascii_bound:Postcondition might not hold
op_error.go:$join_line:Assert might fail
snapshot_dir.go:$batch_bound_line:Postcondition might not hold
memory_range.go:$read_payload_line:Assert might fail
memory_range.go:$write_payload_line:Assert might fail
memory.gobra:$close_line:Postcondition might not hold
EOF

    set -- "$@" memory_snapshot.go memory_length.go memory_namespace.go memory_data.go path_encoding.go
    check_variants "$@" core.go open_dir.go verification/memory.gobra \
        "$scratch/link_target_text.go@$target_line" \
        "$scratch/leaf/path.go@$leaf_line" verification/text.gobra "$scratch/path_text.go@$text_write_line,$json_slice_line,$nil_name_line,$reset_line" \
        "$scratch/gap/memory_range.go@$tail_line,$gap_line" "$scratch/spelling/path_join.go@$spelling_line" \
        "$scratch/fields/op_error.go@$field_line" "$scratch/entry/snapshot_dir.go@$entry_line" <<EOF
path_text.go:$text_write_line:Assignment might fail
path_text.go:$json_slice_line:Precondition of call might not hold
path_text.go:$nil_name_line:Assignment might fail
path_text.go:$reset_bound:Postcondition might not hold
link_target_text.go:$target_bound:Postcondition might not hold
path.go:$leaf_bound:Postcondition might not hold
memory_range.go:$tail_bound:Postcondition might not hold
memory_range.go:$gap_bound:Loop invariant might not be preserved
path_join.go:$spelling_bound:Loop invariant might not be preserved
op_error.go:$field_line:Assignment might fail
snapshot_dir.go:$entry_bound_line:Postcondition might not hold
EOF

    # The weakened public read contract affects clients. Test it in isolation.
    set -- "$@" path.go op_error.go open_dir.go snapshot_dir.go
    check_variants "$@" memory_range.go "$scratch/core.go" "verification/memory.gobra@$payload_line" <<EOF
memory.gobra:$payload_line:Assert might fail
EOF
}

verify_native() {
    printf 'Checking Linux source proofs (%s-bit)\n' "$width"
    check_proofs "$@" verification/text.gobra \
        local.go local_entry_unix.go local_errors_unix.go local_view_unix.go local_metadata_unix.go local_fd_unix.go \
        local_readlink_unix.go local_stream_linux.go local_mutation_linux.go local_metadata_linux.go local_errors_linux.go local_open_linux.go \
        native_linux.go local_constructor_unix.go local_view_linux.go local_length_unix.go \
        local_mutation_unix.go local_entry_linux.go local_handles_unix.go \
        local_policy_linux.go local_stream_unix.go verification/local.gobra verification/linux.gobra
    # Darwin supplies separate selection, admission, metadata and mutation
    # bodies. Recheck Unix callers against these platform contracts.
    printf 'Checking Darwin source proofs (%s-bit)\n' "$width"
    check_proofs "$@" local.go verification/local.gobra verification/darwin.gobra verification/text.gobra \
        "$(go_bodies mac_policy.go)" "$(go_bodies local_view_darwin.go)" "$(go_bodies local_open_darwin.go)" \
        "$(go_bodies local_mutation_darwin.go)" "$(go_bodies local_metadata_darwin.go)" \
        "$(go_bodies local_constructor_unix.go)" "$(go_bodies local_view_unix.go)" "$(go_bodies local_entry_unix.go)" \
        "$(go_bodies local_mutation_unix.go)" "$(go_bodies local_metadata_unix.go)" \
        "$(go_bodies local_handles_unix.go)" "$(go_bodies local_length_unix.go)" \
        local_fd_unix.go local_readlink_unix.go local_errors_unix.go local_stream_unix.go
    # The Windows constructors have the same exported names. Check their
    # bodies and the permission lemma against the same public contracts.
    printf 'Checking Windows source proofs (%s-bit)\n' "$width"
    check_proofs "$@" local.go "$(go_bodies local_from_file_unsupported.go)" "$(go_bodies local_dir.go)" verification/local_dir.gobra \
        "$(go_bodies win_bounds.go)" "$(go_bodies win_policy.go)" "$(go_bodies win_codec.go)" "$(go_bodies local_constructor_windows.go)" \
        "verification/windows.gobra@$(line_of verification/windows.gobra 'func winSuffixes(')" \
        "$(go_bodies local_stream_windows.go)" verification/windows_stream.gobra \
        "$(go_bodies local_cursor_windows.go)" "$(go_bodies local_query_windows.go)" verification/windows_dir.gobra
    printf 'Checking Unix negative controls (%s-bit)\n' "$width"
    set -- "$@" local.go local_entry_unix.go local_open_linux.go local_metadata_unix.go local_errors_unix.go \
        local_stream_linux.go local_mutation_linux.go \
        local_length_unix.go verification/text.gobra verification/local.gobra verification/linux.gobra
    check_variants "$@" "$scratch/local_metadata_linux.go@$stat_line" \
        "$scratch/local_constructor_unix.go@$borrow_line,$control_line,$kind_line" \
        "$scratch/local_view_linux.go@$stat_result_line" "$scratch/local_view_unix.go@$release_line" "$scratch/local_mutation_unix.go@$link_line" \
        "$scratch/local_readlink_unix.go@$link_count_line" local_entry_linux.go "$scratch/mac_policy.go@$mac_name_line,$mac_excl_line" \
        "$scratch/local_errors_linux.go@$as_line" "$scratch/local_fd_unix.go@$missing_fd_line" "$scratch/native_linux.go@$bind_line" \
        "$scratch/local_stream_unix.go@$read_count_line" "$scratch/local_policy_linux.go@$local_root_line" \
        "$scratch/local_handles_unix.go@$local_index_line" <<EOF
local_constructor_unix.go:$borrow_line:Precondition of call localBorrow(dir)
local_constructor_unix.go:$control_line:Precondition of call controlLocalDir(conn)
local_constructor_unix.go:$kind_line:Assert might fail
local_view_linux.go:$stat_result_bound:Postcondition might not hold
local_view_unix.go:$release_bound:Postcondition might not hold
local_mutation_unix.go:$link_bound:Postcondition might not hold
mac_policy.go:$mac_name_bound:Postcondition might not hold
mac_policy.go:$mac_excl_bound:Postcondition might not hold
local_readlink_unix.go:$link_count_line:Precondition of call might not hold
local_metadata_linux.go:$stat_line:Precondition of call localStat
local_errors_linux.go:$as_line:Assignment might fail
local_fd_unix.go:$missing_fd_contract:Postcondition might not hold
native_linux.go:$bind_bound:Postcondition might not hold
local_stream_unix.go:$read_count_bound:Postcondition might not hold
local_policy_linux.go:$local_root_bound_line:Postcondition might not hold
local_handles_unix.go:$local_index_line:Assignment might fail.
EOF
    check_variants "$@" local_errors_linux.go local_handles_unix.go local_view_linux.go local_fd_unix.go local_readlink_unix.go \
        local_constructor_unix.go "$scratch/release/local_view_unix.go@$release_line" local_mutation_unix.go local_entry_linux.go \
        "$scratch/size/local_metadata_linux.go@$size_line" \
        local_policy_linux.go local_stream_unix.go "$scratch/operand/native_linux.go@$operand_line" <<EOF
local_metadata_linux.go:$size_bound:Postcondition might not hold
local_view_unix.go:$close_bound:Assert might fail
native_linux.go:$operand_line:Precondition of call rawLinuxOpenat2
EOF
}

mkdir "$scratch/math"
for width in 64 32; do
    set -- --backend SILICON --overflow --noassumeInjectivityOnInhale --include "$scratch"
    max_int=9223372036854775807
    if [ "$width" = 32 ]; then
        set -- "$@" --int32
        max_int=2147483647
    fi
    # Gobra has no bundled specification for the standard math package.
    printf 'package math\nconst MaxInt = %s\nconst MaxInt64 = 9223372036854775807\n' "$max_int" > "$scratch/math/math.gobra"
    negative_controls_passed=0
    verify_classifier "$@"
    verify_sources "$@"
    check_variants "$@" -i "$scratch/grammar.go" "$scratch/path_length.go" "$scratch/win_bounds.go" <<EOF
win_bounds.go:$record_bound:Postcondition might not hold.
win_bounds.go:$query_bound:Postcondition might not hold.
grammar.go:$bounds_line:Precondition of call might not hold.
path_length.go:$overflow_line:Expression may cause integer overflow.
EOF
    printf 'PASS [%s-bit] All %s negative controls rejected as expected\n' \
        "$width" "$negative_controls_passed"
done
