"""Rebuild the independent Python fixtures with python3 generate.py."""
import gzip
import io
from pathlib import Path
import stat
import tarfile
import zipfile

base = Path(__file__).parent
with tarfile.open(base / "empty.tar", "w") as archive:
    pass
with zipfile.ZipFile(base / "empty.zip", "w") as archive:
    pass

# Both regular files cross the 32 KiB read boundary. The ZIP uses
# Deflate for the readme and Store for the logo.
tree = [
    ("docs/readme", b"abcde" * 8000, stat.S_IFREG),
    ("docs/", b"", stat.S_IFDIR),
    ("assets/logo", b"logo" * 10000, stat.S_IFREG),
    ("empty/", b"", stat.S_IFDIR),
    ("link", b"/docs/readme", stat.S_IFLNK),
    ("fifo", b"", stat.S_IFIFO),
]

with tarfile.open(base / "tree.tar", "w", format=tarfile.PAX_FORMAT) as archive:
    for name, data, kind in tree:
        item = tarfile.TarInfo(name)
        item.type = {stat.S_IFREG: tarfile.REGTYPE, stat.S_IFDIR: tarfile.DIRTYPE,
                     stat.S_IFLNK: tarfile.SYMTYPE, stat.S_IFIFO: tarfile.FIFOTYPE}[kind]
        item.mode = 0o640
        item.mtime = 1700000000.25
        if kind == stat.S_IFLNK:
            item.linkname = data.decode()
        else:
            item.size = len(data)
        archive.addfile(item, io.BytesIO(data))
for stem in ("tree", "empty"):
    tar = (base / (stem + ".tar")).read_bytes()
    (base / (stem + ".tar.gz")).write_bytes(gzip.compress(tar, mtime=0))


class Stream(io.BytesIO):
    def seek(self, *args):
        raise io.UnsupportedOperation


out = Stream()
with zipfile.ZipFile(out, "w") as archive:
    for name, data, kind in tree:
        item = zipfile.ZipInfo(name)
        item.create_system = 3
        item.external_attr = (kind | 0o640) << 16
        if name != "assets/logo":
            item.compress_type = zipfile.ZIP_DEFLATED
        with archive.open(item, "w", force_zip64=True) as f:
            f.write(data)
(base / "tree.zip").write_bytes(out.getvalue())
