package telegram

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"vpsbot/internal/learninghub"
)

func (b *Bot) getAdminPersistentKeyboard() tgbotapi.ReplyKeyboardMarkup {
	keyboard := tgbotapi.NewReplyKeyboard(
		tgbotapi.NewKeyboardButtonRow(
			tgbotapi.NewKeyboardButton("📂 Проекты"),
			tgbotapi.NewKeyboardButton("📬 Почта"),
			tgbotapi.NewKeyboardButton("📊 Статус"),
		),
		tgbotapi.NewKeyboardButtonRow(
			tgbotapi.NewKeyboardButton("📦 Бэкап"),
			tgbotapi.NewKeyboardButton("⚡ Приоритеты"),
			tgbotapi.NewKeyboardButton("🛡 Защита"),
		),
		tgbotapi.NewKeyboardButtonRow(
			tgbotapi.NewKeyboardButton("🧹 Очистить RAM"),
			tgbotapi.NewKeyboardButton("🔄 Новый диалог"),
			tgbotapi.NewKeyboardButton("⚙️ Меню"),
		),
		tgbotapi.NewKeyboardButtonRow(
			tgbotapi.NewKeyboardButton("🎓 Обучение"),
			tgbotapi.NewKeyboardButton("🖥 Сервер"),
		),
	)
	keyboard.ResizeKeyboard = true
	keyboard.InputFieldPlaceholder = "Задача Antigravity Engineer или управление..."
	return keyboard
}

func (b *Bot) getAdminLearningCabinetKeyboard() tgbotapi.ReplyKeyboardMarkup {
	keyboard := tgbotapi.NewReplyKeyboard(
		tgbotapi.NewKeyboardButtonRow(tgbotapi.NewKeyboardButton("🎓 Моё обучение"), tgbotapi.NewKeyboardButton("⚙️ Управление")),
		tgbotapi.NewKeyboardButtonRow(tgbotapi.NewKeyboardButton("🌐 Дашборд"), tgbotapi.NewKeyboardButton("🖥 SuperBot")),
		tgbotapi.NewKeyboardButtonRow(tgbotapi.NewKeyboardButton("🤝 Планы и помощники")),
	)
	keyboard.ResizeKeyboard = true
	return keyboard
}

func (b *Bot) adminModePath(userID int64) string {
	if b.cfg.LearningPrefsFile == "" {
		return ""
	}
	return fmt.Sprintf("%s.mode-%d", b.cfg.LearningPrefsFile, userID)
}

func (b *Bot) getAdminMode(userID int64) string {
	b.adminModeMu.RLock()
	defer b.adminModeMu.RUnlock()
	if mode := b.adminMode[userID]; mode != "" {
		return mode
	}
	if raw, err := os.ReadFile(b.adminModePath(userID)); err == nil {
		switch mode := strings.TrimSpace(string(raw)); mode {
		case "learning", "cabinet", "engineer":
			return mode
		}
	}
	return ""
}

func (b *Bot) isAdminLearningMode(userID int64) bool { return b.getAdminMode(userID) == "learning" }

func (b *Bot) setAdminMode(userID int64, mode string) {
	b.adminModeMu.Lock()
	defer b.adminModeMu.Unlock()
	if b.adminMode == nil {
		b.adminMode = make(map[int64]string)
	}
	b.adminMode[userID] = mode
	path := b.adminModePath(userID)
	if path == "" {
		return
	}
	if os.MkdirAll(filepath.Dir(path), 0700) != nil {
		return
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".learning-mode-*")
	if err != nil {
		return
	}
	defer os.Remove(file.Name())
	_, writeErr := file.WriteString(mode)
	closeErr := file.Close()
	if writeErr == nil && closeErr == nil {
		_ = os.Rename(file.Name(), path)
	}
}

// handleAdminLearningCallback handles admin-only Learning Hub & AI Control Center callbacks.
func (b *Bot) handleAdminLearningCallback(cb *tgbotapi.CallbackQuery, answerCb func(string, bool)) bool {
	data := cb.Data
	if !strings.HasPrefix(data, "adm_learn_") && !strings.HasPrefix(data, "adm_aicc_") && !strings.HasPrefix(data, "adm_rep_") {
		return false
	}
	userID := cb.From.ID
	if !b.auth.IsAdmin(userID) || !cb.Message.Chat.IsPrivate() || cb.Message.Chat.ID != userID {
		answerCb("🔒 Только для администратора.", true)
		return true
	}

	chatID := cb.Message.Chat.ID
	msgID := cb.Message.MessageID
	answerCb("", false)

	switch {
	case data == "adm_learn_menu":
		b.showAdminLearningManagement(chatID, msgID)
	case data == "adm_learn_attention":
		b.showAdminLearningAttention(chatID, msgID)
	case data == "adm_learn_participants":
		b.showAdminLearningSection(chatID, msgID, "👥 Участники", [][]tgbotapi.InlineKeyboardButton{
			{learnButton("Участники и прогресс", "adm_learn_progress"), learnButton("Роли и привязки", "adm_learn_members")},
		})
	case data == "adm_learn_plans":
		b.showAdminLearningSection(chatID, msgID, "📅 Учебные планы", [][]tgbotapi.InlineKeyboardButton{
			{learnButton("Планы и согласования", "adm_learn_proposals"), learnButton("Назначить задание", "adm_learn_assign")},
			{learnButton("Мои планы и помощники", "learn_plans")},
			{learnButton("Расписание", "learn_schedule"), learnButton("Веб-кабинет", "adm_learn_dashboard")},
		})
	case data == "adm_learn_program":
		b.showAdminLearningSection(chatID, msgID, "🗺 Учебная программа", [][]tgbotapi.InlineKeyboardButton{
			{learnButton("Компетенции", "adm_learn_skills"), learnButton("Приоритеты", "adm_learn_priorities")},
			{learnButton("Библиотека", "adm_learn_library"), learnButton("Веб-кабинет", "adm_learn_dashboard")},
		})
	case data == "adm_learn_dashboard":
		b.sendHubDashboardLink(chatID, b.auth.GetGitHubLogin(userID))
	case data == "adm_learn_back":
		b.setAdminMode(userID, "cabinet")
		b.sendPersistentKeyboard(chatID, "🎓 <b>Учебный кабинет</b>")
	case data == "adm_learn_members":
		b.showAdminHubMembers(chatID)
	case data == "adm_learn_progress":
		b.showAdminTeamProgress(chatID)
	case data == "adm_learn_assign":
		if !cb.Message.Chat.IsPrivate() {
			b.sendText(chatID, "Откройте назначение в личном чате с ботом.")
			return true
		}
		account := b.auth.GetUser(userID)
		if account == nil || account.GitHubLogin == "" {
			b.sendText(chatID, "Назначение доступно администратору с привязанным GitHub.")
			return true
		}
		b.sendHubDashboardEntry(chatID, account.GitHubLogin, true)
	case data == "adm_learn_proposals":
		b.showAdminProposals(chatID)
	case data == "adm_learn_skills":
		b.showAdminCompetencies(chatID)
	case data == "adm_learn_priorities":
		b.showAdminPriorities(chatID)
	case data == "adm_learn_library":
		b.showLearnerSearchResultForAdmin(chatID, "курс")
	case data == "adm_aicc_menu":
		b.showAIControlCenter(chatID, msgID)
	case data == "adm_aicc_queue":
		b.showAdminCloudQueue(chatID)
	case data == "adm_aicc_confirm_help":
		b.checkIncomingReportsForAdmin(context.Background())
		b.sendText(chatID, "✅ <b>Подтверждение отчётов:</b>\nПроверены входящие отчёты в <code>reports/incoming/</code>. Если есть новые, карточки с кнопками подтверждения уже отправлены в этот чат; также они доступны в веб-дашборде.")
	case data == "adm_aicc_errors":
		b.showAICCErrors(chatID)
	case data == "adm_aicc_sync":
		b.runAdminHubSync(chatID)
	case data == "adm_aicc_hydrogen":
		b.showHydrogenControlPanel(chatID, msgID)
	case data == "adm_aicc_policy":
		b.sendText(chatID, "📜 <b>Политика моделей ChatGPT Work:</b>\n• Economy: GPT-6 Luna или GPT-6.1 Sol (1 пакет/сутки)\n• Balanced: GPT-6.1 Sol / GPT-6.2 Sol\n• Intensive: GPT-6.2 Sol на PR\n• Astra и доплаты запрещены.")
	case data == "adm_aicc_h_low":
		b.setHydrogenModelAndRefresh(chatID, msgID, learninghub.ModelHydrogenLow)
	case data == "adm_aicc_h_med":
		b.setHydrogenModelAndRefresh(chatID, msgID, learninghub.ModelHydrogenMedium)
	case data == "adm_aicc_h_high":
		b.setHydrogenModelAndRefresh(chatID, msgID, learninghub.ModelHydrogenHigh)
	case data == "adm_aicc_h_xhigh":
		b.setHydrogenModelAndRefresh(chatID, msgID, learninghub.ModelHydrogenXHigh)
	case data == "adm_aicc_h_toggle_xhigh":
		if b.hydrogen != nil {
			b.hydrogen.ToggleXHigh()
		}
		b.showHydrogenControlPanel(chatID, msgID)
	case data == "adm_aicc_h_pause":
		if b.hydrogen != nil {
			b.hydrogen.TogglePaused()
		}
		b.showHydrogenControlPanel(chatID, msgID)
	case data == "adm_aicc_h_conc1":
		if b.hydrogen != nil {
			b.hydrogen.SetMaxConcurrent(1)
		}
		b.showHydrogenControlPanel(chatID, msgID)
	case data == "adm_aicc_h_conc2":
		if b.hydrogen != nil {
			b.hydrogen.SetMaxConcurrent(2)
		}
		b.showHydrogenControlPanel(chatID, msgID)
	case data == "adm_aicc_h_reset_all":
		if b.hydrogen != nil {
			for _, u := range b.auth.ListUsers() {
				if u.GitHubLogin != "" {
					_ = b.hydrogen.ResetSession(u.ID)
				}
			}
		}
		b.sendText(chatID, "🔄 Все учебные сессии Hydrogen сброшены (прогресс в Hub сохранён).")
	case strings.HasPrefix(data, "adm_rep_ref_ok:"):
		key := strings.TrimPrefix(data, "adm_rep_ref_ok:")
		b.learnStateMu.Lock()
		ref, exists := b.adminReportRefs[key]
		b.learnStateMu.Unlock()
		if !exists {
			b.sendText(chatID, "⚠️ Заявка не найдена в кэше уведомлений (проверьте в веб-дашборде).")
			return true
		}
		b.confirmIncomingReportAdmin(chatID, ref[0], ref[1])
	case strings.HasPrefix(data, "adm_rep_ok:"):
		rest := strings.TrimPrefix(data, "adm_rep_ok:")
		reqID, commitSha, ok := strings.Cut(rest, ":")
		if ok {
			b.confirmIncomingReportAdmin(chatID, reqID, commitSha)
		}
	case strings.HasPrefix(data, "adm_rep_no:"):
		reqID := strings.TrimPrefix(data, "adm_rep_no:")
		b.sendText(chatID, fmt.Sprintf("❎ Отчёт по заявке <code>%s</code> отклонён администратором (импорт не выполнен).", html.EscapeString(reqID)))
	}
	return true
}

func (b *Bot) showAdminLearningManagement(chatID int64, msgID int) {
	b.editOrSendHTML(chatID, msgID, "⚙️ <b>Управление обучением</b>", learningMenu([][]tgbotapi.InlineKeyboardButton{
		{learnButton("📥 Требуют внимания", "adm_learn_attention")},
		{learnButton("👥 Участники", "adm_learn_participants"), learnButton("📅 Учебные планы", "adm_learn_plans")},
		{learnButton("🗺 Учебная программа", "adm_learn_program"), learnButton("🤖 AI и интеграции", "adm_aicc_menu")},
		{learnButton("🌐 Дашборд", "adm_learn_dashboard"), learnButton("⬅️ Назад", "adm_learn_back")},
	}))
}

func (b *Bot) showAdminLearningSection(chatID int64, msgID int, name string, rows [][]tgbotapi.InlineKeyboardButton) {
	rows = append(rows, []tgbotapi.InlineKeyboardButton{learnButton("⬅️ Управление", "adm_learn_menu")})
	b.editOrSendHTML(chatID, msgID, "<b>"+html.EscapeString(name)+"</b>", learningMenu(rows))
}

func (b *Bot) showAdminLearningAttention(chatID int64, msgID int) {
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	raw, err := b.hubAdmin.Dashboard(ctx)
	var data struct {
		Proposals []struct{ Status string }
		Sync      struct{ Error string }
		Cloud     struct{ Requests []struct{ Status string } }
	}
	if err != nil || json.Unmarshal(raw, &data) != nil {
		b.sendText(chatID, "Не удалось проверить ожидающие действия. Попробуйте ещё раз.")
		return
	}
	waiting, review := 0, 0
	for _, p := range data.Proposals {
		if p.Status == "pending" {
			waiting++
		}
	}
	for _, r := range data.Cloud.Requests {
		if r.Status == "queued" {
			review++
		}
	}
	text := fmt.Sprintf("📥 <b>Требуют внимания</b>\n\nПланы на согласовании: %d\nЗапросы в очереди ChatGPT: %d", waiting, review)
	if data.Sync.Error != "" {
		text += "\nGitHub сообщает об ошибке синхронизации."
	}
	b.editOrSendHTML(chatID, msgID, text, learningMenu([][]tgbotapi.InlineKeyboardButton{
		{learnButton("Планы", "adm_learn_proposals"), learnButton("Входящие отчёты", "adm_aicc_confirm_help")},
		{learnButton("Очередь ChatGPT", "adm_aicc_queue"), learnButton("Интеграции", "adm_aicc_errors")},
		{learnButton("⬅️ Управление", "adm_learn_menu")},
	}))
}

func (b *Bot) showAIControlCenter(chatID int64, msgID int) {
	text := "🤖 <b>AI Control Center</b>\n\nУправление Hydrogen (Gemini 4), очередью ChatGPT Work, подтверждением отчётов, политикой моделей и ошибками:"
	markup := tgbotapi.NewInlineKeyboardMarkup(
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("🧠 Hydrogen (Gemini 4)", "adm_aicc_hydrogen"),
			tgbotapi.NewInlineKeyboardButtonData("☁️ Очередь ChatGPT", "adm_aicc_queue"),
		),
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("✅ Подтверждение отчётов", "adm_aicc_confirm_help"),
			tgbotapi.NewInlineKeyboardButtonData("📜 Настройки моделей", "adm_aicc_policy"),
		),
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("⚠️ Ошибки и синк", "adm_aicc_errors"),
			tgbotapi.NewInlineKeyboardButtonData("🔄 Синхронизировать GitHub", "adm_aicc_sync"),
		),
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("⬅️ Управление", "adm_learn_menu"),
		),
	)
	b.editOrSendHTML(chatID, msgID, text, markup)
}

func (b *Bot) showHydrogenControlPanel(chatID int64, msgID int) {
	if b.hydrogen == nil {
		b.sendText(chatID, "⚠️ Модуль Hydrogen не инициализирован.")
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	st := b.hydrogen.Status(ctx)

	avail := "не обнаружены"
	if len(st.AvailableModels) > 0 {
		avail = strings.Join(st.AvailableModels, ", ")
	}
	agyBadge := "❌ недоступен"
	if st.AgyAvailable {
		agyBadge = "✅ доступен"
	}
	pauseBtn := "⏸ Пауза Hydrogen"
	statusStr := "🟢 Активен"
	if st.Paused {
		pauseBtn = "▶️ Возобновить Hydrogen"
		statusStr = "⏸ Приостановлен"
	}
	xhighStr := "🔒 запрещён"
	if st.AllowXHigh {
		xhighStr = "🔓 разрешён"
	}
	lastErr := "нет"
	if st.LastError != "" {
		lastErr = truncateRunes(st.LastError, 120)
	}

	text := fmt.Sprintf("🧠 <b>Управление Hydrogen (Gemini 4)</b>\n\n"+
		"• Статус: <b>%s</b>\n"+
		"• Бинарник agy: %s\n"+
		"• Доступные модели: <code>%s</code>\n"+
		"• Активная модель: <code>%s</code>\n"+
		"• Режим XHigh: %s\n"+
		"• Параллельность: <b>%d</b> (в работе: %d, в очереди: %d)\n"+
		"• Сессий с историей: <b>%d</b> | Всего запросов: <b>%d</b>\n"+
		"• Длительность последнего запроса: <b>%d мс</b>\n"+
		"• Последняя ошибка: <i>%s</i>",
		statusStr, agyBadge, html.EscapeString(avail), html.EscapeString(st.DefaultModel),
		xhighStr, st.MaxConcurrent, st.InFlight, st.Queued,
		st.ActiveSessions, st.TotalRequests, st.LastDurationMs, html.EscapeString(lastErr))

	markup := tgbotapi.NewInlineKeyboardMarkup(
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("Low", "adm_aicc_h_low"),
			tgbotapi.NewInlineKeyboardButtonData("Medium", "adm_aicc_h_med"),
			tgbotapi.NewInlineKeyboardButtonData("High", "adm_aicc_h_high"),
			tgbotapi.NewInlineKeyboardButtonData("XHigh", "adm_aicc_h_xhigh"),
		),
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("🔐 XHigh: "+xhighStr, "adm_aicc_h_toggle_xhigh"),
			tgbotapi.NewInlineKeyboardButtonData(pauseBtn, "adm_aicc_h_pause"),
		),
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("Лимит: 1", "adm_aicc_h_conc1"),
			tgbotapi.NewInlineKeyboardButtonData("Лимит: 2", "adm_aicc_h_conc2"),
			tgbotapi.NewInlineKeyboardButtonData("🔄 Сброс сессий", "adm_aicc_h_reset_all"),
		),
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("🔙 AI Control Center", "adm_aicc_menu"),
		),
	)
	b.editOrSendHTML(chatID, msgID, text, markup)
}

func (b *Bot) setHydrogenModelAndRefresh(chatID int64, msgID int, model string) {
	if b.hydrogen == nil {
		return
	}
	if err := b.hydrogen.SetModel(model); err != nil {
		b.sendText(chatID, fmt.Sprintf("⚠️ %s", html.EscapeString(err.Error())))
		return
	}
	b.showHydrogenControlPanel(chatID, msgID)
}

func (b *Bot) showAdminHubMembers(chatID int64) {
	var sb strings.Builder
	sb.WriteString("👤 <b>Привязки Telegram ↔ GitHub:</b>\n\n")
	for _, u := range b.auth.ListUsers() {
		gh := u.GitHubLogin
		if gh == "" {
			gh = "— (не привязан к Hub)"
		}
		sb.WriteString(fmt.Sprintf("• <code>%d</code> | роль <b>%s</b> | GitHub: <code>%s</code>\n", u.ID, html.EscapeString(string(u.Role)), html.EscapeString(gh)))
	}
	b.sendText(chatID, sb.String())
}

func (b *Bot) showAdminTeamProgress(chatID int64) {
	if b.hubAdmin == nil || !b.hubAdmin.Enabled() {
		b.sendText(chatID, "⚠️ HUB_BOOTSTRAP_TOKEN не настроен.")
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	raw, err := b.hubAdmin.Dashboard(ctx)
	if err != nil {
		b.sendText(chatID, fmt.Sprintf("⚠️ %s", html.EscapeString(err.Error())))
		return
	}
	var dash struct {
		Stats struct {
			Open      int `json:"open"`
			Completed int `json:"completed"`
		} `json:"stats"`
		Sync struct {
			Mode        string `json:"mode"`
			Head        string `json:"head"`
			LastSuccess string `json:"last_success"`
			Error       string `json:"error"`
		} `json:"sync"`
		Cloud struct {
			Requests []any `json:"requests"`
			Reports  []any `json:"reports"`
		} `json:"cloud"`
	}
	_ = json.Unmarshal(raw, &dash)
	text := fmt.Sprintf("📊 <b>Общая успеваемость Learning Hub</b>\n\n"+
		"• Открытых задач: <b>%d</b> | Завершено: <b>%d</b>\n"+
		"• Заявок ChatGPT: <b>%d</b> | Оригиналов отчётов: <b>%d</b>\n"+
		"• Зеркало (%s): SHA <code>%s</code>\n• Последний синк: %s",
		dash.Stats.Open, dash.Stats.Completed,
		len(dash.Cloud.Requests), len(dash.Cloud.Reports),
		html.EscapeString(dash.Sync.Mode), html.EscapeString(dash.Sync.Head), html.EscapeString(dash.Sync.LastSuccess))
	if dash.Sync.Error != "" {
		text += "\n⚠️ Ошибка синка: " + html.EscapeString(dash.Sync.Error)
	}
	b.sendText(chatID, text)
}

func (b *Bot) showAdminProposals(chatID int64) {
	if b.hubAdmin == nil || !b.hubAdmin.Enabled() {
		b.sendText(chatID, "⚠️ HUB_BOOTSTRAP_TOKEN не настроен.")
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	raw, err := b.hubAdmin.Dashboard(ctx)
	if err != nil {
		b.sendText(chatID, fmt.Sprintf("⚠️ %s", html.EscapeString(err.Error())))
		return
	}
	var dash struct {
		Proposals []struct {
			Title  string `json:"title"`
			Status string `json:"status"`
		} `json:"proposals"`
	}
	_ = json.Unmarshal(raw, &dash)
	if len(dash.Proposals) == 0 {
		b.sendText(chatID, "🤝 Ожидающих предложений по планам нет.")
		return
	}
	var sb strings.Builder
	sb.WriteString("🤝 <b>Планы и согласования:</b>\n\n")
	for _, p := range dash.Proposals {
		sb.WriteString(fmt.Sprintf("• %s — <i>%s</i>\n", html.EscapeString(p.Title), html.EscapeString(p.Status)))
	}
	b.sendText(chatID, sb.String())
}

func (b *Bot) showAdminCompetencies(chatID int64) {
	if b.hubAdmin == nil || !b.hubAdmin.Enabled() {
		b.sendText(chatID, "⚠️ HUB_BOOTSTRAP_TOKEN не настроен.")
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	raw, err := b.hubAdmin.Dashboard(ctx)
	if err != nil {
		b.sendText(chatID, fmt.Sprintf("⚠️ %s", html.EscapeString(err.Error())))
		return
	}
	var dash struct {
		Competencies []struct {
			ID    string `json:"id"`
			Title string `json:"title"`
			Track string `json:"track"`
		} `json:"competencies"`
	}
	_ = json.Unmarshal(raw, &dash)
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("🗺 <b>Действующая карта компетенций (%d):</b>\n\n", len(dash.Competencies)))
	for i, c := range dash.Competencies {
		if i >= 12 {
			sb.WriteString(fmt.Sprintf("• …и ещё %d (полный граф — в веб-дашборде)\n", len(dash.Competencies)-12))
			break
		}
		sb.WriteString(fmt.Sprintf("• <code>%s</code> — %s (<i>%s</i>)\n", html.EscapeString(c.ID), html.EscapeString(c.Title), html.EscapeString(c.Track)))
	}
	b.sendText(chatID, sb.String())
}

func (b *Bot) showAdminPriorities(chatID int64) {
	ghLogin := b.auth.GetGitHubLogin(b.cfg.TelegramAdminID)
	if ghLogin == "" {
		ghLogin = "ardont"
	}
	b.showLearnerRank(chatID, ghLogin)
}

func (b *Bot) showLearnerSearchResultForAdmin(chatID int64, q string) {
	ghLogin := b.auth.GetGitHubLogin(b.cfg.TelegramAdminID)
	if ghLogin == "" {
		ghLogin = "ardont"
	}
	b.sendLearnerSearch(chatID, ghLogin, q)
}

func (b *Bot) showAICCErrors(chatID int64) {
	var sb strings.Builder
	sb.WriteString("⚠️ <b>Журнал ошибок и состояния AI/Hub:</b>\n\n")
	if b.hubAdmin != nil && b.hubAdmin.Enabled() {
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		health, err := b.readHubSyncHealth(ctx)
		cancel()
		if err == nil {
			sb.WriteString("<b>GitHub</b>\n" + esc(health.text()) + "\n\n")
		}
	}
	if b.hydrogen != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		st := b.hydrogen.Status(ctx)
		cancel()
		hErr := "нет"
		if st.LastError != "" {
			hErr = st.LastError
		}
		sb.WriteString("• <b>Hydrogen:</b> " + html.EscapeString(hErr) + "\n")
	}
	if b.hubAdmin != nil && b.hubAdmin.Enabled() {
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		raw, err := b.hubAdmin.Dashboard(ctx)
		cancel()
		if err != nil {
			sb.WriteString("• <b>Hub API:</b> " + html.EscapeString(err.Error()) + "\n")
		} else {
			var dash struct {
				Sync struct {
					Error string `json:"error"`
				} `json:"sync"`
				Search struct {
					LastError *struct {
						Message string `json:"message"`
					} `json:"last_error"`
				} `json:"search"`
			}
			_ = json.Unmarshal(raw, &dash)
			syncErr := "нет"
			if dash.Sync.Error != "" {
				syncErr = dash.Sync.Error
			}
			idxErr := "нет"
			if dash.Search.LastError != nil && dash.Search.LastError.Message != "" {
				idxErr = dash.Search.LastError.Message
			}
			sb.WriteString("• <b>GitHub Sync:</b> " + html.EscapeString(syncErr) + "\n")
			sb.WriteString("• <b>FTS5 Mirror:</b> " + html.EscapeString(idxErr) + "\n")
		}
	}
	b.sendText(chatID, sb.String())
}

func (b *Bot) showAdminCloudQueue(chatID int64) {
	if b.hubAdmin == nil || !b.hubAdmin.Enabled() {
		b.sendText(chatID, "⚠️ HUB_BOOTSTRAP_TOKEN не настроен.")
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	raw, err := b.hubAdmin.CloudQueue(ctx)
	if err != nil {
		b.sendText(chatID, fmt.Sprintf("⚠️ %s", html.EscapeString(err.Error())))
		return
	}
	var q struct {
		Requests []struct {
			ID       string `json:"id"`
			Type     string `json:"type"`
			Actor    string `json:"actor"`
			Goal     string `json:"goal"`
			Priority string `json:"priority"`
		} `json:"requests"`
	}
	_ = json.Unmarshal(raw, &q)
	if len(q.Requests) == 0 {
		b.sendText(chatID, "☁️ Очередь ChatGPT пуста (0 заявок в статусе queued).")
		return
	}
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("☁️ <b>Очередь ChatGPT (%d):</b>\n\n", len(q.Requests)))
	for i, r := range q.Requests {
		if i >= 8 {
			break
		}
		sb.WriteString(fmt.Sprintf("• <code>%s</code> [%s/%s] (%s)\n  %s\n", r.ID[:12], html.EscapeString(r.Type), html.EscapeString(r.Priority), html.EscapeString(r.Actor), html.EscapeString(truncateRunes(r.Goal, 90))))
	}
	b.sendText(chatID, sb.String())
}

func (b *Bot) runAdminHubSync(chatID int64) {
	if b.hubAdmin == nil || !b.hubAdmin.Enabled() {
		b.sendText(chatID, "⚠️ HUB_BOOTSTRAP_TOKEN не настроен.")
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	raw, err := b.hubAdmin.Sync(ctx)
	if err != nil {
		b.sendText(chatID, fmt.Sprintf("⚠️ Ошибка синхронизации: %s", html.EscapeString(err.Error())))
		return
	}
	var st struct {
		Head   string `json:"head"`
		Search struct {
			Mirror struct {
				SHA     string `json:"sha"`
				Changed int    `json:"changed"`
			} `json:"mirror"`
		} `json:"search"`
	}
	_ = json.Unmarshal(raw, &st)
	b.sendText(chatID, fmt.Sprintf("🔄 <b>Синхронизация выполнена!</b>\n• GitHub HEAD: <code>%s</code>\n• Зеркало FTS5: SHA <code>%s</code> (изменено файлов: %d)",
		html.EscapeString(st.Head), html.EscapeString(st.Search.Mirror.SHA), st.Search.Mirror.Changed))
}

func (b *Bot) confirmIncomingReportAdmin(chatID int64, reqID, commitSha string) {
	if b.hubAdmin == nil || !b.hubAdmin.Enabled() {
		b.sendText(chatID, "⚠️ HUB_BOOTSTRAP_TOKEN не настроен.")
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	raw, err := b.hubAdmin.Command(ctx, "report_confirm", map[string]any{
		"request_id": reqID,
		"commit":     commitSha,
		"confirmed":  true,
	})
	if err != nil {
		b.sendText(chatID, fmt.Sprintf("⚠️ Подтверждение импорта отклонено Hub: %s", html.EscapeString(err.Error())))
		return
	}
	var out struct {
		Target string `json:"target"`
	}
	_ = json.Unmarshal(raw, &out)
	b.sendText(chatID, fmt.Sprintf("✅ <b>Доверенный импорт подтверждён!</b>\n• Заявка: <code>%s</code>\n• Commit SHA: <code>%s</code>\n• Оригинал SHA-256: <code>%s</code>",
		html.EscapeString(reqID), html.EscapeString(commitSha), html.EscapeString(out.Target)))
}

// startLearningWorkers handles opt-in morning plans, evening check-ins, and incoming GitHub report notifications.
func (b *Bot) startLearningWorkers(ctx context.Context) {
	mskLoc := time.FixedZone("MSK", 3*3600)
	ticker := time.NewTicker(60 * time.Second)
	defer ticker.Stop()

	var lastReportCheck, lastSyncCheck time.Time
	var lastSyncIssue string
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if b.hubCli == nil || !b.hubCli.Enabled() {
				continue
			}
			nowMSK := time.Now().In(mskLoc)
			day := nowMSK.Format("2006-01-02")

			if b.learnPrefs != nil {
				for _, u := range b.auth.ListUsers() {
					if u.GitHubLogin == "" || (!b.auth.IsLearner(u.ID) && !b.auth.IsAdmin(u.ID)) {
						continue
					}
					pref := b.learnPrefs.Get(u.ID)
					if pref.MorningPlan && nowMSK.Hour() == 9 && pref.LastMorningDay != day {
						b.learnPrefs.MarkSent(u.ID, "morning", day)
						b.sendMorningFollowup(u.ID, u.GitHubLogin)
					}
					if pref.EveningCheckin && nowMSK.Hour() == 21 && pref.LastEveningDay != day {
						b.learnPrefs.MarkSent(u.ID, "evening", day)
						b.editOrSendHTML(u.ID, 0, "🌙 <b>Итог дня</b>\nЧто удалось? Что застопорилось? Наставник поможет выбрать один следующий шаг.", learningMenu([][]tgbotapi.InlineKeyboardButton{{learnButton("Ответить наставнику", "learn_followup"), learnButton("Уведомления", "learn_settings")}}))
					}
				}
			}

			if b.hubAdmin != nil && b.hubAdmin.Enabled() && time.Since(lastSyncCheck) >= 5*time.Minute {
				lastSyncCheck = time.Now()
				lastSyncIssue = b.monitorHubSync(ctx, lastSyncIssue)
			}

			if b.hubAdmin != nil && b.hubAdmin.Enabled() && b.cfg.GitHubStudyToken != "" && time.Since(lastReportCheck) >= 5*time.Minute {
				lastReportCheck = time.Now()
				b.checkIncomingReportsForAdmin(ctx)
			}

			// Weekly priority review (Sundays 18:00 MSK) and monthly map review (1st day 10:00 MSK) — single unified worker, zero extra daemons
			if b.deliveries != nil && b.cfg.TelegramAdminID > 0 {
				if nowMSK.Weekday() == time.Sunday && nowMSK.Hour() == 18 {
					weekKey := nowMSK.Format("2006-W01")
					if !b.deliveries.HasDelivered("weekly-prio-"+weekKey, b.cfg.TelegramAdminID, "program_cadence") {
						b.deliveries.MarkDelivered("weekly-prio-"+weekKey, b.cfg.TelegramAdminID, "program_cadence")
						b.sendText(b.cfg.TelegramAdminID, "🎯 <b>Еженедельный анализ приоритетов DS Learning Hub</b>\nПроверьте актуальные приоритеты в разделе «👥 Управление обучением» → «🎯 Приоритеты» или отправьте заявку в ChatGPT Work; изменения применяются только после согласования участниками.")
					}
				}
				if nowMSK.Day() == 1 && nowMSK.Hour() == 10 {
					monthKey := nowMSK.Format("2006-01")
					if !b.deliveries.HasDelivered("monthly-map-"+monthKey, b.cfg.TelegramAdminID, "program_cadence") {
						b.deliveries.MarkDelivered("monthly-map-"+monthKey, b.cfg.TelegramAdminID, "program_cadence")
						b.sendText(b.cfg.TelegramAdminID, "🗺 <b>Ежемесячный обзор карты компетенций DS Learning Hub</b>\nПора пересмотреть предложения по развитию карты компетенций в разделе «👥 Управление обучением» → «🗺 Карта компетенций». Изменения вступают в силу только после утверждения.")
					}
				}
			}
		}
	}
}

func (b *Bot) checkIncomingReportsForAdmin(ctx context.Context) {
	qRaw, err := b.hubAdmin.CloudQueue(ctx)
	if err != nil {
		return
	}
	var q struct {
		Requests []struct {
			ID    string `json:"id"`
			Actor string `json:"actor"`
			Goal  string `json:"goal"`
		} `json:"requests"`
	}
	if err := json.Unmarshal(qRaw, &q); err != nil || len(q.Requests) == 0 {
		return
	}

	reqClient := &http.Client{Timeout: 10 * time.Second}
	for _, r := range q.Requests {
		if b.deliveries != nil && b.deliveries.HasDelivered(r.ID, b.cfg.TelegramAdminID, "incoming_report_notice") {
			continue
		}
		path := fmt.Sprintf("reports/incoming/%s.json", r.ID)
		apiURL := fmt.Sprintf("https://api.github.com/repos/%s/commits?path=%s&per_page=1", b.cfg.GitHubStudyRepo, path)
		httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, apiURL, nil)
		if err != nil {
			continue
		}
		httpReq.Header.Set("Authorization", "Bearer "+b.cfg.GitHubStudyToken)
		httpReq.Header.Set("Accept", "application/vnd.github+json")
		resp, err := reqClient.Do(httpReq)
		if err != nil {
			continue
		}
		var commits []struct {
			SHA     string `json:"sha"`
			HTMLURL string `json:"html_url"`
		}
		_ = json.NewDecoder(resp.Body).Decode(&commits)
		resp.Body.Close()
		if len(commits) == 0 || len(commits[0].SHA) < 40 {
			continue
		}
		commitSHA := commits[0].SHA

		// Fetch raw incoming report from that exact commit SHA
		rawURL := fmt.Sprintf("https://api.github.com/repos/%s/contents/%s?ref=%s", b.cfg.GitHubStudyRepo, path, commitSHA)
		rawReq, _ := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
		rawReq.Header.Set("Authorization", "Bearer "+b.cfg.GitHubStudyToken)
		rawReq.Header.Set("Accept", "application/vnd.github.raw+json")
		rawResp, err := reqClient.Do(rawReq)
		if err != nil || rawResp.StatusCode != http.StatusOK {
			if rawResp != nil {
				rawResp.Body.Close()
			}
			continue
		}
		var bodyBuf [4096]byte
		n, _ := rawResp.Body.Read(bodyBuf[:])
		rawResp.Body.Close()

		if b.deliveries != nil {
			b.deliveries.MarkDelivered(r.ID, b.cfg.TelegramAdminID, "incoming_report_notice")
		}

		// Note callback_data limit is 64 bytes; store mapping if >64 or truncate carefully
		// Use short 12-char commit prefix? No, report_confirm needs full 40-char SHA! Store in pendingAdminReport map.
		key := r.ID[:12]
		b.learnStateMu.Lock()
		if b.adminReportRefs == nil {
			b.adminReportRefs = make(map[string][2]string)
		}
		b.adminReportRefs[key] = [2]string{r.ID, commitSHA}
		b.learnStateMu.Unlock()

		msgText := fmt.Sprintf("📥 <b>Новый отчёт ChatGPT на подтверждение</b>\n\n"+
			"• <b>Заявка:</b> <code>%s</code> (%s)\n"+
			"• <b>Цель:</b> %s\n"+
			"• <b>Commit SHA:</b> <code>%s</code>\n"+
			"• <b>GitHub:</b> %s\n\n"+
			"<b>Содержимое:</b>\n<pre>%s</pre>",
			html.EscapeString(r.ID), html.EscapeString(r.Actor),
			html.EscapeString(truncateRunes(r.Goal, 120)),
			html.EscapeString(commitSHA),
			html.EscapeString(commits[0].HTMLURL),
			html.EscapeString(truncateRunes(string(bodyBuf[:n]), 900)))

		markup := tgbotapi.NewInlineKeyboardMarkup(
			tgbotapi.NewInlineKeyboardRow(
				tgbotapi.NewInlineKeyboardButtonData("✅ Подтвердить импорт", "adm_rep_ref_ok:"+key),
				tgbotapi.NewInlineKeyboardButtonData("❌ Отклонить", "adm_rep_no:"+key),
			),
		)
		m := tgbotapi.NewMessage(b.cfg.TelegramAdminID, msgText)
		m.ParseMode = "HTML"
		m.ReplyMarkup = markup
		_, _ = b.api.Send(m)
	}
}
