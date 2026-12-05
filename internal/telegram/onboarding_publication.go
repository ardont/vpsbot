package telegram

import (
	"context"
	"encoding/json"
	"html"
	"time"

	tg "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"vpsbot/internal/learninghub"
)

type onboardingPublication struct {
	Status   string          `json:"status"`
	Digest   string          `json:"digest"`
	Document json.RawMessage `json:"document"`
}

func (b *Bot) loadOnboardingPublication(login string) (*onboardingPublication, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	raw, err := b.hubCli.GetContext(ctx, login)
	if err != nil {
		return nil, err
	}
	var view struct {
		Review *onboardingPublication `json:"onboarding_publication"`
	}
	err = json.Unmarshal(raw, &view)
	return view.Review, err
}

func (b *Bot) previewOnboardingPublication(chatID, userID int64, login string) {
	review, err := b.loadOnboardingPublication(login)
	if err != nil {
		b.sendText(chatID, "Не удалось загрузить резюме. Попробуйте позже.")
		return
	}
	if review == nil {
		b.sendText(chatID, "Сначала сохраните анкету через «Профиль» или наставника.")
		return
	}
	switch review.Status {
	case "applied":
		b.sendText(chatID, "Эта версия резюме уже опубликована в учебном GitHub.")
		return
	case "pending", "failed":
		b.sendText(chatID, "Эта версия уже в очереди GitHub. Синхронизация повторяется автоматически.")
		return
	}
	formatted, err := json.MarshalIndent(review.Document, "", "  ")
	if err != nil {
		return
	}
	nonce := b.registerPendingAction(userID, login, learninghub.PendingAction{
		Command: "onboarding_publish", Summary: "Резюме поставлено в очередь публикации в GitHub",
		Payload: map[string]any{"digest": review.Digest, "confirmed": true},
	})
	markup := learningMenu([][]tg.InlineKeyboardButton{
		{learnButton("Опубликовать эту версию", "learn_p_ok:"+nonce), learnButton("Отмена", "learn_p_no:"+nonce)},
	})
	// Send all preview content before the approval controls, in valid HTML-sized chunks.
	heading := "📤 <b>Проверьте точную версию резюме</b>\nПри подтверждении данные будут записаны в учебный GitHub и доступны подключённым облачным агентам."
	b.sendText(chatID, heading)
	runes := []rune(string(formatted))
	for len(runes) > 0 {
		count := min(600, len(runes))
		b.sendText(chatID, "<pre>"+html.EscapeString(string(runes[:count]))+"</pre>")
		runes = runes[count:]
	}
	b.editOrSendHTML(chatID, 0, "Опубликовать показанное резюме?", markup)
}

func (b *Bot) sendMorningFollowup(chatID int64, login string) {
	b.showLearnerToday(chatID, login, 0)
	review, err := b.loadOnboardingPublication(login)
	if err != nil {
		return
	}
	if review == nil {
		b.editOrSendHTML(chatID, 0, "📋 Анкета ещё не сохранена. Если ответы уже в диалоге, попросите наставника повторить сохранение.", learningMenu([][]tg.InlineKeyboardButton{{learnButton("Открыть профиль", "learn_profile")}}))
	} else if review.Status == "unapproved" {
		b.editOrSendHTML(chatID, 0, "📋 Анкета сохранена. Чтобы команда и облачные агенты могли учесть её при подготовке плана, проверьте резюме перед публикацией.", learningMenu([][]tg.InlineKeyboardButton{{learnButton("Посмотреть резюме", "learn_publish_profile")}}))
	}
}
