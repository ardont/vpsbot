#!/usr/bin/python3
"""Run a single x11vnc instance on a private socket pair, never a TCP port."""
import fcntl
import os
import time
import selectors
import socket
import subprocess
import sys
from pathlib import Path

base = Path("/workspace/.karita-rdp")
os.chdir(base)
os.environ.update(DISPLAY=":77", XAUTHORITY=str(base / "Xauthority"),
                  LD_LIBRARY_PATH=str(base / "usr/lib/x86_64-linux-gnu"))
mode = sys.argv[1]
if mode not in ("control", "view"):
    sys.exit(2)
# Wake a stopped X session after the Cloud computer resumes.
with open("guest-start.lock", "a") as lock:
    fcntl.flock(lock, fcntl.LOCK_EX)
    if subprocess.run(["xdpyinfo"], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL).returncode:
        with open("guest-start.log", "ab") as log:
            subprocess.Popen(["bash", "start"], stdin=subprocess.DEVNULL,
                             stdout=log, stderr=log, start_new_session=True)
        for _ in range(24):
            time.sleep(.5)
            if subprocess.run(["xdpyinfo"], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL).returncode == 0:
                break
        else:
            sys.exit("XFCE display unavailable")
args = ["usr/bin/x11vnc", "-inetd", "-nopw", "-once", "-noremote", "-noclipboard", "-wait", "12", "-defer", "12", "-quiet"]
if mode == "view":
    args.append("-viewonly")
client, server = socket.socketpair()
with client, selectors.DefaultSelector() as selector:
    with server:
        process = subprocess.Popen(args, stdin=server, stdout=server)
    selector.register(client, selectors.EVENT_READ)
    selector.register(sys.stdin, selectors.EVENT_READ)
    try:
        while True:
            for key, _ in selector.select():
                data = os.read(key.fd, 65536)
                if not data:
                    sys.exit()
                if key.fileobj is client:
                    sys.stdout.buffer.write(data)
                    sys.stdout.buffer.flush()
                else:
                    client.sendall(data)
    finally:
        process.terminate()
        process.wait(timeout=4)
