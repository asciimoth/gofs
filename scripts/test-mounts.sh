#!/bin/sh
set -eu

work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT

go test -c -tags gofs_mounts -o "$work/gofs.test" .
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
"$@" sh -eu -s -- "$work" "$uid" "$gid" <<'MOUNTS'
work=$1 uid=$2 gid=$3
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
exec setpriv --reuid="$uid" --regid="$gid" --clear-groups \
    "$work/gofs.test" -test.v -test.run '^TestOpenLocalMounts'
MOUNTS
