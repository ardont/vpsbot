#!/usr/bin/python3
"""On-demand UTF-8 text clipboard over an authenticated SSH stream."""
import json
import sys
import threading
import gi
gi.require_version("Gtk", "3.0")
gi.require_version("Gdk", "3.0")
from gi.repository import Gdk, GLib, Gtk

clipboard = Gtk.Clipboard.get(Gdk.SELECTION_CLIPBOARD)
MAX = 256 * 1024
remote = sys.argv[1:] == ["--remote"]


def send(data):
    print(json.dumps(data, ensure_ascii=False), flush=True)


def report(text):
    if not remote:
        status.set_text(text)


def transmit():
    value = clipboard.wait_for_text()
    if not value or len(value.encode()) > MAX:
        report("Нужен текст до 256 КБ")
        if remote:
            send(None)
        return
    send(value)
    report("Отправлено на машину")


def receive(value):
    if value is None:
        if remote:
            transmit()
        else:
            report("На машине нет текста до 256 КБ")
    elif isinstance(value, str) and len(value.encode()) <= MAX:
        clipboard.set_text(value, -1)
        clipboard.store()
        if remote:
            send(True)
        else:
            report("Скопировано на ноутбук")
    elif value is True:
        report("Можно вставлять на машине")
    return False


def reader():
    try:
        for line in sys.stdin:
            GLib.idle_add(receive, json.loads(line))
    finally:
        GLib.idle_add(Gtk.main_quit)


if not remote:
    window = Gtk.Window(title="Буфер Кариты")
    window.connect("destroy", Gtk.main_quit)
    window.set_border_width(8)
    box = Gtk.Box(orientation=Gtk.Orientation.VERTICAL, spacing=5)
    status = Gtk.Label(label="Скопируйте текст и выберите направление")
    for title, action in [("Ноутбук → машина", lambda _: transmit()),
                          ("Машина → ноутбук", lambda _: send(None))]:
        button = Gtk.Button(label=title)
        button.connect("clicked", action)
        box.add(button)
    box.add(status)
    window.add(box)
    window.show_all()

threading.Thread(target=reader, daemon=True).start()
Gtk.main()
