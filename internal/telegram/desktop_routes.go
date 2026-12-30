package telegram

// A grant keeps its route across all new links, including a member reconnect.
func (d *desktopAccess) routeLocked(tailnet bool) string {
	if tailnet {
		return d.tailnetOrigin
	}
	return d.origin
}

func (d *desktopAccess) hasTailnet() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.tailnetOrigin != ""
}

func routeLabel(tailnet bool) string {
	if tailnet {
		return "Только Tailscale"
	}
	return "Через Кариту"
}

func (b *Bot) directHelp(id int64, mid int) {
	text := "<b>Напрямую с ноутбука</b>\n\nНа рабочем столе ноутбука откройте «Карита — выбрать подключение» → «Напрямую через Codex». Также работает ярлык «Облачная машина — прямой RDP». Соединение идёт через ваш вход в Codex, минуя сервер Кариты. Tailscale для этого не нужен.\n\nЭто доступ владельца ко всему основному столу. Бот не ограничивает его время и не отключает его кнопкой отзыва. Для участников выдавайте временные ссылки ниже."
	rows := []buttons{row(btn("Выдать доступ участнику", "k:people"))}
	if b.desktops.hasTailnet() {
		rows = append(rows, row(btn("Мой вход · Tailscale", "k:selfvpn")))
	}
	rows = append(rows, row(btn("Мой вход · через Кариту", "k:self")), row(btn("‹ Рабочие столы", "k:guests")))
	b.card(id, mid, text, rows...)
}
