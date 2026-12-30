package telegram

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/gorilla/websocket"
)

const extendError = "Сеанс уже закрыт, изменён или превышен лимит 24 часа. Обновите список гостей."

func parseMinutes(raw string) time.Duration {
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 || n > int(maxSession/time.Minute) {
		return 0
	}
	return time.Duration(n) * time.Minute
}
func durationLabel(value time.Duration) string {
	mins := int(value / time.Minute)
	if mins >= 60 && mins%60 == 0 {
		return fmt.Sprintf("%d ч", mins/60)
	}
	return fmt.Sprintf("%d мин", mins)
}
func modeLabel(mode string) string {
	if mode == "desk1" || mode == "desk2" {
		return "Пространство " + mode[4:]
	}
	if mode == "desk" {
		return "Личный стол"
	}
	if mode == "control" {
		return "Управление"
	}
	return "Просмотр"
}

func (d *desktopAccess) defaultTime() time.Duration {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.defaultDuration > 0 {
		return d.defaultDuration
	}
	return sessionTTL
}
func (d *desktopAccess) saveDefault(duration time.Duration) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if duration < time.Minute || duration > maxSession || d.settingsFile == "" {
		return false
	}
	if saveToolState(d.settingsFile, []byte(strconv.Itoa(int(duration/time.Minute)))) != nil {
		return false
	}
	d.defaultDuration = duration
	return true
}
func (d *desktopAccess) durationFor(id int64) time.Duration {
	d.mu.Lock()
	defer d.mu.Unlock()
	if g := d.grants[id]; g != nil {
		return g.duration
	}
	return 0
}

// Recheck the deadline under lock even if an old timer fired concurrently with
// a successful extension.
func (d *desktopAccess) watchGrant(id int64, g *desktopGrant, ctx context.Context) {
	for {
		d.mu.Lock()
		if d.grants[id] != g || g.ctx != ctx {
			d.mu.Unlock()
			return
		}
		left := time.Until(g.until)
		if left <= 0 {
			g.cancel()
			d.mu.Unlock()
			return
		}
		d.mu.Unlock()
		timer := time.NewTimer(left)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-g.changed:
			timer.Stop()
		case <-timer.C:
		}
	}
}

func (d *desktopAccess) extend(id int64, revision string, extra time.Duration) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	g := d.grants[id]
	if g == nil || (!g.repeat && (g.ctx == nil || g.token != "")) || (g.ctx != nil && g.ctx.Err() != nil) || !time.Now().Before(g.until) || extra < time.Minute || extra > maxSession || (revision != "" && g.revision != revision) {
		return false
	}
	if g.duration+extra > maxSession {
		return false
	}
	next := newSecret()
	if next == "" {
		return false
	}
	g.revision = next[:16]
	g.duration += extra
	g.until = g.until.Add(extra)
	select {
	case g.changed <- struct{}{}:
	default:
	}
	return true
}

// Metadata uses text frames. RFB data stays binary on the same socket.
func (d *desktopAccess) sendClock(id int64, ctx context.Context, write func(int, []byte) error) {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	var sent time.Time
	for {
		d.mu.Lock()
		g := d.grants[id]
		if g == nil || g.ctx != ctx {
			d.mu.Unlock()
			return
		}
		until := g.until
		d.mu.Unlock()
		if !until.Equal(sent) {
			left := max(int64(0), time.Until(until).Milliseconds())
			if write(websocket.TextMessage, []byte(fmt.Sprintf("clock:%d", left))) != nil {
				d.finish(id, ctx)
				return
			}
			sent = until
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (d *desktopAccess) sessionRows(owner int64, names map[int64]string) ([]buttons, int, int, int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	active, pending, reserved := 0, 0, 0
	var ids []int64
	for id, g := range d.grants {
		if !time.Now().Before(g.until) {
			continue
		}
		if g.ctx != nil && g.token == "" {
			active++
		} else {
			pending++
		}
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	var rows []buttons
	for _, id := range ids {
		g := d.grants[id]
		who := strconv.FormatInt(id, 10)
		label := names[id]
		if label == "" {
			label = who
		}
		if id == -owner {
			label = "Мой вход"
		} else if id == owner {
			label = "Гостевая ссылка"
		}
		state := "ожидает входа"
		if g.repeat {
			state = "повторно до " + g.until.In(moscow).Format("15:04")
		}
		if g.seat != 0 {
			reserved++
			label = fmt.Sprintf("Стол %d · %s", g.seat, label)
		}
		if g.ctx != nil {
			if g.token != "" {
				state = "подключается"
			} else {
				state = "онлайн до " + g.until.In(moscow).Format("15:04")
			}
		}
		if g.tailnet {
			label = "🔒 " + label
		}
		rows = append(rows, row(btn(label+"  ·  "+state+"  ›", "k:session:"+who)))
	}
	return rows, active, pending, reserved
}

func (b *Bot) guestPanel(id int64, mid int) {
	d := &b.desktops
	names := make(map[int64]string)
	for _, u := range b.auth.ListUsers() {
		names[u.ID] = userLabel(u)
	}
	rows, active, pending, reserved := d.sessionRows(id, names)
	text := fmt.Sprintf("<b>Рабочие столы</b>   ·   свободно %d из 2\nПодключено  <b>%d</b>     Могут войти  <b>%d</b>\n\n<b>Для себя</b> выберите вход с файлами или прямой RDP на своём ноутбуке.\n\n<b>Для участника</b> выберите личный стол, время и способ входа. Для параллельной работы выдайте разные столы.\n\n<b>Гостевые ссылки</b> показывают общий экран. Управление открывает терминал и файлы машины.", 2-reserved, active, pending)
	if d.hasTailnet() {
		text += "\n\n🔒 Tailscale — только внутри сети. Обе браузерные ссылки идут через сервер Кариты с подтверждением в Telegram."
	}
	if active+pending > 0 {
		text += "\n\nНажмите на запись, чтобы продлить или отозвать доступ. Время по Москве."
	}
	owner := row(btn("🖥 Мой экран с файлами", "k:self"))
	if d.hasTailnet() {
		owner = append(owner, btn("🔒 Мой вход · Tailscale", "k:selfvpn"))
	}
	rows = append(rows, owner, row(btn("💻 Напрямую с ноутбука", "k:direct"), btn("🎨 ChatGPT", "st_gpt_image")))
	rows = append(rows, row(btn("👥 Выдать доступ участнику", "k:people")), row(btn("Гостю · просмотр", "k:linkview"), btn("Гостю · управление", "k:linkcontrol")), row(btn("Длительность  ·  "+durationLabel(d.defaultTime()), "k:default")), row(btn("Проверить машину", "k:probe"), btn("↻ Обновить", "k:guests")))
	if active+pending > 0 {
		rows = append(rows, row(btn("Закрыть доступ всем", "k:close")))
	}
	rows = append(rows, row(btn("‹ Машина", "k:machine"), btn("В меню", "menu_main")))
	b.card(id, mid, text, rows...)
}

func (b *Bot) sessionCard(id int64, mid int, target int64) {
	d := &b.desktops
	d.mu.Lock()
	g := d.grants[target]
	if g == nil || time.Until(g.until) <= 0 {
		d.mu.Unlock()
		b.guestPanel(id, mid)
		return
	}
	repeat, seat, tailnet := g.repeat, g.seat, g.tailnet
	active, mode, rev, until, duration := g.ctx != nil && g.token == "", g.mode, g.revision, g.until, g.duration
	d.mu.Unlock()
	who := fmt.Sprintf("Пользователь  <code>%d</code>", target)
	if -id == target {
		who = "Мой вход"
	} else if id == target {
		who = "Гостевая ссылка владельца"
	}
	title := fmt.Sprintf("<b>%s</b>   ·   %s\n%s\n\n", modeLabel(mode), durationLabel(duration), who)
	title += routeLabel(tailnet) + "\n"
	var rows []buttons
	suffix := fmt.Sprintf(":%d:%s", target, rev)
	if seat != 0 {
		title += fmt.Sprintf("Выделен стол № %d.\n", seat)
	}
	if repeat {
		title += "Повторные входы разрешены.\n"
	}
	if active || repeat {
		title += fmt.Sprintf("Осталось  <b>%d мин</b>\nОтключение  <b>%s МСК</b>\n\nВыберите, сколько времени добавить.", int(time.Until(until)/time.Minute)+1, until.In(moscow).Format("02.01 в 15:04"))
		for _, pair := range [][]int{{15, 30}, {60, 120}, {240, 480}} {
			var r buttons
			for _, n := range pair {
				extra := time.Duration(n) * time.Minute
				if duration+extra <= maxSession {
					r = append(r, btn("+ "+durationLabel(extra), "k:more"+suffix+":"+strconv.Itoa(n)))
				}
			}
			if len(r) > 0 {
				rows = append(rows, r)
			}
		}
	} else {
		title += "Ожидает входа до " + until.In(moscow).Format("15:04:05") + " МСК. Продление появится после подключения."
	}
	rows = append(rows, row(btn("Отозвать доступ", "k:stop"+suffix), btn("↻ Обновить", fmt.Sprintf("k:session:%d", target))), row(btn("‹ Все гости", "k:guests")))
	b.card(id, mid, title, rows...)
}

func durationRows(current time.Duration, prefix string) []buttons {
	var rows []buttons
	for _, set := range [][]int{{15, 30, 60}, {120, 240, 480}} {
		var r buttons
		for _, n := range set {
			v := time.Duration(n) * time.Minute
			r = append(r, btn(mark(v == current)+durationLabel(v), prefix+strconv.Itoa(n)))
		}
		rows = append(rows, r)
	}
	return rows
}

func (b *Bot) askGuest(id int64, mid int, target int64, mode string, duration time.Duration) {
	b.askAccess(id, mid, target, mode, duration, false)
}

func (b *Bot) askAccess(id int64, mid int, target int64, mode string, duration time.Duration, repeat bool) {
	if duration < time.Minute || duration > maxSession || target <= 0 || (mode != "view" && mode != "control" && !(isDesk(mode) && repeat)) || (repeat && target == id) {
		return
	}
	who := fmt.Sprintf("Участник  <code>%d</code>", target)
	if target == id {
		who = "Гостевая ссылка · вы подтверждаете вход гостя числом в личном чате с Каритой."
	}
	kind, option, how := "timed", "duration", "Один вход в течение 5 минут. Таймер сеанса пойдёт с подключения."
	if repeat {
		kind, option, how = "pass", "pass", "Участник сможет сам получать ссылки через /rdp. Отсчёт начнётся сразу после подтверждения. В конце срока сеанс закроется."
	}
	minutes := int(duration / time.Minute)
	token := b.approval.issue(panelAction{kind, fmt.Sprintf("%s:%d", mode, minutes), target})
	if token == "" {
		return
	}
	text := fmt.Sprintf("<b>%s  ·  %s</b>\n%s\n\n%s\n\n%s\n\nНовый доступ заменит предыдущий для этого получателя.", modeLabel(mode), durationLabel(duration), who, screenWarning(mode), how)
	var rows []buttons
	if target != id && !isDesk(mode) {
		suffix := fmt.Sprintf(":%d:%s:%d", target, mode, minutes)
		rows = append(rows, row(btn(mark(!repeat)+"Один вход", "k:duration"+suffix), btn(mark(repeat)+"Входить повторно", "k:pass"+suffix)))
	}
	rows = append(rows, durationRows(duration, fmt.Sprintf("k:%s:%d:%s:", option, target, mode))...)
	if b.desktops.hasTailnet() {
		text += "\n\n<b>Как выдать доступ?</b> Tailscale требует подключения к вашей сети. Обычная ссылка Кариты открывается через интернет. Оба варианта требуют код в Telegram."
		rows = append(rows, row(btn("🔒 Только Tailscale · "+durationLabel(duration), "k:yesvpn:"+token)), row(btn("🌐 Через Кариту · "+durationLabel(duration), "k:yes:"+token)), row(btn("Отмена", "k:no:"+token)))
	} else {
		rows = append(rows, row(btn("Выдать на "+durationLabel(duration), "k:yes:"+token), btn("Отмена", "k:no:"+token)))
	}
	b.card(id, mid, text, rows...)
}

func (b *Bot) guestAction(id int64, mid int, a panelAction, tailnet bool) {
	mode, duration, ok := strings.Cut(a.value, ":")
	if !ok || parseMinutes(duration) == 0 {
		return
	}
	if a.target == id {
		if a.kind != "timed" {
			return
		}
		b.guestLink(id, mode, parseMinutes(duration), tailnet)
	} else {
		b.grantMemberOn(id, a.target, mode, parseMinutes(duration), a.kind == "pass", tailnet)
	}
	b.guestPanel(id, mid)
}
