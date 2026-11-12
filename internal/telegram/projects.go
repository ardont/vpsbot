package telegram

import (
	"archive/zip"
	"context"
	"fmt"
	"html"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"vpsbot/internal/projects"
)

// ==============================================================================
// Меню и Навигация по Проектам
// ==============================================================================

func (b *Bot) showProjectsMenu(chatID int64, msgID int, userID int64) {
	projs := b.projMgr.ListProjects()
	activeProj := b.projMgr.GetUserActiveProject(userID)

	var sb strings.Builder
	sb.WriteString("📂 <b>Управление проектами</b>\n\n")

	if activeProj != nil {
		sb.WriteString(fmt.Sprintf("🎯 <b>Текущий активный проект:</b> <code>%s</code>\n", html.EscapeString(activeProj.Name)))
		sb.WriteString(fmt.Sprintf("📁 <i>Папка: %s</i>\n\n", html.EscapeString(activeProj.Path)))
	} else {
		sb.WriteString("🌐 <b>Текущий режим:</b> Общий диалог (без проекта)\n\n")
	}

	if len(projs) == 0 {
		sb.WriteString("<i>У вас пока нет созданных проектов. Нажмите кнопку ниже, чтобы создать первый проект!</i>\n\n")
	} else {
		sb.WriteString(fmt.Sprintf("Доступные проекты (%d):\n", len(projs)))
		for _, p := range projs {
			indicator := "📁"
			if activeProj != nil && activeProj.Name == p.Name {
				indicator = "▶️ <b>[АКТИВЕН]</b>"
			}
			desc := p.Description
			if desc != "" {
				desc = " — " + desc
			}
			sb.WriteString(fmt.Sprintf("• %s <b>%s</b>%s\n", indicator, html.EscapeString(p.Name), html.EscapeString(desc)))
		}
		sb.WriteString("\nВыберите проект для входа в панель управления:")
	}

	var rows [][]tgbotapi.InlineKeyboardButton

	// Buttons for each project
	for _, p := range projs {
		btnLabel := "📁 " + p.Name
		if activeProj != nil && activeProj.Name == p.Name {
			btnLabel = "⭐️ " + p.Name + " (выбран)"
		}
		rows = append(rows, tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData(btnLabel, "proj_open:"+p.Name),
		))
	}

	// Action buttons
	actionRow := []tgbotapi.InlineKeyboardButton{
		tgbotapi.NewInlineKeyboardButtonData("➕ Новый проект", "proj_prompt_create"),
	}
	if activeProj != nil {
		actionRow = append(actionRow, tgbotapi.NewInlineKeyboardButtonData("🌐 Выйти в общий режим", "proj_exit"))
	}
	rows = append(rows, actionRow)

	// Back button
	rows = append(rows, tgbotapi.NewInlineKeyboardRow(
		tgbotapi.NewInlineKeyboardButtonData("🔙 Главное меню", "menu_main"),
	))

	markup := tgbotapi.NewInlineKeyboardMarkup(rows...)
	b.editOrSendMenuWithMarkup(chatID, msgID, sb.String(), markup)
}

func (b *Bot) showProjectDashboard(chatID int64, msgID int, userID int64, projectName string) {
	proj, ok := b.projMgr.GetProject(projectName)
	if !ok {
		b.sendText(chatID, "❌ Проект не найден.")
		b.showProjectsMenu(chatID, msgID, userID)
		return
	}

	activeProj := b.projMgr.GetUserActiveProject(userID)
	isActive := activeProj != nil && activeProj.Name == proj.Name

	files, _ := b.projMgr.ListFiles(projectName)
	schedules, _ := b.projMgr.ListSchedules(projectName)

	var sb strings.Builder
	statusTag := "📂"
	if isActive {
		statusTag = "⭐️ <b>[АКТИВНЫЙ ПРОЕКТ]</b>"
	}

	sb.WriteString(fmt.Sprintf("%s <b>Проект: %s</b>\n", statusTag, html.EscapeString(proj.Name)))
	if proj.Description != "" {
		sb.WriteString(fmt.Sprintf("📝 <i>%s</i>\n\n", html.EscapeString(proj.Description)))
	} else {
		sb.WriteString("\n")
	}

	sb.WriteString(fmt.Sprintf("📁 <b>Директория:</b> <code>%s</code>\n", html.EscapeString(proj.Path)))
	sb.WriteString(fmt.Sprintf("📊 <b>Файлов:</b> %d\n", len(files)))

	aiStatus := "Очищена (новый диалог при первом сообщении)"
	if proj.ConversationID != "" {
		cID := proj.ConversationID
		if len(cID) > 16 {
			cID = cID[:14] + "..."
		}
		aiStatus = fmt.Sprintf("Активна (<code>%s</code>)", html.EscapeString(cID))
	}
	sb.WriteString(fmt.Sprintf("🧠 <b>Память ИИ:</b> %s\n", aiStatus))

	activeSchedCount := 0
	for _, s := range schedules {
		if s.Enabled {
			activeSchedCount++
		}
	}
	sb.WriteString(fmt.Sprintf("⏰ <b>Расписание:</b> %d активных задач (всего: %d)\n", activeSchedCount, len(schedules)))
	sb.WriteString(fmt.Sprintf("🕒 <b>Активность:</b> %s\n\n", proj.LastActivity.Format("02.01 15:04")))

	if isActive {
		sb.WriteString("✅ <i>Все ваши текстовые сообщения и отправленные файлы сейчас автоматически поступают в контекст этого проекта.</i>")
	} else {
		sb.WriteString("💡 <i>Нажмите «💬 Выбрать проект», чтобы начать общение с ИИ в контексте этой папки.</i>")
	}

	var rows [][]tgbotapi.InlineKeyboardButton

	// Primary Actions
	if !isActive {
		rows = append(rows, tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("💬 Выбрать проект (Чат)", "proj_select:"+proj.Name),
			tgbotapi.NewInlineKeyboardButtonData("⚙️ Скрипты", "proj_scripts:"+proj.Name),
		))
	} else {
		rows = append(rows, tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("🌐 Выйти в общий чат", "proj_exit"),
			tgbotapi.NewInlineKeyboardButtonData("⚙️ Скрипты", "proj_scripts:"+proj.Name),
		))
	}

	// Secondary Actions
	rows = append(rows, tgbotapi.NewInlineKeyboardRow(
		tgbotapi.NewInlineKeyboardButtonData("📁 Файлы", "proj_files:"+proj.Name),
		tgbotapi.NewInlineKeyboardButtonData("⏰ Расписание", "proj_cron:"+proj.Name),
	))

	// Backup & Reset AI
	rows = append(rows, tgbotapi.NewInlineKeyboardRow(
		tgbotapi.NewInlineKeyboardButtonData("📦 Скачать ZIP", "proj_zip:"+proj.Name),
		tgbotapi.NewInlineKeyboardButtonData("🔄 Сбросить память ИИ", "proj_reset_ai:"+proj.Name),
	))

	// Web Code Editor via FileBrowser
	fbURL := fmt.Sprintf("http://100.89.7.20:8080/files/projects/%s/", proj.Name)
	rows = append(rows, tgbotapi.NewInlineKeyboardRow(
		tgbotapi.NewInlineKeyboardButtonURL("🌐 Открыть в FileBrowser", fbURL),
		tgbotapi.NewInlineKeyboardButtonData("🗑 Удалить", "proj_del_ask:"+proj.Name),
	))

	// Navigation
	rows = append(rows, tgbotapi.NewInlineKeyboardRow(
		tgbotapi.NewInlineKeyboardButtonData("🔙 Все проекты", "menu_projects"),
		tgbotapi.NewInlineKeyboardButtonData("⚙️ Главное меню", "menu_main"),
	))

	markup := tgbotapi.NewInlineKeyboardMarkup(rows...)
	b.editOrSendMenuWithMarkup(chatID, msgID, sb.String(), markup)
}

func (b *Bot) showProjectFiles(chatID int64, msgID int, projectName string) {
	proj, ok := b.projMgr.GetProject(projectName)
	if !ok {
		b.sendText(chatID, "❌ Проект не найден.")
		return
	}

	files, err := b.projMgr.ListFiles(projectName)
	if err != nil {
		b.sendText(chatID, fmt.Sprintf("❌ Ошибка чтения директории: %s", html.EscapeString(err.Error())))
		return
	}

	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("📁 <b>Файлы проекта: %s</b>\n", html.EscapeString(proj.Name)))
	sb.WriteString(fmt.Sprintf("<code>%s</code>\n\n", html.EscapeString(proj.Path)))

	if len(files) == 0 {
		sb.WriteString("<i>Папка пуста. Отправьте любой документ или скрипт в чат, чтобы загрузить его сюда.</i>\n")
	} else {
		for i, f := range files {
			icon := "📄"
			if f.IsDir {
				icon = "📁"
			} else {
				switch f.Ext {
				case ".py":
					icon = "🐍"
				case ".sh":
					icon = "🐚"
				case ".json":
					icon = "📋"
				case ".log", ".txt":
					icon = "📝"
				case ".db", ".sqlite":
					icon = "🗄"
				}
			}

			sizeStr := formatFileSize(f.Size)
			if f.IsDir {
				sizeStr = "папка"
			}
			sb.WriteString(fmt.Sprintf("%d. %s <b>%s</b> (<i>%s</i>)\n", i+1, icon, html.EscapeString(f.Name), sizeStr))
		}
		sb.WriteString("\n💡 <i>Чтобы скачать файл, используйте команду:</i>\n<code>/send " + html.EscapeString(proj.Path) + "/имя_файла</code>")
	}

	markup := tgbotapi.NewInlineKeyboardMarkup(
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("📦 Скачать все в ZIP", "proj_zip:"+proj.Name),
			tgbotapi.NewInlineKeyboardButtonData("🔙 К проекту", "proj_open:"+proj.Name),
		),
	)

	b.editOrSendMenuWithMarkup(chatID, msgID, sb.String(), markup)
}

func (b *Bot) showProjectScripts(chatID int64, msgID int, projectName string) {
	proj, ok := b.projMgr.GetProject(projectName)
	if !ok {
		b.sendText(chatID, "❌ Проект не найден.")
		return
	}

	scripts, err := b.projMgr.ListRunnableScripts(projectName)
	if err != nil {
		b.sendText(chatID, fmt.Sprintf("❌ Ошибка поиска скриптов: %s", html.EscapeString(err.Error())))
		return
	}

	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("⚙️ <b>Запуск скриптов: %s</b>\n\n", html.EscapeString(proj.Name)))

	if len(scripts) == 0 {
		sb.WriteString("<i>В папке проекта пока нет исполняемых скриптов (.py, .sh, .js).\n" +
			"Создайте скрипт через чат с ИИ или загрузите файл в Telegram.</i>\n")
	} else {
		sb.WriteString(fmt.Sprintf("Найдено скриптов: %d\nНажмите кнопку для быстрого запуска:\n\n", len(scripts)))
	}

	var rows [][]tgbotapi.InlineKeyboardButton
	for _, sc := range scripts {
		icon := "▶️"
		if strings.HasSuffix(sc, ".py") {
			icon = "🐍"
		} else if strings.HasSuffix(sc, ".sh") {
			icon = "🐚"
		}
		rows = append(rows, tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData(fmt.Sprintf("%s Запустить %s", icon, sc), fmt.Sprintf("proj_run:%s:%s", proj.Name, sc)),
		))
	}

	rows = append(rows, tgbotapi.NewInlineKeyboardRow(
		tgbotapi.NewInlineKeyboardButtonData("🔙 К проекту", "proj_open:"+proj.Name),
	))

	markup := tgbotapi.NewInlineKeyboardMarkup(rows...)
	b.editOrSendMenuWithMarkup(chatID, msgID, sb.String(), markup)
}

func (b *Bot) showProjectSchedules(chatID int64, msgID int, projectName string) {
	proj, ok := b.projMgr.GetProject(projectName)
	if !ok {
		b.sendText(chatID, "❌ Проект не найден.")
		return
	}

	schedules, _ := b.projMgr.ListSchedules(projectName)

	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("⏰ <b>Расписание задач: %s</b>\n\n", html.EscapeString(proj.Name)))

	if len(schedules) == 0 {
		sb.WriteString("<i>В этом проекте пока нет запланированных задач.\n\n" +
			"Вы можете сказать ИИ в чате:\n" +
			"«Запускай check.py каждые 2 часа»\n" +
			"или создать команду вручную:</i>\n" +
			"<code>/cron 0 */2 * * * check.py</code>\n")
	} else {
		sb.WriteString(fmt.Sprintf("Всего задач: %d\n\n", len(schedules)))
		for i, s := range schedules {
			statusIcon := "🟢"
			if !s.Enabled {
				statusIcon = "⏸ (выключена)"
			}
			lastRun := "еще не запускалась"
			if s.LastRunAt != nil {
				lastRun = s.LastRunAt.Format("02.01 15:04")
			}
			sb.WriteString(fmt.Sprintf("%d. %s <b>%s</b>\n", i+1, statusIcon, html.EscapeString(s.Command)))
			sb.WriteString(fmt.Sprintf("   • Расписание: <code>%s</code>\n", html.EscapeString(s.CronExpr)))
			if s.Description != "" {
				sb.WriteString(fmt.Sprintf("   • Описание: %s\n", html.EscapeString(s.Description)))
			}
			sb.WriteString(fmt.Sprintf("   • Посл. запуск: %s | Статус: %s\n\n", lastRun, html.EscapeString(s.LastStatus)))
		}
	}

	var rows [][]tgbotapi.InlineKeyboardButton

	// Toggle / delete buttons for each schedule
	for _, s := range schedules {
		toggleText := "⏸ Выкл"
		if !s.Enabled {
			toggleText = "▶️ Вкл"
		}
		rows = append(rows, tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData(fmt.Sprintf("%s: %s", toggleText, s.Command), fmt.Sprintf("proj_cron_toggle:%s:%s", proj.Name, s.ID)),
			tgbotapi.NewInlineKeyboardButtonData("🗑", fmt.Sprintf("proj_cron_del:%s:%s", proj.Name, s.ID)),
		))
	}

	rows = append(rows, tgbotapi.NewInlineKeyboardRow(
		tgbotapi.NewInlineKeyboardButtonData("🔙 К проекту", "proj_open:"+proj.Name),
	))

	markup := tgbotapi.NewInlineKeyboardMarkup(rows...)
	b.editOrSendMenuWithMarkup(chatID, msgID, sb.String(), markup)
}

// ==============================================================================
// Выполнение Скриптов и Безопасность
// ==============================================================================

func (b *Bot) handleRunScript(chatID, userID int64, projectName, scriptName string, forceDanger bool) {
	proj, ok := b.projMgr.GetProject(projectName)
	if !ok {
		b.sendText(chatID, "❌ Проект не найден.")
		return
	}

	scriptPath := filepath.Join(proj.Path, filepath.Base(scriptName))

	// Safety check
	if !forceDanger {
		isDangerous, reason := projects.CheckFileSafety(scriptPath)
		if isDangerous {
			var sb strings.Builder
			sb.WriteString("⚠️ <b>Внимание! Потенциально опасный скрипт</b>\n\n")
			sb.WriteString(fmt.Sprintf("📁 Проект: <b>%s</b>\n", html.EscapeString(proj.Name)))
			sb.WriteString(fmt.Sprintf("📄 Скрипт: <code>%s</code>\n", html.EscapeString(scriptName)))
			sb.WriteString(fmt.Sprintf("🚨 <b>Причина:</b> %s\n\n", html.EscapeString(reason)))
			sb.WriteString("Скрипт содержит деструктивные команды. Вы действительно уверены, что хотите его выполнить?")

			markup := tgbotapi.NewInlineKeyboardMarkup(
				tgbotapi.NewInlineKeyboardRow(
					tgbotapi.NewInlineKeyboardButtonData("⚠️ Да, выполнить!", fmt.Sprintf("proj_run_force:%s:%s", proj.Name, scriptName)),
					tgbotapi.NewInlineKeyboardButtonData("❌ Отмена", "proj_open:"+proj.Name),
				),
			)
			msg := tgbotapi.NewMessage(chatID, sb.String())
			msg.ParseMode = "HTML"
			msg.ReplyMarkup = markup
			_, _ = b.api.Send(msg)
			return
		}
	}

	_ = b.sendTyping(chatID)
	statusMsg, _ := b.api.Send(tgbotapi.NewMessage(chatID, fmt.Sprintf("⚡ <i>Запускаю %s в проекте %s...</i>", html.EscapeString(scriptName), html.EscapeString(projectName))))

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	output, duration, err := b.projMgr.ExecuteScript(ctx, projectName, scriptName, nil)

	if statusMsg.MessageID > 0 {
		_, _ = b.api.Request(tgbotapi.NewDeleteMessage(chatID, statusMsg.MessageID))
	}

	statusEmoji := "✅"
	statusText := "Выполнен успешно"
	if err != nil {
		statusEmoji = "⚠️"
		statusText = fmt.Sprintf("Ошибка: %s", err.Error())
	}

	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("%s <b>Результат выполнения %s</b>\n", statusEmoji, html.EscapeString(scriptName)))
	sb.WriteString(fmt.Sprintf("📁 Проект: <code>%s</code> | ⏱ <i>%.2f сек</i>\n", html.EscapeString(projectName), duration.Seconds()))
	sb.WriteString(fmt.Sprintf("Статус: <b>%s</b>\n\n", html.EscapeString(statusText)))

	if output != "" {
		if len(output) > 3000 {
			output = output[:2900] + "\n... (вывод обрезан из-за лимита Telegram)"
		}
		sb.WriteString("<b>Вывод:</b>\n<pre>" + html.EscapeString(output) + "</pre>")
	} else {
		sb.WriteString("<i>Скрипт завершился без вывода в консоль.</i>")
	}

	markup := tgbotapi.NewInlineKeyboardMarkup(
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("🔄 Запустить снова", fmt.Sprintf("proj_run:%s:%s", proj.Name, scriptName)),
			tgbotapi.NewInlineKeyboardButtonData("🔙 К проекту", "proj_open:"+proj.Name),
		),
	)

	msg := tgbotapi.NewMessage(chatID, sb.String())
	msg.ParseMode = "HTML"
	msg.ReplyMarkup = markup
	_, _ = b.api.Send(msg)
}

// ==============================================================================
// Упаковка Проекта в ZIP и Отправка
// ==============================================================================

func (b *Bot) handleZipProject(chatID int64, projectName string) {
	proj, ok := b.projMgr.GetProject(projectName)
	if !ok {
		b.sendText(chatID, "❌ Проект не найден.")
		return
	}

	_ = b.sendTyping(chatID)
	statusMsg, _ := b.api.Send(tgbotapi.NewMessage(chatID, fmt.Sprintf("📦 <i>Упаковываю проект '%s' в ZIP архив...</i>", html.EscapeString(proj.Name))))

	zipPath := fmt.Sprintf("/tmp/%s_%d.zip", proj.Name, time.Now().Unix())
	if err := zipDirectory(proj.Path, zipPath); err != nil {
		if statusMsg.MessageID > 0 {
			_, _ = b.api.Request(tgbotapi.NewDeleteMessage(chatID, statusMsg.MessageID))
		}
		b.sendText(chatID, fmt.Sprintf("❌ Ошибка создания архива: %s", html.EscapeString(err.Error())))
		return
	}
	defer os.Remove(zipPath)

	if statusMsg.MessageID > 0 {
		_, _ = b.api.Request(tgbotapi.NewDeleteMessage(chatID, statusMsg.MessageID))
	}

	b.replySendFile(chatID, zipPath)
}

func zipDirectory(sourceDir, targetZip string) error {
	zipFile, err := os.Create(targetZip)
	if err != nil {
		return err
	}
	defer zipFile.Close()

	archive := zip.NewWriter(zipFile)
	defer archive.Close()

	baseDir := filepath.Clean(sourceDir)

	return filepath.Walk(baseDir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}

		relPath, err := filepath.Rel(baseDir, path)
		if err != nil {
			return err
		}

		if relPath == "." {
			return nil
		}

		header, err := zip.FileInfoHeader(info)
		if err != nil {
			return err
		}

		header.Name = filepath.ToSlash(relPath)
		if info.IsDir() {
			header.Name += "/"
		} else {
			header.Method = zip.Deflate
		}

		writer, err := archive.CreateHeader(header)
		if err != nil {
			return err
		}

		if !info.IsDir() {
			file, err := os.Open(path)
			if err != nil {
				return err
			}
			defer file.Close()
			_, err = io.Copy(writer, file)
			return err
		}
		return nil
	})
}

func formatFileSize(bytes int64) string {
	const unit = 1024
	if bytes < unit {
		return fmt.Sprintf("%d B", bytes)
	}
	div, exp := int64(unit), 0
	for n := bytes / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(bytes)/float64(div), "KMGTPE"[exp])
}

func (b *Bot) editOrSendMenuWithMarkup(chatID int64, msgID int, text string, markup tgbotapi.InlineKeyboardMarkup) {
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
