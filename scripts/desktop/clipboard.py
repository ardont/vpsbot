#!/usr/bin/python3
"""Transfer explicit clipboard selections through the authenticated desktop channel."""
import getpass
import io
import json
import os
import re
import runpy
import subprocess
import sys
import threading
import time
from pathlib import Path
import gi
gi.require_version("Gtk", "3.0")
gi.require_version("Gdk", "3.0")
from gi.repository import Gdk, GLib, Gtk

files = runpy.run_path(str(Path(__file__).with_name("file_transfer.py")))
clipboard = Gtk.Clipboard.get(Gdk.SELECTION_CLIPBOARD)
MAX = 256 * 1024
remote = sys.argv[1:] == ["--remote"]
last = pending = incoming = None
chooser = None
manual = auto_receive = False
writing = threading.Lock()
sending = threading.Lock()


def send(data):
    with writing:
        print(json.dumps(data, ensure_ascii=False), flush=True)


def report(text):
    if not remote:
        GLib.idle_add(status.set_text, text)


def problem(text):
    if remote:
        send(dict(f="error", message=text))
    else:
        report(text)


def transfer(uris, png):
    if not sending.acquire(False):
        problem("Дождитесь окончания передачи.")
        return
    try:
        if png is not None:
            files["transmit"](send, time.strftime("Снимок %Y-%m-%d %H-%M-%S.png"), io.BytesIO(png), len(png))
        for uri in uris:
            try:
                with files["source"](uri) as (name, stream, size):
                    report("Отправка · " + name)
                    files["transmit"](send, name, stream, size)
            except (OSError, ValueError):
                send(dict(f="abort"))
                problem("Проверьте размер и путь. Выберите обычный файл до 32 МБ в домашней папке или проекте.")
    finally:
        sending.release()
        if remote:
            send(dict(f="done"))


def start_transfer(uris, png=None):
    if len(uris) > 16 or (png and len(png) > files["LIMIT"]):
        problem("До 16 файлов за раз и до 32 МБ каждый.")
        return
    threading.Thread(target=transfer, args=(uris, png), daemon=True).start()


def pick_files():
    global chooser
    if chooser:
        chooser.present()
        return
    if sending.locked():
        problem("Дождитесь окончания передачи.")
        return

    def selected(dialog, response):
        global chooser
        uris = dialog.get_uris() if response == Gtk.ResponseType.ACCEPT else []
        chooser = None
        dialog.destroy()
        if uris:
            start_transfer(uris)
        elif remote:
            send(dict(f="cancel"))

    chooser = Gtk.FileChooserDialog(title="Карита · Выберите файлы",
                                    action=Gtk.FileChooserAction.OPEN)
    chooser.add_buttons("Отмена", Gtk.ResponseType.CANCEL,
                        "Скачать" if remote else "Отправить", Gtk.ResponseType.ACCEPT)
    chooser.set_select_multiple(True)
    chooser.set_local_only(True)
    chooser.set_current_folder(str(Path.home() / "Desktop" if remote else downloads))
    chooser.set_default_response(Gtk.ResponseType.ACCEPT)
    chooser.set_keep_above(True)
    chooser.connect("response", selected)
    chooser.show_all()
    chooser.present()


def selection():
    uris = clipboard.wait_for_uris() or []
    if not uris:
        data = clipboard.wait_for_contents(Gdk.Atom.intern("x-special/gnome-copied-files", False))
        if data and data.get_data():
            uris = data.get_data().decode("utf-8", "replace").splitlines()[1:]
    return uris


def transmit():
    global last
    if incoming:
        uris, png = selection(), None
        if not uris and clipboard.wait_is_image_available():
            image = clipboard.wait_for_image()
            if image:
                if image.get_width() * image.get_height() > 16000000:
                    problem("Слишком большое изображение. Скопируйте сам файл.")
                    return
                png = image.save_to_bufferv("png", [], [])[1]
        if uris or png:
            start_transfer(uris, png)
            return
    value = clipboard.wait_for_text()
    if not value or len(value.encode()) > MAX:
        report("Скопируйте файл или текст до 256 КБ")
        if remote:
            send(None)
        return
    last = value
    send(value)
    report("Отправлено на машину")


def receive(value):
    global last, pending, manual
    if isinstance(value, dict):
        op = value.get("f")
        if op == "pick" and remote and incoming:
            pick_files()
        elif op == "open" and remote and incoming:
            try:
                if not os.path.samestat(incoming.path.lstat(), os.fstat(incoming.fd)):
                    raise ValueError("directory changed")
                subprocess.Popen(["thunar", str(incoming.path)], stdin=subprocess.DEVNULL,
                                 stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
            except (OSError, ValueError):
                problem("Не удалось открыть папку. Проверьте папку «Карита» на рабочем столе.")
        elif op == "cancel" and not remote:
            manual = False
            report("Выбор отменён")
        elif op == "offer" and not remote and sync.get_active() and focused():
            send(None)
        elif op == "saved" and not remote:
            report("На машине · " + value.get("name", ""))
        elif op == "error" and not remote:
            manual = False
            report(value.get("message", "Ошибка передачи"))
    elif value is None:
        if remote:
            transmit()
        else:
            manual = False
            report("Скопируйте на машине файл, изображение или текст")
    elif isinstance(value, str) and len(value.encode()) <= MAX and "\0" not in value:
        if not remote and not sync.get_active() and not manual:
            return False
        manual = False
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
    global pending, last
    # Prefer file-manager URIs over the plain text representation of their paths.
    if clip.wait_is_uris_available() or clip.wait_is_target_available(Gdk.Atom.intern("x-special/gnome-copied-files", False)) or clip.wait_is_image_available():
        pending = last = None
        if remote and incoming:
            send(dict(f="offer"))
        elif not remote:
            if upload.get_active():
                pending = True
            else:
                report("Файл готов · нажмите «На машину»")
        return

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


def focused():
    try:
        focus = subprocess.check_output(["xdotool", "getwindowfocus", "getwindowpid"],
                                         stderr=subprocess.DEVNULL, timeout=1)
    except (OSError, subprocess.SubprocessError):
        return False
    return focus.strip() == client.encode()


def on_focus():
    global pending
    if pending and focused():
        previous, pending = pending, None
        if previous is True and upload.get_active():
            transmit()
        elif isinstance(previous, str) and sync.get_active():
            send(previous)
    return True


def reader():
    global incoming, manual
    failed = False
    try:
        for line in sys.stdin:
            if len(line) > 2 * 1024 * 1024:
                break
            value = json.loads(line)
            if isinstance(value, dict):
                op = value.get("f")
                if remote and op == "profile" and not incoming:
                    try:
                        incoming = files["Receiver"](Path.home() / "Desktop", value["name"])
                        send(dict(f="ready", name=value["name"]))
                    except (OSError, ValueError, KeyError):
                        problem("Не удалось создать личную папку.")
                    continue
                if not remote and op == "done":
                    manual = False
                    continue
                if op in ("start", "chunk", "end", "abort"):
                    if op == "start":
                        failed = False
                        if not remote and not (manual or auto_receive):
                            failed = True
                    if not incoming or failed:
                        continue
                    try:
                        saved = incoming.accept(value)
                        if saved and remote:
                            send(dict(f="saved", name=saved))
                        elif saved:
                            report("Сохранено · " + saved)
                    except (OSError, ValueError, KeyError, TypeError):
                        failed = True
                        problem("Не удалось сохранить файл. Проверьте имя, размер и место.")
                    continue
            GLib.idle_add(receive, value)
    finally:
        if incoming:
            incoming.close()
        GLib.idle_add(Gtk.main_quit)


if not remote:
    client = sys.argv[1] if len(sys.argv) > 1 else ""
    profile = re.sub("[^A-Za-z0-9_-]", "_", getpass.getuser())[:64] or "owner"
    downloads = Path(GLib.get_user_special_dir(GLib.UserDirectory.DIRECTORY_DOWNLOAD) or Path.home() / "Downloads")
    if not downloads.is_relative_to(Path.home()):
        downloads = Path.home() / "Downloads"
    incoming = files["Receiver"](downloads, profile)
    send(dict(f="profile", name=profile))

    def fetch(_):
        global manual
        manual = True
        send(None)

    def pick_remote(_):
        global manual
        manual = True
        report("Выберите файлы в окне на удалённом столе")
        send(dict(f="pick"))

    def toggle(button):
        global pending, auto_receive
        pending = None
        auto_receive = sync.get_active()
        if button == sync:
            report("Копируйте через Ctrl+C" if auto_receive else "Передавайте кнопками")
        else:
            report("Файлы будут отправляться при входе в RDP" if button.get_active() else "Для отправки файла нажмите «На машину»")

    window = Gtk.Window(title="Буфер Кариты")
    window.connect("destroy", Gtk.main_quit)
    window.set_border_width(12)
    box = Gtk.Box(orientation=Gtk.Orientation.VERTICAL, spacing=7)
    status = Gtk.Label(label="Скопируйте текст или файл")
    status.set_max_width_chars(40)
    status.set_line_wrap(True)
    sync = Gtk.CheckButton(label="Автообмен текстом и приём файлов")
    sync.connect("toggled", toggle)
    sync.set_active(bool(client))
    box.add(sync)
    upload = Gtk.CheckButton(label="Отправлять файлы при переходе в RDP")
    upload.connect("toggled", toggle)
    box.add(upload)
    for title, action in [("Выбрать на ноутбуке", lambda _: pick_files()),
                          ("Выбрать на машине", pick_remote),
                          ("Открыть папку на машине", lambda _: send(dict(f="open"))),
                          ("Открыть на ноутбуке · " + profile, lambda _: subprocess.Popen(["xdg-open", str(incoming.path)], stdout=subprocess.DEVNULL)),
                          ("На машину", lambda _: transmit()), ("С машины", fetch)]:
        button = Gtk.Button(label=title)
        button.connect("clicked", action)
        box.add(button)
    internet = Gtk.LinkButton.new_with_label("https://www.google.com/", "Интернет на ноутбуке ↗")
    internet.set_tooltip_text("Открыть браузер ноутбука. Скопируйте нужный текст и вернитесь к столу.")
    box.add(internet)
    box.add(status)
    window.add(box)
    window.set_focus_on_map(False)
    window.show_all()
    GLib.timeout_add(110, on_focus)
clipboard.connect("owner-change", changed)
threading.Thread(target=reader, daemon=True).start()
Gtk.main()
