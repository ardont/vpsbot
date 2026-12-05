package telegram

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"html"
	"net/url"
	"strconv"
	"strings"
	"time"

	tg "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"vpsbot/internal/learninghub"
)

type learningTopic struct {
	ID          string `json:"topic_id"`
	Title       string `json:"title"`
	URL         string `json:"url"`
	PracticeURL string `json:"practice_url"`
	Deadline    string `json:"deadline"`
	Criteria    string `json:"criteria"`
	Minutes     int    `json:"minutes"`
}

func shortRef(value string) string {
	sum := sha256.Sum256([]byte(value))
	return fmt.Sprintf("%x", sum[:6])
}

func learnButton(text, data string) tg.InlineKeyboardButton {
	return tg.NewInlineKeyboardButtonData(text, data)
}
func learningMenu(rows [][]tg.InlineKeyboardButton) tg.InlineKeyboardMarkup {
	return tg.NewInlineKeyboardMarkup(rows...)
}
func esc(s string) string { return html.EscapeString(truncateRunes(s, 240)) }

func learnURL(label, target string) []tg.InlineKeyboardButton {
	u, err := url.Parse(target)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil {
		return nil
	}
	return []tg.InlineKeyboardButton{tg.NewInlineKeyboardButtonURL(label, u.String())}
}

func (b *Bot) showLearnerMore(chatID, userID int64, msgID int) {
	rows := [][]tg.InlineKeyboardButton{
		{learnButton("🤝 Планы и помощники", "learn_plans")},
		{learnButton("🎯 Карьера", "learn_career"), learnButton("👥 Команда", "learn_team")},
		{learnButton("🌐 Дашборд", "learn_dashboard"), learnButton("❓ Помощь", "learn_help")},
		{learnButton("⬅️ Сегодня", "learn_today")},
	}
	if b.auth.IsAdmin(userID) {
		rows = append(rows, []tg.InlineKeyboardButton{learnButton("⚙️ Учебный кабинет", "learn_cabinet")})
	}
	b.editOrSendHTML(chatID, msgID, "☰ <b>Ещё</b>", learningMenu(rows))
}

type learningProposal struct {
	ID        string                     `json:"id"`
	Title     string                     `json:"title"`
	Owner     string                     `json:"owner"`
	Reason    string                     `json:"reason"`
	Affected  []string                   `json:"affected"`
	Approvals map[string]json.RawMessage `json:"approvals"`
	Digest    string                     `json:"digest"`
	Items     []struct {
		Title string  `json:"title"`
		Hours float64 `json:"hours"`
		Date  string  `json:"date"`
		Block *struct {
			TheoryURL   string `json:"theory_url"`
			PracticeURL string `json:"practice_url"`
			Criteria    string `json:"criteria"`
		} `json:"block"`
	} `json:"items"`
}

func (b *Bot) showLearnerPlans(chatID int64, login string, msgID int, proposalID string) {
	view, err := b.fetchContextView(login)
	if err != nil {
		b.sendText(chatID, "Не удалось загрузить планы. Попробуйте ещё раз.")
		return
	}
	var body strings.Builder
	var rows [][]tg.InlineKeyboardButton
	if proposalID == "" {
		body.WriteString("🤝 <b>Планы и помощники</b>\n\n<b>Планы и согласования</b>\n")
		if len(view.Proposals) == 0 {
			body.WriteString("Новых предложений пока нет.\n")
		}
		for i, proposal := range view.Proposals {
			rows = append(rows, []tg.InlineKeyboardButton{
				learnButton(fmt.Sprintf("%d. %s", i+1, truncateRunes(proposal.Title, 48)), "learn_plan:"+proposal.ID),
			})
		}
		if len(view.Proposals) > 0 {
			body.WriteString("Откройте предложение, чтобы прочитать темы, сроки и нагрузку. Общий план вступает в силу, когда его подтвердят все участники.\n")
		}
		if len(view.Plans) > 0 {
			body.WriteString("\n<b>Действующие планы</b>\n")
			for i, plan := range view.Plans {
				if i == 8 {
					body.WriteString("Остальные планы доступны в дашборде.\n")
					break
				}
				body.WriteString("• " + esc(plan.Title) + "\n")
			}
		}
		if view.Onboarding == nil || view.Onboarding.WeeklyHours == nil {
			body.WriteString("\nСколько часов в обычную неделю вы можете выделить на обучение?")
		} else {
			fmt.Fprintf(&body, "\nДоступно по профилю: %g ч в неделю.", *view.Onboarding.WeeklyHours)
		}
		rows = append(rows, []tg.InlineKeyboardButton{learnButton("🕒 Часы в неделю", "learn_profile_hours"), learnButton("💬 Наставник", "learn_ai")})
		if b.auth.IsAdmin(chatID) {
			rows = append(rows, learnURL("🗺 Карта из 74 компетенций · на утверждение",
				"https://github.com/ardont/tehpodderjka/blob/6194f27/curriculum/preparation/competencies.proposed.json"))
		}
	} else {
		found := false
		for _, proposal := range view.Proposals {
			if proposal.ID != proposalID {
				continue
			}
			found = true
			fmt.Fprintf(&body, "<b>%s</b>\n", esc(proposal.Title))
			scope := "Личный план"
			if proposal.Owner == "" {
				scope = "Общий план"
			}
			fmt.Fprintf(&body, "%s · подтверждений %d из %d\n\n%s\n", scope, len(proposal.Approvals), len(proposal.Affected), esc(proposal.Reason))
			var total float64
			structured := false
			for _, item := range proposal.Items {
				total += item.Hours
				structured = structured || item.Block != nil
			}
			fmt.Fprintf(&body, "\n<b>Объём блоков в предложении: %g ч</b>\n", total)
			for i, item := range proposal.Items {
				line := fmt.Sprintf("\n<b>%d. %s</b> · %g ч", i+1, esc(item.Title), item.Hours)
				if item.Date != "" {
					line += " · до " + esc(item.Date)
				}
				if item.Block != nil {
					line += "\n" + esc(item.Block.Criteria)
				}
				if body.Len()+len(line) > 3500 {
					body.WriteString("\nПолный список блоков доступен в дашборде.\n")
					break
				}
				body.WriteString(line + "\n")
				if item.Block != nil {
					links := append(learnURL(fmt.Sprintf("%d. Теория", i+1), item.Block.TheoryURL), learnURL(fmt.Sprintf("%d. Практика", i+1), item.Block.PracticeURL)...)
					if len(links) > 0 {
						rows = append(rows, links)
					}
				}
			}
			if _, voted := proposal.Approvals[login]; voted {
				body.WriteString("\nВаше решение уже учтено.")
			} else if structured {
				body.WriteString("\nПодтвердите блоки в дашборде после проверки материалов и критериев. Hub выдаёт их по одному с учётом предпосылок и доступного времени.")
			} else {
				ref := proposal.ID + ":" + shortRef(proposal.Digest)
				rows = append(rows, []tg.InlineKeyboardButton{
					learnButton("✅ Подтвердить", "learn_appr_ok:"+ref),
					learnButton("Отклонить", "learn_appr_no:"+ref),
				})
			}
			break
		}
		if !found {
			body.WriteString("Это предложение больше не ждёт согласования.")
		}
		rows = append(rows, []tg.InlineKeyboardButton{learnButton("⬅️ К планам", "learn_plans")})
	}
	rows = append(rows, []tg.InlineKeyboardButton{learnButton("🌐 Дашборд", "learn_dashboard"), learnButton("📅 Сегодня", "learn_today")})
	b.editOrSendHTML(chatID, msgID, body.String(), learningMenu(rows))
}

func (b *Bot) showLearnerProfile(chatID int64, login string, msgID int) {
	v, err := b.fetchContextView(login)
	if err != nil {
		b.sendText(chatID, "Не удалось открыть профиль. Попробуйте ещё раз.")
		return
	}
	text := "👤 <b>Профиль</b>\n\n"
	if v.Onboarding != nil {
		text += "🎯 " + esc(v.Onboarding.Goals) + "\n"
		if hours := v.Onboarding.WeeklyHours; hours != nil {
			text += fmt.Sprintf("🕒 %g ч в неделю\n", *hours)
		}
		if len(v.Onboarding.Interests) > 0 {
			text += "Интересы: " + esc(strings.Join(v.Onboarding.Interests, ", ")) + "\n"
		}
		if v.Onboarding.ScheduleNotes != "" {
			text += "🗓 " + esc(v.Onboarding.ScheduleNotes) + "\n"
		}
	} else if len(v.Goals) > 0 {
		text += "🎯 " + esc(strings.Join(v.Goals, ", ")) + "\n"
	} else {
		text += "Начните с учебной цели и доступного времени.\n"
	}
	b.editOrSendHTML(chatID, msgID, text, learningMenu([][]tg.InlineKeyboardButton{
		{learnButton("🎯 Изменить цель", "learn_profile_goal"), learnButton("🕒 Часы в неделю", "learn_profile_hours")},
		{learnButton("🗓 Доступное время", "learn_schedule"), learnButton("🔔 Уведомления", "learn_settings")},
		{learnButton("🚀 Настройка в диалоге", "learn_onboarding"), learnButton("🌐 Веб-профиль", "learn_dashboard")},
		{learnButton("📊 Мой прогресс", "learn_progress"), learnButton("⬅️ Сегодня", "learn_today")},
		{learnButton("📤 Резюме для команды и ChatGPT", "learn_publish_profile")},
	}))
}

func (b *Bot) editLearningProfile(chatID int64, login, kind, text string) {
	v, err := b.fetchContextView(login)
	if err != nil {
		b.sendText(chatID, "Профиль не загрузился. Повторите из раздела «Профиль».")
		return
	}
	payload := map[string]any{"goals": strings.Join(v.Goals, "; ")}
	if v.Onboarding != nil {
		payload["goals"] = v.Onboarding.Goals
	}
	if kind == "profile_goal" {
		payload["goals"] = text
	} else {
		hours, err := strconv.ParseFloat(strings.ReplaceAll(text, ",", "."), 64)
		if err != nil || !(hours >= 0 && hours <= 168) {
			b.sendText(chatID, "Укажите число от 0 до 168. Начните заново из раздела «Профиль».")
			return
		}
		payload["weekly_hours"] = hours
	}
	if payload["goals"] == "" {
		b.sendText(chatID, "Сначала добавьте учебную цель в профиле.")
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	if _, err := b.hubCli.CommandParticipant(ctx, login, "onboarding", learninghub.NewIdempotencyKey("profile"), payload); err != nil {
		b.sendText(chatID, "Не удалось сохранить профиль. Проверьте ответ и попробуйте ещё раз.")
		return
	}
	b.showLearnerProfile(chatID, login, 0)
}

func (b *Bot) openNextLearningStep(chatID, userID int64, login string, msgID int) {
	v, err := b.fetchContextView(login)
	if err == nil && len(v.HandbookAssignments) > 0 {
		b.showLearningTopic(chatID, userID, login, msgID, shortRef(v.HandbookAssignments[0].ID))
		return
	}
	if err == nil && len(v.Assignments) > 0 {
		b.showLearnerTasksMenu(chatID, login, msgID)
		return
	}
	b.handleLearnerContinue(chatID, userID, login)
}

func (b *Bot) currentLearningTopic(login, ref string) (learningTopic, bool) {
	v, err := b.fetchContextView(login)
	if err == nil {
		for _, topic := range v.HandbookAssignments {
			if topic.ID != "" && shortRef(topic.ID) == ref {
				return topic, true
			}
		}
	}
	return learningTopic{}, false
}

func (b *Bot) showLearningTopic(chatID, userID int64, login string, msgID int, ref string) {
	topic, ok := b.currentLearningTopic(login, ref)
	if !ok {
		b.sendText(chatID, "Эта карточка устарела. Откройте «Сегодня».")
		return
	}
	text := fmt.Sprintf("📖 <b>%s</b>\n\nНазначено в вашем кабинете · %d мин", esc(topic.Title), topic.Minutes)
	if topic.Deadline != "" {
		text += " · до " + esc(topic.Deadline)
	}
	if topic.Criteria != "" {
		text += "\nРезультат: " + esc(topic.Criteria)
	}
	rows := [][]tg.InlineKeyboardButton{}
	resources := append(learnURL("📖 Теория", topic.URL), learnURL("💻 Практика", topic.PracticeURL)...)
	if len(resources) > 0 {
		rows = append(rows, resources)
	}
	parts := []struct{ value, label string }{{"theory", "✅ Теория пройдена"}}
	if topic.PracticeURL != "" {
		parts = append(parts, struct{ value, label string }{"practice", "✅ Практика выполнена"}, struct{ value, label string }{"both", "✅ Теория и практика"})
	}
	for _, part := range parts {
		payload := topicProgressPayload(topic, part.value, topic.Title, "self_reported")
		nonce := b.registerPendingAction(userID, login, learninghub.PendingAction{Command: "progress", Summary: topic.Title, Payload: payload})
		rows = append(rows, []tg.InlineKeyboardButton{learnButton(part.label, "learn_p_ok:"+nonce)})
	}
	rows = append(rows, []tg.InlineKeyboardButton{learnButton("📎 Результат", "learn_proof:"+ref), learnButton("❓ Нужна помощь", "learn_topic_ai:"+ref)},
		[]tg.InlineKeyboardButton{learnButton("⏸ Позже", "learn_today"), learnButton("📝 Мои задания", "learn_tasks")})
	b.editOrSendHTML(chatID, msgID, text, learningMenu(rows))
}

func topicProgressPayload(topic learningTopic, part, statement, proof string) map[string]any {
	result := map[string]any{"topic_id": topic.ID, "title": topic.Title, "source": "handbook", "part": part,
		"status": "completed", "proof_type": proof, "statement": truncateRunes(statement, 600)}
	if topic.URL != "" {
		result["url"] = topic.URL
	}
	return result
}

func (b *Bot) promptTopicProof(chatID, userID int64, login, ref string) {
	topic, ok := b.currentLearningTopic(login, ref)
	if !ok {
		b.sendText(chatID, "Карточка устарела. Откройте «Сегодня».")
		return
	}
	b.promptLearnerInput(chatID, userID, "topic_proof", "📎 <b>"+esc(topic.Title)+"</b>\nПришлите текст, ссылку или скриншот результата практики. Если у главы только теория, отметка будет за теорию.")
	b.setLearnerInput(userID, &learnerPromptState{Kind: "topic_proof", Meta: map[string]string{"ref": ref}})
}

func (b *Bot) saveTopicProof(chatID, userID int64, login, ref, text, proof string) {
	topic, ok := b.currentLearningTopic(login, ref)
	if !ok {
		b.sendText(chatID, "Карточка устарела. Откройте «Сегодня».")
		return
	}
	part := "theory"
	if topic.PracticeURL != "" {
		part = "practice"
	}
	act := learninghub.PendingAction{Command: "progress", Summary: "Результат по теме «" + topic.Title + "»", Payload: topicProgressPayload(topic, part, text, proof)}
	nonce := b.registerPendingAction(userID, login, act)
	b.confirmServerAction(chatID, userID, login, nonce)
}

func (b *Bot) askAboutTopic(chatID, userID int64, login, ref string) {
	topic, ok := b.currentLearningTopic(login, ref)
	if !ok {
		b.sendText(chatID, "Карточка устарела. Откройте «Сегодня».")
		return
	}
	b.handleLearnerHydrogen(chatID, userID, login, "Помоги мне разобраться с назначенной темой "+topic.ID+" («"+topic.Title+"»). Предложи один первый шаг, не записывай отметку прохождения.", 0)
}

func (b *Bot) openLearningReport(chatID int64, login, ref string) {
	v, err := b.fetchContextView(login)
	if err == nil {
		for _, report := range v.Reports {
			if shortRef(report.ID) == ref {
				b.showSingleOriginalReport(chatID, login, report.ID)
				return
			}
		}
	}
	b.sendText(chatID, "Отчёт больше не доступен в этой карточке. Откройте список результатов заново.")
}

func (b *Bot) showLearnerRoadmap(chatID int64, login string, msgID, page int) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	v, contextErr := b.fetchContextView(login)
	raw, err := b.hubCli.RankTopics(ctx, login)
	var rank struct {
		Topics []struct{ Title, Track string } `json:"topics"`
	}
	if err != nil || json.Unmarshal(raw, &rank) != nil || contextErr != nil {
		b.sendText(chatID, "Не удалось загрузить Roadmap. Попробуйте ещё раз.")
		return
	}
	const limit = 5
	last := max(0, (len(rank.Topics)-1)/limit)
	page = max(0, min(page, last))
	text := "🗺 <b>Roadmap</b>\n"
	if len(v.Plans) == 0 {
		text += "\nСогласованных планов пока нет. Начните с профиля или обсудите направление с наставником.\n"
	} else {
		for _, p := range v.Plans[:min(3, len(v.Plans))] {
			text += "\n• " + esc(p.Title)
		}
		text += "\n"
	}
	if len(v.Priorities) > 0 {
		text += "\nВаши приоритеты: " + esc(strings.Join(v.Priorities, ", ")) + "\n"
	}
	text += fmt.Sprintf("\nПодтверждённых навыков: %d · Отметок по темам: %d\n", len(v.Skills), len(v.Progress))
	if len(rank.Topics) > 0 {
		text += fmt.Sprintf("\n<b>Темы с выполненными предпосылками · %d/%d</b>\n", page+1, last+1)
		for _, topic := range rank.Topics[page*limit : min((page+1)*limit, len(rank.Topics))] {
			text += "• " + esc(topic.Title) + "\n"
		}
	} else {
		text += "\nВ текущей карте пока нет доступных рекомендаций."
	}
	var pages []tg.InlineKeyboardButton
	if page > 0 {
		pages = append(pages, learnButton("‹ Предыдущие", fmt.Sprintf("learn_road:%d", page-1)))
	}
	if page < last {
		pages = append(pages, learnButton("Следующие ›", fmt.Sprintf("learn_road:%d", page+1)))
	}
	rows := [][]tg.InlineKeyboardButton{}
	if len(pages) > 0 {
		rows = append(rows, pages)
	}
	rows = append(rows, []tg.InlineKeyboardButton{learnButton("🗓 Планы и встречи", "learn_schedule"), learnButton("🔁 Повторение", "learn_rank")},
		[]tg.InlineKeyboardButton{learnButton("🌐 Полная карта", "learn_dashboard"), learnButton("⬅️ Сегодня", "learn_today")})
	b.editOrSendHTML(chatID, msgID, text, learningMenu(rows))
}
