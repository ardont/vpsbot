package telegram

import (
	"context"
	_ "embed"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"github.com/gorilla/websocket"
)

const (
	desktopListen = "127.0.0.1:41487"
	guestClient   = "/opt/karita-cloud/novnc"
	invitationTTL = 5 * time.Minute
	sessionTTL    = 15 * time.Minute
	maxSession    = 24 * time.Hour
)

//go:embed guest.html
var guestHTML []byte

// A grant gives one Telegram user one redemption. Restarting invalidates all grants.
type desktopGrant struct {
	mode, token, revision string
	duration              time.Duration
	changed               chan struct{}
	until                 time.Time
	cancel                context.CancelFunc
	ctx                   context.Context
}

type desktopAccess struct {
	mu              sync.Mutex
	origin          string
	grants          map[int64]*desktopGrant
	defaultDuration time.Duration
	settingsFile    string
}

func (d *desktopAccess) revoke(id int64) { d.stopRevision(id, "") }
func (d *desktopAccess) stopRevision(id int64, rev string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if g := d.grants[id]; g != nil && (rev == "" || g.revision == rev) {
		if g.cancel != nil {
			g.cancel()
		}
		delete(d.grants, id)
	}
}

func (d *desktopAccess) revokeAll() {
	d.mu.Lock()
	defer d.mu.Unlock()
	for id, g := range d.grants {
		if g.cancel != nil {
			g.cancel()
		}
		delete(d.grants, id)
	}
}

func (d *desktopAccess) invite(id int64, mode string) bool {
	return d.inviteFor(id, mode, d.defaultTime())
}

func (d *desktopAccess) inviteFor(id int64, mode string, duration time.Duration) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if duration < time.Minute || duration > maxSession || d.origin == "" || id <= 0 || (mode != "view" && mode != "control") {
		return false
	}
	rev := newSecret()
	if rev == "" {
		return false
	}
	if old := d.grants[id]; old != nil && old.cancel != nil {
		old.cancel()
	}
	d.grants[id] = &desktopGrant{revision: rev[:16], mode: mode, duration: duration, changed: make(chan struct{}, 1), until: time.Now().Add(invitationTTL)}
	return true
}

func (d *desktopAccess) link(id int64) (string, string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	g := d.grants[id]
	if g == nil || g.cancel != nil || time.Now().After(g.until) {
		return "", ""
	}
	g.token = newSecret()
	if g.token == "" {
		return "", ""
	}
	return d.origin + "/#" + g.token, g.mode
}

func (d *desktopAccess) claim(token string) (int64, string, context.Context) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(token) != 48 {
		return 0, "", nil
	}
	for id, g := range d.grants {
		if g.token == token && g.cancel == nil && time.Now().Before(g.until) {
			g.token = ""
			start := time.Now()
			g.until = start.Add(g.duration)
			ctx, cancel := context.WithDeadline(context.Background(), start.Add(maxSession))
			g.cancel = cancel
			g.ctx = ctx
			go d.watchGrant(id, g)
			context.AfterFunc(ctx, func() {
				d.mu.Lock()
				defer d.mu.Unlock()
				if d.grants[id] == g {
					delete(d.grants, id)
				}
			})
			return id, g.mode, ctx
		}
	}
	return 0, "", nil
}

func (d *desktopAccess) list() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.origin == "" {
		return "Веб-вход отключён. Проверьте конфигурацию гостевого сервиса."
	}
	var lines []string
	for id, g := range d.grants {
		if time.Now().After(g.until) {
			continue
		}
		state := "ожидает входа · " + durationLabel(g.duration)
		if g.cancel != nil {
			state = "до " + g.until.In(moscow).Format("15:04 МСК")
		}
		lines = append(lines, fmt.Sprintf("• <code>%d</code> · %s · %s", id, modeLabel(g.mode), state))
	}
	sort.Strings(lines)
	if len(lines) == 0 {
		return "Активных приглашений и сеансов нет."
	}
	return strings.Join(lines, "\n")
}

func (b *Bot) desktopCommand(id int64, owner bool, args []string) {
	d := &b.desktops
	duration := d.defaultTime()
	if owner && len(args) > 0 {
		switch args[0] {
		case "default":
			if len(args) != 2 || !d.saveDefault(parseMinutes(args[1])) {
				b.sendText(id, "Укажите от 1 до 1440 минут. Пример <code>/rdp default 60</code>")
				return
			}
			b.guestPanel(id, 0)
			return
		case "extend":
			if len(args) != 3 {
				b.sendText(id, "Пример <code>/rdp extend ID 30</code>")
				return
			}
			target, _ := strconv.ParseInt(args[1], 10, 64)
			if !d.extend(target, "", parseMinutes(args[2])) {
				b.sendText(id, extendError)
				return
			}
			b.guestPanel(id, 0)
			return
		case "view", "control", "link":
			if len(args) == 3 {
				duration = parseMinutes(args[2])
				if duration == 0 {
					b.sendText(id, "Длительность от 1 до 1440 минут.")
					return
				}
				args = args[:2]
			}
		}
	}
	// The owner can also hand one temporary bearer link to a trusted person
	// without registering a Telegram account. It uses the owner's own slot.
	if owner && len(args) == 1 && args[0] == "close" {
		d.revokeAll()
		b.sendText(id, "Все приглашения и сеансы закрыты.")
		return
	}
	if owner && len(args) == 2 && args[0] == "link" {
		if !d.inviteFor(id, args[1], duration) {
			b.sendText(id, "Проверьте режим и состояние /rdp.")
			return
		}
		link, mode := d.link(id)
		if link == "" {
			b.sendText(id, "Не удалось создать ссылку.")
			return
		}
		msg := tgbotapi.NewMessage(id, fmt.Sprintf("Общий экран · %s. Передайте только одному доверенному человеку. Вход в течение 5 минут, сеанс %s. В режиме control доступны терминал и файлы. Отозвать — /rdp revoke %d\n%s", modeLabel(mode), durationLabel(duration), id, link))
		msg.DisableWebPagePreview = true
		if _, err := b.api.Send(msg); err != nil {
			d.revoke(id)
		}
		return
	}
	if owner && len(args) == 2 {
		target, err := strconv.ParseInt(args[1], 10, 64)
		if err != nil || target <= 0 {
			b.sendText(id, "Укажите числовой Telegram ID.")
			return
		}
		if args[0] == "revoke" {
			d.revoke(target)
			b.sendText(id, "Приглашение и активный сеанс отозваны.")
			return
		}
		if id == target {
			b.sendText(id, "Для своей ссылки используйте /rdp link view или /rdp link control.")
			return
		}
		if !b.studioCanUse(target) || !d.inviteFor(target, args[0], duration) {
			b.sendText(id, "Не удалось выдать доступ. Проверьте режим, регистрацию пользователя и состояние /rdp.")
			return
		}
		b.sendText(id, fmt.Sprintf("Доступ <b>%s</b> для <code>%d</code> на %s. В течение 5 минут пользователь должен написать мне /rdp в личном чате и войти. Закрыть — <code>/rdp revoke %d</code>.", modeLabel(args[0]), target, durationLabel(duration), target))
		return
	}
	if !owner && len(args) == 0 {
		if link, mode := d.link(id); link != "" {
			label := "Только просмотр"
			if mode == "control" {
				label = "Управление общим рабочим столом"
			}
			msg := tgbotapi.NewMessage(id, label+" · "+durationLabel(d.durationFor(id))+". Не пересылайте эту одноразовую ссылку. Повторный /rdp заменяет ссылку до входа.\n"+link)
			msg.DisableWebPagePreview = true
			if _, err := b.api.Send(msg); err != nil {
				log.Print("[Desktop] link delivery failed")
			}
			return
		}
	}
	if !owner {
		b.sendText(id, "Активного приглашения нет. Попросите владельца предоставить доступ по вашему Telegram ID.")
		return
	}
	b.sendText(id, "<b>Общий рабочий стол</b>\nГость увидит ваши открытые окна. Управление даёт доступ к файлам и терминалу agent. Выдавайте его только доверенным людям.\n\n<code>/rdp view ID</code> — просмотр\n<code>/rdp control ID</code> — управление\n<code>/rdp link view</code> или <code>/rdp link control</code> — одноразовая ссылка для передачи гостю\n<code>/rdp revoke ID</code> — закрыть доступ\n<code>/rdp link view 60</code> — просмотр на час\n<code>/rdp default 60</code> — время новых подключений\n<code>/rdp extend ID 30</code> — добавить 30 минут\n<code>/rdp list</code> — состояние\n<code>/rdp close</code> — закрыть всем\n\n"+d.list())
}

func (b *Bot) startDesktop(ctx context.Context) {
	origin := strings.TrimSuffix(os.Getenv("KARITA_DESKTOP_ORIGIN"), "/")
	if origin == "" {
		return
	}
	u, err := url.Parse(origin)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.String() != "https://"+u.Host {
		log.Print("[Desktop] invalid HTTPS origin")
		return
	}
	if _, err := os.Stat(filepath.Join(guestClient, "core/rfb.js")); err != nil {
		log.Print("[Desktop] noVNC unavailable")
		return
	}
	ln, err := net.Listen("tcp", desktopListen)
	if err != nil {
		log.Print("[Desktop] listener unavailable")
		return
	}
	d := &b.desktops
	d.mu.Lock()
	d.settingsFile = "/opt/superbot/desktop-minutes"
	if raw, err := os.ReadFile(d.settingsFile); err == nil {
		d.defaultDuration = parseMinutes(strings.TrimSpace(string(raw)))
	}
	d.origin = origin
	d.grants = make(map[int64]*desktopGrant)
	d.mu.Unlock()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Robots-Tag", "noindex, nofollow")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'self' 'unsafe-inline'; connect-src 'self' wss://"+u.Host+"; img-src 'self' blob: data:; style-src 'unsafe-inline'; frame-ancestors 'none'; base-uri 'none'")
		w.Write(guestHTML)
	})
	files := http.FileServer(http.Dir(guestClient))
	for _, prefix := range []string{"GET /core/", "GET /vendor/"} {
		mux.HandleFunc(prefix, func(w http.ResponseWriter, r *http.Request) {
			if !strings.HasSuffix(r.URL.Path, ".js") {
				http.NotFound(w, r)
				return
			}
			files.ServeHTTP(w, r)
		})
	}
	slots := make(chan struct{}, 12)
	mux.HandleFunc("GET /session", func(w http.ResponseWriter, r *http.Request) {
		select {
		case slots <- struct{}{}:
			defer func() { <-slots }()
		default:
			http.Error(w, "busy", 429)
			return
		}
		b.guestSocket(w, r, origin)
	})
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 30 * time.Second, WriteTimeout: 20 * time.Second, MaxHeaderBytes: 16384}
	go func() {
		<-ctx.Done()
		srv.Close()
		d.mu.Lock()
		defer d.mu.Unlock()
		for _, g := range d.grants {
			if g.cancel != nil {
				g.cancel()
			}
		}
		d.origin = ""
		d.grants = nil
	}()
	go func() {
		if err := srv.Serve(ln); err != nil && err != http.ErrServerClosed {
			log.Print("[Desktop] service stopped")
		}
	}()
}

func (b *Bot) guestSocket(w http.ResponseWriter, r *http.Request, origin string) {
	upgrader := websocket.Upgrader{CheckOrigin: func(req *http.Request) bool { return req.Header.Get("Origin") == origin }}
	ws, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer ws.Close()
	ws.SetReadLimit(128)
	ws.SetReadDeadline(time.Now().Add(8 * time.Second))
	kind, token, err := ws.ReadMessage()
	if err != nil || kind != websocket.TextMessage {
		return
	}
	id, mode, ctx := b.desktops.claim(string(token))
	if ctx == nil {
		return
	}
	// Only cancel this grant. A newer invitation may already have replaced it.
	defer b.desktops.finish(id, ctx)
	if !b.studioCanUse(id) {
		return
	}
	ws.SetReadLimit(1 << 20)
	ws.SetReadDeadline(time.Time{})
	stop := context.AfterFunc(ctx, func() { ws.Close() })
	defer stop()
	if err := ws.WriteMessage(websocket.TextMessage, []byte(mode)); err != nil {
		return
	}
	var writeMu sync.Mutex
	write := func(kind int, data []byte) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		ws.SetWriteDeadline(time.Now().Add(10 * time.Second))
		return ws.WriteMessage(kind, data)
	}
	if r.URL.Query().Get("clock") == "1" {
		go b.desktops.sendClock(id, ctx, write)
	}
	cmd := exec.CommandContext(ctx, bridge, fmt.Sprintf("timeout %d python3 /workspace/.karita-rdp/guest.py %s", int(maxSession.Seconds())+10, mode))
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return
	}
	if err = cmd.Start(); err != nil {
		return
	}
	log.Printf("[Desktop] start user=%d mode=%s", id, mode)
	go func() {
		defer stdin.Close()
		for {
			kind, r, err := ws.NextReader()
			if err != nil || kind != websocket.BinaryMessage {
				break
			}
			if _, err = io.Copy(stdin, r); err != nil {
				break
			}
		}
		b.desktops.finish(id, ctx)
	}()
	buf := make([]byte, 64*1024)
	for {
		n, err := stdout.Read(buf)
		if n > 0 {
			if write(websocket.BinaryMessage, buf[:n]) != nil {
				break
			}
		}
		if err != nil {
			break
		}
	}
	b.desktops.finish(id, ctx)
	cmd.Wait()
	log.Printf("[Desktop] end user=%d", id)
}

func (d *desktopAccess) finish(id int64, ctx context.Context) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if g := d.grants[id]; g != nil && g.ctx == ctx && g.cancel != nil {
		g.cancel()
		delete(d.grants, id)
	}
}
