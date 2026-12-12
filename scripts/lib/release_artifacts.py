"""Shared CLI and agent kit build arguments and archive metadata."""

import gzip
import hashlib
import io
import stat
import tarfile
import zipfile
from pathlib import PurePosixPath


def build_command(version, commit, build_date, binary):
    ldflags = " ".join((
        "-s", "-w",
        f"-X github.com/kogriv/replan/internal/buildinfo.Version={version}",
        f"-X github.com/kogriv/replan/internal/buildinfo.Commit={commit}",
        f"-X github.com/kogriv/replan/internal/buildinfo.BuildDate={build_date}",
    ))
    return ("go", "build", "-trimpath", "-buildvcs=false", "-ldflags", ldflags, "-o", str(binary), "./cmd/replan")


def write_tar(path, members, mtime):
    with path.open("wb") as raw:
        with gzip.GzipFile(filename="", mode="wb", fileobj=raw, mtime=mtime, compresslevel=9) as zipped:
            with tarfile.open(fileobj=zipped, mode="w", format=tarfile.PAX_FORMAT) as archive:
                for source, name, mode in members:
                    data = b"" if source is None else source.read_bytes()
                    info = tarfile.TarInfo(name)
                    if source is None:
                        info.type = tarfile.DIRTYPE
                    info.size, info.mode, info.mtime = len(data), mode, mtime
                    info.uid = info.gid = 0
                    info.uname = info.gname = ""
                    archive.addfile(info, io.BytesIO(data))


def write_zip(path, members, mtime):
    # ZIP stores local time without a timezone. UTC and fixed permissions make
    # the byte stream independent of the machine running the release.
    from datetime import datetime, timezone
    stamp = datetime.fromtimestamp(max(mtime, 315532800), timezone.utc).timetuple()[:6]
    with zipfile.ZipFile(path, "w", compression=zipfile.ZIP_DEFLATED, compresslevel=9) as archive:
        for source, name, mode in members:
            directory = source is None
            info = zipfile.ZipInfo(str(PurePosixPath(name)) + ("/" if directory else ""), stamp)
            info.create_system = 3
            info.external_attr = ((stat.S_IFDIR if directory else stat.S_IFREG) | mode) << 16
            info.compress_type = zipfile.ZIP_DEFLATED
            archive.writestr(info, b"" if directory else source.read_bytes(), compress_type=zipfile.ZIP_DEFLATED, compresslevel=9)


def checksum(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()
