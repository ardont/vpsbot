package telegram

import (
	"fmt"
	"html"
	"log"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	tg "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"vpsbot/internal/auth"
)

type panelAction struct {
	kind, value string
	target      int64
}
type approval struct {
	mu     sync.Mutex
	token  string
	action panelAction
	until  time.Time
}

func (a *approval) issue(action panelAction) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.token = newSecret()
	a.action = action
	a.until = time.Now().Add(2 * time.Minute)
	return a.token
}
func (a *approval) invalidate() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.token = ""
	a.action = panelAction{}
}
func (a *approval) consume(token string) (panelAction, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if token == "" || a.token != token || !time.Now().Before(a.until) {
		return panelAction{}, false
	}
	a.token = ""
	action := a.action
	a.action = panelAction{}
	return action, true
}

type buttons = []tg.InlineKeyboardButton

func btn(label, data string) tg.InlineKeyboardButton {
	return tg.NewInlineKeyboardButtonData(label, data)
}
func row(items ...tg.InlineKeyboardButton) buttons { return items }
func (b *Bot) card(chat int64, mid int, title string, rows ...buttons) {
	b.editOrSendMarkup(chat, mid, title, tg.NewInlineKeyboardMarkup(rows...))
}
func (b *Bot) ownerChat(user int64, chat *tg.Chat) bool {
	return user > 0 && chat != nil && chat.Type == "private" && user == chat.ID && b.cfg != nil && user == b.cfg.TelegramAdminID && b.auth.IsAdmin(user)
}

var toolsList = []struct{ key, label string }{
	{"search", "Поиск и сайты"}, {"monitor", "Подписки"},
	{"studio", "Студия"}, {"photos", "Входящие фото"},
	{"pdf", "Создание PDF"}, {"media", "Файлы и звук"},
	{"cloud", "Обработка в облаке"},
}

func mark(enabled bool) string {
	if enabled {
		return "✓ "
	}
	return "○ "
}
func userLabel(u *auth.User) string {
	name := strings.TrimSpace(u.Username)
	if name != "" {
		return "@" + name
	}
	return strconv.FormatInt(u.ID, 10)
}
func (b *Bot) people(id int64, mid, page int) {
	users := b.auth.ListUsers()
	sort.Slice(users, func(i, j int) bool { return users[i].ID < users[j].ID })
	const size = 6
	last := (len(users) - 1) / size
	if page < 0 || page > last {
		page = 0
	}
	rows := []buttons{}
	labels := map[auth.Role]string{auth.RoleUser: "Пользователь", auth.RoleAdmin: "Админ", auth.RoleLearner: "Ученик", auth.RoleJobseeker: "Вакансии"}
	for _, u := range users[page*size : min(len(users), page*size+size)] {
		label := labels[u.Role]
		if u.ID == id {
			label = "Владелец"
		}
		rows = append(rows, row(btn(userLabel(u)+"  ·  "+label, fmt.Sprintf("k:user:%d", u.ID))))
	}
	nav := buttons{}
	if page > 0 {
		nav = append(nav, btn("‹ Назад", fmt.Sprintf("k:people:%d", page-1)))
	}
	if page < last {
		nav = append(nav, btn("Далее ›", fmt.Sprintf("k:people:%d", page+1)))
	}
	if len(nav) > 0 {
		rows = append(rows, nav)
	}
	rows = append(rows, row(btn("＋ Пригласить", "act_create_invite"), btn("🖥 Гости", "k:guests")), row(btn("‹ В меню", "menu_main")))
	b.card(id, mid, fmt.Sprintf("<b>Команда  ·  %d</b>\nСтраница %d из %d\n\nВыберите человека, чтобы настроить инструменты, модели и доступ к экрану.", len(users), page+1, last+1), rows...)
}

func (b *Bot) person(id int64, mid int, target int64) {
	u := b.auth.GetUser(target)
	if u == nil {
		b.people(id, mid, 0)
		return
	}
	suffix := ":" + strconv.FormatInt(target, 10)
	title := fmt.Sprintf("<b>%s</b>  ·  %s\nID  <code>%d</code>", html.EscapeString(userLabel(u)), html.EscapeString(string(u.Role)), target)
	rows := []buttons{}
	if target == id {
		title += "\n\nВладелец управляет всеми разделами."
	} else {
		if u.Role == auth.RoleUser {
			title += "\n\n✓ разрешено     ○ выключено\nПодпискам нужен поиск. Для PDF нужна Студия. В облако передаются фото и содержимое проверяемых страниц."
			for i, f := range toolsList {
				on := b.auth.Allows(target, f.key)
				if i%2 == 0 {
					rows = append(rows, buttons{})
				}
				rows[len(rows)-1] = append(rows[len(rows)-1], btn(mark(on)+f.label, "k:set"+suffix+":"+f.key+":"+strconv.FormatBool(!on)))
			}
			rows = append(rows, row(btn("Модели  ·  "+b.auth.ImageAccess(target), "k:models"+suffix)))
		}
		if b.studioCanUse(target) {
			rows = append(rows, row(btn("👁 Просмотр", "k:view"+suffix), btn("🖱 Управление", "k:control"+suffix)), row(btn("Закрыть доступ к экрану", "k:revoke"+suffix)))
		}
		rows = append(rows, row(btn("Изменить роль", "k:role"+suffix)))
	}
	rows = append(rows, row(btn("‹ Команда", "k:people"), btn("В меню", "menu_main")))
	b.card(id, mid, title, rows...)
}

func (b *Bot) guestPanel(id int64, mid int) {
	text := "<b>Общий рабочий стол</b>\nВход в течение 5 минут  ·  Сеанс до 15 минут\n\n" + b.desktops.list() + "\n\nДля зарегистрированного гостя выберите человека в команде. Ссылку без регистрации может открыть первый получивший её."
	b.card(id, mid, text, row(btn("Выбрать человека", "k:people")), row(btn("Ссылка · смотреть", "k:linkview"), btn("Управлять", "k:linkcontrol")), row(btn("Обновить", "k:guests"), btn("Закрыть всем", "k:close")), row(btn("‹ Машина", "k:machine"), btn("В меню", "menu_main")))
}

func (b *Bot) askOwner(id int64, mid int, a panelAction, warning string) {
	token := b.approval.issue(a)
	if token == "" {
		b.sendText(id, "Не удалось подготовить подтверждение.")
		return
	}
	b.card(id, mid, "<b>Подтвердите действие</b>\n\n"+warning+"\n\nПодтверждение действует 2 минуты. Новый запрос отменит этот.", row(btn("Подтверждаю", "k:yes:"+token), btn("Отмена", "k:no:"+token)))
}

func (b *Bot) panelCallback(cb *tg.CallbackQuery, answer func(string, bool)) bool {
	data := cb.Data
	if !strings.HasPrefix(data, "k:") && !strings.HasPrefix(data, "adm_role_") {
		return false
	}
	id, mid := cb.From.ID, cb.Message.MessageID
	if !b.ownerChat(id, cb.Message.Chat) {
		answer("Только в личном чате владельца", true)
		return true
	}
	if strings.HasPrefix(data, "adm_role_") {
		fields := strings.Split(data, "_")
		if len(fields) != 4 {
			return true
		}
		target, err := strconv.ParseInt(fields[2], 10, 64)
		label := map[string]string{"admin": "Администратор с полным доступом к серверу", "user": "Обычный пользователь", "learner": "Ученик", "jobseeker": "Соискатель", "block": "Отозвать доступ к боту"}[fields[3]]
		if err != nil || target <= 0 || target == id || label == "" {
			answer("Проверьте роль и ID", true)
			return true
		}
		answer("", false)
		b.askOwner(id, mid, panelAction{"role", fields[3], target}, fmt.Sprintf("%s\nПользователь <code>%d</code>. При смене роли индивидуальные разрешения сбросятся, гостевой сеанс закроется.", label, target))
		return true
	}
	parts := strings.Split(data, ":")
	op := parts[1]
	if op == "yes" || op == "no" {
		if len(parts) != 3 {
			return true
		}
		a, ok := b.approval.consume(parts[2])
		if !ok {
			answer("Подтверждение уже недействительно", true)
			return true
		}
		if op == "no" {
			answer("Отменено", false)
			b.editOrSendMenu(id, mid, panelTitle)
			return true
		}
		answer("Выполняю…", false)
		b.applyOwner(id, mid, a)
		return true
	}
	answer("", false)
	var target int64
	if len(parts) > 2 {
		target, _ = strconv.ParseInt(parts[2], 10, 64)
	}
	switch op {
	case "people":
		b.people(id, mid, int(target))
	case "guests":
		b.guestPanel(id, mid)
	case "close":
		b.approval.invalidate()
		b.desktops.revokeAll()
		b.guestPanel(id, mid)
	case "linkview", "linkcontrol":
		b.askOwner(id, mid, panelAction{"link", strings.TrimPrefix(op, "link"), id}, screenWarning(strings.TrimPrefix(op, "link"))+"\nСсылка без регистрации заменит предыдущую ссылку владельца.")
	case "machine", "probe":
		b.machinePanel(id, mid, op == "probe")
	case "deploy":
		if len(parts) != 3 {
			return true
		}
		label := machineRecipes[parts[2]]
		if label != "" {
			b.askOwner(id, mid, panelAction{"deploy", parts[2], id}, label)
		}
	default:
		u := b.auth.GetUser(target)
		if u == nil || target <= 0 || (target == id && op != "user") {
			return true
		}
		switch op {
		case "user":
			b.person(id, mid, target)
		case "role":
			b.showUserSetupCard(id, target)
		case "models":
			if u.Role != auth.RoleUser {
				return true
			}
			mode := b.auth.ImageAccess(target)
			var choices buttons
			for _, name := range []string{"openai", "gemini", "both", "off"} {
				label := map[string]string{"openai": "OpenAI", "gemini": "Gemini", "both": "Обе", "off": "Отключить"}[name]
				choices = append(choices, btn(mark(name == mode)+label, fmt.Sprintf("k:model:%d:%s", target, name)))
			}
			b.card(id, mid, "<b>Генерация и правки</b>  ·  "+html.EscapeString(userLabel(u))+"\n\nOpenAI "+keyStatus(b.getOpenAIKey())+"\nGemini "+keyStatus(b.getGeminiKey())+"\n\nРасходы идут на аккаунт владельца API. Для работы нужна Студия.", choices[:2], choices[2:], row(btn("‹ Права", fmt.Sprintf("k:user:%d", target))))
		case "model":
			if len(parts) == 4 && u.Role == auth.RoleUser {
				b.askOwner(id, mid, panelAction{"model", parts[3], target}, fmt.Sprintf("Изменить доступ к моделям для <code>%d</code> на <b>%s</b>?", target, html.EscapeString(parts[3])))
			}
		case "set":
			if len(parts) != 5 || u.Role != auth.RoleUser {
				return true
			}
			enabled, err := strconv.ParseBool(parts[4])
			if err != nil {
				return true
			}
			if enabled && parts[3] == "cloud" {
				b.askOwner(id, mid, panelAction{"cloud", "", target}, fmt.Sprintf("Разрешить обработку фото и страниц пользователя <code>%d</code> на общей машине agent? Доверяйте только проверенным операторам этой машины.", target))
				return true
			}
			if err = b.auth.SetFeature(id, target, parts[3], enabled); err != nil {
				b.sendText(id, "Не удалось сохранить право.")
				return true
			}
			log.Printf("[Access] owner=%d target=%d feature=%s enabled=%t", id, target, parts[3], enabled)
			if !enabled {
				b.approval.invalidate()
				b.clearUserPending(target)
				b.setDraft(target, nil)
				if parts[3] == "studio" {
					b.setStudioActive(target, false)
				}
			}
			b.person(id, mid, target)
		case "view", "control":
			b.askOwner(id, mid, panelAction{"guest", op, target}, fmt.Sprintf("Пользователь <code>%d</code>\n", target)+screenWarning(op))
		case "revoke":
			b.approval.invalidate()
			b.desktops.revoke(target)
			b.person(id, mid, target)
			b.sendText(id, "Доступ к экрану закрыт.")
		}
	}
	return true
}

func screenWarning(mode string) string {
	if mode == "control" {
		return "<b>Управление</b> даёт доступ к общему экрану, файлам и терминалу agent. Разрешайте только доверенным людям."
	}
	return "<b>Просмотр</b> открывает весь экран. Спрячьте личные окна до выдачи ссылки."
}
func (b *Bot) applyOwner(id int64, mid int, a panelAction) {
	target := a.target
	var err error
	switch a.kind {
	case "role":
		if a.value == "block" {
			err = b.auth.RemoveUser(target)
		} else {
			err = b.auth.AddUser(target, "", auth.Role(a.value))
		}
		if err == nil {
			b.desktops.revoke(target)
			b.clearUserPending(target)
			b.setDraft(target, nil)
			label := map[string]string{"admin": "Администратор", "learner": "Обучение", "jobseeker": "Вакансии", "user": "Личный помощник", "block": "Доступ закрыт"}[a.value]
			b.sendText(target, "<b>Карита · Доступ изменён</b>\n"+label+"\nОбновить меню — /start")
		}
	case "model":
		err = b.auth.SetImageAccess(id, target, a.value)
	case "cloud":
		err = b.auth.SetFeature(id, target, "cloud", true)
	case "guest", "link":
		args := []string{a.value, strconv.FormatInt(target, 10)}
		if a.kind == "link" {
			args = []string{"link", a.value}
		}
		b.desktopCommand(id, true, args)
		b.guestPanel(id, mid)
		return
	case "script":
		b.executeCloudScript(id, mid, a.value)
		return
	case "deploy":
		if a.value == "guest-private" {
			b.desktops.revokeAll()
		}
		b.card(id, mid, "<b>Машина</b>\nВыполняю сценарий…", row(btn("Обновить", "k:machine")))
		b.sendText(id, b.deploy.confirmed(a.value))
		b.machinePanel(id, mid, false)
		return
	default:
		return
	}
	if err != nil {
		b.sendText(id, "Изменение не сохранено. Проверьте роль и ID.")
		return
	}
	log.Printf("[Access] owner=%d target=%d action=%s value=%s", id, target, a.kind, a.value)
	b.person(id, mid, target)
}
