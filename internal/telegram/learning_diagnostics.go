package telegram

import (
	"fmt"
	"log"
	"strings"
	"time"

	"vpsbot/internal/learninghub"
)

// Summarizes an observed turn; never includes prompt, stderr, questionnaire, or tokens.
func (b *Bot) handleLearningDiagnostics(userID int64, result *learninghub.AskResult, runErr error) (incident, onboarding string) {
	var lines []string
	var failed, saved, repaired bool
	if result != nil {
		for _, event := range result.ToolDiagnostics {
			success := event.Code == "saved" || event.Code == "normalized"
			if event.Tool == "hub_save_onboarding" {
				if success {
					saved = true
					repaired = repaired || failed || event.Code == "normalized"
				} else {
					failed = true
					saved = false
				}
			}
			if !success || event.Code == "normalized" {
				line := event.Tool + " · " + event.Code
				if event.HTTP != 0 {
					line += fmt.Sprintf(" · HTTP %d", event.HTTP)
				}
				if len(lines) < 8 {
					lines = append(lines, line)
				}
			}
		}
	}
	if runErr != nil {
		lines = append(lines, "Hydrogen · запрос завершился ошибкой раннера")
	}
	now := time.Now()
	b.learnStateMu.Lock()
	if b.learningAlerts == nil {
		b.learningAlerts = make(map[int64]time.Time)
	}
	if b.onboardingFailures == nil {
		b.onboardingFailures = make(map[int64]time.Time)
	}
	if saved {
		prior := b.onboardingFailures[userID]
		repaired = repaired || (!prior.IsZero() && now.Sub(prior) < 24*time.Hour)
		delete(b.onboardingFailures, userID)
	} else if failed {
		b.onboardingFailures[userID] = now
	}
	alert := len(lines) > 0 && now.Sub(b.learningAlerts[userID]) > 3*time.Minute
	if alert {
		b.learningAlerts[userID] = now
	}
	b.learnStateMu.Unlock()
	if len(lines) > 0 {
		id := learninghub.NewIdempotencyKey("incident")
		model := "unknown"
		if b.hydrogen != nil {
			model = b.hydrogen.Settings().ActiveModel
		}
		log.Printf("[Learning] incident=%s model=%s recovered=%t details=%s", id, model, saved, strings.Join(lines, " | "))
		if alert && b.cfg.TelegramAdminID != 0 && b.auth.IsAdmin(b.cfg.TelegramAdminID) {
			status := "Нужна проверка"
			if saved {
				status = "Анкета сохранена после восстановления"
			}
			b.sendText(b.cfg.TelegramAdminID, "⚠️ <b>Диагностика Learning Hub</b>\nКод: "+esc(id)+"\nМодель: "+esc(model)+"\n"+esc(status)+"\n"+esc(strings.Join(lines, "\n")))
		}
		if failed && !saved {
			incident = " Код ошибки: " + esc(id) + "."
		}
	}
	switch {
	case saved && repaired:
		onboarding = "✅ Ошибка исправлена, анкета сохранена. Можно продолжить обучение."
	case saved:
		onboarding = "✅ Анкета сохранена. Можно продолжить обучение."
	case failed:
		onboarding = "Не удалось сохранить анкету. Напишите наставнику «Повтори сохранение анкеты», чтобы использовать ответы из текущего диалога."
	}
	return
}
