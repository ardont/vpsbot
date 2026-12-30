#!/usr/bin/python3
"""Check the owner's actual HTTPS route. No background service or proxy changes."""
from concurrent.futures import ThreadPoolExecutor
import subprocess

SITES = (("Google", "www.google.com"), ("Bing", "www.bing.com"),
         ("GitHub", "github.com"), ("ChatGPT", "chatgpt.com"))


def probe(host):
    try:
        result = subprocess.run(
            ["curl", "-q", "--silent", "--max-time", "8", "--output", "/dev/null",
             "--write-out", "%{http_connect} %{http_code}", "https://" + host + "/"],
            stdout=subprocess.PIPE, text=True, timeout=10)
        tunnel, status = result.stdout.split()
    except (OSError, ValueError, subprocess.TimeoutExpired):
        return "Не удалось проверить"
    if tunnel == "403":
        return "Ограничено средой"
    if result.returncode == 60:
        return "Ошибка сертификата"
    if result.returncode or status == "000":
        return "Нет соединения"
    return "Доступен" if status.startswith(("2", "3")) else "Ответ сайта " + status


def main():
    import gi
    gi.require_version("Gtk", "3.0")
    from gi.repository import GLib, Gtk

    window = Gtk.Window(title="Карита · Интернет")
    window.set_border_width(22)
    window.set_position(Gtk.WindowPosition.CENTER)
    window.connect("destroy", Gtk.main_quit)
    grid = Gtk.Grid(column_spacing=28, row_spacing=12)
    window.add(grid)
    grid.attach(Gtk.Label(label="Сайты на этой машине", xalign=0), 0, 0, 2, 1)
    labels = {}
    for index, (title, host) in enumerate(SITES, start=1):
        site = Gtk.LinkButton.new_with_label("https://" + host + "/", title + " ↗")
        site.set_halign(Gtk.Align.START)
        grid.attach(site, 0, index, 1, 1)
        labels[host] = Gtk.Label(xalign=0)
        grid.attach(labels[host], 1, index, 1, 1)
    hint = Gtk.Label(label="Для поиска без смены настроек откройте «Интернет»\n"
                           "в верхней панели Кариты или в окне буфера ноутбука.\n\n"
                           "Настройки облака меняются в исходном чате Codex.\n"
                           "После применения нажмите «Проверить ещё раз».", xalign=0)
    grid.attach(hint, 0, 5, 2, 1)
    retry = Gtk.Button(label="Проверить ещё раз")
    grid.attach(retry, 0, 6, 2, 1)
    pool = ThreadPoolExecutor(max_workers=4)
    pending = set()

    def update(host, status):
        labels[host].set_text(status)
        pending.remove(host)
        retry.set_sensitive(not pending)
        return False

    def refresh(_):
        retry.set_sensitive(False)
        pending.update(labels)
        for host, label in labels.items():
            label.set_text("Проверяем…")
            pool.submit(probe, host).add_done_callback(
                lambda task, h=host: GLib.idle_add(update, h, task.result()))

    retry.connect("clicked", refresh)
    window.show_all()
    refresh(None)
    Gtk.main()
    pool.shutdown(wait=False)


if __name__ == "__main__":
    main()
