#!/bin/sh
set -eu

work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT

set -- -c -tags gofs_mounts -o "$work/gofs.test"
if [ -n "${GOFS_COVER_DIR:-}" ]; then
    set -- "$@" -cover -coverpkg=./... -covermode=atomic
    for mode in mounts ordinary detached readonly subset masked; do
        mkdir "$GOFS_COVER_DIR/$mode"
    done
fi
go test "$@" ./native
for fs in ext4 xfs btrfs; do
    # A sparse 512 MiB image accommodates the XFS and Btrfs minimum sizes.
    truncate -s 512M "$work/$fs.img"
    if [ "$fs" = ext4 ]; then
        # A small block size also exercises a symlink limit below PATH_MAX.
        mkfs.ext4 -q -b 1024 "$work/$fs.img"
    else
        "mkfs.$fs" -q "$work/$fs.img"
    fi
    mkdir "$work/$fs"
done
mkdir "$work/tmpfs"

uid=$(id -u)
gid=$(id -g)
set -- unshare --mount --propagation private
if [ "$uid" != 0 ]; then
    set -- sudo "$@"
fi

# The mounts and their auto-clearing loop devices are released on namespace
# exit, including when fixture setup or the test binary fails.
"$@" sh -eu -s -- "$work" "$uid" "$gid" "${GOFS_COVER_DIR:-}" <<'MOUNTS'
work=$1 uid=$2 gid=$3 cover=$4
for fs in ext4 xfs btrfs; do
    mount -t "$fs" -o loop,nodev,nosuid "$work/$fs.img" "$work/$fs"
done
mount -t tmpfs -o size=16M,nodev,nosuid tmpfs "$work/tmpfs"
mkdir "$work/tmpfs/ramfs"
mount -t ramfs -o nodev,nosuid ramfs "$work/tmpfs/ramfs"
chown "$uid:$gid" "$work/ext4" "$work/xfs" "$work/btrfs" "$work/tmpfs" "$work/tmpfs/ramfs"
cd "$work"
mkdir ext4/shared tmpfs/shared
chown "$uid:$gid" ext4/shared
mount --bind ext4/shared tmpfs/shared

# Model a procfs layout on a different filesystem with root inode 1.
# The numbered entry crosses a mount even though its name is local.
mkdir -p tmpfs/thread-self/fd/7
chown "$uid:$gid" tmpfs/thread-self tmpfs/thread-self/fd
mount --bind ext4/shared tmpfs/thread-self/fd/7

# Put the layers on different filesystems so a writable reopen can
# change the file's reported device and inode during copy-up.
mkdir tmpfs/lower ext4/upper ext4/work overlay
printf original > tmpfs/lower/seed
chown "$uid:$gid" tmpfs/lower tmpfs/lower/seed ext4/upper
mount -t overlay -o lowerdir=tmpfs/lower,upperdir=ext4/upper,workdir=ext4/work,xino=off,nodev,nosuid overlay overlay
export GOFS_MOUNT_DIR="$work"
# Exercise native creation with a known umask in the test process.
umask 027
as_user() {
    setpriv --reuid="$uid" --regid="$gid" --clear-groups --bounding-set=-all "$@"
}

run_fixture() {
    export GOFS_PROC_MODE=$1
    shift
    tests="$*"
    pattern=$(printf '%s' "$tests" | tr ' ' '|')
    echo "mount profile=$GOFS_PROC_MODE kernel=$(uname -srmo)"
    set -- "$work/gofs.test" -test.timeout=90s -test.v "-test.run=^($pattern)$"
    if [ -n "$cover" ]; then
        set -- "$@" "-test.gocoverdir=$cover/$GOFS_PROC_MODE"
    fi
    if [ "$GOFS_PROC_MODE" = detached ]; then
        set -- unshare -Urnm "$@"
    fi
    # A Go test binary exits successfully even when its filter matches
    # nothing or a passing parent contains skipped subtests. Require each
    # named result, allowing older kernels to lack statx mount IDs.
    if ! output=$(as_user "$@"); then
        printf '%s\n' "$output" >&2
        exit 1
    fi
    printf '%s\n' "$output"
    printf '%s\n' "$output" | awk -v tests="$tests" '
        /^--- PASS: / { ran[$3] = 1 }
        /: statx mount IDs unavailable$/ { missingIDs = 1 }
        $1 == "---" && $2 == "SKIP:" {
            if (missingIDs && $3 == "TestLocalProcFDMountIdentity") {
                ran[$3] = 1
            } else {
                print "Skipped mount assertions for " $3 > "/dev/stderr"
                skipped = 1
            }
        }
        END {
            if (skipped) exit 1
            n = split(tests, names, " ")
            for (i = 1; i <= n; i++) {
                if (!ran[names[i]]) {
                    print "Missing mount assertions for " names[i] > "/dev/stderr"
                    exit 1
                }
            }
        }
    '
}

run_fixture mounts TestOpenLocalMounts TestOpenLocalMountsProcChecks TestOpenLocalMountsOverlayCopyUp
printf marker > seed
chown "$uid:$gid" seed
# Check mount IDs as well as the result of opening the pinned marker.
run_fixture ordinary TestProcMount TestLocalProcFDMountIdentity
if as_user unshare -Urnm true; then
    run_fixture detached TestProcMount TestLocalProcFDMountIdentity
else
    echo "SKIP detached procfs directory (user namespaces unavailable)"
fi
mount -t proc -o ro,nodev,nosuid,noexec proc /proc
run_fixture readonly TestProcMount
umount /proc

if mount -t proc -o subset=pid,nodev,nosuid,noexec proc /proc; then
    run_fixture subset TestProcMount
    umount /proc
else
    echo "SKIP subset (procfs subset=pid unavailable)"
fi

# Hide global metadata even on kernels without subset=pid. Restore access
# while the same unprivileged process still holds the view.
mount -t tmpfs -o ro,nodev,nosuid,noexec tmpfs /proc/sys
run_fixture masked TestProcMount &
child=$!
while [ ! -f ready ] && kill -0 "$child" 2>/dev/null; do
    sleep 0.05
done
umount /proc/sys
wait "$child"
MOUNTS
