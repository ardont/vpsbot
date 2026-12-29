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
)

//go:embed guest.html
var guestHTML []byte

// A grant gives one Telegram user one redemption. Restarting invalidates all grants.
type desktopGrant struct {
	mode, token string
	until       time.Time
	cancel      context.CancelFunc
	ctx         context.Context
}

type desktopAccess struct {
	mu     sync.Mutex
	origin string
	grants map[int64]*desktopGrant
}

func (d *desktopAccess) revoke(id int64) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if g := d.grants[id]; g != nil {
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
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.origin == "" || id <= 0 || (mode != "view" && mode != "control") {
		return false
	}
	if old := d.grants[id]; old != nil && old.cancel != nil {
		old.cancel()
	}
	d.grants[id] = &desktopGrant{mode: mode, until: time.Now().Add(invitationTTL)}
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
			g.until = time.Now().Add(sessionTTL)
			ctx, cancel := context.WithDeadline(context.Background(), g.until)
			g.cancel = cancel
			g.ctx = ctx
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
		state := "ожидает входа"
		if g.cancel != nil {
			state = "подключён"
		}
		lines = append(lines, fmt.Sprintf("• <code>%d</code> · %s · %s · %d с", id, g.mode, state, int(time.Until(g.until).Seconds())))
	}
	sort.Strings(lines)
	if len(lines) == 0 {
		return "Активных приглашений и сеансов нет."
	}
	return strings.Join(lines, "\n")
}

func (b *Bot) desktopCommand(id int64, owner bool, args []string) {
	d := &b.desktops
	// The owner can also hand one temporary bearer link to a trusted person
	// without registering a Telegram account. It uses the owner's own slot.
	if owner && len(args) == 1 && args[0] == "close" {
		d.revokeAll()
		b.sendText(id, "Все приглашения и сеансы закрыты.")
		return
	}
	if owner && len(args) == 2 && args[0] == "link" {
		if !d.invite(id, args[1]) {
			b.sendText(id, "Проверьте режим и состояние /rdp.")
			return
		}
		link, mode := d.link(id)
		if link == "" {
			b.sendText(id, "Не удалось создать ссылку.")
			return
		}
		msg := tgbotapi.NewMessage(id, fmt.Sprintf("Общий экран · %s. Передайте только одному доверенному человеку. Вход в течение 5 минут, сеанс до 15 минут. В режиме control доступны терминал и файлы. Отозвать — /rdp revoke %d\n%s", mode, id, link))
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
		if !b.studioCanUse(target) || !d.invite(target, args[0]) {
			b.sendText(id, "Не удалось выдать доступ. Проверьте режим, регистрацию пользователя и состояние /rdp.")
			return
		}
		b.sendText(id, fmt.Sprintf("Доступ <b>%s</b> для <code>%d</code>. В течение 5 минут пользователь должен написать мне /rdp в личном чате и войти. Закрыть — <code>/rdp revoke %d</code>.", args[0], target, target))
		return
	}
	if !owner && len(args) == 0 {
		if link, mode := d.link(id); link != "" {
			label := "Только просмотр"
			if mode == "control" {
				label = "Управление общим рабочим столом"
			}
			msg := tgbotapi.NewMessage(id, label+". Сеанс до 15 минут. Не пересылайте эту одноразовую ссылку. Повторный /rdp заменяет ссылку до входа.\n"+link)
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
	b.sendText(id, "<b>Общий рабочий стол</b>\nГость увидит ваши открытые окна. Управление даёт доступ к файлам и терминалу agent. Выдавайте его только доверенным людям.\n\n<code>/rdp view ID</code> — просмотр\n<code>/rdp control ID</code> — управление\n<code>/rdp link view</code> или <code>/rdp link control</code> — одноразовая ссылка для передачи гостю\n<code>/rdp revoke ID</code> — закрыть доступ\n<code>/rdp list</code> — состояние\n<code>/rdp close</code> — закрыть всем\n\n"+d.list())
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
	cmd := exec.CommandContext(ctx, "/usr/local/bin/karita-cloud", "timeout 910 python3 /workspace/.karita-rdp/guest.py "+mode)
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
			ws.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if ws.WriteMessage(websocket.BinaryMessage, buf[:n]) != nil {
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
