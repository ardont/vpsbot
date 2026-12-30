"""One private download directory per profile. No input frame can name a source path."""
import base64
import os
import re
import secrets
import stat
from contextlib import contextmanager
from pathlib import Path
from urllib.parse import unquote, urlsplit

LIMIT = 32 * 1024 * 1024
CHUNK = 48 * 1024
DIR = os.O_DIRECTORY | os.O_NOFOLLOW | os.O_RDONLY
PROJECTS = {"DataOps": Path("/workspace/DataOps"), "VPSBot": Path("/workspace/vpsbot")}


def filename(name):
    if (not isinstance(name, str) or not name or name.startswith(".") or name != name.strip()
            or re.search(r'[\\/:*?"<>|\x00-\x1f\x7f\u202a-\u202e\u2066-\u2069]', name)
            or len(name.encode()) > 210):
        raise ValueError("name")
    return name


def directory(root, profile):
    if not re.fullmatch(r"[a-zA-Z0-9_-]{1,70}", profile):
        raise ValueError("profile")
    fd = os.open(Path.home(), DIR)
    try:
        for part in root.relative_to(Path.home()).parts + ("Карита", profile):
            if part in ("", ".", ".."):
                raise ValueError("directory")
            try:
                os.mkdir(part, mode=0o700, dir_fd=fd)
            except FileExistsError:
                pass
            child = os.open(part, DIR, dir_fd=fd)
            os.close(fd)
            fd = child
        return fd
    except Exception:
        os.close(fd)
        raise


@contextmanager
def source(uri):
    # Only the local file manager supplies URIs. Never accept a path over the wire.
    url = urlsplit(uri)
    if url.scheme != "file" or url.netloc not in ("", "localhost") or url.query or url.fragment:
        raise ValueError("local only")
    path = Path(unquote(url.path, errors="strict"))
    root = Path.home()
    for label, project in PROJECTS.items():
        alias = Path.home() / "Desktop" / label
        if path.is_relative_to(alias) and alias.is_symlink() and alias.readlink() == project:
            path = project / path.relative_to(alias)
        if path.is_relative_to(project):
            root = project
            break
    parts = path.relative_to(root).parts
    if not parts or any(part.startswith(".") for part in parts):
        raise ValueError("hidden")
    name = filename(parts[-1])
    if root == PROJECTS["VPSBot"] and root.is_symlink():
        release = root.resolve(strict=True)
        if release.parent != root.parent / ".karita-releases" or not release.name.startswith("vpsbot."):
            raise ValueError("project")
        root = release
    fd = os.open(root, DIR)
    try:
        for part in parts[:-1]:
            child = os.open(part, DIR, dir_fd=fd)
            os.close(fd)
            fd = child
        raw = os.open(name, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK, dir_fd=fd)
    finally:
        os.close(fd)
    with os.fdopen(raw, "rb") as stream:
        info = os.fstat(raw)
        if not stat.S_ISREG(info.st_mode) or info.st_size > LIMIT:
            raise ValueError("regular files up to 32 MiB")
        yield name, stream, info.st_size


def transmit(send, name, stream, size):
    if not 0 <= size <= LIMIT:
        raise ValueError("size")
    send(dict(f="start", name=filename(name), size=size))
    left = size
    while left:
        data = stream.read(min(left, CHUNK))
        if not data:
            send(dict(f="abort"))
            raise ValueError("incomplete")
        send(dict(f="chunk", data=base64.b64encode(data).decode("ascii")))
        left -= len(data)
    send(dict(f="end"))


class Receiver:
    def __init__(self, root, profile):
        self.fd = directory(root, profile)
        self.path = root / "Карита" / profile
        self.temp = self.file = None
        self.count = self.total = 0

    def abort(self):
        if self.file is not None:
            self.file.close()
            self.file = None
        if self.temp:
            os.unlink(self.temp, dir_fd=self.fd)
            self.temp = None

    def close(self):
        self.abort()
        os.close(self.fd)

    def accept(self, msg):
        op = msg["f"]
        try:
            if op == "abort":
                self.abort()
                return
            if op == "start" and self.file is None:
                self.name = filename(msg["name"])
                self.left = msg["size"]
                if (type(self.left) is not int or not 0 <= self.left <= LIMIT
                        or self.total + self.left > 512 * 1024 * 1024 or self.count >= 256):
                    raise ValueError("limit")
                temp = ".part-" + secrets.token_hex(12)
                fd = os.open(temp, os.O_WRONLY | os.O_EXCL | os.O_CREAT, 0o600, dir_fd=self.fd)
                self.file, self.temp = os.fdopen(fd, "wb", buffering=0), temp
                self.count += 1
                self.total += self.left
                return
            if self.file is None:
                raise ValueError("no transfer")
            if op == "chunk":
                data = base64.b64decode(msg["data"], validate=True)
                if not 0 < len(data) <= min(self.left, CHUNK) or self.file.write(data) != len(data):
                    raise ValueError("chunk")
                self.left -= len(data)
                return
            if op != "end" or self.left:
                raise ValueError("incomplete")
            self.file.close()
            self.file = None
            file = Path(self.name)
            for i in range(1000):
                name = self.name if not i else f"{file.stem} ({i}){file.suffix}"
                try:
                    os.link(self.temp, name, src_dir_fd=self.fd, dst_dir_fd=self.fd, follow_symlinks=False)
                    self.abort()
                    return name
                except FileExistsError:
                    pass
            raise ValueError("collisions")
        except Exception:
            self.abort()
            raise
