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

const extendError = "Сеанс уже закрыт, изменён или превышен лимит 24 часа от входа. Обновите список гостей."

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
// a successful extension. The context retains a separate absolute time cap.
func (d *desktopAccess) watchGrant(id int64, g *desktopGrant) {
	for {
		d.mu.Lock()
		if d.grants[id] != g {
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
		case <-g.ctx.Done():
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
	if g == nil || g.ctx == nil || g.ctx.Err() != nil || !time.Now().Before(g.until) || extra < time.Minute || extra > maxSession || (revision != "" && g.revision != revision) {
		return false
	}
	limit, ok := g.ctx.Deadline()
	if !ok || g.until.Add(extra).After(limit) {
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

func (d *desktopAccess) sessionRows(owner int64) ([]buttons, int, int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	active, pending := 0, 0
	var ids []int64
	for id, g := range d.grants {
		if !time.Now().Before(g.until) {
			continue
		}
		if g.ctx != nil {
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
		label := who
		if id == owner {
			label = "Прямая ссылка"
		}
		state := "ожидает входа"
		if g.ctx != nil {
			state = "до " + g.until.In(moscow).Format("15:04")
		}
		rows = append(rows, row(btn(label+"  ·  "+state+"  ›", "k:session:"+who)))
	}
	return rows, active, pending
}

func (b *Bot) guestPanel(id int64, mid int) {
	d := &b.desktops
	rows, active, pending := d.sessionRows(id)
	text := fmt.Sprintf("<b>Гостевой доступ</b>   ·   общий экран\n\nПодключено  <b>%d</b>     Ожидают входа  <b>%d</b>\n\nНажмите на сеанс, чтобы продлить его или отключить гостя. Время указано по Москве.", active, pending)
	if active+pending == 0 {
		text = "<b>Гостевой доступ</b>   ·   общий экран\n\nСейчас гостей нет. Пригласите человека из команды или создайте ссылку. Первый открывший её сможет войти в течение 5 минут."
	}
	rows = append(rows, row(btn("＋ Из команды", "k:people")), row(btn("Ссылка · смотреть", "k:linkview"), btn("Управлять", "k:linkcontrol")), row(btn("Время по умолчанию  ·  "+durationLabel(d.defaultTime()), "k:default")), row(btn("↻ Обновить", "k:guests"), btn("Закрыть всем", "k:close")), row(btn("‹ Машина", "k:machine"), btn("В меню", "menu_main")))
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
	active, mode, rev, until, duration := g.ctx != nil, g.mode, g.revision, g.until, g.duration
	d.mu.Unlock()
	who := fmt.Sprintf("Пользователь  <code>%d</code>", target)
	if id == target {
		who = "Прямая ссылка владельца"
	}
	title := fmt.Sprintf("<b>%s</b>   ·   %s\n%s\n\n", modeLabel(mode), durationLabel(duration), who)
	var rows []buttons
	suffix := fmt.Sprintf(":%d:%s", target, rev)
	if active {
		title += fmt.Sprintf("Осталось  <b>%d мин</b>\nОтключение  <b>%s МСК</b>\n\nДобавьте время без переподключения.", int(time.Until(until)/time.Minute)+1, until.In(moscow).Format("02.01 в 15:04"))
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
	rows = append(rows, row(btn("Отключить", "k:stop"+suffix), btn("↻ Обновить", fmt.Sprintf("k:session:%d", target))), row(btn("‹ Все гости", "k:guests")))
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
	if duration < time.Minute || duration > maxSession || target <= 0 || (mode != "view" && mode != "control") {
		return
	}
	who := fmt.Sprintf("Пользователь  <code>%d</code>", target)
	if target == id {
		who = "Прямая ссылка · её может открыть первый получатель."
	}
	value := mode + ":" + strconv.Itoa(int(duration/time.Minute))
	token := b.approval.issue(panelAction{"timed", value, target})
	if token == "" {
		return
	}
	text := fmt.Sprintf("<b>%s  ·  %s</b>\n%s\n\n%s\n\nВыберите длительность. Подтверждение заменит прежний доступ этого гостя.", modeLabel(mode), durationLabel(duration), who, screenWarning(mode))
	rows := durationRows(duration, fmt.Sprintf("k:duration:%d:%s:", target, mode))
	rows = append(rows, row(btn("Выдать на "+durationLabel(duration), "k:yes:"+token), btn("Отмена", "k:no:"+token)))
	b.card(id, mid, text, rows...)
}

func (b *Bot) guestAction(id int64, mid int, a panelAction) {
	mode, duration, ok := strings.Cut(a.value, ":")
	if !ok || parseMinutes(duration) == 0 {
		return
	}
	args := []string{mode, strconv.FormatInt(a.target, 10), duration}
	if a.target == id {
		args = []string{"link", mode, duration}
	}
	b.desktopCommand(id, true, args)
	b.guestPanel(id, mid)
}
