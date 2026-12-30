import os
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

from file_transfer import CHUNK, LIMIT, Receiver, source, transmit


class TransferTest(unittest.TestCase):
    def setUp(self):
        area = tempfile.TemporaryDirectory()
        self.addCleanup(area.cleanup)
        self.root = Path(area.name)
        env = patch.dict(os.environ, HOME=area.name)
        env.start()
        self.addCleanup(env.stop)
        self.r = Receiver(self.root / "Desktop", "user-7")
        self.addCleanup(self.r.close)

    def test_exact_bytes_and_no_replace(self):
        p = self.root / "Отчёт 💚.bin"
        for i in range(2):
            data = os.urandom(CHUNK * 2 + i)
            p.write_bytes(data)
            with source(p.as_uri()) as packet:
                transmit(self.r.accept, *packet)
            name = p.name if not i else "Отчёт 💚 (1).bin"
            saved = self.r.path / name
            self.assertEqual(saved.read_bytes(), data)
            self.assertEqual(saved.stat().st_mode & 0o777, 0o600)
        self.assertNotEqual((self.r.path / p.name).read_bytes(), data)

    def test_paths_and_symlinks(self):
        for name in (".env", "/", "../target", "C:\\bad.txt", "foo/bar", "bad\nname", "a" * 211):
            with self.assertRaises(ValueError):
                self.r.accept(dict(f="start", name=name, size=1))
        with self.assertRaises(ValueError):
            Receiver(self.root, "../someone")
        fake = self.root / "alias"
        fake.symlink_to(self.root)
        with self.assertRaises(OSError):
            Receiver(fake, "x")
        with self.assertRaises(OSError):
            with source(fake.as_uri()):
                self.fail("followed symlink")
        for uri in ("file:///etc/hosts", "file://elsewhere/1", (self.root / ".ssh/secret").as_uri()):
            with self.assertRaises(ValueError):
                with source(uri):
                    self.fail("untrusted path")
        outside = self.root / "original"
        outside.write_text("unchanged")
        (self.r.path / "copy").symlink_to(outside)
        self.r.accept(dict(f="start", name="copy", size=0))
        self.assertEqual(self.r.accept(dict(f="end")), "copy (1)")
        self.assertEqual(outside.read_text(), "unchanged")

    def test_limits_and_interrupted_stream(self):
        for size in (True, -1, LIMIT + 1):
            with self.assertRaises(ValueError):
                self.r.accept(dict(f="start", name="ok", size=size))
        for bad in (dict(f="end"), dict(f="chunk", data="@@@"), dict(f="chunk", data="YWJj")):
            self.r.accept(dict(f="start", name="sample", size=1))
            with self.assertRaises(ValueError):
                self.r.accept(bad)
            self.assertFalse(any(self.r.path.iterdir()))
        self.r.accept(dict(f="start", name="sample", size=CHUNK))
        self.r.accept(dict(f="abort"))
        self.assertFalse(any(self.r.path.iterdir()))

    def test_project_shortcut_only_at_the_known_destination(self):
        with tempfile.TemporaryDirectory() as external:
            project = Path(external) / "DataOps"
            project.mkdir()
            (project / "отчёт.csv").write_bytes(b"a,b")
            alias = self.root / "Desktop" / "DataOps"
            alias.symlink_to(project)
            with patch.dict("file_transfer.PROJECTS", DataOps=project):
                for location in (alias, project):
                    with source((location / "отчёт.csv").as_uri()) as (_, stream, _):
                        self.assertEqual(stream.read(), b"a,b")
                alias.unlink()
                alias.symlink_to(self.root)
                with self.assertRaises(OSError):
                    with source((alias / "отчёт.csv").as_uri()):
                        self.fail("unexpected shortcut")


if __name__ == "__main__":
    unittest.main()
