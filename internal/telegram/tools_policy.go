package telegram

import "strings"

const closedText = "🔒 Действие недоступно. Проверьте права в /models в личном чате с Каритой."

func (b *Bot) monitorAllowed(id int64) bool {
	return b.auth.Allows(id, "search") && b.auth.Allows(id, "monitor")
}
func (b *Bot) toolAllowed(chat, id int64, code string) bool {
	if id <= 0 || chat != id {
		return false
	}
	switch {
	case strings.HasPrefix(code, "st_"):
		if !b.auth.Allows(id, "studio") || b.loadStudioSession(id).invalid {
			return false
		}
		if strings.HasPrefix(code, "st_edit") && !b.auth.Allows(id, "edit") {
			return false
		}
		if code == "st_ocr" && !b.auth.Allows(id, "ocr") {
			return false
		}
		if strings.Contains(code, "pdf") && !strings.HasPrefix(code, "st_pdf_tog:") && !b.auth.Allows(id, "pdf") {
			return false
		}
		if (code == "st_album_pdf" || code == "st_ocr") && !b.auth.Allows(id, "photos") {
			return false
		}
		return true
	case strings.HasPrefix(code, "pm_"):
		if !b.auth.Allows(id, "search") {
			return false
		}
		switch strings.SplitN(code, ":", 2)[0] {
		case "pm_follow", "pm_mon_city", "pm_new_url", "pm_new_web", "pm_sched", "pm_list", "pm_run", "pm_tog", "pm_del":
			b.loadMonitors()
			return !b.monitorsInvalid && b.monitorAllowed(id)
		}
		return true
	}
	return false
}
func (b *Bot) commandAllowed(msg *IncomingMessage, cmd string) bool {
	id := msg.From.ID
	code := ""
	switch cmd {
	case "/user_setup", "/invite", "/users", "/adduser", "/deluser":
		if b.ownerChat(id, msg.Chat) {
			return true
		}
		b.sendText(msg.Chat.ID, "Управление пользователями доступно владельцу в личном чате.")
		return false
	case "/studio", "/img", "/image", "/gptimg":
		code = "st_home"
	case "/pdf":
		code = "st_pdf"
	case "/afisha", "/tickets", "/search", "/web", "/parse", "/scrape", "/track", "/monitors", "/watch":
		code = "pm_home"
	default:
		return true
	}
	if !b.toolAllowed(msg.Chat.ID, id, code) {
		b.sendText(msg.Chat.ID, closedText)
		return false
	}
	return true
}
