package telegram

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"os"
	"strconv"
	"strings"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"vpsbot/internal/formatter"
	"vpsbot/internal/learninghub"
)

type learnerPromptState struct {
	Kind string // "search", "submit", "material", "cloud", "avail"
	Meta map[string]string
}

func (b *Bot) getLearnerKeyboard(isAdmin bool) tgbotapi.ReplyKeyboardMarkup {
	rows := [][]tgbotapi.KeyboardButton{
		tgbotapi.NewKeyboardButtonRow(
			tgbotapi.NewKeyboardButton("📅 Сегодня"),
			tgbotapi.NewKeyboardButton("📝 Задания"),
		),
		tgbotapi.NewKeyboardButtonRow(
			tgbotapi.NewKeyboardButton("🧠 Учебный AI"),
			tgbotapi.NewKeyboardButton("📊 Мой прогресс"),
		),
		tgbotapi.NewKeyboardButtonRow(
			tgbotapi.NewKeyboardButton("📚 Материалы"),
			tgbotapi.NewKeyboardButton("🗓 Расписание"),
		),
		tgbotapi.NewKeyboardButtonRow(
			tgbotapi.NewKeyboardButton("🎯 Карьера"),
			tgbotapi.NewKeyboardButton("👥 Команда"),
		),
		tgbotapi.NewKeyboardButtonRow(
			tgbotapi.NewKeyboardButton("🌐 Дашборд"),
			tgbotapi.NewKeyboardButton("⚙️ Настройки"),
		),
	}
	if isAdmin {
		rows = append(rows, tgbotapi.NewKeyboardButtonRow(
			tgbotapi.NewKeyboardButton("🛠 Antigravity"),
			tgbotapi.NewKeyboardButton("🖥 Сервер"),
		))
	}
	kb := tgbotapi.NewReplyKeyboard(rows...)
	kb.ResizeKeyboard = true
	kb.InputFieldPlaceholder = "Вопрос учебному Hydrogen или кнопка меню..."
	return kb
}

func (b *Bot) sendLearnerKeyboard(chatID int64, isAdmin bool, text string) {
	msg := tgbotapi.NewMessage(chatID, text)
	msg.ParseMode = "HTML"
	msg.ReplyMarkup = b.getLearnerKeyboard(isAdmin)
	_, _ = b.api.Send(msg)
}

func (b *Bot) setLearnerInput(userID int64, state *learnerPromptState) {
	b.learnStateMu.Lock()
	defer b.learnStateMu.Unlock()
	if b.learnInputs == nil {
		b.learnInputs = make(map[int64]*learnerPromptState)
	}
	if state == nil {
		delete(b.learnInputs, userID)
	} else {
		b.learnInputs[userID] = state
	}
}

func (b *Bot) popLearnerInput(userID int64) *learnerPromptState {
	b.learnStateMu.Lock()
	defer b.learnStateMu.Unlock()
	if b.learnInputs == nil {
		return nil
	}
	st := b.learnInputs[userID]
	delete(b.learnInputs, userID)
	return st
}

// handleLearnerMessage strictly isolates RoleLearner from Antigravity Engineer, terminal, VPN, logs, keys, and admin tools.
func (b *Bot) handleLearnerMessage(msg *IncomingMessage) {
	b.handleLearningSessionMessage(msg, false)
}

func (b *Bot) handleLearningSessionMessage(msg *IncomingMessage, isAdmin bool) {
	chatID := msg.Chat.ID
	userID := msg.From.ID
	text := strings.TrimSpace(msg.Text)

	ghLogin := b.auth.GetGitHubLogin(userID)
	if ghLogin == "" {
		b.sendText(chatID, "🔒 <b>Аккаунт ещё не привязан к GitHub-логину.</b>\nОбратитесь к администратору программы.")
		return
	}

	if b.hubCli == nil || !b.hubCli.Enabled() {
		b.sendText(chatID, "⏳ <b>Учебный модуль Learning Hub сейчас не подключён.</b>\nОбратитесь к администратору.")
		return
	}

	if msg.Voice != nil || msg.Audio != nil {
		b.handleLearnerVoice(msg, ghLogin)
		return
	}

	if len(msg.Photo) > 0 || msg.Document != nil {
		b.sendText(chatID, "📎 Для сдачи работы или добавления материала пришлите <b>HTTPS-ссылку</b> на PR/файл и описание — я проверю контекст и оформлю через Learning Hub.")
		return
	}

	// Main navigation buttons & commands (handled in Go + Hub API without calling LLM)
	switch text {
	case "/start", "/menu":
		b.setLearnerInput(userID, nil)
		b.sendLearnerKeyboard(chatID, isAdmin, fmt.Sprintf(
			"🎓 <b>Учебный кабинет DS Learning Hub (%s)</b>\n\n"+
				"Активный AI-режим: <b>Antigravity Learning (Hydrogen)</b>\n"+
				"Пользуйтесь меню внизу или пишите учебные вопросы обычным текстом.",
			html.EscapeString(ghLogin)))
		return
	case "📅 Сегодня", "/today":
		b.setLearnerInput(userID, nil)
		b.showLearnerToday(chatID, ghLogin, 0)
		return
	case "📝 Задания", "/tasks":
		b.setLearnerInput(userID, nil)
		b.showLearnerTasksMenu(chatID, ghLogin, 0)
		return
	case "🧠 Учебный AI", "/ai":
		b.setLearnerInput(userID, nil)
		b.showLearnerAIMenu(chatID, userID, ghLogin, 0)
		return
	case "📊 Мой прогресс", "/progress", "/context":
		b.setLearnerInput(userID, nil)
		b.showLearnerProgressMenu(chatID, ghLogin, 0)
		return
	case "📚 Материалы", "/materials":
		b.setLearnerInput(userID, nil)
		b.showLearnerMaterialsMenu(chatID, 0)
		return
	case "🗓 Расписание", "/schedule":
		b.setLearnerInput(userID, nil)
		b.showLearnerScheduleMenu(chatID, ghLogin, 0)
		return
	case "🎯 Карьера", "/career":
		b.setLearnerInput(userID, nil)
		b.showLearnerCareerMenu(chatID, 0)
		return
	case "👥 Команда", "/team":
		b.setLearnerInput(userID, nil)
		b.showLearnerTeam(chatID, ghLogin, 0)
		return
	case "🌐 Дашборд", "/dashboard":
		b.setLearnerInput(userID, nil)
		b.sendHubDashboardLink(chatID, ghLogin)
		return
	case "⚙️ Настройки", "/settings":
		b.setLearnerInput(userID, nil)
		b.showLearnerSettingsMenu(chatID, userID, 0)
		return
	case "🔄 Новый учебный диалог", "/reset":
		b.setLearnerInput(userID, nil)
		if b.hydrogen != nil {
			_ = b.hydrogen.ResetSession(userID)
		}
		b.sendText(chatID, "🔄 <b>История диалога с Hydrogen сброшена.</b>\nВаш учебный прогресс, задания, оценки и цели сохранены.")
		return
	case "❓ Помощь", "/help":
		b.sendText(chatID, "🎓 <b>Навигация DS Learning Hub</b>\n\n"+
			"• Кнопки меню работают мгновенно без ожидания ответа модели.\n"+
			"• Любой свободный вопрос в чате обрабатывает учебный ассистент <b>Hydrogen (Gemini 4)</b>.\n"+
			"• Команды: <code>/today</code>, <code>/tasks</code>, <code>/progress</code>, <code>/search запрос</code>, <code>/dashboard</code>, <code>/reset</code>.")
		return
	}

	if strings.HasPrefix(strings.ToLower(text), "/search ") {
		b.setLearnerInput(userID, nil)
		q := strings.TrimSpace(text[len("/search "):])
		b.sendLearnerSearch(chatID, ghLogin, q)
		return
	}

	// Block any unrecognized slash commands for learners (security boundary)
	if strings.HasPrefix(text, "/") {
		b.sendText(chatID, "ℹ️ В учебном режиме доступны команды: <code>/today</code>, <code>/tasks</code>, <code>/progress</code>, <code>/search</code>, <code>/dashboard</code>, <code>/reset</code>, <code>/help</code>.")
		return
	}

	if text == "" {
		return
	}

	// Check pending interactive input state (search/submit/material/cloud/availability)
	if st := b.popLearnerInput(userID); st != nil {
		b.processLearnerInput(chatID, userID, ghLogin, st, text)
		return
	}

	b.handleLearnerHydrogen(chatID, userID, ghLogin, text, msg.MessageID)
}

// handleLearnerCallback restricts RoleLearner callbacks strictly to learn_* namespace.
func (b *Bot) handleLearnerCallback(cb *tgbotapi.CallbackQuery, answerCb func(string, bool)) {
	userID := cb.From.ID
	chatID := cb.Message.Chat.ID
	msgID := cb.Message.MessageID
	data := cb.Data

	if !strings.HasPrefix(data, "learn_") {
		answerCb("🔒 Доступ ограничен учебным режимом.", true)
		return
	}

	ghLogin := b.auth.GetGitHubLogin(userID)
	if ghLogin == "" {
		answerCb("Аккаунт не привязан к GitHub.", true)
		return
	}

	answerCb("", false)

	switch {
	case data == "learn_main":
		b.setLearnerInput(userID, nil)
		b.sendLearnerKeyboard(chatID, b.auth.IsAdmin(userID), "🎓 <b>Учебный режим Learning Hub</b>\nВыберите раздел в меню или напишите вопрос.")
	case data == "learn_today":
		b.showLearnerToday(chatID, ghLogin, msgID)
	case data == "learn_tasks":
		b.showLearnerTasksMenu(chatID, ghLogin, msgID)
	case data == "learn_ai":
		b.showLearnerAIMenu(chatID, userID, ghLogin, msgID)
	case data == "learn_progress":
		b.showLearnerProgressMenu(chatID, ghLogin, msgID)
	case data == "learn_materials":
		b.showLearnerMaterialsMenu(chatID, msgID)
	case data == "learn_schedule":
		b.showLearnerScheduleMenu(chatID, ghLogin, msgID)
	case data == "learn_career":
		b.showLearnerCareerMenu(chatID, msgID)
	case data == "learn_team":
		b.showLearnerTeam(chatID, ghLogin, msgID)
	case data == "learn_dashboard":
		b.sendHubDashboardLink(chatID, ghLogin)
	case data == "learn_settings":
		b.showLearnerSettingsMenu(chatID, userID, msgID)
	case data == "learn_cancel_input":
		b.setLearnerInput(userID, nil)
		b.sendText(chatID, "❎ Ввод отменён.")
	case data == "learn_ai_reset":
		if b.hydrogen != nil {
			_ = b.hydrogen.ResetSession(userID)
		}
		b.sendText(chatID, "🔄 <b>Диалог с Hydrogen сброшен.</b> Прогресс и цели сохранены.")
	case data == "learn_ask_search":
		b.promptLearnerInput(chatID, userID, "search", "🔍 Отправьте запрос для поиска (например: <code>ML-REG-002</code>, <code>#12</code> или <code>SQL</code>):")
	case data == "learn_ask_submit":
		b.promptLearnerInput(chatID, userID, "submit", "📤 Отправьте сдачу в одну строку:\n<code>&lt;номер_Issue&gt; &lt;commit_SHA&gt; &lt;https_ссылка_на_PR&gt; [краткий комментарий]</code>")
	case data == "learn_ask_material":
		b.promptLearnerInput(chatID, userID, "material", "➕ Отправьте материал в формате:\n<code>&lt;https_ссылка&gt; | &lt;название&gt; | &lt;тип: course/article/notebook/notes&gt;</code>")
	case data == "learn_ask_cloud":
		b.promptLearnerInput(chatID, userID, "cloud", "☁️ Опишите задачу или сложный вопрос для очереди ChatGPT (при необходимости приложите HTTPS-ссылку):")
	case data == "learn_ask_avail":
		b.promptLearnerInput(chatID, userID, "avail", "🕒 Укажите часовой пояс и доступность (например: <code>Europe/Moscow | Пн,Ср 19:00-21:00</code>):")
	case data == "learn_reports":
		b.showLearnerReports(chatID, ghLogin)
	case strings.HasPrefix(data, "learn_rep_"):
		repID := strings.TrimPrefix(data, "learn_rep_")
		b.showSingleOriginalReport(chatID, ghLogin, repID)
	case data == "learn_quiz_check":
		b.showLearnerQuizPrompt(chatID, ghLogin)
	case data == "learn_peer_info":
		b.sendText(chatID, "🤝 <b>Взаимное ревью:</b>\nЧтобы зафиксировать статус ревью, напишите Hydrogen номер Issue, SHA и итог (например, «отметить peer review по #12 недоступным» или ссылку на ревью).")
	case data == "learn_defense_info":
		b.sendText(chatID, "🛡 <b>Защита работы:</b>\nУтверждение защиты фиксируется преподавателем/администратором после устной или письменной проверки. Посмотреть назначена ли защита можно в списке заданий.")
	case data == "learn_rank":
		b.showLearnerRank(chatID, ghLogin)
	case data == "learn_mat_list":
		b.sendLearnerSearch(chatID, ghLogin, "курс")
	case data == "learn_vacancies":
		b.sendLearnerSearch(chatID, ghLogin, "вакансия")
	case data == "learn_mock_interview":
		b.handleLearnerHydrogen(chatID, userID, ghLogin, "Проведи короткое пробное собеседование по Data Science с учётом моего профиля и последних тем.", 0)
	case data == "learn_pref_morning":
		if b.learnPrefs != nil {
			on := b.learnPrefs.ToggleMorning(userID)
			b.showLearnerSettingsMenu(chatID, userID, msgID)
			stateStr := "выключен"
			if on {
				stateStr = "включён (09:00 МСК)"
			}
			b.sendText(chatID, fmt.Sprintf("🌅 Утренний план: <b>%s</b>.", stateStr))
		}
	case data == "learn_pref_evening":
		if b.learnPrefs != nil {
			on := b.learnPrefs.ToggleEvening(userID)
			b.showLearnerSettingsMenu(chatID, userID, msgID)
			stateStr := "выключен"
			if on {
				stateStr = "включён (21:00 МСК)"
			}
			b.sendText(chatID, fmt.Sprintf("🌙 Вечерний check-in: <b>%s</b>.", stateStr))
		}
	case data == "learn_send_morning":
		b.showLearnerToday(chatID, ghLogin, 0)
	case data == "learn_send_evening":
		b.sendText(chatID, "🌙 <b>Вечерний check-in:</b>\nНапишите в чат, что удалось изучить сегодня, что вызвало трудности, и нужно ли скорректировать план на завтра.")
	case data == "learn_confirm_cloud":
		b.confirmPendingCloud(chatID, userID, ghLogin)
	case data == "learn_confirm_material":
		b.confirmPendingMaterial(chatID, userID, ghLogin)
	case strings.HasPrefix(data, "learn_appr_ok:"):
		b.submitPlanApproval(chatID, ghLogin, strings.TrimPrefix(data, "learn_appr_ok:"), "approve")
	case strings.HasPrefix(data, "learn_appr_no:"):
		b.submitPlanApproval(chatID, ghLogin, strings.TrimPrefix(data, "learn_appr_no:"), "reject")
	}
}

func (b *Bot) promptLearnerInput(chatID, userID int64, kind, prompt string) {
	b.setLearnerInput(userID, &learnerPromptState{Kind: kind})
	markup := tgbotapi.NewInlineKeyboardMarkup(
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("❌ Отмена", "learn_cancel_input"),
		),
	)
	msg := tgbotapi.NewMessage(chatID, prompt)
	msg.ParseMode = "HTML"
	msg.ReplyMarkup = markup
	_, _ = b.api.Send(msg)
}

func (b *Bot) processLearnerInput(chatID, userID int64, ghLogin string, st *learnerPromptState, text string) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	switch st.Kind {
	case "search":
		b.sendLearnerSearch(chatID, ghLogin, text)
	case "submit":
		parts := strings.Fields(text)
		if len(parts) < 3 {
			b.sendText(chatID, "❌ Нужно указать минимум 3 поля: <code>&lt;номер_Issue&gt; &lt;SHA&gt; &lt;https_ссылка&gt;</code>.")
			return
		}
		issue, err := strconv.Atoi(strings.TrimPrefix(parts[0], "#"))
		if err != nil || issue <= 0 {
			b.sendText(chatID, "❌ Некорректный номер Issue.")
			return
		}
		rev := parts[1]
		urlStr := parts[2]
		summary := strings.Join(parts[3:], " ")
		_, err = b.hubCli.CommandParticipant(ctx, ghLogin, "submission", learninghub.NewIdempotencyKey("sub"), map[string]any{
			"issue":    issue,
			"revision": rev,
			"url":      urlStr,
			"summary":  summary,
		})
		if err != nil {
			b.sendText(chatID, fmt.Sprintf("⚠️ Не удалось зарегистрировать сдачу: %s", html.EscapeString(err.Error())))
			return
		}
		b.sendText(chatID, fmt.Sprintf("✅ <b>Сдача по #%d зарегистрирована</b> (SHA <code>%s</code>) и поставлена в очередь проверки.", issue, html.EscapeString(rev)))

	case "material":
		parts := strings.Split(text, "|")
		if len(parts) < 2 {
			b.sendText(chatID, "❌ Формат: <code>https://ссылка | Название | kind</code>")
			return
		}
		u := strings.TrimSpace(parts[0])
		title := strings.TrimSpace(parts[1])
		kind := "article"
		if len(parts) >= 3 && strings.TrimSpace(parts[2]) != "" {
			kind = strings.TrimSpace(parts[2])
		}
		b.learnStateMu.Lock()
		if b.learnPending == nil {
			b.learnPending = make(map[int64]map[string]string)
		}
		b.learnPending[userID] = map[string]string{"url": u, "title": title, "kind": kind}
		b.learnStateMu.Unlock()

		markup := tgbotapi.NewInlineKeyboardMarkup(
			tgbotapi.NewInlineKeyboardRow(
				tgbotapi.NewInlineKeyboardButtonData("✅ Подтвердить публикацию", "learn_confirm_material"),
				tgbotapi.NewInlineKeyboardButtonData("❌ Отмена", "learn_cancel_input"),
			),
		)
		msg := tgbotapi.NewMessage(chatID, fmt.Sprintf("📚 <b>Подтвердите добавление материала:</b>\n• <b>Название:</b> %s\n• <b>Тип:</b> <code>%s</code>\n• <b>URL:</b> %s", html.EscapeString(title), html.EscapeString(kind), html.EscapeString(u)))
		msg.ParseMode = "HTML"
		msg.ReplyMarkup = markup
		_, _ = b.api.Send(msg)

	case "cloud":
		b.learnStateMu.Lock()
		if b.learnPending == nil {
			b.learnPending = make(map[int64]map[string]string)
		}
		b.learnPending[userID] = map[string]string{"goal": text}
		b.learnStateMu.Unlock()

		markup := tgbotapi.NewInlineKeyboardMarkup(
			tgbotapi.NewInlineKeyboardRow(
				tgbotapi.NewInlineKeyboardButtonData("✅ Опубликовать заявку в ChatGPT", "learn_confirm_cloud"),
				tgbotapi.NewInlineKeyboardButtonData("❌ Отмена", "learn_cancel_input"),
			),
		)
		msg := tgbotapi.NewMessage(chatID, fmt.Sprintf("☁️ <b>Подтвердите отправку заявки в очередь ChatGPT:</b>\n\n<i>%s</i>", html.EscapeString(text)))
		msg.ParseMode = "HTML"
		msg.ReplyMarkup = markup
		_, _ = b.api.Send(msg)

	case "avail":
		parts := strings.Split(text, "|")
		if len(parts) < 2 {
			b.sendText(chatID, "❌ Укажите через <code>|</code>: <code>Europe/Moscow | Пн,Ср 19:00-21:00</code>")
			return
		}
		tz := strings.TrimSpace(parts[0])
		note := strings.TrimSpace(parts[1])
		_, err := b.hubCli.CommandParticipant(ctx, ghLogin, "availability", learninghub.NewIdempotencyKey("avail"), map[string]any{
			"timezone": tz,
			"windows":  []map[string]string{{"day": "mon", "start": "19:00", "end": "21:00"}},
			"note":     note,
		})
		if err != nil {
			b.sendText(chatID, fmt.Sprintf("⚠️ Ошибка обновления доступности: %s", html.EscapeString(err.Error())))
			return
		}
		b.sendText(chatID, "✅ <b>Доступность обновлена.</b> Для детальной настройки интервалов используйте веб-дашборд (/dashboard).")
	}
}

func (b *Bot) confirmPendingCloud(chatID, userID int64, ghLogin string) {
	b.learnStateMu.Lock()
	pending := b.learnPending[userID]
	delete(b.learnPending, userID)
	b.learnStateMu.Unlock()
	if pending == nil || pending["goal"] == "" {
		b.sendText(chatID, "⚠️ Нет ожидающей заявки.")
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	raw, err := b.hubCli.CommandParticipant(ctx, ghLogin, "cloud_request", learninghub.NewIdempotencyKey("cloudreq"), map[string]any{
		"type":            "participant_question",
		"goal":            pending["goal"],
		"share_with_work": true,
	})
	if err != nil {
		b.sendText(chatID, fmt.Sprintf("⚠️ Ошибка постановки заявки: %s", html.EscapeString(err.Error())))
		return
	}
	var out struct {
		Target string `json:"target"`
	}
	_ = json.Unmarshal(raw, &out)
	b.sendText(chatID, fmt.Sprintf("☁️ <b>Заявка поставлена в очередь ChatGPT (queued):</b>\nID: <code>%s</code>\n\nКогда отчёт будет готов и подтверждён администратором, вы получите оригинальный результат.", html.EscapeString(out.Target)))
}

func (b *Bot) confirmPendingMaterial(chatID, userID int64, ghLogin string) {
	b.learnStateMu.Lock()
	pending := b.learnPending[userID]
	delete(b.learnPending, userID)
	b.learnStateMu.Unlock()
	if pending == nil || pending["url"] == "" {
		b.sendText(chatID, "⚠️ Нет ожидающего материала.")
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	raw, err := b.hubCli.CommandParticipant(ctx, ghLogin, "material_intake", learninghub.NewIdempotencyKey("mat"), map[string]any{
		"title":           pending["title"],
		"url":             pending["url"],
		"kind":            pending["kind"],
		"share_with_work": true,
	})
	if err != nil {
		b.sendText(chatID, fmt.Sprintf("⚠️ Ошибка добавления материала: %s", html.EscapeString(err.Error())))
		return
	}
	var out struct {
		Target string `json:"target"`
	}
	_ = json.Unmarshal(raw, &out)
	b.sendText(chatID, fmt.Sprintf("📚 <b>Материал сохранён и добавлен в индекс!</b>\nID: <code>%s</code>", html.EscapeString(out.Target)))
}

func (b *Bot) editOrSendHTML(chatID int64, msgID int, text string, markup tgbotapi.InlineKeyboardMarkup) {
	if msgID > 0 {
		edit := tgbotapi.NewEditMessageText(chatID, msgID, text)
		edit.ParseMode = "HTML"
		edit.ReplyMarkup = &markup
		if _, err := b.api.Send(edit); err == nil {
			return
		}
	}
	msg := tgbotapi.NewMessage(chatID, text)
	msg.ParseMode = "HTML"
	msg.ReplyMarkup = markup
	_, _ = b.api.Send(msg)
}

type hubContextView struct {
	Participant string   `json:"participant"`
	Goals       []string `json:"goals"`
	Priorities  []string `json:"priorities"`
	Skills      []struct {
		CompetencyID string `json:"competency_id"`
		Level        int    `json:"level"`
	} `json:"skills"`
	Assignments []struct {
		Issue           int      `json:"issue"`
		Title           string   `json:"title"`
		Status          string   `json:"status"`
		Skills          []string `json:"skills"`
		DefenseRequired bool     `json:"defense_required"`
	} `json:"assignments"`
	Sessions []struct {
		ID    string `json:"id"`
		Title string `json:"title"`
		Start string `json:"start"`
	} `json:"sessions"`
	Proposals []struct {
		ID     string `json:"id"`
		Title  string `json:"title"`
		Digest string `json:"digest"`
	} `json:"proposals"`
	Requests []struct {
		ID       string `json:"id"`
		Type     string `json:"type"`
		Status   string `json:"status"`
		ReportID string `json:"report_id"`
	} `json:"requests"`
	Reports []struct {
		ID      string   `json:"id"`
		Summary string   `json:"summary"`
		Score   *float64 `json:"score"`
	} `json:"reports"`
}

func (b *Bot) fetchContextView(ghLogin string) (*hubContextView, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	raw, err := b.hubCli.GetContext(ctx, ghLogin)
	if err != nil {
		return nil, err
	}
	var v hubContextView
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil, err
	}
	return &v, nil
}

func (b *Bot) showLearnerToday(chatID int64, ghLogin string, msgID int) {
	v, err := b.fetchContextView(ghLogin)
	if err != nil {
		b.sendText(chatID, fmt.Sprintf("⚠️ Не удалось загрузить план на сегодня: %s", html.EscapeString(err.Error())))
		return
	}
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("📅 <b>Сегодня (%s)</b>\n\n", html.EscapeString(v.Participant)))
	if len(v.Goals) > 0 {
		sb.WriteString("🎯 <b>Цели:</b> " + html.EscapeString(strings.Join(v.Goals, ", ")) + "\n")
	}
	sb.WriteString(fmt.Sprintf("📝 <b>Открытых заданий:</b> %d\n", len(v.Assignments)))
	for i, a := range v.Assignments {
		if i >= 4 {
			break
		}
		sb.WriteString(fmt.Sprintf("• #%d %s — <i>%s</i>\n", a.Issue, html.EscapeString(a.Title), html.EscapeString(a.Status)))
	}
	if len(v.Sessions) > 0 {
		sb.WriteString(fmt.Sprintf("\n🗓 <b>Ближайшие встречи:</b> %d\n", len(v.Sessions)))
		for i, s := range v.Sessions {
			if i >= 2 {
				break
			}
			sb.WriteString(fmt.Sprintf("• %s (%s)\n", html.EscapeString(s.Title), html.EscapeString(s.Start)))
		}
	}
	if len(v.Proposals) > 0 {
		sb.WriteString(fmt.Sprintf("\n🤝 <b>Ожидают вашего согласования:</b> %d\n", len(v.Proposals)))
	}
	markup := tgbotapi.NewInlineKeyboardMarkup(
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("📝 Задания", "learn_tasks"),
			tgbotapi.NewInlineKeyboardButtonData("🗓 Расписание", "learn_schedule"),
		),
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("🔁 Что повторить", "learn_rank"),
			tgbotapi.NewInlineKeyboardButtonData("🏠 Главное меню", "learn_main"),
		),
	)
	b.editOrSendHTML(chatID, msgID, sb.String(), markup)
}

func (b *Bot) showLearnerTasksMenu(chatID int64, ghLogin string, msgID int) {
	v, err := b.fetchContextView(ghLogin)
	if err != nil {
		b.sendText(chatID, fmt.Sprintf("⚠️ Ошибка: %s", html.EscapeString(err.Error())))
		return
	}
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("📝 <b>Мои задания (%d):</b>\n\n", len(v.Assignments)))
	if len(v.Assignments) == 0 {
		sb.WriteString("Открытых заданий пока нет.\n")
	} else {
		for _, a := range v.Assignments {
			def := ""
			if a.DefenseRequired {
				def = " • 🛡 защита"
			}
			sb.WriteString(fmt.Sprintf("• <b>#%d</b> %s — <i>%s</i>%s\n", a.Issue, html.EscapeString(a.Title), html.EscapeString(a.Status), def))
		}
	}
	markup := tgbotapi.NewInlineKeyboardMarkup(
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("📤 Сдать работу", "learn_ask_submit"),
			tgbotapi.NewInlineKeyboardButtonData("📄 Результаты проверок", "learn_reports"),
		),
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("🛡 Защита", "learn_defense_info"),
			tgbotapi.NewInlineKeyboardButtonData("🤝 Взаимное ревью", "learn_peer_info"),
		),
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("📝 Учебный опрос", "learn_quiz_check"),
			tgbotapi.NewInlineKeyboardButtonData("🏠 Главное меню", "learn_main"),
		),
	)
	b.editOrSendHTML(chatID, msgID, sb.String(), markup)
}

func (b *Bot) showLearnerAIMenu(chatID, userID int64, ghLogin string, msgID int) {
	model := learninghub.ModelHydrogenMedium
	turns := 0
	if b.hydrogen != nil {
		model = b.hydrogen.Settings().ActiveModel
		turns = b.hydrogen.LoadSession(userID, ghLogin).TurnCount
	}
	text := fmt.Sprintf("🧠 <b>Учебный AI — Antigravity Learning (Hydrogen)</b>\n\n"+
		"• Модель: <code>%s</code>\n"+
		"• Участник: <code>%s</code> (отдельная история: %d реплик)\n\n"+
		"Просто напишите любой вопрос в чат — объясню тему, помогу с заданием, проверю понимание или подготовлю заявку в ChatGPT.",
		html.EscapeString(model), html.EscapeString(ghLogin), turns)
	markup := tgbotapi.NewInlineKeyboardMarkup(
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("☁️ Запрос в ChatGPT", "learn_ask_cloud"),
			tgbotapi.NewInlineKeyboardButtonData("📄 Ответы ChatGPT", "learn_reports"),
		),
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("🔄 Сбросить диалог", "learn_ai_reset"),
			tgbotapi.NewInlineKeyboardButtonData("🏠 Главное меню", "learn_main"),
		),
	)
	b.editOrSendHTML(chatID, msgID, text, markup)
}

func (b *Bot) showLearnerProgressMenu(chatID int64, ghLogin string, msgID int) {
	v, err := b.fetchContextView(ghLogin)
	if err != nil {
		b.sendText(chatID, fmt.Sprintf("⚠️ Ошибка: %s", html.EscapeString(err.Error())))
		return
	}
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("📊 <b>Мой прогресс (%s)</b>\n\n", html.EscapeString(v.Participant)))
	if len(v.Skills) == 0 {
		sb.WriteString("Подтверждённых навыков пока нет.\n")
	} else {
		sb.WriteString("<b>🗺 Карта знаний (подтверждено):</b>\n")
		for i, sk := range v.Skills {
			if i >= 10 {
				break
			}
			sb.WriteString(fmt.Sprintf("• <code>%s</code> — уровень %d/5\n", html.EscapeString(sk.CompetencyID), sk.Level))
		}
	}
	sb.WriteString(fmt.Sprintf("\n• Принятых отчётов ChatGPT: <b>%d</b>\n• Заявок в работе: <b>%d</b>", len(v.Reports), len(v.Requests)))
	markup := tgbotapi.NewInlineKeyboardMarkup(
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("🔁 Повторение / темы", "learn_rank"),
			tgbotapi.NewInlineKeyboardButtonData("📄 Отчёты", "learn_reports"),
		),
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("🌐 Граф в дашборде", "learn_dashboard"),
			tgbotapi.NewInlineKeyboardButtonData("🏠 Главное меню", "learn_main"),
		),
	)
	b.editOrSendHTML(chatID, msgID, sb.String(), markup)
}

func (b *Bot) showLearnerMaterialsMenu(chatID int64, msgID int) {
	text := "📚 <b>Библиотека материалов и поиск по зеркалу GitHub</b>\n\nВыберите действие:"
	markup := tgbotapi.NewInlineKeyboardMarkup(
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("🔍 Поиск по библиотеке", "learn_ask_search"),
			tgbotapi.NewInlineKeyboardButtonData("➕ Добавить материал", "learn_ask_material"),
		),
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("📖 Обзор курсов", "learn_mat_list"),
			tgbotapi.NewInlineKeyboardButtonData("🏠 Главное меню", "learn_main"),
		),
	)
	b.editOrSendHTML(chatID, msgID, text, markup)
}

func (b *Bot) showLearnerScheduleMenu(chatID int64, ghLogin string, msgID int) {
	v, err := b.fetchContextView(ghLogin)
	if err != nil {
		b.sendText(chatID, fmt.Sprintf("⚠️ Ошибка: %s", html.EscapeString(err.Error())))
		return
	}
	var sb strings.Builder
	sb.WriteString("🗓 <b>Расписание и согласования</b>\n\n")
	if len(v.Sessions) == 0 {
		sb.WriteString("Предстоящих встреч не запланировано.\n")
	} else {
		for _, s := range v.Sessions {
			sb.WriteString(fmt.Sprintf("• %s — <code>%s</code>\n", html.EscapeString(s.Title), html.EscapeString(s.Start)))
		}
	}
	var rows [][]tgbotapi.InlineKeyboardButton
	for i, p := range v.Proposals {
		if i >= 2 {
			break
		}
		sb.WriteString(fmt.Sprintf("\n🤝 План на согласовании: <b>%s</b>\n", html.EscapeString(p.Title)))
		rows = append(rows, tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("✅ Согласовать", "learn_appr_ok:"+p.ID+":"+p.Digest),
			tgbotapi.NewInlineKeyboardButtonData("❌ Отклонить", "learn_appr_no:"+p.ID+":"+p.Digest),
		))
	}
	rows = append(rows,
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("🕒 Изменить доступность", "learn_ask_avail"),
			tgbotapi.NewInlineKeyboardButtonData("🏠 Главное меню", "learn_main"),
		),
	)
	b.editOrSendHTML(chatID, msgID, sb.String(), tgbotapi.NewInlineKeyboardMarkup(rows...))
}

func (b *Bot) showLearnerCareerMenu(chatID int64, msgID int) {
	text := "🎯 <b>Карьера и подготовка к стажировкам</b>\n\nВыберите действие:"
	markup := tgbotapi.NewInlineKeyboardMarkup(
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("💼 Вакансии", "learn_vacancies"),
			tgbotapi.NewInlineKeyboardButtonData("🎤 Пробное интервью", "learn_mock_interview"),
		),
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("🌐 Дашборд карьеры", "learn_dashboard"),
			tgbotapi.NewInlineKeyboardButtonData("🏠 Главное меню", "learn_main"),
		),
	)
	b.editOrSendHTML(chatID, msgID, text, markup)
}

func (b *Bot) showLearnerTeam(chatID int64, ghLogin string, msgID int) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	raw, err := b.hubCli.Search(ctx, ghLogin, "пилот")
	if err != nil {
		b.sendText(chatID, fmt.Sprintf("⚠️ Ошибка: %s", html.EscapeString(err.Error())))
		return
	}
	var res struct {
		Results []struct {
			Title string `json:"title"`
			ID    string `json:"id"`
		} `json:"results"`
	}
	_ = json.Unmarshal(raw, &res)
	var sb strings.Builder
	sb.WriteString("👥 <b>Команда и утверждённые планы</b>\n\n")
	sb.WriteString("В программе участвуют 3 участника (единый ритм и взаимное ревью). Детальные планы команды видны в дашборде.\n\n")
	for i, r := range res.Results {
		if i >= 4 {
			break
		}
		sb.WriteString(fmt.Sprintf("• %s [<code>%s</code>]\n", html.EscapeString(r.Title), html.EscapeString(r.ID)))
	}
	markup := tgbotapi.NewInlineKeyboardMarkup(
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("🌐 Открыть дашборд команды", "learn_dashboard"),
			tgbotapi.NewInlineKeyboardButtonData("🏠 Главное меню", "learn_main"),
		),
	)
	b.editOrSendHTML(chatID, msgID, sb.String(), markup)
}

func (b *Bot) showLearnerSettingsMenu(chatID, userID int64, msgID int) {
	pref := learninghub.UserNotifPref{}
	if b.learnPrefs != nil {
		pref = b.learnPrefs.Get(userID)
	}
	mIcon := "🔕 Выкл"
	if pref.MorningPlan {
		mIcon = "🔔 Вкл (09:00 МСК)"
	}
	eIcon := "🔕 Выкл"
	if pref.EveningCheckin {
		eIcon = "🔔 Вкл (21:00 МСК)"
	}
	text := fmt.Sprintf("⚙️ <b>Персональные настройки уведомлений</b>\n\n• 🌅 Утренний план: <b>%s</b>\n• 🌙 Вечерний check-in: <b>%s</b>", mIcon, eIcon)
	markup := tgbotapi.NewInlineKeyboardMarkup(
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("🌅 Утренний план: "+mIcon, "learn_pref_morning"),
		),
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("🌙 Вечерний check-in: "+eIcon, "learn_pref_evening"),
		),
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("▶️ План сейчас", "learn_send_morning"),
			tgbotapi.NewInlineKeyboardButtonData("▶️ Check-in сейчас", "learn_send_evening"),
		),
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("🏠 Главное меню", "learn_main"),
		),
	)
	b.editOrSendHTML(chatID, msgID, text, markup)
}

func (b *Bot) showLearnerReports(chatID int64, ghLogin string) {
	v, err := b.fetchContextView(ghLogin)
	if err != nil {
		b.sendText(chatID, fmt.Sprintf("⚠️ Ошибка: %s", html.EscapeString(err.Error())))
		return
	}
	var sb strings.Builder
	sb.WriteString("📄 <b>Ответы и заявки ChatGPT</b>\n\n")
	if len(v.Requests) > 0 {
		sb.WriteString("<b>Заявки:</b>\n")
		for i, r := range v.Requests {
			if i >= 6 {
				break
			}
			sb.WriteString(fmt.Sprintf("• <code>%s</code> (%s) — <b>%s</b>\n", r.ID[:12], html.EscapeString(r.Type), html.EscapeString(r.Status)))
		}
	}
	var rows [][]tgbotapi.InlineKeyboardButton
	if len(v.Reports) > 0 {
		sb.WriteString("\n<b>Принятые оригиналы:</b>\n")
		for i, rep := range v.Reports {
			if i >= 4 {
				break
			}
			scoreStr := "без оценки"
			if rep.Score != nil {
				scoreStr = fmt.Sprintf("%.1f/10", *rep.Score)
			}
			sb.WriteString(fmt.Sprintf("• <code>%s</code> — <b>%s</b>\n  %s\n", rep.ID[:12], scoreStr, html.EscapeString(truncateRunes(rep.Summary, 100))))
			rows = append(rows, tgbotapi.NewInlineKeyboardRow(
				tgbotapi.NewInlineKeyboardButtonData("📄 Оригинал "+rep.ID[:10], "learn_rep_"+rep.ID),
			))
		}
	} else {
		sb.WriteString("\nПринятых отчётов ChatGPT пока нет.")
	}
	rows = append(rows, tgbotapi.NewInlineKeyboardRow(
		tgbotapi.NewInlineKeyboardButtonData("☁️ Новый запрос в ChatGPT", "learn_ask_cloud"),
		tgbotapi.NewInlineKeyboardButtonData("🏠 Главное меню", "learn_main"),
	))
	msg := tgbotapi.NewMessage(chatID, sb.String())
	msg.ParseMode = "HTML"
	msg.ReplyMarkup = tgbotapi.NewInlineKeyboardMarkup(rows...)
	_, _ = b.api.Send(msg)
}

func (b *Bot) showSingleOriginalReport(chatID int64, ghLogin, reportID string) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	raw, err := b.hubCli.GetReport(ctx, ghLogin, reportID)
	if err != nil {
		b.sendText(chatID, fmt.Sprintf("⚠️ Не удалось получить оригинал отчёта: %s", html.EscapeString(err.Error())))
		return
	}
	var resp struct {
		ID         string `json:"id"`
		Original   string `json:"original"`
		ImportedAt string `json:"imported_at"`
		Provenance struct {
			Kind   string `json:"kind"`
			Commit string `json:"commit"`
		} `json:"provenance"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		b.sendText(chatID, "⚠️ Ошибка разбора отчёта.")
		return
	}
	var doc struct {
		Model     string   `json:"model"`
		Reasoning string   `json:"reasoning"`
		Decision  string   `json:"decision"`
		Score     *float64 `json:"score"`
		Summary   string   `json:"summary"`
		CreatedAt string   `json:"created_at"`
	}
	_ = json.Unmarshal([]byte(resp.Original), &doc)
	scoreStr := "не задана"
	if doc.Score != nil {
		scoreStr = fmt.Sprintf("%.2f / 10", *doc.Score)
	}
	text := fmt.Sprintf("📄 <b>Оригинальный отчёт ChatGPT</b>\n\n"+
		"• <b>SHA-256:</b> <code>%s</code>\n"+
		"• <b>Модель:</b> %s (%s)\n"+
		"• <b>Решение:</b> %s\n"+
		"• <b>Оценка (оригинал):</b> <b>%s</b>\n"+
		"• <b>Происхождение:</b> %s (<code>%s</code>)\n\n"+
		"<b>Заключение ChatGPT:</b>\n%s",
		html.EscapeString(resp.ID),
		html.EscapeString(doc.Model), html.EscapeString(doc.Reasoning),
		html.EscapeString(doc.Decision),
		scoreStr,
		html.EscapeString(resp.Provenance.Kind), html.EscapeString(resp.Provenance.Commit),
		html.EscapeString(doc.Summary))
	b.sendHTMLChunked(chatID, text, nil, 0)
}

func (b *Bot) showLearnerQuizPrompt(chatID int64, ghLogin string) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	raw, err := b.hubCli.GetOperatorActions(ctx)
	if err != nil {
		b.sendText(chatID, fmt.Sprintf("⚠️ Ошибка: %s", html.EscapeString(err.Error())))
		return
	}
	var res struct {
		Actions []struct {
			Payload struct {
				Issue    int    `json:"issue"`
				Revision string `json:"revision"`
			} `json:"payload"`
			Questions []string `json:"questions"`
		} `json:"actions"`
	}
	_ = json.Unmarshal(raw, &res)
	if len(res.Actions) == 0 {
		b.sendText(chatID, "📝 Сейчас нет назначенных контрольных опросов по вашим работам.")
		return
	}
	a := res.Actions[0]
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("📝 <b>Контрольный опрос по #%d</b> (<code>%s</code>)\n\n", a.Payload.Issue, html.EscapeString(a.Payload.Revision)))
	for i, q := range a.Questions {
		sb.WriteString(fmt.Sprintf("%d. %s\n", i+1, html.EscapeString(q)))
	}
	sb.WriteString("\nОтветьте на эти вопросы сообщением в чат, чтобы Hydrogen провёл проверку и зафиксировал результат.")
	b.sendText(chatID, sb.String())
}

func (b *Bot) showLearnerRank(chatID int64, ghLogin string) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	raw, err := b.hubCli.RankTopics(ctx, ghLogin)
	if err != nil {
		b.sendText(chatID, fmt.Sprintf("⚠️ Ошибка: %s", html.EscapeString(err.Error())))
		return
	}
	var res struct {
		Topics []struct {
			ID    string `json:"id"`
			Title string `json:"title"`
			Track string `json:"track"`
		} `json:"topics"`
	}
	_ = json.Unmarshal(raw, &res)
	var sb strings.Builder
	sb.WriteString("🔁 <b>Рекомендуемые темы и повторение:</b>\n\n")
	for i, t := range res.Topics {
		if i >= 6 {
			break
		}
		sb.WriteString(fmt.Sprintf("• <code>%s</code> %s (<i>%s</i>)\n", html.EscapeString(t.ID), html.EscapeString(t.Title), html.EscapeString(t.Track)))
	}
	b.sendText(chatID, sb.String())
}

func (b *Bot) submitPlanApproval(chatID int64, ghLogin, rest, decision string) {
	id, digest, ok := strings.Cut(rest, ":")
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, err := b.hubCli.CommandParticipant(ctx, ghLogin, "approval", learninghub.NewIdempotencyKey("appr"), map[string]any{
		"id":       id,
		"digest":   digest,
		"decision": decision,
	})
	if err != nil {
		b.sendText(chatID, fmt.Sprintf("⚠️ Не удалось сохранить решение: %s", html.EscapeString(err.Error())))
		return
	}
	b.sendText(chatID, fmt.Sprintf("✅ Решение по плану (<b>%s</b>) зафиксировано.", decision))
}

func (b *Bot) handleLearnerVoice(msg *IncomingMessage, ghLogin string) {
	chatID := msg.Chat.ID
	userID := msg.From.ID
	groqKey := b.cfg.GroqAPIKey
	openaiKey := b.cfg.OpenAIAPIKey
	if groqKey == "" && openaiKey == "" {
		b.sendText(chatID, "🎤 Расшифровка голосовых не настроена — напишите вопрос текстом.")
		return
	}
	var fileID string
	if msg.Voice != nil {
		fileID = msg.Voice.FileID
	} else if msg.Audio != nil {
		fileID = msg.Audio.FileID
	}
	tmpFile, err := os.CreateTemp("", "learner-voice-*.ogg")
	if err != nil {
		b.sendText(chatID, "❌ Ошибка подготовки временного файла.")
		return
	}
	localPath := tmpFile.Name()
	_ = tmpFile.Close()
	defer os.Remove(localPath)

	if err := b.downloadTelegramFile(fileID, localPath); err != nil {
		b.sendText(chatID, "❌ Ошибка загрузки аудио.")
		return
	}
	transcribed, err := b.transcribeAudioCloud(localPath, groqKey, openaiKey)
	if err != nil || strings.TrimSpace(transcribed) == "" {
		b.sendText(chatID, "⚠️ Не удалось распознать речь. Попробуйте написать текстом.")
		return
	}
	b.sendText(chatID, fmt.Sprintf("🗣 <b>«%s»</b>", html.EscapeString(strings.TrimSpace(transcribed))))
	b.handleLearnerHydrogen(chatID, userID, ghLogin, strings.TrimSpace(transcribed), msg.MessageID)
}

func (b *Bot) handleLearnerHydrogen(chatID, userID int64, ghLogin, prompt string, replyToMsgID int) {
	if b.hydrogen == nil {
		b.sendText(chatID, "⏳ Учебный ассистент Hydrogen временно недоступен.")
		return
	}
	_ = b.sendTyping(chatID)
	waitMsg := tgbotapi.NewMessage(chatID, "🎓 <i>Hydrogen (Gemini 4) готовит ответ…</i>")
	waitMsg.ParseMode = "HTML"
	sentWait, _ := b.api.Send(waitMsg)

	ctx, cancel := context.WithTimeout(context.Background(), 95*time.Second)
	defer cancel()

	var lastEdit time.Time
	reply, err := b.hydrogen.Ask(ctx, userID, ghLogin, prompt, func(step string) {
		if sentWait.MessageID <= 0 || time.Since(lastEdit) < 1500*time.Millisecond {
			return
		}
		lastEdit = time.Now()
		edit := tgbotapi.NewEditMessageText(chatID, sentWait.MessageID, fmt.Sprintf("🎓 <i>%s…</i>", html.EscapeString(step)))
		edit.ParseMode = "HTML"
		_, _ = b.api.Send(edit)
	})

	if sentWait.MessageID > 0 {
		_, _ = b.api.Request(tgbotapi.NewDeleteMessage(chatID, sentWait.MessageID))
	}
	if err != nil {
		b.sendText(chatID, fmt.Sprintf("⚠️ <b>Antigravity Learning (Hydrogen):</b> %s", html.EscapeString(err.Error())))
		return
	}

	formatted := formatter.ConvertMarkdownToTelegramHTML(reply)
	b.sendHTMLChunked(chatID, formatted.HTMLText, nil, replyToMsgID)
}

func (b *Bot) sendHubDashboardLink(chatID int64, ghLogin string) {
	if b.hubCli == nil || !b.hubCli.Enabled() {
		b.sendText(chatID, "⏳ Learning Hub пока не подключён.")
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	link, err := b.hubCli.CreateLoginLink(ctx, ghLogin)
	if err != nil {
		b.sendText(chatID, fmt.Sprintf("⚠️ Не удалось создать ссылку входа: %s", html.EscapeString(err.Error())))
		return
	}
	targetURL := link.URL
	if targetURL == "" && b.cfg.HubPublicOrigin != "" {
		targetURL = b.cfg.HubPublicOrigin + link.Path
	}
	if targetURL == "" || !strings.HasPrefix(targetURL, "https://") {
		b.sendText(chatID, fmt.Sprintf("🔗 Одноразовая ссылка подготовлена для <b>%s</b>, но публичный HTTPS origin ещё не настроен.\nПуть: <code>%s</code>", html.EscapeString(ghLogin), html.EscapeString(link.Path)))
		return
	}
	markup := tgbotapi.NewInlineKeyboardMarkup(
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonURL("🔐 Войти в дашборд ("+ghLogin+")", targetURL),
		),
	)
	msg := tgbotapi.NewMessage(chatID, "🌐 <b>Одноразовый вход в DS Learning Hub</b>\n\nНажмите кнопку ниже — вход произойдёт автоматически без пароля (ссылка действует 15 минут, 1 раз).")
	msg.ParseMode = "HTML"
	msg.ReplyMarkup = markup
	_, _ = b.api.Send(msg)
}

func (b *Bot) sendLearnerSearch(chatID int64, ghLogin, query string) {
	if strings.TrimSpace(query) == "" {
		b.sendText(chatID, "Укажите запрос: <code>/search ML-REG-002</code>")
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	raw, err := b.hubCli.Search(ctx, ghLogin, query)
	if err != nil {
		b.sendText(chatID, fmt.Sprintf("⚠️ Ошибка поиска: %s", html.EscapeString(err.Error())))
		return
	}
	var data struct {
		Results []struct {
			ID      string `json:"id"`
			Kind    string `json:"kind"`
			Title   string `json:"title"`
			Excerpt string `json:"excerpt"`
			URL     string `json:"url"`
		} `json:"results"`
	}
	if err := json.Unmarshal(raw, &data); err != nil {
		b.sendText(chatID, "⚠️ Не удалось разобрать результаты поиска.")
		return
	}
	if len(data.Results) == 0 {
		b.sendText(chatID, fmt.Sprintf("🔍 По запросу «%s» ничего не найдено.", html.EscapeString(query)))
		return
	}
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("🔍 <b>Результаты по «%s» (%d):</b>\n\n", html.EscapeString(query), len(data.Results)))
	for i, r := range data.Results {
		if i >= 6 {
			break
		}
		sb.WriteString(fmt.Sprintf("• <b>%s</b> [<code>%s</code>]\n", html.EscapeString(r.Title), html.EscapeString(r.ID)))
		if r.Excerpt != "" {
			sb.WriteString("  " + html.EscapeString(truncateRunes(strings.ReplaceAll(r.Excerpt, "\n", " "), 140)) + "\n")
		}
	}
	b.sendText(chatID, sb.String())
}

func truncateRunes(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max]) + "..."
}
