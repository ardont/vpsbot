#!/usr/bin/python3
"""Private XFCE desktop. Only an authenticated gateway can reach the Unix socket."""
import fcntl
import os
import re
import selectors
import socket
import subprocess as sp
import sys
import time
from pathlib import Path

BASE = Path("/workspace/.karita-rdp")
STATE = Path("/workspace/.karita-desks")
NULL = sp.DEVNULL


def setup():
    STATE.mkdir(mode=0o700, exist_ok=True)
    if STATE.is_symlink() or STATE.stat().st_uid != os.getuid() or os.getuid() == 0:
        sys.exit("Run setup as the cloud desktop owner")
    STATE.chmod(0o700)
    (STATE / "passwd").write_text(
        "root:x:0:0:root:/root:/bin/false\n"
        f"desk:x:{os.getuid()}:{os.getgid()}:Desk:/home/desk:/bin/bash\n")
    (STATE / "group").write_text(f"root:x:0:\ndesk:x:{os.getgid()}:\n")
    (STATE / "hosts").write_text("127.0.0.1 localhost karita-1 karita-2\n")
    if not (STATE / "machine-id").exists():
        (STATE / "machine-id").write_text(os.urandom(16).hex() + "\n")


def stop(child):
    if child.poll() is None:
        child.terminate()
        try:
            child.wait(timeout=2)
        except sp.TimeoutExpired:
            child.kill()
            child.wait()


def shortcuts(base):
    root = Path.home() / "Desktop"
    root.mkdir(exist_ok=True)
    env = "env LANG=ru_RU.UTF-8 LC_ALL=ru_RU.UTF-8 LANGUAGE=ru:en"
    gui = base / "app/usr/lib/chatgpt/ChatGPT"
    icons = [
        ("Karita-Codex", "Codex CLI · Терминал", "utilities-terminal",
         f"{env} xfce4-terminal --disable-server --hold --title=Codex -x {base}/codex-cli/bin/codex"),
        ("Karita-Files", "Мои файлы", "folder", f"{env} thunar {root}/Карита"),
    ]
    (root / "Карита").mkdir(mode=0o700, exist_ok=True)
    if base == BASE and (base / "internet.py").is_file():
        icons.append(("Karita-Internet", "Интернет · Проверить доступ", "web-browser",
                      f"{env} /usr/bin/python3 -I {base}/internet.py"))
    if gui.is_file():
        icons.append(("Karita-ChatGPT", "ChatGPT · Codex", base / "app/usr/share/pixmaps/chatgpt.png",
                      f"{env} {gui} --lang=ru"))
    for stem, label, icon, cmd in icons:
        file = root / (stem + ".desktop")
        if file.is_symlink():
            continue
        if file.exists():
            if stem != "Karita-Codex" or not file.is_file() or file.stat().st_size > 512:
                continue
            old = f"Exec=xfce4-terminal --hold --title=Codex -x {base}/codex-cli/bin/codex"
            if old not in file.read_text(errors="replace").splitlines():
                continue
        tmp = root / ("." + os.urandom(10).hex())
        with tmp.open("x") as f:
            f.write(f"[Desktop Entry]\nType=Application\nName={label}\n"
                    f"Icon={icon}\nTerminal=false\nExec={cmd}\n")
        tmp.chmod(0o700)
        tmp.replace(file)


def inside():
    # The listening socket is inherited. No host paths for other seats are mounted.
    listener = socket.socket(fileno=0)
    env = dict(os.environ, LD_LIBRARY_PATH="/opt/rdp/lib/x86_64-linux-gnu")
    display = os.environ["DISPLAY"]
    Path("/run/user").mkdir(mode=0o700, exist_ok=True)
    Path("/tmp/.X11-unix").mkdir(mode=0o700, exist_ok=True)
    Path(os.environ["XAUTHORITY"]).touch(mode=0o600)
    sp.run(["xauth", "add", display, ".", os.urandom(16).hex()], check=True, stdin=NULL)
    x = sp.Popen(["/opt/rdp/bin/Xvfb", display, "-screen", "0", "1600x900x24",
                  "-noreset", "-nolisten", "tcp", "-auth", os.environ["XAUTHORITY"]], stdin=NULL, env=env)
    for _ in range(100):
        if sp.run(["xdpyinfo"], stdin=NULL, stdout=NULL, stderr=NULL).returncode == 0:
            break
        if x.poll() is not None:
            sys.exit("Display failed")
        time.sleep(.1)
    else:
        sys.exit("Display timeout")
    sp.run(["xset", "s", "off"], stdin=NULL, check=True)
    sp.run(["setxkbmap", "-layout", "us,ru", "-option", "grp:alt_shift_toggle"], stdin=NULL, check=True)
    # Create shortcuts inside the namespace, never by following guest paths on the host.
    shortcuts(Path("/opt"))
    desktop = sp.Popen(["dbus-run-session", "--", "xfce4-session"], stdin=NULL, stdout=NULL)
    listener.settimeout(1)
    viewer = clipboard = None
    while x.poll() is None and desktop.poll() is None:
        try:
            client, _ = listener.accept()
        except socket.timeout:
            continue
        with client:
            client.settimeout(2)
            try:
                channel = client.recv(1)
            except OSError:
                continue
            client.settimeout(None)
            if channel == b"C":
                if clipboard:
                    stop(clipboard)
                clipboard = sp.Popen(["/usr/bin/python3", "-I", "/opt/clipboard.py", "--remote"],
                                     stdin=client, stdout=client, stderr=NULL)
                continue
            if channel != b"V":
                continue
            if viewer:
                stop(viewer)
            viewer = sp.Popen(["/opt/rdp/bin/x11vnc", "-inetd", "-nopw", "-once",
                               "-noremote", "-noclipboard", "-wait", "12", "-defer", "12", "-quiet"], env=env,
                              stdin=client, stdout=client, stderr=NULL)


def serve(uid, seat, path):
    if not re.fullmatch("[1-9][0-9]{0,18}", uid) or seat not in ("1", "2"):
        sys.exit("Invalid seat")
    # Keep all host-side locks, sockets and configuration outside writable homes.
    home = STATE / ("member-" + uid)
    home.mkdir(mode=0o700, exist_ok=True)
    if home.is_symlink() or not home.is_dir():
        sys.exit("Invalid profile")
    lock = open(STATE / ("member-" + uid + ".lock"), "a")
    fcntl.flock(lock, fcntl.LOCK_EX)
    opts = ["bwrap", "--unshare-all", "--unshare-user", "--unshare-net", "--unshare-pid",
            "--die-with-parent", "--new-session", "--clearenv", "--cap-drop", "ALL",
            "--hostname", "karita-" + seat, "--proc", "/proc", "--dev", "/dev",
            "--tmpfs", "/tmp", "--tmpfs", "/run", "--tmpfs", "/var/tmp",
            "--symlink", "usr/bin", "/bin", "--symlink", "usr/lib", "/lib",
            "--symlink", "usr/lib64", "/lib64", "--symlink", "usr/sbin", "/sbin",
            "--ro-bind", "/usr", "/usr", "--ro-bind", str(BASE / "usr"), "/opt/rdp",
            "--ro-bind", str(BASE / "codex-cli"), "/opt/codex-cli",
            "--ro-bind", str(BASE / "file_transfer.py"), "/opt/file_transfer.py",
            "--ro-bind", str(BASE / "clipboard.py"), "/opt/clipboard.py",
            "--ro-bind", str(Path(__file__).resolve()), "/opt/desk.py",
            "--bind", str(home), "/home/desk", "--chdir", "/home/desk"]
    if (BASE / "app/usr/lib/chatgpt/ChatGPT").is_file():
        opts += ["--ro-bind", str(BASE / "app"), "/opt/app"]
    for entry in ("alternatives", "fonts", "gtk-3.0", "xdg", "ld.so.cache", "dbus-1",
                  "os-release", "ssl/certs", "X11", "inputrc", "bash.bashrc", "mime.types",
                  "nsswitch.conf", "chromium", "localtime", "magic", "magic.mime"):
        source = "/etc/" + entry
        if Path(source).exists():
            opts += ["--ro-bind", source, source]
    for name in ("passwd", "group", "hosts", "machine-id"):
        opts += ["--ro-bind", str(STATE / name), "/etc/" + name]
    for key, value in dict(USER="desk", LOGNAME="desk", HOME="/home/desk", SHELL="/bin/bash",
                           LANG="ru_RU.UTF-8", LC_ALL="ru_RU.UTF-8", LANGUAGE="ru:en",
                           PATH="/opt/codex-cli/bin:/usr/local/bin:/usr/bin:/bin", TZ="Europe/Moscow",
                           DISPLAY=":8" + seat, XAUTHORITY="/run/authority",
                           XDG_RUNTIME_DIR="/run/user", XDG_CURRENT_DESKTOP="XFCE",
                           XDG_SESSION_TYPE="x11").items():
        opts += ["--setenv", key, value]
    with socket.socket(socket.AF_UNIX) as listener:
        listener.bind(str(path))
        listener.listen(2)
        try:
            child = sp.Popen(opts + ["--", "/usr/bin/python3", "-I", "/opt/desk.py", "inside"],
                             stdin=listener, stdout=NULL, cwd="/")
            try:
                with selectors.DefaultSelector() as selector:
                    selector.register(sys.stdin, selectors.EVENT_READ)
                    while child.poll() is None:
                        if selector.select(1):
                            break
            finally:
                stop(child)
        finally:
            path.unlink(missing_ok=True)


def connect(path, channel):
    with socket.socket(socket.AF_UNIX) as sock, selectors.DefaultSelector() as selector:
        for _ in range(160):
            try:
                sock.connect(str(path))
                break
            except (FileNotFoundError, ConnectionRefusedError):
                time.sleep(.1)
        else:
            sys.exit("Desk not ready")
        sock.sendall(channel)
        selector.register(sock, selectors.EVENT_READ)
        selector.register(sys.stdin, selectors.EVENT_READ)
        while True:
            for key, _ in selector.select():
                data = os.read(key.fd, 65536)
                if not data:
                    return
                if key.fileobj is sock:
                    sys.stdout.buffer.write(data)
                    sys.stdout.buffer.flush()
                else:
                    sock.sendall(data)


if __name__ == "__main__":
    os.umask(0o077)
    if sys.argv[1:] == ["setup"]:
        setup()
        shortcuts(BASE)
    elif sys.argv[1:] == ["inside"]:
        inside()
    elif len(sys.argv) in (3, 5) and re.fullmatch("[a-f0-9]{48}", sys.argv[2]):
        address = STATE / (sys.argv[2] + ".sock")
        if sys.argv[1] == "serve" and len(sys.argv) == 5:
            serve(sys.argv[3], sys.argv[4], address)
        elif sys.argv[1] in ("join", "clip") and len(sys.argv) == 3:
            connect(address, b"C" if sys.argv[1] == "clip" else b"V")
        else:
            sys.exit(64)
    else:
        sys.exit(64)
