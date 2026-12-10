package telegram

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"regexp"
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
		tgbotapi.NewKeyboardButtonRow(
			tgbotapi.NewKeyboardButton("🎓 Моё обучение"),
			tgbotapi.NewKeyboardButton("👥 Управление обучением"),
		),
		tgbotapi.NewKeyboardButtonRow(
			tgbotapi.NewKeyboardButton("🤖 AI Control Center"),
			tgbotapi.NewKeyboardButton("🌐 Дашборд"),
		),
		tgbotapi.NewKeyboardButtonRow(
			tgbotapi.NewKeyboardButton("⬅️ Вернуться в SuperBot"),
		),
	)
	keyboard.ResizeKeyboard = true
	keyboard.InputFieldPlaceholder = "Учебный кабинет администратора..."
	return keyboard
}

func (b *Bot) isAdminLearningMode(userID int64) bool {
	b.adminModeMu.RLock()
	defer b.adminModeMu.RUnlock()
	return b.adminMode[userID] == "learning"
}

func (b *Bot) setAdminMode(userID int64, mode string) {
	b.adminModeMu.Lock()
	defer b.adminModeMu.Unlock()
	if b.adminMode == nil {
		b.adminMode = make(map[int64]string)
	}
	b.adminMode[userID] = mode
}

// handleAdminLearningCallback handles admin-only Learning Hub & AI Control Center callbacks.
func (b *Bot) handleAdminLearningCallback(cb *tgbotapi.CallbackQuery, answerCb func(string, bool)) bool {
	data := cb.Data
	if !strings.HasPrefix(data, "adm_learn_") && !strings.HasPrefix(data, "adm_aicc_") && !strings.HasPrefix(data, "adm_rep_") {
		return false
	}
	userID := cb.From.ID
	if !b.auth.IsAdmin(userID) && userID != b.cfg.TelegramAdminID {
		answerCb("🔒 Только для администратора.", true)
		return true
	}

	chatID := cb.Message.Chat.ID
	msgID := cb.Message.MessageID
	answerCb("", false)

	switch {
	case data == "adm_learn_menu":
		b.showAdminLearningManagement(chatID, msgID)
	case data == "adm_learn_members":
		b.showAdminHubMembers(chatID)
	case data == "adm_learn_progress":
		b.showAdminTeamProgress(chatID)
	case data == "adm_learn_assign":
		b.sendText(chatID, "📌 <b>Назначение задания:</b>\nОтправьте команду:\n<code>/hub_assign &lt;Issue&gt; &lt;github_login&gt; &lt;Название&gt;</code>")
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
	text := "👥 <b>Управление обучением DS Learning Hub</b>\n\nУправление участниками, прогрессом, компетенциями, планами, приоритетами, библиотекой и GitHub:"
	markup := tgbotapi.NewInlineKeyboardMarkup(
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("👤 Участники и привязки", "adm_learn_members"),
			tgbotapi.NewInlineKeyboardButtonData("📊 Общий прогресс", "adm_learn_progress"),
		),
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("🗺 Карта компетенций", "adm_learn_skills"),
			tgbotapi.NewInlineKeyboardButtonData("📌 Назначить задание", "adm_learn_assign"),
		),
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("🤝 Планы и согласования", "adm_learn_proposals"),
			tgbotapi.NewInlineKeyboardButtonData("🎯 Приоритеты", "adm_learn_priorities"),
		),
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("📚 Библиотека", "adm_learn_library"),
			tgbotapi.NewInlineKeyboardButtonData("🔄 Синхронизация GitHub", "adm_aicc_sync"),
		),
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("🛡 Роли SuperBot", "menu_users"),
			tgbotapi.NewInlineKeyboardButtonData("⬅️ Назад в SuperBot", "menu_main"),
		),
	)
	b.editOrSendHTML(chatID, msgID, text, markup)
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
			tgbotapi.NewInlineKeyboardButtonData("⬅️ Назад в SuperBot", "menu_main"),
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

	var lastReportCheck time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			nowMSK := time.Now().In(mskLoc)
			b.runDynamicUserCoachTick(ctx, nowMSK)
			if b.hubCli == nil || !b.hubCli.Enabled() {
				continue
			}
			day := nowMSK.Format("2006-01-02")

			if b.learnPrefs != nil {
				for _, u := range b.auth.ListUsers() {
					if u.GitHubLogin == "" {
						continue
					}
					pref := b.learnPrefs.Get(u.ID)
					if pref.MorningPlan && nowMSK.Hour() == 9 && pref.LastMorningDay != day {
						b.learnPrefs.MarkSent(u.ID, "morning", day)
						b.showLearnerToday(u.ID, u.GitHubLogin, 0)
					}
					if pref.EveningCheckin && nowMSK.Hour() == 21 && pref.LastEveningDay != day {
						b.learnPrefs.MarkSent(u.ID, "evening", day)
						b.sendText(u.ID, "🌙 <b>Вечерний check-in:</b>\nКак прошёл учебный день? Напишите пару слов Hydrogen — подведём итог и скорректируем завтрашний план.")
					}
				}
				b.runDynamicLearnerCoachTick(ctx, nowMSK)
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

var thinkTagRe = regexp.MustCompile(`(?is)<think>.*?</think>`)

func (b *Bot) runDynamicLearnerCoachTick(ctx context.Context, nowMSK time.Time) {
	if b.learnPrefs == nil || b.hubCli == nil || !b.hubCli.Enabled() {
		return
	}
	if nowMSK.Hour() < 9 || nowMSK.Hour() > 22 {
		return
	}
	nowUTC := time.Now().UTC()
	for _, u := range b.auth.ListUsers() {
		if u.GitHubLogin == "" || u.ID == b.cfg.TelegramAdminID {
			continue
		}
		pref := b.learnPrefs.Get(u.ID)
		if !pref.IsDynamicEnabled() {
			continue
		}
		if pref.MorningPlan && nowMSK.Hour() == 9 && nowMSK.Minute() < 25 {
			continue
		}
		if pref.EveningCheckin && nowMSK.Hour() == 21 && nowMSK.Minute() < 25 {
			continue
		}

		lastAct := learninghub.ParsePrefTime(pref.LastActivityAt)
		if lastAct.IsZero() {
			lastAct = u.CreatedAt
		}
		sinceAct := 120 * time.Minute
		if !lastAct.IsZero() {
			sinceAct = nowUTC.Sub(lastAct)
		}
		// Never interrupt while learner is actively chatting in the bot
		if sinceAct < 45*time.Minute {
			continue
		}

		minCoachInterval := 90 * time.Minute
		if sinceAct >= 6*time.Hour {
			minCoachInterval = 4 * time.Hour
		}
		lastCoach := learninghub.ParsePrefTime(pref.LastCoachSentAt)
		if !lastCoach.IsZero() && nowUTC.Sub(lastCoach) < minCoachInterval {
			continue
		}

		v, err := b.fetchContextView(u.GitHubLogin)
		if err != nil {
			continue
		}

		focus := pickNextLearnerFocus(pref.LastCoachFocus, v)
		msgText := b.generateDynamicLearnerCoachText(ctx, u.GitHubLogin, v, focus, int(sinceAct.Minutes()))
		var btnRow []tgbotapi.InlineKeyboardButton
		if v.Onboarding == nil {
			btnRow = []tgbotapi.InlineKeyboardButton{
				tgbotapi.NewInlineKeyboardButtonData("🚀 Начать Onboarding", "learn_onboarding"),
				tgbotapi.NewInlineKeyboardButtonData("📖 Продолжить", "learn_continue"),
			}
		} else {
			btnRow = []tgbotapi.InlineKeyboardButton{
				tgbotapi.NewInlineKeyboardButtonData("📖 Продолжить обучение", "learn_continue"),
				tgbotapi.NewInlineKeyboardButtonData("📄 План (.md)", "learn_today_md"),
			}
		}
		markup := tgbotapi.NewInlineKeyboardMarkup(btnRow)
		b.editOrSendHTML(u.ID, 0, msgText, markup)

		if v.hasRichDetails() {
			dateTag := nowMSK.Format("2006-01-02")
			_ = b.sendLearnerMarkdownDoc(u.ID, fmt.Sprintf("plan_%s_%s.md", sanitizeFileSlug(u.GitHubLogin), dateTag),
				"📄 Подробный план и материалы на сегодня в .md.", buildDailyPlanMarkdown(v))
		}
		b.learnPrefs.MarkDynamicCoachSent(u.ID, focus, nowUTC)
	}
}

func pickNextLearnerFocus(lastFocus string, v *hubContextView) string {
	if v == nil || v.Onboarding == nil {
		return "onboarding"
	}
	order := []string{"tasks", "learning_question", "roadmap"}
	if len(v.Assignments) == 0 && len(v.Plans) == 0 {
		order = []string{"plan", "learning_question"}
	}
	for i, k := range order {
		if k == lastFocus {
			return order[(i+1)%len(order)]
		}
	}
	return order[0]
}

func (b *Bot) generateDynamicLearnerCoachText(ctx context.Context, ghLogin string, v *hubContextView, focus string, idleMins int) string {
	if strings.TrimSpace(b.cfg.GroqAPIKey) != "" {
		if out := b.callGroqLearnerCoach(ctx, ghLogin, v, focus, idleMins); out != "" {
			return out
		}
	}
	switch focus {
	case "onboarding":
		return fmt.Sprintf("☀️ <b>Напоминание (%s)</b>\n\nПрофиль в DS Learning Hub ещё не настроен — без этого у нас нет твоего личного Roadmap и плана на день.\n\nНажми <b>«🚀 Начать Onboarding»</b> (займёт 2 минуты): расскажи про цели, опыт и свободные часы, и я сразу соберу индивидуальный маршрут!", html.EscapeString(ghLogin))
	case "plan":
		return "🧭 <b>Пора сдвинуть обучение с мёртвой точки!</b>\n\nOnboarding уже есть, но персональный план и задания ещё не запущены. Нажми <b>«📖 Продолжить обучение»</b>, чтобы я подобрал тебе первый конкретный шаг и тему на 30–40 минут сегодня."
	case "tasks":
		taskHint := "открой ближайшую тему из плана"
		if len(v.Assignments) > 0 {
			taskHint = fmt.Sprintf("задание <b>#%d %s</b>", v.Assignments[0].Issue, html.EscapeString(v.Assignments[0].Title))
		}
		return fmt.Sprintf("⚡ <b>Динамический чекин</b>\n\nУдели следующие <b>30–45 минут</b> практике: %s.\nКак продвигается решение и на каком шаге сейчас остановился(ась)?", taskHint)
	default:
		return "🧠 <b>Разминка по Data Science</b>\n\nНебольшой перерыв — отличный повод уделить 30 минут теории и практике. Напиши в чат свой вопрос или нажми <b>«📖 Продолжить обучение»</b>, чтобы получить следующий шаг и мини-квиз!"
	}
}

func (b *Bot) callGroqLearnerCoach(ctx context.Context, ghLogin string, v *hubContextView, focus string, idleMins int) string {
	goals := "Data Science и практика"
	if v != nil {
		if len(v.Goals) > 0 {
			goals = strings.Join(v.Goals, "; ")
		} else if v.Onboarding != nil && v.Onboarding.Goals != "" {
			goals = v.Onboarding.Goals
		}
	}
	openAssign := 0
	passedCnt := 0
	if v != nil {
		openAssign = len(v.Assignments)
		passedCnt = len(v.Progress)
	}
	userPrompt := fmt.Sprintf(
		"Участник: %s. Фокус: %s. Пауза активности в боте: ~%d мин. Цели: %s. Открытых заданий: %d, отмечено тем: %d.\n"+
			"Напиши короткое, тёплое, но требовательное сообщение (300-500 символов) на русском, чтобы вернуть ученика к учёбе: "+
			"мотивация, 1 конкретный вопрос (по прогрессу или лёгкий вопрос по DS/Python/математике по уровню) и чёткий микро-шаг на 30 минут. "+
			"Только Telegram HTML (<b>, <i>), без ** и без <think>.",
		ghLogin, focus, idleMins, goals, openAssign, passedCnt)

	payload, _ := json.Marshal(map[string]any{
		"model": "openai/gpt-oss-120b",
		"messages": []map[string]string{
			{"role": "system", "content": "Ты заботливый, но настойчивый AI-ментор ученика в DS Learning Hub. Никаких <think> блоков и Markdown (**). Только чистый Telegram HTML."},
			{"role": "user", "content": userPrompt},
		},
		"max_tokens":       1200,
		"temperature":      0.75,
		"reasoning_effort": "low",
	})
	reqCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, "https://api.groq.com/openai/v1/chat/completions", bytes.NewReader(payload))
	if err != nil {
		return ""
	}
	req.Header.Set("Authorization", "Bearer "+b.cfg.GroqAPIKey)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "SuperBot-LearnerCoach/1.0")
	resp, err := (&http.Client{Timeout: 15 * time.Second}).Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return ""
	}
	var out struct {
		Choices []struct {
			FinishReason string `json:"finish_reason"`
			Message      struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil || len(out.Choices) == 0 {
		return ""
	}
	if out.Choices[0].FinishReason != "stop" {
		return ""
	}
	raw := thinkTagRe.ReplaceAllString(out.Choices[0].Message.Content, "")
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	return "⚡ <b>Учебный ментор</b>\n\n" + raw
}

func (b *Bot) runDynamicUserCoachTick(ctx context.Context, nowMSK time.Time) {
	if b.learnPrefs == nil {
		return
	}
	if nowMSK.Hour() < 9 || nowMSK.Hour() > 22 {
		return
	}
	nowUTC := time.Now().UTC()
	for _, u := range b.auth.ListUsers() {
		if u.ID == b.cfg.TelegramAdminID || u.Role != "user" {
			continue
		}
		pref := b.learnPrefs.Get(u.ID)
		if !pref.IsDynamicEnabled() {
			continue
		}

		lastAct := learninghub.ParsePrefTime(pref.LastActivityAt)
		if lastAct.IsZero() {
			lastAct = u.CreatedAt
		}
		sinceAct := 120 * time.Minute
		if !lastAct.IsZero() {
			sinceAct = nowUTC.Sub(lastAct)
		}
		if sinceAct < 60*time.Minute {
			continue
		}

		minCoachInterval := 3 * time.Hour
		if sinceAct >= 12*time.Hour {
			minCoachInterval = 6 * time.Hour
		}
		lastCoach := learninghub.ParsePrefTime(pref.LastCoachSentAt)
		if !lastCoach.IsZero() && nowUTC.Sub(lastCoach) < minCoachInterval {
			continue
		}

		var openTasks []string
		if b.groups != nil {
			for _, t := range b.groups.GetTasks(u.ID) {
				if !t.Done {
					openTasks = append(openTasks, t.Text)
				}
			}
		}

		focus := "tasks"
		if len(openTasks) == 0 {
			focus = "plan_or_topic"
		}
		msgText := b.generateDynamicUserCoachText(ctx, u.Username, openTasks, focus)
		markup := tgbotapi.NewInlineKeyboardMarkup(
			tgbotapi.NewInlineKeyboardRow(
				tgbotapi.NewInlineKeyboardButtonData("📋 Мои задачи", fmt.Sprintf("grp_todo_%d", u.ID)),
				tgbotapi.NewInlineKeyboardButtonData("➕ Добавить задачу", "usr_add_task"),
			),
			tgbotapi.NewInlineKeyboardRow(
				tgbotapi.NewInlineKeyboardButtonData("⏰ Напоминания", fmt.Sprintf("grp_rems_%d", u.ID)),
			),
		)
		b.editOrSendHTML(u.ID, 0, msgText, markup)
		b.learnPrefs.MarkDynamicCoachSent(u.ID, focus, nowUTC)
	}
}

func (b *Bot) generateDynamicUserCoachText(ctx context.Context, username string, openTasks []string, focus string) string {
	groqKey := ""
	if b.cfg != nil {
		groqKey = strings.TrimSpace(b.cfg.GroqAPIKey)
	}
	if groqKey != "" {
		tasksStr := "чек-лист пока пустой"
		if len(openTasks) > 0 {
			if len(openTasks) > 4 {
				openTasks = openTasks[:4]
			}
			tasksStr = "открытые задачи: " + strings.Join(openTasks, "; ")
		}
		prompt := fmt.Sprintf(
			"Пользователь: %s. %s. Фокус: %s.\n"+
				"Напиши короткое дружелюбное динамическое сообщение (250-450 символов) на русском: поддержи темп, "+
				"если есть открытые задачи — спроси по одной из них и предложи отметить прогресс; если задач нет — предложи добавить 1-2 цели на сегодня в чек-лист или разобрать новую тему. "+
				"Только Telegram HTML (<b>, <i>), без ** и без <think>.",
			username, tasksStr, focus)
		payload, _ := json.Marshal(map[string]any{
			"model": "openai/gpt-oss-120b",
			"messages": []map[string]string{
				{"role": "system", "content": "Ты дружелюбный личный ассистент-трекер в Telegram. Никаких <think> и Markdown (**). Только чистый Telegram HTML."},
				{"role": "user", "content": prompt},
			},
			"max_tokens":       900,
			"temperature":      0.75,
			"reasoning_effort": "low",
		})
		reqCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, "https://api.groq.com/openai/v1/chat/completions", bytes.NewReader(payload))
		if err == nil {
			req.Header.Set("Authorization", "Bearer "+groqKey)
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("User-Agent", "SuperBot-UserCoach/1.0")
			resp, err := (&http.Client{Timeout: 15 * time.Second}).Do(req)
			if err == nil {
				defer resp.Body.Close()
				var out struct {
					Choices []struct {
						FinishReason string `json:"finish_reason"`
						Message      struct {
							Content string `json:"content"`
						} `json:"message"`
					} `json:"choices"`
				}
				if resp.StatusCode == http.StatusOK && json.NewDecoder(resp.Body).Decode(&out) == nil && len(out.Choices) > 0 && out.Choices[0].FinishReason == "stop" {
					raw := strings.TrimSpace(thinkTagRe.ReplaceAllString(out.Choices[0].Message.Content, ""))
					if raw != "" {
						return "⚡ <b>Напоминание и фокус</b>\n\n" + raw
					}
				}
			}
		}
	}

	if len(openTasks) > 0 {
		return fmt.Sprintf("⚡ <b>Как идут задачи?</b>\n\nВ твоём чек-листе сейчас <b>%d</b> активных задач (например: «%s»).\nЧто уже удалось закрыть? Нажми «📋 Мои задачи», чтобы отметить прогресс, или напиши сюда!", len(openTasks), html.EscapeString(openTasks[0]))
	}
	return "⚡ <b>Время сфокусироваться!</b>\n\nВ твоём чек-листе пока пусто. Накидай 1–2 задачи на сегодня кнопкой <b>«➕ Добавить задачу»</b> или напиши, над чем работаешь — помогу составить план и поставлю напоминания!"
}
