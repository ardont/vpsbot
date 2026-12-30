#!/usr/bin/python3
"""UTF-8 text via the authenticated session. Never send the pre-login clipboard."""
import json
import subprocess
import sys
import threading
import gi
gi.require_version("Gtk", "3.0")
gi.require_version("Gdk", "3.0")
from gi.repository import Gdk, GLib, Gtk

clipboard = Gtk.Clipboard.get(Gdk.SELECTION_CLIPBOARD)
MAX = 256 * 1024
remote = sys.argv[1:] == ["--remote"]
last = None
pending = None


def send(data):
    print(json.dumps(data, ensure_ascii=False), flush=True)


def report(text):
    if not remote:
        status.set_text(text)


def transmit():
    global last
    value = clipboard.wait_for_text()
    if not value or len(value.encode()) > MAX:
        report("Нужен текст до 256 КБ")
        if remote:
            send(None)
        return
    last = value
    send(value)
    report("Отправлено на машину")


def receive(value):
    global last, pending
    if value is None:
        if remote:
            transmit()
        else:
            report("На машине нет текста до 256 КБ")
    elif isinstance(value, str) and len(value.encode()) <= MAX and "\0" not in value:
        if not remote and not sync.get_active() and not manual[0]:
            return False
        if not remote:
            manual[0] = False
        last, pending = value, None
        clipboard.set_text(value, -1)
        clipboard.store()
        if remote:
            send(True)
        else:
            report("Скопировано на ноутбук")
    elif value is True:
        report("Можно вставлять на машине")
    return False


def changed(clip, _event):
    def ready(_clip, value):
        global pending, last
        if not value or len(value.encode()) > MAX:
            pending = last = None
        elif value != last:
            last = value
            if remote:
                send(value)
            elif sync.get_active():
                pending = value
    clip.request_text(ready)


def on_focus():
    global pending
    if pending and sync.get_active():
        # A newly copied local value only leaves the laptop when its desktop
        # window gets focus. Never poll or send the initial clipboard.
        try:
            focus = subprocess.check_output(["xdotool", "getwindowfocus", "getwindowpid"],
                                             stderr=subprocess.DEVNULL, timeout=1)
        except (OSError, subprocess.SubprocessError):
            return True
        if focus.strip() == client.encode():
            send(pending)
            pending = None
    return True


def reader():
    try:
        for line in sys.stdin:
            if len(line) > 2 * 1024 * 1024:
                break
            GLib.idle_add(receive, json.loads(line))
    finally:
        GLib.idle_add(Gtk.main_quit)


if not remote:
    client = sys.argv[1] if len(sys.argv) > 1 else ""
    manual = [False]
    def fetch(_):
        manual[0] = True
        send(None)
    def toggle(button):
        global pending
        pending = None
        report("Новый текст при переходе в RDP" if button.get_active() else "Только кнопками")
    window = Gtk.Window(title="Буфер Кариты")
    window.connect("destroy", Gtk.main_quit)
    window.set_border_width(10)
    box = Gtk.Box(orientation=Gtk.Orientation.VERTICAL, spacing=6)
    status = Gtk.Label(label="Новый текст при переходе в RDP")
    sync = Gtk.CheckButton(label="Автообмен текстом · Ctrl+C / Ctrl+V")
    sync.connect("toggled", toggle)
    sync.set_active(bool(client))
    box.add(sync)
    for title, action in [("Ноутбук → машина", lambda _: transmit()), ("Машина → ноутбук", fetch)]:
        button = Gtk.Button(label=title)
        button.connect("clicked", action)
        box.add(button)
    box.add(status)
    window.add(box)
    window.set_focus_on_map(False)
    window.show_all()
    GLib.timeout_add(110, on_focus)
clipboard.connect("owner-change", changed)
threading.Thread(target=reader, daemon=True).start()
Gtk.main()
