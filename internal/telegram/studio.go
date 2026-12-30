package telegram

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

var (
	studioTimerTick = 3 * time.Second
	openAIBaseURL   = "https://api.openai.com/v1"
	geminiBaseURL   = "https://generativelanguage.googleapis.com/v1beta"
	groqChatURL     = "https://api.groq.com/openai/v1/chat/completions"
)

const (
	studioModelOpenAI = "openai"
	studioModelGemini = "gemini"
)

type studioAsset struct {
	ID             string    `json:"id"`
	RelPath        string    `json:"rel_path"`
	Prompt         string    `json:"prompt,omitempty"`
	Model          string    `json:"model,omitempty"`
	MsgID          int       `json:"msg_id,omitempty"`
	SelectedForPDF bool      `json:"selected_for_pdf"`
	CreatedAt      time.Time `json:"created_at"`
}

type studioTurn struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type studioSession struct {
	invalid        bool
	UserID         int64         `json:"user_id"`
	Active         bool          `json:"active"`
	Model          string        `json:"model"`
	LastPrompt     string        `json:"last_prompt,omitempty"`
	ProposedPrompt string        `json:"proposed_prompt,omitempty"`
	ProposedPDF    string        `json:"proposed_pdf,omitempty"`
	LastPDFRel     string        `json:"last_pdf_rel,omitempty"`
	NextSeq        int           `json:"next_seq"`
	Assets         []studioAsset `json:"assets,omitempty"`
	Discussion     []studioTurn  `json:"discussion,omitempty"`
}

func (b *Bot) studioRoot() string {
	if b.studioDir != "" {
		return b.studioDir
	}
	return "/opt/superbot/studio"
}

func (b *Bot) studioUserDir(userID int64) string {
	return filepath.Join(b.studioRoot(), fmt.Sprintf("%d", userID))
}

func (b *Bot) studioLock() {
	b.studioMu.Lock()
}

func (b *Bot) studioUnlock() {
	b.studioMu.Unlock()
}

func (b *Bot) loadStudioSession(userID int64) *studioSession {
	b.studioLock()
	defer b.studioUnlock()

	if b.studioSessions == nil {
		b.studioSessions = make(map[int64]*studioSession)
	}
	if s, ok := b.studioSessions[userID]; ok && s != nil {
		return s
	}

	s := &studioSession{
		UserID: userID,
		Model:  studioModelOpenAI,
	}
	statePath := filepath.Join(b.studioUserDir(userID), "state.json")
	if data, err := os.ReadFile(statePath); err == nil {
		if json.Unmarshal(data, s) != nil {
			s = &studioSession{invalid: true}
		}
	} else if !os.IsNotExist(err) {
		s.invalid = true
	}
	s.UserID = userID
	if s.Model != studioModelOpenAI && s.Model != studioModelGemini {
		s.Model = studioModelOpenAI
	}
	b.studioSessions[userID] = s
	return s
}

func (b *Bot) saveStudioSession(s *studioSession) {
	if s == nil || s.invalid {
		return
	}
	userDir := b.studioUserDir(s.UserID)
	_ = os.MkdirAll(filepath.Join(userDir, "assets"), 0o755)
	if len(s.Assets) > 12 {
		s.Assets = s.Assets[len(s.Assets)-12:]
	}
	if len(s.Discussion) > 12 {
		s.Discussion = s.Discussion[len(s.Discussion)-12:]
	}
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return
	}
	_ = saveToolState(filepath.Join(userDir, "state.json"), data)
}

func (b *Bot) getOpenAIKey() string {
	if k := strings.TrimSpace(os.Getenv("OPENAI_API_KEY")); k != "" {
		return k
	}
	if b.cfg != nil {
		return strings.TrimSpace(b.cfg.OpenAIAPIKey)
	}
	return ""
}

func (b *Bot) getGeminiKey() string {
	if k := strings.TrimSpace(os.Getenv("GEMINI_API_KEY")); k != "" {
		return k
	}
	if k := strings.TrimSpace(os.Getenv("GOOGLE_API_KEY")); k != "" {
		return k
	}
	return ""
}

func (b *Bot) getGroqKey() string {
	if k := strings.TrimSpace(os.Getenv("GROQ_API_KEY")); k != "" {
		return k
	}
	if b.cfg != nil {
		return strings.TrimSpace(b.cfg.GroqAPIKey)
	}
	return ""
}

func (b *Bot) studioCanUse(userID int64) bool {
	return !b.auth.Paused(userID) && b.auth.IsAuthorized(userID) && !b.auth.IsLearner(userID) && !b.auth.IsJobseeker(userID)
}

func (b *Bot) isStudioActive(userID int64) bool {
	if !b.auth.Allows(userID, "studio") {
		return false
	}
	s := b.loadStudioSession(userID)
	b.studioLock()
	defer b.studioUnlock()
	return s.Active
}

func (b *Bot) setStudioActive(userID int64, active bool) {
	s := b.loadStudioSession(userID)
	b.studioLock()
	s.Active = active
	b.saveStudioSession(s)
	b.studioUnlock()
}

func (b *Bot) studioModelLabel(model string) string {
	if model == ownerImageProvider {
		return "ChatGPT · Codex"
	}
	if model == studioModelGemini {
		return "Gemini (Nano Banana)"
	}
	return "OpenAI (" + imageModel() + ")"
}

func (b *Bot) askGPTImage(chat, id int64) {
	if !b.studioCanUse(id) || !b.toolAllowed(chat, id, "st_img") {
		b.sendText(chat, closedText)
		return
	}
	provider, _, err := b.pickStudioProvider(id, studioModelOpenAI)
	if err != nil {
		b.sendText(chat, err.Error())
		return
	}
	b.promptUserInput(chat, id, "st_gpt", "🎨 <b>"+html.EscapeString(b.studioModelLabel(provider))+"</b>\nПришлите описание. Изображение появится здесь и в галерее Студии.")
}

func (b *Bot) showStudioHome(chatID, userID int64, editMsgID int) {
	if !b.toolAllowed(chatID, userID, "st_home") {
		b.sendText(chatID, closedText)
		return
	}
	b.clearUserPending(userID)
	s := b.loadStudioSession(userID)
	if s.invalid {
		b.sendText(chatID, "Не удалось открыть галерею. Прежние файлы сохранены.")
		return
	}
	b.studioLock()
	s.Active = true
	if access := b.auth.ImageAccess(userID); access == "gemini" || access == "openai" {
		s.Model = access
	}
	if b.ownerImages(userID) && s.Model == studioModelGemini && b.getGeminiKey() == "" {
		s.Model = studioModelOpenAI
	}
	model := s.Model
	assetCount := len(s.Assets)
	selectedCount := 0
	for _, a := range s.Assets {
		if a.SelectedForPDF {
			selectedCount++
		}
	}
	b.saveStudioSession(s)
	b.studioUnlock()
	access := b.auth.ImageAccess(userID)
	provider, _, err := b.pickStudioProvider(userID, model)
	title := fmt.Sprintf("<b>Студия</b>   ·   Галерея %d / 12   ·   Выбрано %d", assetCount, selectedCount)
	rows := []buttons{}
	if err == nil {
		title += "\n" + html.EscapeString(b.studioModelLabel(provider))
		if provider == ownerImageProvider {
			rows = append(rows, row(btn("✦  Создать в ChatGPT", "st_gpt_image")))
		} else {
			rows = append(rows, row(btn("✦  Создать изображение", "st_ask_img")))
		}
	} else if access == "off" {
		title += "\nГенерация закрыта · /models"
	} else {
		title += "\nМодель пока не подключена · /models"
	}
	if b.auth.Allows(userID, "photos") {
		title += "\n\nПришлите фото для правок или альбом для PDF. В галерее можно выбрать отдельные страницы."
		if cloudEnabled() && b.auth.Allows(userID, "cloud") {
			title += "\n☁️ Текст и PDF обрабатываются на общей машине."
		}
	}
	rows = append(rows, row(btn(fmt.Sprintf("▧  Галерея   ·   %d", assetCount), "st_gallery")))
	rows = append(rows, b.albumButtons(userID)...)
	if b.getGroqKey() != "" {
		ideas := row(btn("✨ Идеи", "st_ask_discuss"))
		if b.auth.Allows(userID, "pdf") {
			ideas = append(ideas, btn("PDF по теме", "st_ask_pdf"))
		}
		rows = append(rows, ideas)
	}
	if access == "both" && b.getGeminiKey() != "" && (b.getOpenAIKey() != "" || b.ownerImages(userID)) {
		rows = append(rows, row(btn("Сменить модель", "st_toggle_model")))
	}
	rows = append(rows, row(btn("Очистить…", "st_clear"), btn("‹ В чат", "st_exit")))
	b.card(chatID, editMsgID, title, rows...)
}

// runWithLiveTimer displays a live ticking Telegram status message while work runs.
func (b *Bot) runWithLiveTimer(chatID int64, replyToMsgID int, initialLabel string, work func(updateLabel func(string))) {
	_ = b.sendTyping(chatID)
	start := time.Now()

	var mu sync.Mutex
	curLabel := initialLabel
	lastEdit := time.Now()

	initText := fmt.Sprintf("⏳ <i>%s</i>\n⏱ <b>В работе: 0с</b>", html.EscapeString(curLabel))
	waitMsg := tgbotapi.NewMessage(chatID, initText)
	waitMsg.ParseMode = "HTML"
	if replyToMsgID > 0 {
		waitMsg.ReplyToMessageID = replyToMsgID
		waitMsg.AllowSendingWithoutReply = true
	}
	sent, err := b.api.Send(waitMsg)
	waitMsgID := 0
	if err == nil {
		waitMsgID = sent.MessageID
	}

	stopCh := make(chan struct{})
	doneTicker := make(chan struct{})

	editThrottle := studioTimerTick / 2
	if editThrottle > 1500*time.Millisecond {
		editThrottle = 1500 * time.Millisecond
	}

	sendEdit := func(force bool) {
		if waitMsgID <= 0 {
			return
		}
		mu.Lock()
		if !force && time.Since(lastEdit) < editThrottle {
			mu.Unlock()
			return
		}
		lbl := curLabel
		lastEdit = time.Now()
		mu.Unlock()

		elapsed := int(time.Since(start).Seconds())
		txt := fmt.Sprintf("⏳ <i>%s</i>\n⏱ <b>В работе: %dс</b>", html.EscapeString(lbl), elapsed)
		edit := tgbotapi.NewEditMessageText(chatID, waitMsgID, txt)
		edit.ParseMode = "HTML"
		_, _ = b.api.Send(edit)
	}

	go func() {
		defer close(doneTicker)
		ticker := time.NewTicker(studioTimerTick)
		defer ticker.Stop()
		for {
			select {
			case <-stopCh:
				return
			case <-ticker.C:
				_ = b.sendTyping(chatID)
				sendEdit(false)
			}
		}
	}()

	updateLabel := func(next string) {
		mu.Lock()
		curLabel = next
		mu.Unlock()
		sendEdit(true)
	}

	work(updateLabel)

	close(stopCh)
	<-doneTicker
	if waitMsgID > 0 {
		_, _ = b.api.Request(tgbotapi.NewDeleteMessage(chatID, waitMsgID))
	}
}

func (b *Bot) handleStudioCallback(cb *tgbotapi.CallbackQuery, answerCb func(string, bool)) bool {
	data := cb.Data
	if !strings.HasPrefix(data, "st_") {
		return false
	}
	userID := cb.From.ID
	chatID := cb.Message.Chat.ID
	msgID := cb.Message.MessageID

	if !b.toolAllowed(chatID, userID, data) {
		answerCb(closedText, true)
		return true
	}

	switch {
	case data == "st_home":
		answerCb("", false)
		b.showStudioHome(chatID, userID, msgID)
		return true

	case data == "st_exit":
		b.setStudioActive(userID, false)
		b.clearUserPending(userID)
		answerCb("Обычный чат включён", false)
		b.sendText(chatID, "💬 <b>Вышли из Студии в обычный чат.</b>\nВернуться можно в любой момент кнопкой «🎨 Студия» или командой <code>/studio</code>.")
		return true

	case data == "st_toggle_model":
		if b.auth.ImageAccess(userID) != "both" {
			answerCb("Смена модели закрыта. Проверьте /models.", true)
			return true
		}
		s := b.loadStudioSession(userID)
		b.studioLock()
		if s.Model == studioModelOpenAI {
			s.Model = studioModelGemini
		} else {
			s.Model = studioModelOpenAI
		}
		newModel := s.Model
		b.saveStudioSession(s)
		b.studioUnlock()
		answerCb("Модель: "+b.studioModelLabel(newModel), false)
		b.showStudioHome(chatID, userID, msgID)
		return true

	case data == "st_gpt_image":
		answerCb("", false)
		b.askGPTImage(chatID, userID)
	case data == "st_ask_img":
		answerCb("", false)
		b.promptUserInput(chatID, userID, "st_img", "🎨 <b>Опишите картинку, которую нужно сгенерировать:</b>\n\n<i>Например: зимняя Казань на закате, парень на электросамокате на фоне мечети Кул-Шариф</i>")
		return true

	case data == "st_ask_pdf":
		answerCb("", false)
		b.promptUserInput(chatID, userID, "st_pdf", "📄 <b>Опишите, какой PDF собрать:</b>\nВсе выбранные картинки из вашей сессии будут вставлены автоматически.\n\n<i>Например: презентационный буклет на 2 страницы про поездку в Казань с фото и выводами</i>")
		return true

	case data == "st_ask_discuss":
		answerCb("", false)
		b.setStudioActive(userID, true)
		b.sendText(chatID, "✨ <b>Режим обсуждения открыт.</b>\nНапишите в общих чертах, что хотите получить (для картинки или PDF) — помогу продумать стиль, детали и соберу промпт.")
		return true

	case data == "st_run_proposed_img":
		answerCb("Запускаю генерацию...", false)
		s := b.loadStudioSession(userID)
		b.studioLock()
		p := s.ProposedPrompt
		if p == "" {
			p = s.LastPrompt
		}
		b.studioUnlock()
		if strings.TrimSpace(p) == "" {
			b.sendText(chatID, "⚠️ Пока нет готового описания — напишите, что нарисовать.")
			return true
		}
		b.runStudioImageGenerate(chatID, userID, p, "", msgID)
		return true

	case data == "st_make_pdf" || data == "st_run_proposed_pdf":
		answerCb("Собираю PDF...", false)
		s := b.loadStudioSession(userID)
		b.studioLock()
		topic := s.ProposedPDF
		if topic == "" {
			topic = "Аккуратный иллюстрированный PDF-документ по материалам текущей сессии Студии"
		}
		b.studioUnlock()
		b.runStudioPDF(chatID, userID, topic, msgID)
		return true

	case data == "st_gallery":
		answerCb("", false)
		b.showStudioGallery(chatID, userID, msgID)
		return true

	case data == "st_ocr" || data == "st_album_pdf":
		answerCb("", false)
		b.albumResult(userID, data)
		return true
	case data == "st_clear":
		answerCb("", false)
		b.card(chatID, msgID, "<b>Очистить Студию?</b>\nФото и обсуждение этой сессии будут удалены.", row(btn("Да, очистить", "st_confirm_clear"), btn("Оставить", "st_home")))
		return true
	case data == "st_confirm_clear":
		s := b.loadStudioSession(userID)
		b.studioLock()
		s.Assets = nil
		s.Discussion = nil
		s.LastPrompt = ""
		s.ProposedPrompt = ""
		s.ProposedPDF = ""
		s.LastPDFRel = ""
		b.saveStudioSession(s)
		_ = os.RemoveAll(filepath.Join(b.studioUserDir(userID), "assets"))
		_ = os.MkdirAll(filepath.Join(b.studioUserDir(userID), "assets"), 0o755)
		b.studioUnlock()
		answerCb("Сессия очищена", false)
		b.showStudioHome(chatID, userID, msgID)
		return true

	case strings.HasPrefix(data, "st_regen:"):
		id := strings.TrimPrefix(data, "st_regen:")
		a := b.findStudioAsset(userID, id)
		if a == nil || a.Prompt == "" {
			answerCb("Промпт для этой картинки не найден", true)
			return true
		}
		answerCb("Генерирую новый вариант...", false)
		b.runStudioImageGenerate(chatID, userID, a.Prompt, "", msgID)
		return true

	case strings.HasPrefix(data, "st_alt:"):
		id := strings.TrimPrefix(data, "st_alt:")
		a := b.findStudioAsset(userID, id)
		if a == nil || a.Prompt == "" {
			answerCb("Картинка не найдена", true)
			return true
		}
		alt := studioModelGemini
		if a.Model == studioModelGemini {
			alt = studioModelOpenAI
		}
		answerCb("Пробую через "+b.studioModelLabel(alt), false)
		b.runStudioImageGenerate(chatID, userID, a.Prompt, alt, msgID)
		return true

	case strings.HasPrefix(data, "st_edit:"):
		id := strings.TrimPrefix(data, "st_edit:")
		a := b.findStudioAsset(userID, id)
		if a == nil {
			answerCb("Картинка не найдена", true)
			return true
		}
		answerCb("", false)
		b.promptUserInput(chatID, userID, "st_edit:"+id, "✏️ <b>Что изменить на этой картинке?</b>\nОпишите правку одним сообщением (или отправьте реплаем прямо на картинку).\n\n<i>Например: сделай куртку красной и добавь падающий снег</i>")
		return true

	case strings.HasPrefix(data, "st_raw:"):
		id := strings.TrimPrefix(data, "st_raw:")
		a := b.findStudioAsset(userID, id)
		if a == nil {
			answerCb("Файл не найден", true)
			return true
		}
		fullPath := filepath.Join(b.studioUserDir(userID), a.RelPath)
		if _, err := os.Stat(fullPath); err != nil {
			answerCb("Файл уже удалён", true)
			return true
		}
		answerCb("Отправляю оригинал...", false)
		doc := tgbotapi.NewDocument(chatID, tgbotapi.FilePath(fullPath))
		doc.Caption = fmt.Sprintf("📎 Оригинал (%s)", a.ID)
		_, _ = b.api.Send(doc)
		return true

	case strings.HasPrefix(data, "st_pdf_tog:"):
		id := strings.TrimPrefix(data, "st_pdf_tog:")
		s := b.loadStudioSession(userID)
		b.studioLock()
		for i := range s.Assets {
			if s.Assets[i].ID == id {
				s.Assets[i].SelectedForPDF = !s.Assets[i].SelectedForPDF
				break
			}
		}
		b.saveStudioSession(s)
		b.studioUnlock()
		answerCb("Подборка обновлена", false)
		b.showStudioGallery(chatID, userID, msgID)
		return true
	}

	return false
}

func (b *Bot) findStudioAsset(userID int64, assetID string) *studioAsset {
	s := b.loadStudioSession(userID)
	b.studioLock()
	defer b.studioUnlock()
	for i := range s.Assets {
		if s.Assets[i].ID == assetID {
			cp := s.Assets[i]
			return &cp
		}
	}
	return nil
}

func (b *Bot) findStudioAssetByMsgID(userID int64, replyMsgID int) *studioAsset {
	if replyMsgID <= 0 {
		return nil
	}
	s := b.loadStudioSession(userID)
	b.studioLock()
	defer b.studioUnlock()
	for i := range s.Assets {
		if s.Assets[i].MsgID == replyMsgID {
			cp := s.Assets[i]
			return &cp
		}
	}
	return nil
}

func (b *Bot) showStudioGallery(chatID, userID int64, editMsgID int) {
	s := b.loadStudioSession(userID)
	b.studioLock()
	assets := append([]studioAsset(nil), s.Assets...)
	b.studioUnlock()

	rows := []buttons{}
	selected := 0
	for i, a := range assets {
		if a.SelectedForPDF {
			selected++
		}
		desc := strings.Join(strings.Fields(a.Prompt), " ")
		if len([]rune(desc)) > 30 {
			desc = string([]rune(desc)[:29]) + "…"
		}
		rows = append(rows, row(btn(fmt.Sprintf("%s%d  ·  %s", mark(a.SelectedForPDF), i+1, desc), "st_pdf_tog:"+a.ID)))
	}
	title := fmt.Sprintf("<b>Галерея</b>   ·   Выбрано %d из %d\nНажмите на строку, чтобы изменить подборку.", selected, len(assets))
	if len(assets) == 0 {
		title = "<b>Галерея пуста</b>\nПришлите фото в Студию."
	}
	if selected > 0 {
		rows = append(rows, b.albumButtons(userID)...)
	}
	rows = append(rows, row(btn("‹ В Студию", "st_home")))
	b.card(chatID, editMsgID, title, rows...)
}

func (b *Bot) processStudioPendingInput(msg *IncomingMessage, kind, text string) bool {
	chatID := msg.Chat.ID
	userID := msg.From.ID
	switch {
	case kind == "st_gpt":
		b.runStudioImageGenerate(chatID, userID, text, studioModelOpenAI, msg.MessageID)
		return true
	case kind == "st_img":
		b.runStudioImageGenerate(chatID, userID, text, "", msg.MessageID)
		return true
	case kind == "st_pdf":
		b.runStudioPDF(chatID, userID, text, msg.MessageID)
		return true
	case strings.HasPrefix(kind, "st_edit:"):
		id := strings.TrimPrefix(kind, "st_edit:")
		b.runStudioImageEdit(chatID, userID, id, text, msg.MessageID)
		return true
	}
	return false
}

// handleStudioTextMessage handles Studio commands, reply-to-image edits, and interactive discussion.
func (b *Bot) handleStudioTextMessage(msg *IncomingMessage, text string) bool {
	userID := msg.From.ID
	chatID := msg.Chat.ID
	if !b.auth.Allows(userID, "studio") {
		return false
	}

	// 1. Reply directly to a generated/uploaded Studio image -> treat as image edit / discussion!
	if msg.ReplyToMessage != nil && !strings.HasPrefix(text, "/") {
		if asset := b.findStudioAssetByMsgID(userID, msg.ReplyToMessage.MessageID); asset != nil {
			b.runStudioImageEdit(chatID, userID, asset.ID, text, msg.MessageID)
			return true
		}
	}

	// 2. If user is in active Studio discussion mode, route non-command text to Studio Art Director
	if b.isStudioActive(userID) && !strings.HasPrefix(text, "/") {
		b.runStudioDiscussion(chatID, userID, text, msg.MessageID)
		return true
	}

	return false
}

func (b *Bot) saveStudioPhotoAssets(chatID, userID int64, items []photoBatchItem, replyToID int) {
	if !b.toolAllowed(chatID, userID, "st_home") || !b.auth.Allows(userID, "photos") {
		b.sendText(chatID, closedText)
		return
	}

	s := b.loadStudioSession(userID)
	if s.invalid {
		b.sendText(chatID, "Не удалось открыть галерею. Прежние файлы сохранены.")
		return
	}
	b.studioLock()
	s.Active = true
	userDir := b.studioUserDir(userID)
	_ = os.MkdirAll(filepath.Join(userDir, "assets"), 0o755)
	var added []studioAsset
	for _, it := range items {
		data, err := os.ReadFile(it.LocalPath)
		if err != nil {
			continue
		}
		s.NextSeq++
		id := fmt.Sprintf("img%d", s.NextSeq)
		ext := strings.ToLower(filepath.Ext(it.LocalPath))
		if ext != ".png" && ext != ".webp" {
			ext = ".jpg"
		}
		rel := filepath.ToSlash(filepath.Join("assets", fmt.Sprintf("%s%s", id, ext)))
		dst := filepath.Join(userDir, rel)
		if err := os.WriteFile(dst, data, 0o600); err != nil {
			continue
		}
		desc := strings.TrimSpace(it.Caption)
		if desc == "" {
			desc = "Загруженное фото " + id
		}
		asset := studioAsset{
			ID:             id,
			RelPath:        rel,
			Prompt:         desc,
			Model:          "upload",
			MsgID:          it.MessageID,
			SelectedForPDF: true,
			CreatedAt:      time.Now(),
		}
		s.Assets = append(s.Assets, asset)
		added = append(added, asset)
	}
	b.saveStudioSession(s)
	b.studioUnlock()

	if len(added) == 0 {
		b.sendText(chatID, "❌ Не удалось сохранить фото в Студию.")
		return
	}
	last := added[len(added)-1]
	txt := fmt.Sprintf("<b>Добавлено фото  ·  %d</b>\nНовые фото уже выбраны. Проверьте подборку перед сборкой.", len(added))
	rows := b.albumButtons(userID)
	if _, _, err := b.pickStudioProvider(userID, studioModelOpenAI); b.auth.Allows(userID, "edit") && (err == nil || (b.getGeminiKey() != "" && (b.auth.ImageAccess(userID) == "both" || b.auth.ImageAccess(userID) == "gemini"))) {
		rows = append(rows, row(btn("✎ Изменить фото", "st_edit:"+last.ID)))
	}
	rows = append(rows, row(btn("Галерея", "st_gallery"), btn("‹ В Студию", "st_home")))
	markup := tgbotapi.NewInlineKeyboardMarkup(rows...)
	out := tgbotapi.NewMessage(chatID, txt)
	out.ParseMode = "HTML"
	out.ReplyMarkup = markup
	if replyToID > 0 {
		out.ReplyToMessageID = replyToID
		out.AllowSendingWithoutReply = true
	}
	_, _ = b.api.Send(out)
}

func (b *Bot) pickStudioProvider(id int64, preferred string) (string, string, error) {
	access := b.auth.ImageAccess(id)
	if access != "both" && access != preferred {
		return "", "", fmt.Errorf("эта модель закрыта. Проверьте /models или обратитесь к владельцу")
	}
	switch preferred {
	case studioModelOpenAI:
		if b.ownerImages(id) {
			return ownerImageProvider, "", nil
		}
		if k := b.getOpenAIKey(); k != "" {
			return preferred, k, nil
		}
	case studioModelGemini:
		if k := b.getGeminiKey(); k != "" {
			return preferred, k, nil
		}
	}
	return "", "", fmt.Errorf("владелец ещё не подключил API этой модели")
}

func imageModel() string {
	if name := strings.TrimSpace(os.Getenv("OPENAI_IMAGE_MODEL")); name != "" {
		return name
	}
	return "gpt-image-2.5-flare"
}

func (b *Bot) runStudioImageGenerate(chatID, userID int64, prompt, modelOverride string, replyToMsgID int) {
	if !b.toolAllowed(chatID, userID, "st_img") {
		b.sendText(chatID, closedText)
		return
	}

	prompt = strings.TrimSpace(prompt)
	if prompt == "" {
		b.sendText(chatID, "⚠️ Укажите описание картинки, например: <code>/img человек на электросамокате зимой в Казани</code>")
		return
	}

	s := b.loadStudioSession(userID)
	b.studioLock()
	prefModel := s.Model
	if modelOverride != "" {
		prefModel = modelOverride
	}
	b.studioUnlock()

	if access := b.auth.ImageAccess(userID); modelOverride == "" && (access == "gemini" || access == "openai") {
		prefModel = access
	}
	provider, apiKey, err := b.pickStudioProvider(userID, prefModel)
	if err != nil {
		b.sendText(chatID, "🔑 <b>Генерация недоступна:</b> "+html.EscapeString(err.Error())+"\n\n<i>Пока вы можете загружать свои фото в Студию и собирать с ними PDF!</i>")
		return
	}

	var imgBytes []byte
	var usedModel string
	var genErr error

	b.runWithLiveTimer(chatID, replyToMsgID, fmt.Sprintf("🎨 Создаю картинку (%s)...", b.studioModelLabel(provider)), func(updateLabel func(string)) {
		if provider == ownerImageProvider {
			usedModel = "ChatGPT"
			imgBytes, genErr = b.ownerImage(userID, chatID, prompt, "")
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()
		if provider == studioModelGemini {
			usedModel = "gemini-2.5-flash-image"
			imgBytes, genErr = generateOrEditImageGemini(ctx, apiKey, prompt, "")
		} else {
			imgBytes, usedModel, genErr = generateImageOpenAI(ctx, apiKey, prompt)
		}
	})

	if genErr != nil {
		b.sendText(chatID, fmt.Sprintf("❌ <b>Не удалось сгенерировать картинку:</b>\n<code>%s</code>", html.EscapeString(genErr.Error())))
		return
	}

	if b.toolAllowed(chatID, userID, "st_img") && b.auth.ImageAccess(userID) != "off" {
		b.saveAndSendStudioImage(chatID, userID, imgBytes, prompt, provider, usedModel, replyToMsgID, false)
	}
}

func (b *Bot) runStudioImageEdit(chatID, userID int64, assetID, editInstruction string, replyToMsgID int) {
	if !b.toolAllowed(chatID, userID, "st_edit") {
		b.sendText(chatID, closedText)
		return
	}

	asset := b.findStudioAsset(userID, assetID)
	if asset == nil {
		b.sendText(chatID, "⚠️ Исходная картинка не найдена в вашей Студии.")
		return
	}
	fullSrc := filepath.Join(b.studioUserDir(userID), asset.RelPath)
	if _, err := os.Stat(fullSrc); err != nil {
		b.sendText(chatID, "⚠️ Исходный файл картинки не найден на диске.")
		return
	}

	s := b.loadStudioSession(userID)
	b.studioLock()
	prefModel := s.Model
	b.studioUnlock()

	if access := b.auth.ImageAccess(userID); access == "gemini" || access == "openai" {
		prefModel = access
	}
	provider, apiKey, err := b.pickStudioProvider(userID, prefModel)
	if err != nil {
		b.sendText(chatID, "🔑 <b>Редактирование недоступно:</b> "+html.EscapeString(err.Error()))
		return
	}

	combinedPrompt := editInstruction
	if asset.Prompt != "" {
		combinedPrompt = fmt.Sprintf("Исходный сюжет: %s. Правка: %s", asset.Prompt, editInstruction)
	}

	var imgBytes []byte
	var usedModel string
	var editErr error

	b.runWithLiveTimer(chatID, replyToMsgID, fmt.Sprintf("✏️ Редактирую картинку %s (%s)...", asset.ID, b.studioModelLabel(provider)), func(updateLabel func(string)) {
		if provider == ownerImageProvider {
			usedModel = "ChatGPT"
			imgBytes, editErr = b.ownerImage(userID, chatID, editInstruction, fullSrc)
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()
		if provider == studioModelGemini {
			usedModel = "gemini-2.5-flash-image"
			imgBytes, editErr = generateOrEditImageGemini(ctx, apiKey, editInstruction, fullSrc)
		} else {
			imgBytes, usedModel, editErr = editImageOpenAI(ctx, apiKey, fullSrc, editInstruction)
		}
	})

	if editErr != nil {
		b.sendText(chatID, fmt.Sprintf("❌ <b>Не удалось изменить картинку:</b>\n<code>%s</code>", html.EscapeString(editErr.Error())))
		return
	}

	b.saveAndSendStudioImage(chatID, userID, imgBytes, combinedPrompt, provider, usedModel, replyToMsgID, true)
}

func (b *Bot) saveAndSendStudioImage(chatID, userID int64, imgBytes []byte, prompt, provider, usedModel string, replyToMsgID int, isEdit bool) {
	s := b.loadStudioSession(userID)
	if s.invalid {
		b.sendText(chatID, "Не удалось открыть галерею. Прежние файлы сохранены.")
		return
	}
	b.studioLock()
	s.Active = true
	s.LastPrompt = prompt
	s.ProposedPrompt = prompt
	s.NextSeq++
	id := fmt.Sprintf("img%d", s.NextSeq)
	rel := filepath.ToSlash(filepath.Join("assets", id+".png"))
	userDir := b.studioUserDir(userID)
	_ = os.MkdirAll(filepath.Join(userDir, "assets"), 0o755)
	fullPath := filepath.Join(userDir, rel)
	writeErr := os.WriteFile(fullPath, imgBytes, 0o600)
	asset := studioAsset{
		ID:             id,
		RelPath:        rel,
		Prompt:         prompt,
		Model:          provider,
		SelectedForPDF: true,
		CreatedAt:      time.Now(),
	}
	if writeErr == nil {
		s.Assets = append(s.Assets, asset)
		s.Discussion = append(s.Discussion, studioTurn{Role: "assistant", Content: fmt.Sprintf("[Создана картинка %s: %s]", id, prompt)})
	}
	b.saveStudioSession(s)
	b.studioUnlock()

	if writeErr != nil {
		b.sendText(chatID, "❌ Ошибка сохранения картинки на сервере.")
		return
	}

	shortPrompt := prompt
	if len([]rune(shortPrompt)) > 160 {
		shortPrompt = string([]rune(shortPrompt)[:157]) + "..."
	}
	prefix := "🎨 <b>Готово!</b>"
	if isEdit {
		prefix = "✏️ <b>Правка применена!</b>"
	}
	caption := fmt.Sprintf("%s [<code>%s</code> • %s]\n<i>%s</i>\n\n💡 <i>Ответьте реплаем на это фото, чтобы поменять детали.</i>",
		prefix, html.EscapeString(id), html.EscapeString(usedModel), html.EscapeString(shortPrompt))

	actions := row(btn("↻ Ещё вариант", "st_regen:"+id))
	if b.auth.Allows(userID, "edit") {
		actions = append(actions, btn("✎ Изменить", "st_edit:"+id))
	}
	files := row(btn("Оригинал", "st_raw:"+id))
	if b.auth.Allows(userID, "pdf") && b.auth.Allows(userID, "photos") {
		files = append(files, btn("Фото → PDF", "st_gallery"))
	}
	rows := []buttons{actions, files}
	if b.auth.ImageAccess(userID) == "both" && b.getGeminiKey() != "" && (b.getOpenAIKey() != "" || b.ownerImages(userID)) {
		rows = append(rows, row(btn("Другая модель", "st_alt:"+id)))
	}
	rows = append(rows, row(btn("‹ В Студию", "st_home")))
	markup := tgbotapi.NewInlineKeyboardMarkup(rows...)
	photo := tgbotapi.NewPhoto(chatID, tgbotapi.FilePath(fullPath))
	photo.Caption = caption
	photo.ParseMode = "HTML"
	photo.ReplyMarkup = markup
	if replyToMsgID > 0 {
		photo.ReplyToMessageID = replyToMsgID
		photo.AllowSendingWithoutReply = true
	}
	sent, err := b.api.Send(photo)
	if err != nil {
		b.sendText(chatID, fmt.Sprintf("❌ Не удалось отправить картинку: %s", html.EscapeString(err.Error())))
		return
	}

	b.studioLock()
	for i := range s.Assets {
		if s.Assets[i].ID == id {
			s.Assets[i].MsgID = sent.MessageID
			break
		}
	}
	b.saveStudioSession(s)
	b.studioUnlock()
}

func (b *Bot) runStudioDiscussion(chatID, userID int64, userMsg string, replyToMsgID int) {
	groqKey := b.getGroqKey()
	if groqKey == "" {
		b.sendText(chatID, "⚠️ Для режима обсуждения требуется GROQ_API_KEY.")
		return
	}

	s := b.loadStudioSession(userID)
	b.studioLock()
	var assetsSummary []string
	for _, a := range s.Assets {
		sel := ""
		if a.SelectedForPDF {
			sel = " [в PDF]"
		}
		assetsSummary = append(assetsSummary, fmt.Sprintf("- %s (%s)%s: %s", a.ID, a.RelPath, sel, a.Prompt))
	}
	hist := append([]studioTurn(nil), s.Discussion...)
	lastPrompt := s.LastPrompt
	b.studioUnlock()

	sysPrompt := "Ты — креативный арт-директор и дизайнер документов в Telegram-студии.\n" +
		"Помогай пользователю обсуждать идеи для изображений и PDF-документов: уточняй детали, предлагай композицию/стиль/структуру и формулируй чёткие промпты.\n" +
		"Никакого доступа к VPS, файлам сервера или почте у тебя нет.\n" +
		"Если пользователь уже описал понятную сцену для генерации или доработки картинки, в самом конце ответа добавь отдельную строку строго вида:\n" +
		"READY_IMAGE_PROMPT: <детальный промпт для генерации изображения на русском или английском>\n" +
		"Если пользователь хочет оформить PDF-документ/буклет/презентацию, добавь строку:\n" +
		"READY_PDF_TOPIC: <краткое ТЗ для сборки PDF>\n" +
		"Не добавляй эти служебные строки, если вы только задаёте уточняющие вопросы."

	if len(assetsSummary) > 0 {
		sysPrompt += "\n\nКартинки в текущей сессии пользователя:\n" + strings.Join(assetsSummary, "\n")
	}
	if lastPrompt != "" {
		sysPrompt += "\nПоследний промпт картинки: " + lastPrompt
	}

	msgs := []map[string]string{{"role": "system", "content": sysPrompt}}
	for _, t := range hist {
		msgs = append(msgs, map[string]string{"role": t.Role, "content": t.Content})
	}
	msgs = append(msgs, map[string]string{"role": "user", "content": userMsg})

	var reply string
	var callErr error
	b.runWithLiveTimer(chatID, replyToMsgID, "✨ Обдумываю идею и промпт...", func(updateLabel func(string)) {
		ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
		defer cancel()
		reply, callErr = callGroqChat(ctx, groqKey, "openai/gpt-oss-120b", msgs, 1500, 0.7)
	})

	if callErr != nil {
		b.sendText(chatID, "⚠️ ИИ временно не ответил: "+html.EscapeString(callErr.Error()))
		return
	}

	var readyImgPrompt, readyPDFTopic string
	var visibleLines []string
	for _, ln := range strings.Split(reply, "\n") {
		trim := strings.TrimSpace(ln)
		if strings.HasPrefix(trim, "READY_IMAGE_PROMPT:") {
			readyImgPrompt = strings.TrimSpace(strings.TrimPrefix(trim, "READY_IMAGE_PROMPT:"))
			continue
		}
		if strings.HasPrefix(trim, "READY_PDF_TOPIC:") {
			readyPDFTopic = strings.TrimSpace(strings.TrimPrefix(trim, "READY_PDF_TOPIC:"))
			continue
		}
		visibleLines = append(visibleLines, ln)
	}
	cleanReply := strings.TrimSpace(strings.Join(visibleLines, "\n"))

	b.studioLock()
	s.Discussion = append(s.Discussion,
		studioTurn{Role: "user", Content: userMsg},
		studioTurn{Role: "assistant", Content: cleanReply},
	)
	if readyImgPrompt != "" {
		s.ProposedPrompt = readyImgPrompt
	}
	if readyPDFTopic != "" {
		s.ProposedPDF = readyPDFTopic
	}
	b.saveStudioSession(s)
	b.studioUnlock()

	var rows [][]tgbotapi.InlineKeyboardButton
	if readyImgPrompt != "" {
		rows = append(rows, tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("🚀 Сгенерировать картинку", "st_run_proposed_img"),
		))
	}
	if readyPDFTopic != "" {
		rows = append(rows, tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("📄 Собрать PDF сейчас", "st_run_proposed_pdf"),
		))
	}
	rows = append(rows, tgbotapi.NewInlineKeyboardRow(
		tgbotapi.NewInlineKeyboardButtonData("🏠 Меню Студии", "st_home"),
		tgbotapi.NewInlineKeyboardButtonData("🚪 Выйти в чат", "st_exit"),
	))
	markup := tgbotapi.NewInlineKeyboardMarkup(rows...)

	out := tgbotapi.NewMessage(chatID, "✨ "+html.EscapeString(cleanReply))
	out.ParseMode = "HTML"
	out.ReplyMarkup = markup
	if replyToMsgID > 0 {
		out.ReplyToMessageID = replyToMsgID
		out.AllowSendingWithoutReply = true
	}
	_, _ = b.api.Send(out)
}

func (b *Bot) runStudioPDF(chatID, userID int64, topic string, replyToMsgID int) {
	if !b.toolAllowed(chatID, userID, "st_pdf") {
		b.sendText(chatID, closedText)
		return
	}

	groqKey := b.getGroqKey()
	if groqKey == "" {
		b.sendText(chatID, "⚠️ Для генерации PDF требуется GROQ_API_KEY.")
		return
	}

	s := b.loadStudioSession(userID)
	userDir := b.studioUserDir(userID)
	_ = os.MkdirAll(filepath.Join(userDir, "assets"), 0o755)

	b.studioLock()
	var selected []studioAsset
	for _, a := range s.Assets {
		if a.SelectedForPDF {
			selected = append(selected, a)
		}
	}

	hist := append([]studioTurn(nil), s.Discussion...)
	b.studioUnlock()

	allowedAssets := make(map[string]bool)
	var assetDesc []string
	for _, a := range selected {
		full := filepath.Join(userDir, a.RelPath)
		if _, err := os.Stat(full); err == nil {
			allowedAssets[a.RelPath] = true
			assetDesc = append(assetDesc, fmt.Sprintf("- src=%q | описание: %s", a.RelPath, a.Prompt))
		}
	}

	sysPrompt := "Ты — профессиональный верстальщик PDF на HTML + CSS для движка WeasyPrint 61.\n" +
		"Сгенерируй ОДИН полноценный, стильный и читаемый HTML5-документ (<!DOCTYPE html><html>...</html>) со встроенным <style>.\n" +
		"Правила дизайна:\n" +
		"1. @page { size: A4; margin: 16mm 18mm; @bottom-right { content: counter(page) ' / ' counter(pages); font-size: 9pt; color: #64748b; } }\n" +
		"2. Современный стиль (аккуратные карточки, мягкие тени/бордеры, чистая типографика sans-serif, читабельные заголовки, бейджи, отступы, page-break-inside: avoid для карточек и фигур).\n" +
		"3. НЕ используй внешние ссылки (никаких Google Fonts URL, внешних картинок, CDN, JavaScript).\n" +
		"4. Для вставки изображений пользователя используй ТОЛЬКО точные пути `src` из списка ниже (со стилем `max-width: 100%; height: auto; border-radius: 10px; display: block; margin: 10px auto;`).\n" +
		"5. Верни ТОЛЬКО чистый HTML без markdown-обёрток ```html и без пояснений до или после."

	var userPrompt strings.Builder
	userPrompt.WriteString("Задание / тема PDF:\n" + topic + "\n\n")
	if len(assetDesc) > 0 {
		userPrompt.WriteString("Доступные картинки пользователя (обязательно органично вставь их в PDF):\n" + strings.Join(assetDesc, "\n") + "\n\n")
	} else {
		userPrompt.WriteString("Картинок нет — сделай красивый структурированный документ с акцентами и карточками.\n\n")
	}
	if len(hist) > 0 {
		userPrompt.WriteString("Контекст недавнего обсуждения в Студии:\n")
		for _, t := range hist {
			userPrompt.WriteString(t.Role + ": " + t.Content + "\n")
		}
	}

	var pdfPath string
	var pageCount int
	var buildErr error

	b.runWithLiveTimer(chatID, replyToMsgID, "📄 Пишу HTML-макет для PDF...", func(updateLabel func(string)) {
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()

		rawHTML, err := callGroqChat(ctx, groqKey, "openai/gpt-oss-120b", []map[string]string{
			{"role": "system", "content": sysPrompt},
			{"role": "user", "content": userPrompt.String()},
		}, 3500, 0.4)
		if err != nil {
			buildErr = fmt.Errorf("ошибка генерации макета: %w", err)
			return
		}

		cleanHTML := sanitizeStudioHTML(extractHTMLBlock(rawHTML), allowedAssets)
		if !strings.Contains(strings.ToLower(cleanHTML), "<body") {
			cleanHTML = "<!DOCTYPE html><html lang=\"ru\"><head><meta charset=\"utf-8\"></head><body>" + cleanHTML + "</body></html>"
		}

		updateLabel("🖨 Компилирую PDF через WeasyPrint...")
		ts := time.Now().Format("20060102_150405")
		htmlPath := filepath.Join(userDir, "doc_"+ts+".html")
		outPDF := filepath.Join(userDir, "studio_"+ts+".pdf")
		if err := os.WriteFile(htmlPath, []byte(cleanHTML), 0o600); err != nil {
			buildErr = err
			return
		}

		cmd := exec.CommandContext(ctx, "weasyprint", "--base-url", userDir, htmlPath, outPDF)
		cmd.Dir = userDir
		if out, err := cmd.CombinedOutput(); err != nil {
			buildErr = fmt.Errorf("weasyprint: %v (%s)", err, strings.TrimSpace(string(out)))
			return
		}

		updateLabel("🔎 Проверяю страницы PDF (pdftoppm)...")
		prefix := filepath.Join(userDir, "check_"+ts)
		_ = exec.CommandContext(ctx, "pdftoppm", "-png", "-r", "80", outPDF, prefix).Run()
		pages, _ := filepath.Glob(prefix + "-*.png")
		pageCount = len(pages)
		for _, p := range pages {
			_ = os.Remove(p)
		}
		_ = os.Remove(htmlPath)
		pdfPath = outPDF
	})

	if buildErr != nil {
		b.sendText(chatID, fmt.Sprintf("❌ <b>Не удалось собрать PDF:</b>\n<code>%s</code>", html.EscapeString(buildErr.Error())))
		return
	}

	b.studioLock()
	s.LastPDFRel = filepath.Base(pdfPath)
	b.saveStudioSession(s)
	b.studioUnlock()

	doc := tgbotapi.NewDocument(chatID, tgbotapi.FilePath(pdfPath))
	doc.Caption = fmt.Sprintf("📄 <b>Готовый PDF</b> (страниц: %d, вставлено картинок: %d)\n<i>Можете доработать текст или добавить ещё картинок в Студии.</i>", pageCount, len(allowedAssets))
	doc.ParseMode = "HTML"
	doc.ReplyMarkup = tgbotapi.NewInlineKeyboardMarkup(
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("✏️ Пересобрать PDF", "st_ask_pdf"),
			tgbotapi.NewInlineKeyboardButtonData("🎨 Ещё картинку", "st_ask_img"),
		),
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("🏠 Меню Студии", "st_home"),
		),
	)
	if replyToMsgID > 0 {
		doc.ReplyToMessageID = replyToMsgID
		doc.AllowSendingWithoutReply = true
	}
	if _, err := b.api.Send(doc); err != nil {
		b.sendText(chatID, fmt.Sprintf("❌ Ошибка отправки PDF: %s", html.EscapeString(err.Error())))
	}
}

var (
	reCodeFenceHTML = regexp.MustCompile("(?is)```html\\s*(.*?)\\s*```")
	reDangerousTags = []*regexp.Regexp{
		regexp.MustCompile(`(?is)<\s*script[^>]*>.*?</\s*script\s*>|<\s*script[^>]*/?>`),
		regexp.MustCompile(`(?is)<\s*iframe[^>]*>.*?</\s*iframe\s*>|<\s*iframe[^>]*/?>`),
		regexp.MustCompile(`(?is)<\s*object[^>]*>.*?</\s*object\s*>|<\s*object[^>]*/?>`),
		regexp.MustCompile(`(?is)<\s*embed[^>]*>.*?</\s*embed\s*>|<\s*embed[^>]*/?>`),
		regexp.MustCompile(`(?is)<\s*link[^>]*>.*?</\s*link\s*>|<\s*link[^>]*/?>`),
	}
	reOnEventAttr = regexp.MustCompile(`(?i)\son[a-z]+\s*=\s*("[^"]*"|'[^']*'|[^\s>]+)`)
	reSrcAttr     = regexp.MustCompile(`(?i)\bsrc\s*=\s*("([^"]*)"|'([^']*)')`)
	reCSSUrl      = regexp.MustCompile(`(?i)url\(\s*([^)]+)\s*\)`)
)

func extractHTMLBlock(raw string) string {
	if m := reCodeFenceHTML.FindStringSubmatch(raw); len(m) > 1 {
		return strings.TrimSpace(m[1])
	}
	low := strings.ToLower(raw)
	if idx := strings.Index(low, "<!doctype"); idx >= 0 {
		return strings.TrimSpace(raw[idx:])
	}
	if idx := strings.Index(low, "<html"); idx >= 0 {
		return strings.TrimSpace(raw[idx:])
	}
	return strings.TrimSpace(raw)
}

// sanitizeStudioHTML blocks scripts, external links, and any local path outside allowedAssets.
func sanitizeStudioHTML(raw string, allowedAssets map[string]bool) string {
	s := raw
	for _, reTag := range reDangerousTags {
		s = reTag.ReplaceAllString(s, "")
	}
	s = reOnEventAttr.ReplaceAllString(s, "")
	s = reSrcAttr.ReplaceAllStringFunc(s, func(match string) string {
		m := reSrcAttr.FindStringSubmatch(match)
		if len(m) < 2 {
			return `src=""`
		}
		val := strings.TrimSpace(m[2])
		if val == "" {
			val = strings.TrimSpace(m[3])
		}
		clean := filepath.ToSlash(filepath.Clean(val))
		if allowedAssets[clean] && !strings.Contains(clean, "..") && !strings.HasPrefix(clean, "/") {
			return fmt.Sprintf(`src="%s"`, html.EscapeString(clean))
		}
		return `src=""`
	})
	s = reCSSUrl.ReplaceAllStringFunc(s, func(match string) string {
		m := reCSSUrl.FindStringSubmatch(match)
		if len(m) < 2 {
			return "none"
		}
		val := strings.Trim(strings.TrimSpace(m[1]), `"'`)
		if strings.HasPrefix(val, "#") {
			return match // SVG local gradient/clip-path id
		}
		clean := filepath.ToSlash(filepath.Clean(val))
		if allowedAssets[clean] && !strings.Contains(clean, "..") && !strings.HasPrefix(clean, "/") {
			return fmt.Sprintf(`url("%s")`, html.EscapeString(clean))
		}
		return "none"
	})
	return s
}

func callGroqChat(ctx context.Context, groqKey, model string, msgs []map[string]string, maxTokens int, temp float64) (string, error) {
	candidates := []groqCandidate{
		{Model: model, UseSearch: false},
		{Model: "openai/gpt-oss-20b", UseSearch: false},
		{Model: "qwen/qwen3.8-27b", UseSearch: false},
	}
	return callGroqWithFallback(ctx, groqKey, candidates, msgs, maxTokens, temp)
}

func generateImageOpenAI(ctx context.Context, apiKey, prompt string) ([]byte, string, error) {
	model := imageModel()
	body, err := json.Marshal(map[string]any{"model": model, "prompt": prompt, "n": 1, "size": "1024x1024", "quality": "medium"})
	if err != nil {
		return nil, "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(openAIBaseURL, "/")+"/images/generations", bytes.NewReader(body))
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("Content-Type", "application/json")
	return requestOpenAIImage(req, apiKey, model)
}

func editImageOpenAI(ctx context.Context, apiKey, srcPath, prompt string) ([]byte, string, error) {
	srcBytes, err := os.ReadFile(srcPath)
	if err != nil {
		return nil, "", err
	}
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	model := imageModel()
	_ = mw.WriteField("model", model)
	_ = mw.WriteField("prompt", prompt)
	_ = mw.WriteField("size", "1024x1024")
	fw, err := mw.CreateFormFile("image", filepath.Base(srcPath))
	if err != nil {
		return nil, "", err
	}
	if _, err := fw.Write(srcBytes); err != nil {
		return nil, "", err
	}
	_ = mw.Close()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(openAIBaseURL, "/")+"/images/edits", &body)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	return requestOpenAIImage(req, apiKey, model)
}

func requestOpenAIImage(req *http.Request, apiKey, model string) ([]byte, string, error) {
	req.Header.Set("Authorization", "Bearer "+apiKey)
	resp, err := (&http.Client{Timeout: 85 * time.Second}).Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("OpenAI Images HTTP %d", resp.StatusCode)
	}
	var v struct {
		Data []struct {
			Image []byte `json:"b64_json"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 25<<20)).Decode(&v); err != nil || len(v.Data) == 0 || len(v.Data[0].Image) == 0 {
		return nil, "", fmt.Errorf("OpenAI не вернул изображение")
	}
	return v.Data[0].Image, model, nil
}

func generateOrEditImageGemini(ctx context.Context, apiKey, prompt, refImagePath string) ([]byte, error) {
	parts := []map[string]any{{"text": prompt}}
	if refImagePath != "" {
		imgBytes, err := os.ReadFile(refImagePath)
		if err != nil {
			return nil, err
		}
		mimeType := http.DetectContentType(imgBytes)
		if mimeType == "application/octet-stream" {
			mimeType = "image/png"
		}
		parts = append(parts, map[string]any{
			"inline_data": map[string]any{
				"mime_type": mimeType,
				"data":      base64.StdEncoding.EncodeToString(imgBytes),
			},
		})
	}
	payload, _ := json.Marshal(map[string]any{
		"contents": []map[string]any{{"parts": parts}},
		"generationConfig": map[string]any{
			"responseModalities": []string{"TEXT", "IMAGE"},
		},
	})
	url := fmt.Sprintf("%s/models/gemini-2.5-flash-image:generateContent", strings.TrimRight(geminiBaseURL, "/"))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("x-goog-api-key", apiKey)
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 85 * time.Second}).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 25<<20))
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("Gemini Image HTTP %d", resp.StatusCode)
	}
	var parsed struct {
		Candidates []struct {
			Content struct {
				Parts []struct {
					InlineData *struct {
						MimeType string `json:"mimeType"`
						Data     string `json:"data"`
					} `json:"inlineData"`
				} `json:"parts"`
			} `json:"content"`
		} `json:"candidates"`
	}
	if err := json.Unmarshal(b, &parsed); err != nil {
		return nil, fmt.Errorf("ошибка разбора ответа Gemini")
	}
	for _, c := range parsed.Candidates {
		for _, p := range c.Content.Parts {
			if p.InlineData != nil && p.InlineData.Data != "" {
				return base64.StdEncoding.DecodeString(p.InlineData.Data)
			}
		}
	}
	return nil, fmt.Errorf("Gemini не вернул изображение")
}
