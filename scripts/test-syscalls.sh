#!/bin/sh
set -eu

work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
export TZ=UTC LC_ALL=C GOFS_TIME_DIR="$work/time"
mkdir "$GOFS_TIME_DIR"
printf data > "$GOFS_TIME_DIR/file"
# Qualify the fixture outside strace and independently of the child's ABI.
touch -d '2040-01-02 03:04:05.123456789 UTC' "$GOFS_TIME_DIR/file"
stored=$(stat -c %y "$GOFS_TIME_DIR/file")
echo "kernel=$(uname -srmo) filesystem=$(stat -f -c %T "$work") $(go version) stored=$stored"
strace --version | head -1
if [ "$stored" != '2040-01-02 03:04:05.123456789 +0000' ]; then
    echo "filesystem did not preserve the time64 fixture" >&2
    exit 1
fi

# Inspect only the traced operations for the selected profile.
check_trace() {
    case "$1" in
        openat2)
            # Each pathname constructor opens / once before probing.
            # The borrowed-file constructor duplicates its input instead.
            # Check that each probe uses the descriptor just acquired.
            awk '
                /write\(1, "begin constructors/ { active = 1 }
                /write\(1, "end constructors/ { active = 0 }
                active && /open(at)?\(/ {
                    if (!/"\/", / || !/O_PATH/ || !/O_DIRECTORY/ || !/O_CLOEXEC/ || !/ = [0-9]+$/) exit 1
                    base = $NF
                    sequence = sequence "root "
                }
                active && /fcntl(64)?\(.*F_DUPFD_CLOEXEC/ {
                    if (!/ = [0-9]+$/) exit 1
                    base = $NF
                    sequence = sequence "duplicate "
                }
                active && /openat2\(/ {
                    if (!index($0, "openat2(" base ", \".\", ") || !/O_PATH/ || !/O_DIRECTORY/ || !/O_CLOEXEC/) exit 1
                    if (!/RESOLVE_NO_SYMLINKS/ || !/RESOLVE_BENEATH.*ENOSYS.*INJECTED/) exit 1
                    sequence = sequence "probe "
                }
                END { if (active || sequence != "root probe root probe duplicate probe ") exit 1 }
            '
            ;;
        statx)
            # Match each stat to its own open. The directory cursor can
            # reuse the descriptor number just released by Lstat.
            awk '
                /openat2\([0-9]+, "file", .*O_NOFOLLOW.* = [0-9]+$/ && /O_PATH/ { pin = $NF }
                /openat2\([0-9]+, "\.", .*O_DIRECTORY.* = [0-9]+$/ && !/O_PATH/ { dir = $NF }
                /statx\(.*AT_SYMLINK_NOFOLLOW.*ENOSYS.*INJECTED/ {
                    if (pin != "" && index($0, "statx(" pin ", \"\", ") && /AT_EMPTY_PATH/) pinned = 1
                    if (dir != "" && index($0, "statx(" dir ", \"file\", ")) child = 1
                }
                END { exit !(pinned && child) }
            '
            ;;
        fchmodat2)
            # The empty-path update must target the selected file.
            awk '
                /openat2\([0-9]+, "file", .*O_NOFOLLOW.* = [0-9]+$/ && /O_PATH/ { pin = $NF }
                /fchmodat2\(.*ENOSYS.*INJECTED/ {
                    if (pin != "" && index($0, "fchmodat2(" pin ", \"\", 0400, ") &&
                        /AT_EMPTY_PATH/ && /AT_SYMLINK_NOFOLLOW/) attempted = 1
                }
                END { exit !attempted }
            '
            ;;
        faccessat2)
            # Both renames must check the effective rights on a parent.
            awk '
                /faccessat2\([0-9]+, "\.", .*AT_EACCESS.*ENOSYS.*INJECTED/ && /W_OK/ && /X_OK/ { checks++ }
                END { exit (checks < 2) }
            '
            ;;
        renameat2)
            grep -Eq 'renameat2\([0-9]+, "file", [0-9]+, "other", RENAME_NOREPLACE\).*ENOSYS.*INJECTED'
            ;;
        open_tree|open_tree-public)
            # Follow each returned descriptor through the reopen.
            # A second lookup by name or through a different directory
            # could read the same bytes without using the checked entry.
            awk -v profile="$1" '
                /openat2\(.*"\.".*O_NOCTTY.*EINVAL.*INJECTED/ { steps = steps "probe " }
                /open(at2?)?\(.*"file",/ {
                    if (!/openat2\(/ || !/O_PATH/ || !/O_NOFOLLOW/ || !/ = [0-9]/) bad = 1
                    if (!/RESOLVE_BENEATH/ || !/RESOLVE_NO_SYMLINKS/) bad = 1
                    pin = $NF
                    steps = steps "pin "
                }
                /openat\(AT_FDCWD, "\/proc", .*O_PATH.* = [0-9]/ {
                    root = $NF
                    steps = steps "root "
                }
                /openat2\(.*"thread-self\/fd".*RESOLVE_NO_XDEV.* = [0-9]/ {
                    if (!index($0, "openat2(" root ", ") || !/RESOLVE_BENEATH/ || !/RESOLVE_NO_MAGICLINKS/) bad = 1
                    dir = $NF
                    entry = "(" dir ", \"" pin "\", "
                    steps = steps "dir "
                }
                /open_tree\(.*ENOSYS.*INJECTED/ {
                    if (!/open_tree\([0-9]+, "", / || !/AT_EMPTY_PATH/ || !/OPEN_TREE_CLONE/ || !/CLOEXEC/) bad = 1
                    if (profile == "open_tree") next
                    if (!index($0, "open_tree(" dir ", \"\",")) bad = 1
                    steps = steps "clone "
                }
                /openat2\(.*"[0-9]+".*RESOLVE_NO_XDEV.* = [0-9]/ {
                    if (!index($0, "openat2" entry) || !/O_NOFOLLOW/ || !/O_PATH/) bad = 1
                    if (!/RESOLVE_BENEATH/ || !/RESOLVE_NO_SYMLINKS/) bad = 1
                    steps = steps "check "
                }
                /openat\([0-9]+, "[0-9]+", .*O_NOCTTY.* = [0-9]/ {
                    if (!index($0, "openat" entry)) bad = 1
                    steps = steps "stream "
                }
                END {
                    one = "probe pin root dir clone check stream "
                    exit (bad || (profile == "open_tree-public" && steps != (one one)))
                }
            '
            ;;
    esac
}

profile() {
    label=$1 call=${1%-public} minimum=$2
    shift 2
    tests="$*"
    pattern=$(printf '%s' "$tests" | tr ' ' '|')
    for mode in normal missing; do
        echo "arch=$arch syscall=$call mode=$mode case=$tests"
        set -- "$work/gofs.test" -test.v -test.timeout=30s "-test.run=^($pattern)$"
        if [ -n "${GOFS_COVER_DIR:-}" ]; then
            data="$GOFS_COVER_DIR/$arch-$label-$mode"
            mkdir "$data"
            set -- "$@" "-test.gocoverdir=$data"
        fi
        export GOFS_MISSING=
        if [ "$mode" = missing ]; then
            export GOFS_MISSING="$call"
            : > "$work/trace"
            trace=$call
            if [ "$call" = openat2 ]; then
                trace=open,openat,openat2,write,fcntl,fcntl64
            elif [ "$call" = fchmodat2 ] || [ "$call" = statx ]; then
                trace=$call,openat2
            elif [ "$label" = open_tree-public ]; then
                # After one directory bind, each Open uses openat2 for
                # the probe, pin, procfs directory and numbered entry.
                # Emulate kernels that reject OPENAT2_REGULAR at the probe.
                trace=open_tree,openat2,openat,open
                set -- -e inject=openat2:error=EINVAL:when=2..6+4 "$@"
            fi
            set -- strace -f -o "$work/trace" -e signal=none -e "trace=$trace" -e "inject=$call:error=ENOSYS" "$@"
        fi
        if ! "$@" > "$work/log" 2>&1; then
            cat "$work/log" >&2
            if [ "$mode" = missing ]; then
                cat "$work/trace" >&2
            fi
            exit 1
        fi
        cat "$work/log"
        for test in $tests; do
            if ! grep -q "^--- PASS: $test " "$work/log" || grep -q -- '--- SKIP:' "$work/log"; then
                echo "missing or skipped assertions for $test" >&2
                exit 1
            fi
        done
        if [ "$mode" = missing ]; then
            if ! check_trace "$label" < "$work/trace"; then
                cat "$work/trace" >&2
                echo "unexpected syscall trace for $arch $label" >&2
                exit 1
            fi
            count=$(awk -v call="$call" 'index($0, call "(") && /ENOSYS.*INJECTED/ { n++ } END { print n+0 }' "$work/trace")
            echo "arch=$arch syscall=$call injections=$count skips=0 case=$tests"
            if [ "$count" -lt "$minimum" ]; then
                echo "expected at least $minimum injections" >&2
                exit 1
            fi
        fi
    done
}

for arch in amd64 386; do
    set -- -c -tags gofs_profiles -o "$work/gofs.test"
    if [ -n "${GOFS_COVER_DIR:-}" ]; then
        set -- "$@" -cover -coverpkg=./... -covermode=atomic
    fi
    GOARCH=$arch CGO_ENABLED=0 go test "$@" ./native
    profile openat2 3 TestLinuxProfileOpenat2
    profile statx 2 TestLinuxProfileStatx
    if [ "$arch" = amd64 ]; then
        profile open_tree-public 2 TestLinuxProfileOpenTree
        profile open_tree 3 TestLocalPinnedReopen TestLocalProcFDMountIdentity
        profile fchmodat2 1 TestLinuxProfileFchmodat2
        profile faccessat2 2 TestLinuxProfileFaccessat2
        profile renameat2 1 TestLinuxProfileRenameat2
    fi
done
