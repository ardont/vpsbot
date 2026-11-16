package telegram

import (
	"encoding/json"
	"fmt"
	"html"
	"os/exec"
	"strings"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

func (b *Bot) showJobRadarMenu(chatID int64, msgID int) {
	statusText := b.getJobRadarQuickStatus()

	text := "🎯 <b>Job-Radar Кластер (Поиск вакансий):</b>\n\n" +
		statusText + "\n\n" +
		"Выберите действие:"

	markup := tgbotapi.NewInlineKeyboardMarkup(
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("📊 Статус кластера", "act_radar_status"),
			tgbotapi.NewInlineKeyboardButtonData("📋 Список задач", "act_radar_tasks"),
		),
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("💼 Последние вакансии", "act_radar_vacancies"),
			tgbotapi.NewInlineKeyboardButtonData("🔍 Быстрый поиск Go", "act_radar_scan_go"),
		),
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("🔙 Сервисы", "menu_services"),
			tgbotapi.NewInlineKeyboardButtonData("🏠 Главное меню", "menu_main"),
		),
	)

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

func (b *Bot) getJobRadarQuickStatus() string {
	out, err := exec.Command("/usr/local/bin/job-radar-cli", "status").CombinedOutput()
	if err != nil {
		return "⚠️ <i>Ошибка опроса кластера</i>"
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	var result []string
	for _, l := range lines {
		if strings.Contains(l, "Master") || strings.Contains(l, "Worker") {
			result = append(result, "• "+strings.TrimSpace(l))
		}
	}
	if len(result) == 0 {
		return string(out)
	}
	return strings.Join(result, "\n")
}

func (b *Bot) handleRadarTasks(chatID int64, msgID int) {
	out, err := exec.Command("/usr/local/bin/job-radar-cli", "tasks").CombinedOutput()
	var text string
	if err != nil {
		text = "⚠️ Ошибка получения задач: " + err.Error()
	} else {
		text = "📋 <b>Задачи Job-Radar:</b>\n<pre>" + string(out) + "</pre>"
	}

	markup := tgbotapi.NewInlineKeyboardMarkup(
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("🔄 Обновить", "act_radar_tasks"),
			tgbotapi.NewInlineKeyboardButtonData("🔙 Меню Job-Radar", "menu_job_radar"),
		),
	)

	if msgID > 0 {
		edit := tgbotapi.NewEditMessageText(chatID, msgID, text)
		edit.ParseMode = "HTML"
		edit.ReplyMarkup = &markup
		_, _ = b.api.Send(edit)
		return
	}
	msg := tgbotapi.NewMessage(chatID, text)
	msg.ParseMode = "HTML"
	msg.ReplyMarkup = markup
	_, _ = b.api.Send(msg)
}

func (b *Bot) handleRadarVacancies(chatID int64, msgID int) {
	out, err := exec.Command("/usr/bin/python3", "-c", "import sqlite3; con = sqlite3.connect('/var/lib/job-radar/master/master.db'); row = con.execute('SELECT result_json FROM task_events WHERE status = \"succeeded\" ORDER BY occurred_at DESC LIMIT 1').fetchone(); print(row[0] if row else '')").CombinedOutput()
	resultJSON := strings.TrimSpace(string(out))
	if err != nil || len(resultJSON) == 0 {
		b.sendText(chatID, "ℹ️ Нет завершенных задач с вакансиями.")
		return
	}

	type Vacancy struct {
		Company string `json:"company"`
		Title   string `json:"title"`
		URL     string `json:"url"`
	}
	type VacResult struct {
		Count     int       `json:"count"`
		Vacancies []Vacancy `json:"vacancies"`
	}

	var res VacResult
	if err := json.Unmarshal([]byte(resultJSON), &res); err != nil {
		b.sendText(chatID, "⚠️ Ошибка парсинга вакансий: "+err.Error())
		return
	}

	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("💼 <b>Найденные вакансии (%d шт.):</b>\n\n", len(res.Vacancies)))
	maxDisplay := 8
	if len(res.Vacancies) < maxDisplay {
		maxDisplay = len(res.Vacancies)
	}

	for i := 0; i < maxDisplay; i++ {
		v := res.Vacancies[i]
		sb.WriteString(fmt.Sprintf("• <a href=\"%s\"><b>%s</b></a>\n  🏢 %s\n\n", v.URL, v.Title, v.Company))
	}

	markup := tgbotapi.NewInlineKeyboardMarkup(
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("🔙 Меню Job-Radar", "menu_job_radar"),
		),
	)

	text := sb.String()
	if msgID > 0 {
		edit := tgbotapi.NewEditMessageText(chatID, msgID, text)
		edit.ParseMode = "HTML"
		edit.DisableWebPagePreview = true
		edit.ReplyMarkup = &markup
		_, _ = b.api.Send(edit)
		return
	}
	msg := tgbotapi.NewMessage(chatID, text)
	msg.ParseMode = "HTML"
	msg.DisableWebPagePreview = true
	msg.ReplyMarkup = markup
	_, _ = b.api.Send(msg)
}

func (b *Bot) handleRadarScanGo(chatID int64, msgID int) {
	out, err := exec.Command("/usr/local/bin/job-radar-cli", "scan", "--user", "ramis", "--keywords", "Golang, Backend", "--limit", "10", "--dry-run").CombinedOutput()
	var text string
	if err != nil {
		text = "⚠️ Ошибка запуска поиска: " + err.Error() + "\n" + string(out)
	} else {
		text = "🚀 <b>Поиск вакансий запущен в кластере!</b>\nЗадача передана на Laptop Worker:\n<pre>" + string(out) + "</pre>"
	}

	markup := tgbotapi.NewInlineKeyboardMarkup(
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("📋 Проверить статус", "act_radar_tasks"),
			tgbotapi.NewInlineKeyboardButtonData("🔙 Меню Job-Radar", "menu_job_radar"),
		),
	)

	if msgID > 0 {
		edit := tgbotapi.NewEditMessageText(chatID, msgID, text)
		edit.ParseMode = "HTML"
		edit.ReplyMarkup = &markup
		_, _ = b.api.Send(edit)
		return
	}
	msg := tgbotapi.NewMessage(chatID, text)
	msg.ParseMode = "HTML"
	msg.ReplyMarkup = markup
	_, _ = b.api.Send(msg)
}

// ==============================================================================
// Режим Соискателя (Jobseeker: @ardont & @amlv_talk): Полная изоляция от сервера
// И зеркальная синхронизация сообщений (два аккаунта Александра Миляева)
// ==============================================================================

const (
	JobseekerArdontID   int64 = 8572963676
	JobseekerAmlvTalkID int64 = 1097527961
)

func (b *Bot) getJobseekerMirrorTarget(chatID int64) int64 {
	if chatID == JobseekerArdontID {
		return JobseekerAmlvTalkID
	}
	if chatID == JobseekerAmlvTalkID {
		return JobseekerArdontID
	}
	return 0
}

func (b *Bot) handleJobseekerMessage(msg *IncomingMessage) {
	chatID := msg.Chat.ID
	text := strings.TrimSpace(msg.Text)
	mirrorID := b.getJobseekerMirrorTarget(chatID)

	// Зеркалирование входящего сообщения на второй связанный аккаунт
	if mirrorID != 0 && text != "" && !strings.HasPrefix(text, "/") {
		senderNick := "@" + msg.From.UserName
		if msg.From.UserName == "" {
			senderNick = msg.From.FirstName
		}
		mirrorNotice := fmt.Sprintf("👤 <b>[%s]:</b> %s", senderNick, html.EscapeString(text))
		b.sendHTMLChunked(mirrorID, mirrorNotice, nil, 0)
	}

	// Bottom keyboard buttons for Jobseeker
	switch text {
	case "💼 Топ вакансий с ЗП", "💼 Мои вакансии", "вакансии", "поиск":
		b.runCareerAgent(chatID, "Покажи вакансии РОП")
		return
	case "🎯 Поиск по фильтрам", "🎯 Подобрать вакансии", "фильтры":
		msgText := "🎯 <b>Поиск вакансий РОП по критериям:</b>\n\n" +
			"Вы можете написать в чат любой запрос в свободной форме:\n" +
			"• «<i>Найди вакансии РОП от 350к</i>»\n" +
			"• «<i>Покажи гибридный формат</i>»\n" +
			"• «<i>Вакансии в IT и SaaS</i>»\n" +
			"• «<i>Вакансии в автобизнесе</i>»\n" +
			"• «<i>Зафиксируй минимальную зарплату 350 тысяч</i>»\n\n" +
			"Или выберите быстрый фильтр ниже 👇"

		markup := tgbotapi.NewInlineKeyboardMarkup(
			tgbotapi.NewInlineKeyboardRow(
				tgbotapi.NewInlineKeyboardButtonData("💰 От 300 000 ₽", "job_filter_300k"),
				tgbotapi.NewInlineKeyboardButtonData("💰 От 400 000 ₽", "job_filter_400k"),
			),
			tgbotapi.NewInlineKeyboardRow(
				tgbotapi.NewInlineKeyboardButtonData("💻 IT & SaaS", "job_filter_it"),
				tgbotapi.NewInlineKeyboardButtonData("🚗 Авто & Транспорт", "job_filter_auto"),
			),
			tgbotapi.NewInlineKeyboardRow(
				tgbotapi.NewInlineKeyboardButtonData("🏛 C-level / CCO", "job_filter_clevel"),
				tgbotapi.NewInlineKeyboardButtonData("⭐ Только Белый список", "job_filter_white"),
			),
		)
		b.sendHTMLChunked(chatID, msgText, &markup, 0)
		if mirrorID != 0 {
			b.sendHTMLChunked(mirrorID, msgText, &markup, 0)
		}
		return
	case "📊 Аналитика зарплат", "📊 Аналитика рынка", "аналитика", "рынок", "зарплаты":
		b.runCareerAgent(chatID, "Аналитика рынка")
		return
	case "⭐ Приоритетные компании", "приоритеты", "белый список", "черный список", "компании":
		b.runCareerAgent(chatID, "Приоритетные компании")
		return
	case "📝 Мое резюме & KPI", "📝 Мое резюме", "резюме":
		msgText := "👤 <b>Резюме кандидата: Александр Миляев (30 лет, Москва)</b>\n\n" +
			"🎯 <b>Желаемая должность:</b> Руководитель отдела продаж (РОП) / Head of Sales / CCO\n\n" +
			"⚡ <b>Ключевые результаты и масштаб:</b>\n" +
			"• <b>«Атом» (B2B электромобили):</b> Привлечение ~32 млрд руб. финансирования (Росатом, ПСБ, ВЭБ.РФ). Перевыполнение плана корпоративных продаж на 1200% и 100+ прямых контрактов.\n" +
			"• <b>Команда с нуля:</b> Сформировал отдел корпоративных продаж из 9 человек, внедрил KPI и грейды.\n" +
			"• <b>IT & Аналитика:</b> CRM + ELMA + 1C + DataLens (150+ метрик в реальном времени).\n" +
			"• <b>«Gett» (Enterprise B2B SaaS):</b> ~1 млрд руб. выручки, госконтракт по 223-ФЗ на 245+800 млн руб. Рост GP с минуса до 29%.\n" +
			"• <b>«Наука Поиска»:</b> Основатель консалтинга, P&L, AI/LLM пайплайны, C-level сделки.\n\n" +
			"<i>На основе этих метрик ИИ генерирует сопроводительные письма под каждую вакансию.</i>"
		b.sendHTMLChunked(chatID, msgText, nil, 0)
		if mirrorID != 0 {
			b.sendHTMLChunked(mirrorID, msgText, nil, 0)
		}
		return
	case "🌐 Открыть дашборд", "🌐 Веб-портал", "портал", "дашборд":
		msgText := "🌐 <b>Панель управления и вакансии Job-Radar:</b>\n\n" +
			"• <b>Прямой доступ (без VPN и без Tailscale):</b>\n" +
			"<code>http://89.125.169.180:18082</code>\n\n" +
			"🔒 <b>Данные для входа:</b>\n" +
			"• Логин: <code>amlv_talk</code>\n" +
			"• Пароль: <code>amlv2026</code>\n\n" +
			"<i>В дашборде доступны гибкие фильтры, белые/черные списки компаний, аналитика зарплат и копирование сопроводительных писем в 1 клик.</i>"
		markup := tgbotapi.NewInlineKeyboardMarkup(
			tgbotapi.NewInlineKeyboardRow(
				tgbotapi.NewInlineKeyboardButtonURL("🚀 Войти в дашборд", "http://89.125.169.180:18082/?auth=amlv2026"),
			),
		)
		b.sendHTMLChunked(chatID, msgText, &markup, 0)
		if mirrorID != 0 {
			b.sendHTMLChunked(mirrorID, msgText, &markup, 0)
		}
		return
	}

	// Slash commands
	if strings.HasPrefix(text, "/") {
		parts := strings.Fields(text)
		cmd := strings.ToLower(parts[0])
		switch cmd {
		case "/start", "/help", "/menu":
			welcomeText := "👋 <b>Добро пожаловать в Job-Radar!</b>\nКнопки быстрого доступа закреплены внизу экрана 👇"
			b.sendHTMLChunked(chatID, welcomeText, nil, 0)
			if mirrorID != 0 {
				b.sendHTMLChunked(mirrorID, welcomeText, nil, 0)
			}
			b.runCareerAgent(chatID, "Привет")
			return
		case "/vacancies", "/radar", "/jobs":
			b.runCareerAgent(chatID, "Покажи вакансии РОП")
			return
		case "/analytics", "/stats":
			b.runCareerAgent(chatID, "Аналитика рынка")
			return
		case "/dashboard", "/web":
			msgText := "🌐 <b>Прямой доступ к дашборду (без VPN):</b>\n" +
				"<code>http://89.125.169.180:18082</code>\n\n" +
				"🔒 <b>Данные для входа:</b>\n" +
				"• Логин: <code>amlv_talk</code>\n" +
				"• Пароль: <code>amlv2026</code>"
			markup := tgbotapi.NewInlineKeyboardMarkup(
				tgbotapi.NewInlineKeyboardRow(
					tgbotapi.NewInlineKeyboardButtonURL("🚀 Войти в дашборд", "http://89.125.169.180:18082/?auth=amlv2026"),
				),
			)
			b.sendHTMLChunked(chatID, msgText, &markup, 0)
			if mirrorID != 0 {
				b.sendHTMLChunked(mirrorID, msgText, &markup, 0)
			}
			return
		default:
			denied := "🔒 <b>Доступ ограничен:</b> ваш аккаунт настроен исключительно для работы с вакансиями и карьерным ассистентом Job-Radar.\nИспользуйте кнопки меню внизу экрана или задайте вопрос по вакансиям."
			b.sendHTMLChunked(chatID, denied, nil, 0)
			return
		}
	}

	// Normal text query -> Run Career Agent!
	b.runCareerAgent(chatID, text)
}

func (b *Bot) runCareerAgent(chatID int64, query string) {
	_ = b.sendTyping(chatID)
	mirrorID := b.getJobseekerMirrorTarget(chatID)
	if mirrorID != 0 {
		_ = b.sendTyping(mirrorID)
	}

	cmd := exec.Command("python3", "/opt/job-radar/career_agent.py", query)
	out, err := cmd.CombinedOutput()
	if err != nil {
		errText := fmt.Sprintf("⚠️ Ошибка обработки запроса: %s", html.EscapeString(string(out)))
		b.sendHTMLChunked(chatID, errText, nil, 0)
		if mirrorID != 0 {
			b.sendHTMLChunked(mirrorID, errText, nil, 0)
		}
		return
	}
	replyText := strings.TrimSpace(string(out))
	if replyText == "" {
		replyText = "Не удалось сформировать ответ. Попробуйте другой запрос."
	}

	parts := strings.Split(replyText, "===SPLIT===")
	for _, part := range parts {
		trimmed := strings.TrimSpace(part)
		if trimmed != "" {
			b.sendHTMLChunked(chatID, trimmed, nil, 0)
			if mirrorID != 0 {
				b.sendHTMLChunked(mirrorID, trimmed, nil, 0)
			}
		}
	}
}

func (b *Bot) sendJobseekerKeyboard(chatID int64, text string) {
	keyboard := tgbotapi.NewReplyKeyboard(
		tgbotapi.NewKeyboardButtonRow(
			tgbotapi.NewKeyboardButton("💼 Мои вакансии"),
			tgbotapi.NewKeyboardButton("🎯 Подобрать вакансии"),
		),
		tgbotapi.NewKeyboardButtonRow(
			tgbotapi.NewKeyboardButton("📊 Аналитика рынка"),
			tgbotapi.NewKeyboardButton("⚙️ Мои фильтры"),
		),
		tgbotapi.NewKeyboardButtonRow(
			tgbotapi.NewKeyboardButton("📝 Мое резюме"),
			tgbotapi.NewKeyboardButton("🌐 Веб-портал"),
		),
	)
	keyboard.ResizeKeyboard = true
	msg := tgbotapi.NewMessage(chatID, text)
	msg.ParseMode = "HTML"
	msg.ReplyMarkup = keyboard
	_, _ = b.api.Send(msg)
}
