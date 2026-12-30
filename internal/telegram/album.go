package telegram

import (
	"bytes"
	"encoding/json"
	"fmt"
	tg "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"html"
	"strings"
)

func (b *Bot) albumButtons(id int64) []buttons {
	if !b.auth.Allows(id, "photos") {
		return nil
	}
	var r buttons
	if b.auth.Allows(id, "ocr") {
		r = append(r, btn("Текст с фото", "st_ocr"))
	}
	if b.auth.Allows(id, "pdf") {
		r = append(r, btn("Фото → PDF", "st_album_pdf"))
	}
	if len(r) == 0 {
		return nil
	}
	return []buttons{r}
}
func (b *Bot) albumResult(id int64, code string) {
	if !b.toolAllowed(id, id, code) {
		return
	}
	paths := b.selectedPaths(id)
	if len(paths) == 0 {
		b.sendText(id, "В галерее отметьте хотя бы одно фото.")
		return
	}
	kind, label := "ocr", "Читаю текст на фото…"
	if code == "st_album_pdf" {
		kind, label = "pdf", "Собираю страницы…"
	}
	var data []byte
	var err error
	b.runWithLiveTimer(id, 0, label, func(func(string)) { data, err = b.photoJob(id, kind, paths) })
	if !b.toolAllowed(id, id, code) {
		return
	}
	if err != nil {
		b.sendText(id, "Не получилось. "+html.EscapeString(err.Error()))
		return
	}
	if kind == "pdf" {
		if !bytes.HasPrefix(data, []byte("%PDF-")) {
			b.sendText(id, "Не удалось собрать PDF.")
			return
		}
		doc := tg.NewDocument(id, tg.FileBytes{Name: "karita-album.pdf", Bytes: data})
		doc.Caption = fmt.Sprintf("Фото → PDF   ·   Страниц %d", len(paths))
		if _, err = b.api.Send(doc); err != nil {
			b.sendText(id, "Не удалось отправить PDF. Уменьшите подборку.")
		}
		return
	}
	var texts []string
	if json.Unmarshal(data, &texts) != nil || len(texts) != len(paths) {
		b.sendText(id, "Не удалось прочитать фото.")
		return
	}
	for i, text := range texts {
		if strings.TrimSpace(text) == "" {
			text = "Текст не найден."
		}
		b.sendText(id, fmt.Sprintf("<b>Фото %d из %d</b>\n%s", i+1, len(paths), html.EscapeString(text)))
	}
}
