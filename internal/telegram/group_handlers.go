package telegram

import (
	"context"
	"fmt"
	"html"
	"strconv"
	"strings"
	"time"

	"vpsbot/internal/auth"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

// sendUserAccessRequestToAdmin dispatches an interactive onboarding card to the admin.
func (b *Bot) sendUserAccessRequestToAdmin(userID int64, username, fullName, source, firstMsg string) {
	uName := username
	if uName == "" {
		uName = "без @username"
	} else {
		uName = "@" + uName
	}
	if fullName == "" {
		fullName = "Не указано"
	}

	text := fmt.Sprintf(
		"👤 <b>Новый запрос доступа к SuperBot!</b>\n\n"+
			"• <b>Пользователь:</b> %s\n"+
			"• <b>Имя:</b> %s\n"+
			"• <b>Telegram ID:</b> <code>%d</code>\n"+
			"• <b>Источник:</b> %s\n",
		html.EscapeString(uName), html.EscapeString(fullName), userID, html.EscapeString(source),
	)
	if firstMsg != "" {
		text += fmt.Sprintf("• <b>Первое сообщение:</b> <i>%s</i>\n", html.EscapeString(firstMsg))
	}
	text += "\n⚠️ <b>Права по умолчанию НЕ выданы.</b> Выберите роль для пользователя:"

	btnUser := tgbotapi.NewInlineKeyboardButtonData("👤 Обычный (AI-диалог)", fmt.Sprintf("adm_role_%d_user", userID))
	btnLearner := tgbotapi.NewInlineKeyboardButtonData("🎓 Ученик (Learning Hub)", fmt.Sprintf("adm_role_%d_learner", userID))
	btnJob := tgbotapi.NewInlineKeyboardButtonData("💼 Соискатель (Job Radar)", fmt.Sprintf("adm_role_%d_jobseeker", userID))
	btnAdmin := tgbotapi.NewInlineKeyboardButtonData("👑 Администратор", fmt.Sprintf("adm_role_%d_admin", userID))
	btnBlock := tgbotapi.NewInlineKeyboardButtonData("🚫 Заблокировать", fmt.Sprintf("adm_role_%d_block", userID))

	markup := tgbotapi.NewInlineKeyboardMarkup(
		[]tgbotapi.InlineKeyboardButton{btnUser, btnLearner},
		[]tgbotapi.InlineKeyboardButton{btnJob, btnAdmin},
		[]tgbotapi.InlineKeyboardButton{btnBlock},
	)

	msg := tgbotapi.NewMessage(b.cfg.TelegramAdminID, text)
	msg.ParseMode = "HTML"
	msg.ReplyMarkup = markup
	_, _ = b.api.Send(msg)
}

// sendGroupAccessRequestToAdmin alerts admin when an unauthorized user attempts to invoke bot in a group.
func (b *Bot) sendGroupAccessRequestToAdmin(chatID int64, groupTitle string, userID int64, username, fullName, queryText string) {
	uName := username
	if uName == "" {
		uName = "без @username"
	} else {
		uName = "@" + uName
	}

	text := fmt.Sprintf(
		"👥 <b>Запрос использования бота в группе!</b>\n\n"+
			"• <b>Группа:</b> «%s» (ID: <code>%d</code>)\n"+
			"• <b>Пользователь:</b> %s (ID: <code>%d</code>)\n"+
			"• <b>Запрос:</b> <i>%s</i>\n\n"+
			"Разрешить доступ этому участнику в группе?",
		html.EscapeString(groupTitle), chatID, html.EscapeString(uName), userID, html.EscapeString(queryText),
	)

	btnAllowGroup := tgbotapi.NewInlineKeyboardButtonData("✅ Разрешить в этой группе", fmt.Sprintf("grp_allow_%d_%d", chatID, userID))
	btnRoleUser := tgbotapi.NewInlineKeyboardButtonData("👤 Дать доступ ко всему боту", fmt.Sprintf("adm_role_%d_user", userID))
	btnDeny := tgbotapi.NewInlineKeyboardButtonData("❌ Отклонить", fmt.Sprintf("grp_deny_%d_%d", chatID, userID))

	markup := tgbotapi.NewInlineKeyboardMarkup(
		[]tgbotapi.InlineKeyboardButton{btnAllowGroup},
		[]tgbotapi.InlineKeyboardButton{btnRoleUser, btnDeny},
	)

	msg := tgbotapi.NewMessage(b.cfg.TelegramAdminID, text)
	msg.ParseMode = "HTML"
	msg.ReplyMarkup = markup
	_, _ = b.api.Send(msg)
}

// showGroupSetupCard presents an interactive configuration panel for a Telegram group.
func (b *Bot) showGroupSetupCard(chatID int64, targetGroupID int64) {
	g := b.groups.GetOrCreateGroup(targetGroupID, "")
	modeName := "👑 Только админ"
	if g.AccessMode == auth.GroupModeAuthorized {
		modeName = "👥 Авторизованные участники"
	} else if g.AccessMode == auth.GroupModeAll {
		modeName = "🌐 Все участники группы"
	}

	text := fmt.Sprintf(
		"👥 <b>Настройка группы:</b> «%s»\n"+
			"🆔 <b>Chat ID:</b> <code>%d</code>\n"+
			"🔒 <b>Текущий режим доступа:</b> <b>%s</b>\n"+
			"⏰ <b>Активных напоминаний:</b> %d\n\n"+
			"Выберите режим доступа к боту в этой группе:",
		html.EscapeString(g.Title), g.ChatID, modeName, len(g.Reminders),
	)

	btnAdminOnly := tgbotapi.NewInlineKeyboardButtonData("👑 Только админ", fmt.Sprintf("grp_setmode_%d_admin_only", g.ChatID))
	btnAuthOnly := tgbotapi.NewInlineKeyboardButtonData("👥 Авторизованные", fmt.Sprintf("grp_setmode_%d_authorized", g.ChatID))
	btnAll := tgbotapi.NewInlineKeyboardButtonData("🌐 Все участники", fmt.Sprintf("grp_setmode_%d_all", g.ChatID))
	btnRems := tgbotapi.NewInlineKeyboardButtonData("⏰ Напоминания группы", fmt.Sprintf("grp_rems_%d", g.ChatID))

	markup := tgbotapi.NewInlineKeyboardMarkup(
		[]tgbotapi.InlineKeyboardButton{btnAdminOnly},
		[]tgbotapi.InlineKeyboardButton{btnAuthOnly},
		[]tgbotapi.InlineKeyboardButton{btnAll},
		[]tgbotapi.InlineKeyboardButton{btnRems},
	)

	msg := tgbotapi.NewMessage(chatID, text)
	msg.ParseMode = "HTML"
	msg.ReplyMarkup = markup
	_, _ = b.api.Send(msg)
}

// showGroupsListCard lists all configured groups with setup shortcuts.
func (b *Bot) showGroupsListCard(chatID int64) {
	groups := b.groups.ListGroups()
	if len(groups) == 0 {
		b.sendText(chatID, "👥 Бот пока не добавлен ни в одну группу.\nДобавьте бота в группу, и она появится здесь для настройки!")
		return
	}

	var rows [][]tgbotapi.InlineKeyboardButton
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("👥 <b>Подключенные группы (%d):</b>\n\n", len(groups)))

	for _, g := range groups {
		modeBadge := "👑 Только админ"
		if g.AccessMode == auth.GroupModeAuthorized {
			modeBadge = "👥 Авторизованные"
		} else if g.AccessMode == auth.GroupModeAll {
			modeBadge = "🌐 Все"
		}
		sb.WriteString(fmt.Sprintf("• «%s» (<code>%d</code>) — <b>%s</b> | Напоминаний: %d\n", html.EscapeString(g.Title), g.ChatID, modeBadge, len(g.Reminders)))

		btn := tgbotapi.NewInlineKeyboardButtonData(fmt.Sprintf("⚙️ Настроить «%s»", g.Title), fmt.Sprintf("btn_setup_grp_%d", g.ChatID))
		rows = append(rows, []tgbotapi.InlineKeyboardButton{btn})
	}

	msg := tgbotapi.NewMessage(chatID, sb.String())
	msg.ParseMode = "HTML"
	msg.ReplyMarkup = tgbotapi.NewInlineKeyboardMarkup(rows...)
	_, _ = b.api.Send(msg)
}

// showUserSetupCard opens the role management panel for a specific user.
func (b *Bot) showUserSetupCard(chatID int64, targetUserID int64) {
	u := b.auth.GetUser(targetUserID)
	if u == nil {
		b.sendText(chatID, fmt.Sprintf("❌ Пользователь <code>%d</code> не найден в базе.", targetUserID))
		return
	}

	roleName := "👤 user (обычный)"
	if u.Role == auth.RoleAdmin {
		roleName = "👑 admin (администратор)"
	} else if u.Role == auth.RoleLearner {
		roleName = "🎓 learner (ученик Learning Hub)"
	} else if u.Role == auth.RoleJobseeker {
		roleName = "💼 jobseeker (соискатель)"
	}

	uName := u.Username
	if uName == "" {
		uName = "без @username"
	} else {
		uName = "@" + uName
	}

	text := fmt.Sprintf(
		"👤 <b>Настройка прав пользователя:</b>\n\n"+
			"• <b>Пользователь:</b> %s\n"+
			"• <b>Telegram ID:</b> <code>%d</code>\n"+
			"• <b>Текущая роль:</b> <b>%s</b>\n\n"+
			"Выберите новую роль для пользователя:",
		html.EscapeString(uName), u.ID, roleName,
	)

	btnUser := tgbotapi.NewInlineKeyboardButtonData("👤 Обычный (AI-диалог)", fmt.Sprintf("adm_role_%d_user", u.ID))
	btnLearner := tgbotapi.NewInlineKeyboardButtonData("🎓 Ученик (Learning Hub)", fmt.Sprintf("adm_role_%d_learner", u.ID))
	btnJob := tgbotapi.NewInlineKeyboardButtonData("💼 Соискатель (Job Radar)", fmt.Sprintf("adm_role_%d_jobseeker", u.ID))
	btnAdmin := tgbotapi.NewInlineKeyboardButtonData("👑 Администратор", fmt.Sprintf("adm_role_%d_admin", u.ID))
	btnRemove := tgbotapi.NewInlineKeyboardButtonData("❌ Удалить доступ", fmt.Sprintf("adm_role_%d_block", u.ID))

	markup := tgbotapi.NewInlineKeyboardMarkup(
		[]tgbotapi.InlineKeyboardButton{btnUser, btnLearner},
		[]tgbotapi.InlineKeyboardButton{btnJob, btnAdmin},
		[]tgbotapi.InlineKeyboardButton{btnRemove},
	)

	msg := tgbotapi.NewMessage(chatID, text)
	msg.ParseMode = "HTML"
	msg.ReplyMarkup = markup
	_, _ = b.api.Send(msg)
}

// showGroupRemindersList displays active reminders for a group or private user chat.
func (b *Bot) showGroupRemindersList(chatID int64, targetGroupID int64) {
	g := b.groups.GetGroup(targetGroupID)
	isPersonal := targetGroupID > 0

	var rows [][]tgbotapi.InlineKeyboardButton
	var sb strings.Builder

	if g == nil || len(g.Reminders) == 0 {
		if isPersonal {
			sb.WriteString("⏰ <b>Мои напоминания</b>\n\n<i>У вас пока нет активных напоминаний.</i>\nНажмите «➕ Добавить напоминание» или отправьте:\n<code>/remind ЧЧ:ММ текст</code>")
		} else {
			title := ""
			if g != nil {
				title = g.Title
			}
			sb.WriteString(fmt.Sprintf("⏰ В группе «%s» пока нет активных напоминаний.\nЧтобы добавить: <code>/remind ЧЧ:ММ текст</code>", html.EscapeString(title)))
		}
	} else {
		if isPersonal {
			sb.WriteString(fmt.Sprintf("⏰ <b>Мои напоминания (%d):</b>\n\n", len(g.Reminders)))
		} else {
			sb.WriteString(fmt.Sprintf("⏰ <b>Напоминания группы «%s» (%d):</b>\n\n", html.EscapeString(g.Title), len(g.Reminders)))
		}
		for _, r := range g.Reminders {
			sb.WriteString(fmt.Sprintf("• <b>%s МСК</b> — %s\n", r.TimeMSK, html.EscapeString(r.Text)))
			btnDel := tgbotapi.NewInlineKeyboardButtonData(fmt.Sprintf("❌ Удалить [%s]", r.TimeMSK), fmt.Sprintf("grp_delrem_%d_%s", targetGroupID, r.ID))
			rows = append(rows, []tgbotapi.InlineKeyboardButton{btnDel})
		}
	}

	if isPersonal {
		rows = append(rows, []tgbotapi.InlineKeyboardButton{
			tgbotapi.NewInlineKeyboardButtonData("➕ Добавить напоминание", "usr_add_rem"),
			tgbotapi.NewInlineKeyboardButtonData("📋 Задачи", fmt.Sprintf("grp_todo_%d", targetGroupID)),
		})
		if b.learnPrefs != nil {
			dynLabel := "⚡ Динамический коуч: 🔕 Выкл"
			if b.learnPrefs.Get(targetGroupID).IsDynamicEnabled() {
				dynLabel = "⚡ Динамический коуч: 🔔 Вкл"
			}
			rows = append(rows, []tgbotapi.InlineKeyboardButton{
				tgbotapi.NewInlineKeyboardButtonData(dynLabel, "usr_dyn_toggle"),
			})
		}
	}

	msg := tgbotapi.NewMessage(chatID, sb.String())
	msg.ParseMode = "HTML"
	if len(rows) > 0 {
		msg.ReplyMarkup = tgbotapi.NewInlineKeyboardMarkup(rows...)
	}
	_, _ = b.api.Send(msg)
}

// startReminderWorker checks and dispatches due reminders for groups every 30 seconds.
func (b *Bot) startReminderWorker(ctx context.Context) {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()

	mskLoc := time.FixedZone("MSK", 3*3600)

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			nowMSK := time.Now().In(mskLoc)
			due := b.groups.GetDueReminders(nowMSK)
			for _, d := range due {
				msgText := fmt.Sprintf(
					"⏰ <b>Напоминание:</b>\n\n📌 %s",
					html.EscapeString(d.Text),
				)
				b.sendText(d.ChatID, msgText)
			}
		}
	}
}

// handleGroupAndUserCallbacks processes inline button clicks for user and group administration.
func (b *Bot) handleGroupAndUserCallbacks(cb *tgbotapi.CallbackQuery) bool {
	data := cb.Data
	adminID := b.cfg.TelegramAdminID
	callerID := cb.From.ID

	// Only admin can configure roles and groups
	if callerID != adminID && !b.auth.IsAdmin(callerID) {
		return false
	}

	// 1. Role Assignment: adm_role_{userID}_{role}
	if strings.HasPrefix(data, "adm_role_") {
		parts := strings.Split(data, "_")
		if len(parts) >= 4 {
			targetID, _ := strconv.ParseInt(parts[2], 10, 64)
			roleStr := parts[3]

			if roleStr == "block" {
				_ = b.auth.RemoveUser(targetID)
				b.sendText(cb.Message.Chat.ID, fmt.Sprintf("🚫 Доступ для пользователя <code>%d</code> отклонён/отозван.", targetID))
				b.sendText(targetID, "❌ Ваш доступ к SuperBot отклонён администратором.")
			} else {
				role := auth.Role(roleStr)
				_ = b.auth.AddUser(targetID, "", role)
				roleBadge := "👤 Обычный (AI-диалог)"
				welcomeMsg := "🎉 <b>Доступ предоставлен!</b>\nАдминистратор одобрил ваш доступ к SuperBot. Теперь вы можете общаться с ИИ и пользоваться возможностями сервера."
				if role == auth.RoleJobseeker {
					roleBadge = "💼 Соискатель (Job Radar)"
					welcomeMsg = "🎉 <b>Доступ предоставлен!</b>\nВам открыт доступ к модулю Job Radar."
				} else if role == auth.RoleLearner {
					roleBadge = "🎓 Ученик (Learning Hub)"
					welcomeMsg = "🎓 <b>Доступ предоставлен!</b>\nВам открыт учебный режим DS Learning Hub с помощником Hydrogen."
				} else if role == auth.RoleAdmin {
					roleBadge = "👑 Администратор"
					welcomeMsg = "👑 <b>Вам предоставлен полный административный доступ к серверу.</b>"
				}

				b.sendText(cb.Message.Chat.ID, fmt.Sprintf("✅ Пользователю <code>%d</code> успешно назначена роль: <b>%s</b>", targetID, roleBadge))
				b.sendText(targetID, welcomeMsg)
			}
			return true
		}
	}

	// 2. Group Mode: grp_setmode_{chatID}_{mode}
	if strings.HasPrefix(data, "grp_setmode_") {
		parts := strings.Split(data, "_")
		if len(parts) >= 4 {
			grpID, _ := strconv.ParseInt(parts[2], 10, 64)
			mode := auth.GroupAccessMode(parts[3])
			_ = b.groups.SetGroupMode(grpID, "", mode)

			modeBadge := "👑 Только админ"
			if mode == auth.GroupModeAuthorized {
				modeBadge = "👥 Авторизованные"
			} else if mode == auth.GroupModeAll {
				modeBadge = "🌐 Все участники"
			}
			b.sendText(cb.Message.Chat.ID, fmt.Sprintf("✅ Режим доступа для группы <code>%d</code> изменён на: <b>%s</b>", grpID, modeBadge))
			return true
		}
	}

	// 3. Group Allow User: grp_allow_{chatID}_{userID}
	if strings.HasPrefix(data, "grp_allow_") {
		parts := strings.Split(data, "_")
		if len(parts) >= 4 {
			grpID, _ := strconv.ParseInt(parts[2], 10, 64)
			targetID, _ := strconv.ParseInt(parts[3], 10, 64)
			_ = b.groups.AddAllowedUser(grpID, targetID)
			b.sendText(cb.Message.Chat.ID, fmt.Sprintf("✅ Пользователю <code>%d</code> разрешён доступ к боту в группе <code>%d</code>.", targetID, grpID))
			return true
		}
	}

	// 4. Group Deny: grp_deny_{chatID}_{userID}
	if strings.HasPrefix(data, "grp_deny_") {
		parts := strings.Split(data, "_")
		if len(parts) >= 4 {
			grpID, _ := strconv.ParseInt(parts[2], 10, 64)
			targetID, _ := strconv.ParseInt(parts[3], 10, 64)
			_ = b.groups.RemoveAllowedUser(grpID, targetID)
			b.sendText(cb.Message.Chat.ID, fmt.Sprintf("🚫 Пользователь <code>%d</code> отклонён в группе <code>%d</code>.", targetID, grpID))
			return true
		}
	}

	// 5. Group Reminders list: grp_rems_{chatID}
	if strings.HasPrefix(data, "grp_rems_") {
		grpIDStr := strings.TrimPrefix(data, "grp_rems_")
		grpID, _ := strconv.ParseInt(grpIDStr, 10, 64)
		b.showGroupRemindersList(cb.Message.Chat.ID, grpID)
		return true
	}

	// 6. Group Delete Reminder: grp_delrem_{chatID}_{remID}
	if strings.HasPrefix(data, "grp_delrem_") {
		parts := strings.SplitN(strings.TrimPrefix(data, "grp_delrem_"), "_", 2)
		if len(parts) == 2 {
			grpID, _ := strconv.ParseInt(parts[0], 10, 64)
			remID := parts[1]
			_ = b.groups.DeleteReminder(grpID, remID)
			b.sendText(cb.Message.Chat.ID, "✅ Напоминание удалено.")
			b.showGroupRemindersList(cb.Message.Chat.ID, grpID)
			return true
		}
	}

	// 7. Setup user shortcut: btn_setup_user_{userID}
	if strings.HasPrefix(data, "btn_setup_user_") {
		userIDStr := strings.TrimPrefix(data, "btn_setup_user_")
		targetID, _ := strconv.ParseInt(userIDStr, 10, 64)
		b.showUserSetupCard(cb.Message.Chat.ID, targetID)
		return true
	}

	// 8. Setup group shortcut: btn_setup_grp_{chatID}
	if strings.HasPrefix(data, "btn_setup_grp_") {
		grpIDStr := strings.TrimPrefix(data, "btn_setup_grp_")
		grpID, _ := strconv.ParseInt(grpIDStr, 10, 64)
		b.showGroupSetupCard(cb.Message.Chat.ID, grpID)
		return true
	}

	// 9. Show Group Checklist: grp_todo_{chatID}
	if strings.HasPrefix(data, "grp_todo_") {
		grpIDStr := strings.TrimPrefix(data, "grp_todo_")
		grpID, _ := strconv.ParseInt(grpIDStr, 10, 64)
		b.showGroupChecklist(cb.Message.Chat.ID, 0, grpID)
		return true
	}

	// 10. Toggle Task: grp_task_toggle_{chatID}_{taskID}
	if strings.HasPrefix(data, "grp_task_toggle_") {
		parts := strings.SplitN(strings.TrimPrefix(data, "grp_task_toggle_"), "_", 2)
		if len(parts) == 2 {
			grpID, _ := strconv.ParseInt(parts[0], 10, 64)
			taskID := parts[1]
			_, _ = b.groups.ToggleTask(grpID, taskID)
			b.showGroupChecklist(cb.Message.Chat.ID, cb.Message.MessageID, grpID)
			return true
		}
	}

	// 11. Delete Task: grp_task_del_{chatID}_{taskID}
	if strings.HasPrefix(data, "grp_task_del_") {
		parts := strings.SplitN(strings.TrimPrefix(data, "grp_task_del_"), "_", 2)
		if len(parts) == 2 {
			grpID, _ := strconv.ParseInt(parts[0], 10, 64)
			taskID := parts[1]
			_ = b.groups.DeleteTask(grpID, taskID)
			b.showGroupChecklist(cb.Message.Chat.ID, cb.Message.MessageID, grpID)
			return true
		}
	}

	// 12. Pin Message: grp_pin_{chatID}_{msgID}
	if strings.HasPrefix(data, "grp_pin_") {
		parts := strings.Split(data, "_")
		if len(parts) >= 4 {
			grpID, _ := strconv.ParseInt(parts[2], 10, 64)
			msgID, _ := strconv.Atoi(parts[3])
			b.pinMessage(grpID, msgID)
			return true
		}
	}

	// 13. Group Check-in: grp_checkin_{chatID}
	if strings.HasPrefix(data, "grp_checkin_") {
		grpIDStr := strings.TrimPrefix(data, "grp_checkin_")
		grpID, _ := strconv.ParseInt(grpIDStr, 10, 64)
		b.showGroupCheckinPrompt(grpID)
		return true
	}

	// 14. Hint for adding task: grp_addtask_hint_{chatID}
	if strings.HasPrefix(data, "grp_addtask_hint_") {
		b.sendText(cb.Message.Chat.ID, "📝 <b>Как добавить задачу в чек-лист группы:</b>\nОтправьте команду:\n<code>/addtask &lt;текст задачи&gt;</code>\n\nПример:\n<code>/addtask Подготовить драфт презентации к пятнице</code>")
		return true
	}

	return false
}

// showGroupChecklist displays an interactive checklist for a group or personal chat with toggle/delete buttons.
func (b *Bot) showGroupChecklist(chatID int64, editMsgID int, targetGroupID int64) {
	isPersonal := targetGroupID > 0
	defaultTitle := ""
	if isPersonal {
		defaultTitle = "Личный чат"
	}
	g := b.groups.GetOrCreateGroup(targetGroupID, defaultTitle)
	tasks := b.groups.GetTasks(targetGroupID)

	total := len(tasks)
	doneCount := 0
	for _, t := range tasks {
		if t.Done {
			doneCount++
		}
	}

	var sb strings.Builder
	if isPersonal {
		sb.WriteString("📋 <b>Личный чек-лист задач</b>\n")
	} else {
		sb.WriteString(fmt.Sprintf("📋 <b>Чек-лист задач группы «%s»</b>\n", html.EscapeString(g.Title)))
	}
	sb.WriteString(fmt.Sprintf("📊 Прогресс: <b>%d из %d</b> выполнено\n\n", doneCount, total))

	var rows [][]tgbotapi.InlineKeyboardButton

	if total == 0 {
		if isPersonal {
			sb.WriteString("<i>У вас пока нет задач. Нажмите «➕ Добавить задачу» или напишите:</i>\n<code>/addtask &lt;текст задачи&gt;</code>\n")
		} else {
			sb.WriteString("<i>В группе пока нет задач. Добавьте первую задачу командой:</i>\n<code>/addtask &lt;текст задачи&gt;</code>\n")
		}
	} else {
		for i, t := range tasks {
			statusIcon := "⬜"
			if t.Done {
				statusIcon = "✅"
			}
			authorInfo := ""
			if !isPersonal && t.AddedBy != "" {
				authorInfo = fmt.Sprintf(" <i>(от %s)</i>", html.EscapeString(t.AddedBy))
			}
			sb.WriteString(fmt.Sprintf("%s <b>%d.</b> %s%s\n", statusIcon, i+1, html.EscapeString(t.Text), authorInfo))

			btnToggle := tgbotapi.NewInlineKeyboardButtonData(fmt.Sprintf("%s #%d", statusIcon, i+1), fmt.Sprintf("grp_task_toggle_%d_%s", targetGroupID, t.ID))
			btnDel := tgbotapi.NewInlineKeyboardButtonData("❌", fmt.Sprintf("grp_task_del_%d_%s", targetGroupID, t.ID))
			rows = append(rows, []tgbotapi.InlineKeyboardButton{btnToggle, btnDel})
		}
	}

	addCb := fmt.Sprintf("grp_addtask_hint_%d", targetGroupID)
	if isPersonal {
		addCb = "usr_add_task"
	}
	btnHint := tgbotapi.NewInlineKeyboardButtonData("➕ Добавить задачу", addCb)
	btnRems := tgbotapi.NewInlineKeyboardButtonData("⏰ Напоминания", fmt.Sprintf("grp_rems_%d", targetGroupID))
	rows = append(rows, []tgbotapi.InlineKeyboardButton{btnHint, btnRems})

	if !isPersonal {
		btnCheckin := tgbotapi.NewInlineKeyboardButtonData("🎯 Синхронизация / Чек-ин", fmt.Sprintf("grp_checkin_%d", targetGroupID))
		rows = append(rows, []tgbotapi.InlineKeyboardButton{btnCheckin})
	}

	markup := tgbotapi.NewInlineKeyboardMarkup(rows...)

	if editMsgID > 0 {
		edit := tgbotapi.NewEditMessageText(chatID, editMsgID, sb.String())
		edit.ParseMode = "HTML"
		edit.ReplyMarkup = &markup
		_, _ = b.api.Send(edit)
	} else {
		msg := tgbotapi.NewMessage(chatID, sb.String())
		msg.ParseMode = "HTML"
		msg.ReplyMarkup = markup
		_, _ = b.api.Send(msg)
	}
}

// handlePersonalTodoAndReminderCallback handles checklist & reminder callbacks safely for ordinary RoleUser in their own DM.
func (b *Bot) handlePersonalTodoAndReminderCallback(cb *tgbotapi.CallbackQuery) bool {
	data := cb.Data
	chatID := cb.Message.Chat.ID
	userID := cb.From.ID
	if chatID <= 0 || chatID != userID {
		return false
	}
	switch {
	case strings.HasPrefix(data, "grp_rems_"):
		grpID, _ := strconv.ParseInt(strings.TrimPrefix(data, "grp_rems_"), 10, 64)
		if grpID == userID {
			b.showGroupRemindersList(chatID, grpID)
			return true
		}
	case strings.HasPrefix(data, "grp_delrem_"):
		parts := strings.SplitN(strings.TrimPrefix(data, "grp_delrem_"), "_", 2)
		if len(parts) == 2 {
			grpID, _ := strconv.ParseInt(parts[0], 10, 64)
			if grpID == userID {
				_ = b.groups.DeleteReminder(grpID, parts[1])
				b.sendText(chatID, "✅ Напоминание удалено.")
				b.showGroupRemindersList(chatID, grpID)
				return true
			}
		}
	case strings.HasPrefix(data, "grp_todo_"):
		grpID, _ := strconv.ParseInt(strings.TrimPrefix(data, "grp_todo_"), 10, 64)
		if grpID == userID {
			b.showGroupChecklist(chatID, 0, grpID)
			return true
		}
	case strings.HasPrefix(data, "grp_task_toggle_"):
		parts := strings.SplitN(strings.TrimPrefix(data, "grp_task_toggle_"), "_", 2)
		if len(parts) == 2 {
			grpID, _ := strconv.ParseInt(parts[0], 10, 64)
			if grpID == userID {
				_, _ = b.groups.ToggleTask(grpID, parts[1])
				b.showGroupChecklist(chatID, cb.Message.MessageID, grpID)
				return true
			}
		}
	case strings.HasPrefix(data, "grp_task_del_"):
		parts := strings.SplitN(strings.TrimPrefix(data, "grp_task_del_"), "_", 2)
		if len(parts) == 2 {
			grpID, _ := strconv.ParseInt(parts[0], 10, 64)
			if grpID == userID {
				_ = b.groups.DeleteTask(grpID, parts[1])
				b.showGroupChecklist(chatID, cb.Message.MessageID, grpID)
				return true
			}
		}
	case strings.HasPrefix(data, "grp_addtask_hint_"):
		grpID, _ := strconv.ParseInt(strings.TrimPrefix(data, "grp_addtask_hint_"), 10, 64)
		if grpID == userID {
			b.promptUserInput(chatID, userID, "addtask", "📝 Напишите текст новой задачи одним сообщением:")
			return true
		}
	}
	return false
}

// pinMessage pins a Telegram message in a group.
func (b *Bot) pinMessage(chatID int64, msgID int) {
	pinCfg := tgbotapi.PinChatMessageConfig{
		ChatID:              chatID,
		MessageID:           msgID,
		DisableNotification: true,
	}
	_, err := b.api.Request(pinCfg)
	if err != nil {
		b.sendText(chatID, "⚠️ <b>Не удалось закрепить сообщение.</b>\nУбедитесь, что боту выдано право «Закрепление сообщений» в настройках администраторов этой группы.")
	} else {
		b.sendText(chatID, "📌 <b>Сообщение успешно закреплено в группе!</b>")
	}
}

// showGroupCheckinPrompt sends a proactive group status sync question.
func (b *Bot) showGroupCheckinPrompt(chatID int64) {
	text := "🎯 <b>Синхронизация группы / Чек-ин:</b>\n\n" +
		"• Что удалось сделать по задачам?\n" +
		"• Какой главный фокус и дедлайны на сегодня?\n" +
		"• Есть ли сложности или блокеры?\n\n" +
		"💬 <i>Ответьте мне реплаем на это сообщение — я структурирую ответы и обновлю чек-лист группы!</i>"

	btnTodo := tgbotapi.NewInlineKeyboardButtonData("📋 Открыть чек-лист", fmt.Sprintf("grp_todo_%d", chatID))
	btnRemind := tgbotapi.NewInlineKeyboardButtonData("⏰ Напоминания", fmt.Sprintf("grp_rems_%d", chatID))

	msg := tgbotapi.NewMessage(chatID, text)
	msg.ParseMode = "HTML"
	msg.ReplyMarkup = tgbotapi.NewInlineKeyboardMarkup([]tgbotapi.InlineKeyboardButton{btnTodo, btnRemind})
	_, _ = b.api.Send(msg)
}

// getGroupReplyMarkup returns the standard action keyboard attached below AI answers in groups.
func (b *Bot) getGroupReplyMarkup(chatID int64, msgID int) tgbotapi.InlineKeyboardMarkup {
	btnTodo := tgbotapi.NewInlineKeyboardButtonData("📋 Чек-лист", fmt.Sprintf("grp_todo_%d", chatID))
	btnRems := tgbotapi.NewInlineKeyboardButtonData("⏰ Напоминания", fmt.Sprintf("grp_rems_%d", chatID))
	btnPin := tgbotapi.NewInlineKeyboardButtonData("📌 Закрепить", fmt.Sprintf("grp_pin_%d_%d", chatID, msgID))
	btnCheckin := tgbotapi.NewInlineKeyboardButtonData("🎯 Чек-ин", fmt.Sprintf("grp_checkin_%d", chatID))

	return tgbotapi.NewInlineKeyboardMarkup(
		[]tgbotapi.InlineKeyboardButton{btnTodo, btnRems},
		[]tgbotapi.InlineKeyboardButton{btnPin, btnCheckin},
	)
}
