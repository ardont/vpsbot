package telegram

import (
	"context"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/gorilla/websocket"
)

// Only the signed-in owner and personal desks may spend the bot's search quota.
// A direct invitation carries the owner's positive ID and must never inherit it.
func (b *Bot) desktopSearchAllowed(id int64, mode string) bool {
	if b.cfg == nil || b.getGroqKey() == "" {
		return false
	}
	switch {
	case id < 0 && -id == b.cfg.TelegramAdminID && mode == "control":
		id = -id
	case id > 0 && id != b.cfg.TelegramAdminID && (mode == "desk1" || mode == "desk2"):
	default:
		return false
	}
	return b.studioCanUse(id) && b.auth.Allows(id, "search")
}

type desktopSearch struct {
	busy atomic.Bool
	next time.Time // Only the socket reader schedules queries.
}

func (s *desktopSearch) start(ctx context.Context, b *Bot, id int64, mode, raw string, write func(int, []byte) error) {
	if ctx.Err() != nil || s.busy.Load() {
		return
	}
	send := func(reply string) {
		if ctx.Err() == nil {
			write(websocket.TextMessage, []byte("web:"+reply))
		}
	}
	query := strings.TrimSpace(raw)
	switch {
	case !b.desktopSearchAllowed(id, mode):
		send("denied")
		return
	case !utf8.ValidString(query) || query == "" || utf8.RuneCountInString(query) > 500:
		send("error:Введите запрос до 500 символов.")
		return
	case time.Now().Before(s.next):
		send("error:Между запросами нужно подождать 15 секунд.")
		return
	}
	s.next = time.Now().Add(15 * time.Second)
	s.busy.Store(true)
	go func() {
		defer s.busy.Store(false)
		request, cancel := context.WithTimeout(ctx, 40*time.Second)
		defer cancel()
		// The provider performs browser_search. No user-supplied URL is fetched by the gateway.
		answer, err := callGroqWithFallback(request, b.getGroqKey(), []groqCandidate{
			{Model: "openai/gpt-oss-120b", UseSearch: true},
			{Model: "openai/gpt-oss-20b", UseSearch: true},
		}, []map[string]string{
			{"role": "system", "content": "Используй browser_search для поиска в интернете. Ответь кратко по-русски обычным текстом без разметки. Приведи ссылки на источники с https:// отдельными строками. Если проверить информацию не удалось, скажи об этом."},
			{"role": "user", "content": query},
		}, 1200, 0.3)
		if !b.desktopSearchAllowed(id, mode) {
			send("denied")
		} else if err != nil {
			send("error:Карита не получила ответ. Откройте поиск в браузере или повторите позже.")
		} else {
			send("answer:" + answer)
		}
	}()
}
