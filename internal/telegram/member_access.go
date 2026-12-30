package telegram

import (
	"fmt"
	"strings"
	"time"

	tg "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

func moscowDeadline(t time.Time) string { return t.In(moscow).Format("02.01 в 15:04:05 МСК") }

func (b *Bot) grantMember(owner, target int64, mode string, duration time.Duration, repeat bool) {
	b.grantMemberOn(owner, target, mode, duration, repeat, false)
}

func (b *Bot) grantMemberOn(owner, target int64, mode string, duration time.Duration, repeat, tailnet bool) {
	d := &b.desktops
	if owner != b.cfg.TelegramAdminID || target == owner || !b.studioCanUse(target) || !d.issueOn(target, mode, duration, repeat, tailnet) {
		if isDesk(mode) {
			b.sendText(owner, "Личный стол не выдан. Проверьте два места в /rdp и права участника. При занятых местах действующие сеансы продолжают работать.")
			return
		}
		b.sendText(owner, "Доступ не выдан. Проверьте пользователя и состояние машины в /machine.")
		return
	}
	d.mu.Lock()
	g := d.grants[target]
	if g == nil {
		d.mu.Unlock()
		return
	}
	until, seat := g.until, g.seat
	mode = g.mode
	d.mu.Unlock()
	summary := fmt.Sprintf("%s · один вход на %s. Войдите до %s.", modeLabel(mode), durationLabel(duration), moscowDeadline(until))
	if repeat {
		summary = fmt.Sprintf("%s · повторные входы до %s. До этого времени можно получать новые ссылки в /rdp.", modeLabel(mode), moscowDeadline(until))
	}
	note := "Экран общий."
	if seat != 0 {
		summary = fmt.Sprintf("Стол № %d. %s", seat, summary)
		note = "Отдельный рабочий стол без интернета. Смена раскладки — Alt + Shift. Сохраняйте файлы в домашней папке. Окна закроются в конце срока."
	}
	summary += "\n" + routeLabel(tailnet)
	if tailnet {
		note += " Включите Tailscale и подключитесь к сети владельца до открытия ссылки."
	}
	notice := tg.NewMessage(target, "Рабочий стол доступен\n\n"+summary+"\n\n"+note+" Ссылку нельзя передавать другим.")
	notice.ReplyMarkup = tg.NewInlineKeyboardMarkup(row(btn("Получить ссылку", "rdp:new")))
	delivery := "Карита отправила участнику кнопку входа."
	if _, err := b.api.Send(notice); err != nil {
		delivery = "Не удалось доставить кнопку. Попросите участника написать Карите /rdp в личном чате."
	}
	b.sendText(owner, fmt.Sprintf("Доступ выдан · <code>%d</code>\n%s\n\n%s\nОтозвать — <code>/rdp revoke %d</code>.", target, summary, delivery, target))
}

// A participant can replace only their own active connection, never the deadline or mode.
func (b *Bot) memberLink(id int64, replace string) {
	if !b.studioCanUse(id) || id == b.cfg.TelegramAdminID {
		return
	}
	d := &b.desktops
	d.mu.Lock()
	g := d.grants[id]
	if g == nil || !time.Now().Before(g.until) {
		d.mu.Unlock()
		b.sendText(id, fmt.Sprintf("<b>Рабочий стол</b>\n\nСейчас доступа нет. Передайте владельцу свой ID <code>%d</code> и попросите разрешить вход.", id))
		return
	}
	if g.ctx != nil && g.repeat && replace == g.revision && replace != "" {
		g.cancel()
		g.ctx, g.cancel, g.login = nil, nil, nil
	}
	if g.ctx != nil {
		var rows []buttons
		text := "Сеанс уже открыт или подключается. Вернитесь в окно браузера."
		if g.repeat {
			text += "\n\nЕсли связь оборвалась, закройте прежний сеанс кнопкой ниже. Время доступа сохранится."
			rows = append(rows, row(btn("Закрыть прежний и получить ссылку", "rdp:switch:"+g.revision)))
		}
		d.mu.Unlock()
		b.card(id, 0, text, append(rows, row(btn("Обновить", "rdp:new")))...)
		return
	}
	link, mode := d.linkLocked(id)
	until, limit, repeat, duration, tailnet := g.until, g.tokenUntil, g.repeat, g.duration, g.tailnet
	d.mu.Unlock()
	if link == "" {
		b.sendText(id, "Не удалось получить ссылку. Попробуйте /rdp ещё раз.")
		return
	}
	text := fmt.Sprintf("%s · один вход на %s", modeLabel(mode), durationLabel(duration))
	if repeat {
		text = fmt.Sprintf("%s · входить можно до %s", modeLabel(mode), moscowDeadline(until))
	}
	note := "Экран общий."
	if mode == "desk" {
		link = strings.Replace(link, "/#", "/#desk/", 1)
		note = "У вас свои окна и мышь. Сохраняйте файлы в домашней папке."
	}
	text += "\n" + routeLabel(tailnet)
	if tailnet {
		text += " · сначала подключитесь к сети владельца."
	}
	text += "\n\nОткройте до " + moscowDeadline(limit) + ". " + note + " После открытия отправьте число со страницы Карите в этом чате. Новая ссылка заменяет предыдущую."
	rows := []buttons{row(tg.NewInlineKeyboardButtonURL("Открыть рабочий стол  →", link)), row(btn("Получить новую ссылку", "rdp:new"))}
	msg := tg.NewMessage(id, text)
	msg.ReplyMarkup = tg.NewInlineKeyboardMarkup(rows...)
	msg.DisableWebPagePreview = true
	if _, err := b.api.Send(msg); err != nil {
		b.sendText(id, "Не удалось доставить кнопку. Запросите новую ссылку через /rdp.")
	}
}

// A negative slot keeps the owner's private login independent of shared links.
// Actual Telegram accounts and invitation targets must always have positive IDs.
func (b *Bot) ownerLink(id int64) {
	b.ownerLinkOn(id, false)
}

func (b *Bot) ownerLinkOn(id int64, tailnet bool) {
	if id <= 0 || b.cfg == nil || id != b.cfg.TelegramAdminID || !b.auth.IsAdmin(id) {
		return
	}
	d := &b.desktops
	slot := -id
	duration := d.defaultTime()
	rev := newSecret()
	d.mu.Lock()
	if d.routeLocked(tailnet) == "" || rev == "" {
		d.mu.Unlock()
		b.sendText(id, "Веб-вход недоступен. Проверьте /machine.")
		return
	}
	if g := d.grants[slot]; g != nil && g.ctx != nil && g.token == "" && time.Now().Before(g.until) {
		d.mu.Unlock()
		b.sessionCard(id, 0, slot)
		return
	}
	if old := d.grants[slot]; old != nil {
		old.close()
	}
	d.grants[slot] = freshGrant("control", rev, duration, invitationTTL, false)
	d.grants[slot].tailnet = tailnet
	url, _ := d.linkLocked(slot)
	d.mu.Unlock()
	if url == "" {
		b.sendText(id, "Не удалось создать ссылку. Попробуйте /rdp me.")
		return
	}
	again := "k:self"
	if tailnet {
		again = "k:selfvpn"
	}
	b.card(id, 0, "<b>"+routeLabel(tailnet)+"  ·  "+durationLabel(duration)+"</b>\n\nОбщий экран с передачей файлов. Для отправки и скачивания нажмите «Буфер и файлы».\n\nВ течение 5 минут откройте ссылку и отправьте число со страницы сюда. Никому не пересылайте кнопку.", row(tg.NewInlineKeyboardButtonURL("Открыть рабочий стол  →", url)), row(btn("Получить новую ссылку", again)))
}
