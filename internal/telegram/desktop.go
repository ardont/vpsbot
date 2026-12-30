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
	tailnetListen = "127.0.0.1:41488"
	guestClient   = "/opt/karita-cloud/novnc"
	invitationTTL = 5 * time.Minute
	sessionTTL    = 15 * time.Minute
	maxSession    = 24 * time.Hour
)

//go:embed guest.html
var guestHTML []byte

// A personal pass survives disconnects until its fixed deadline. Each link still admits one connection.
type desktopGrant struct {
	mode, token, revision string
	tailnet               bool
	seat                  int
	login                 *loginChallenge
	desk                  *deskServer
	expiry                *time.Timer
	duration              time.Duration
	repeat                bool
	tokenUntil            time.Time
	changed               chan struct{}
	until                 time.Time
	cancel                context.CancelFunc
	ctx                   context.Context
}

type desktopAccess struct {
	mu              sync.Mutex
	origin          string
	tailnetOrigin   string
	grants          map[int64]*desktopGrant
	defaultDuration time.Duration
	settingsFile    string
}

func (d *desktopAccess) revoke(id int64) { d.stopRevision(id, "") }
func (d *desktopAccess) stopRevision(id int64, rev string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if g := d.grants[id]; g != nil && (rev == "" || g.revision == rev) {
		g.close()
		delete(d.grants, id)
	}
}

func (d *desktopAccess) revokeAll() {
	d.mu.Lock()
	defer d.mu.Unlock()
	for id, g := range d.grants {
		g.close()
		delete(d.grants, id)
	}
}

func (d *desktopAccess) invite(id int64, mode string) bool {
	return d.inviteFor(id, mode, d.defaultTime())
}

func (d *desktopAccess) inviteFor(id int64, mode string, duration time.Duration) bool {
	return d.issue(id, mode, duration, false)
}

func (d *desktopAccess) issue(id int64, mode string, duration time.Duration, repeat bool) bool {
	return d.issueOn(id, mode, duration, repeat, false)
}

func (d *desktopAccess) issueOn(id int64, mode string, duration time.Duration, repeat, tailnet bool) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if duration < time.Minute || duration > maxSession || d.routeLocked(tailnet) == "" || id <= 0 || (mode != "view" && mode != "control" && !(isDesk(mode) && repeat)) {
		return false
	}
	rev := newSecret()
	if rev == "" {
		return false
	}
	seat := 0
	if isDesk(mode) {
		seat = d.freeSeat(id, mode)
		mode = "desk"
		if seat == 0 {
			return false
		}
	}
	if old := d.grants[id]; old != nil {
		old.close()
	}
	ttl := invitationTTL
	if repeat {
		ttl = duration
	}
	g := freshGrant(mode, rev, duration, ttl, repeat)
	g.tailnet = tailnet
	d.grants[id] = g
	if seat != 0 {
		g.seat = seat
		g.expiry = time.AfterFunc(time.Until(g.until), func() { d.expireDesk(id, g) })
	}
	return true
}

func freshGrant(mode, rev string, duration, ttl time.Duration, repeat bool) *desktopGrant {
	return &desktopGrant{revision: rev[:16], mode: mode, duration: duration, repeat: repeat, changed: make(chan struct{}, 1), until: time.Now().Add(ttl)}
}

func (d *desktopAccess) link(id int64) (string, string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.linkLocked(id)
}

func (d *desktopAccess) linkLocked(id int64) (string, string) {
	g := d.grants[id]
	if g == nil || d.routeLocked(g.tailnet) == "" || g.ctx != nil || !time.Now().Before(g.until) {
		return "", ""
	}
	g.tokenUntil = time.Now().Add(invitationTTL)
	if g.until.Before(g.tokenUntil) {
		g.tokenUntil = g.until
	}
	g.token = newSecret()
	if g.token == "" {
		return "", ""
	}
	return d.routeLocked(g.tailnet) + "/#" + g.token, g.mode
}

// Reserve the link while SSH starts. Only a valid desktop handshake spends it.
func (d *desktopAccess) reserve(token, origin string) (int64, string, context.Context) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(token) != 48 || origin == "" {
		return 0, "", nil
	}
	for id, g := range d.grants {
		now := time.Now()
		if g.token != token || d.routeLocked(g.tailnet) != origin || g.ctx != nil || !now.Before(g.tokenUntil) || !now.Before(g.until) {
			continue
		}
		g.ctx, g.cancel = context.WithCancel(context.Background())
		return id, g.mode, g.ctx
	}
	return 0, "", nil
}

func (d *desktopAccess) activate(id int64, ctx context.Context) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	g := d.grants[id]
	now := time.Now()
	if g == nil || g.ctx != ctx || ctx.Err() != nil || g.token == "" || !now.Before(g.tokenUntil) || !now.Before(g.until) {
		return false
	}
	rev := newSecret()
	if rev == "" {
		return false
	}
	g.revision = rev[:16]
	g.token = ""
	if !g.repeat {
		g.until = now.Add(g.duration)
	}
	go d.watchGrant(id, g, ctx)
	return true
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
		if g.repeat {
			state = "повторные входы до " + g.until.In(moscow).Format("02.01 15:04 МСК")
		} else if g.cancel != nil {
			state = "до " + g.until.In(moscow).Format("15:04 МСК")
		}
		label := fmt.Sprintf("<code>%d</code>", id)
		if id < 0 {
			label = "Мой вход"
		}
		lines = append(lines, fmt.Sprintf("• %s · %s · %s", label, modeLabel(g.mode)+" · "+routeLabel(g.tailnet), state))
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
		case "vpn":
			b.ownerLinkOn(id, true)
			return
		case "direct":
			b.directHelp(id, 0)
			return
		case "me":
			b.ownerLink(id)
			return
		case "desk", "desk1", "desk2":
			if len(args) == 3 {
				target, err := strconv.ParseInt(args[1], 10, 64)
				if err == nil && target > 0 && target != id && b.studioCanUse(target) && parseMinutes(args[2]) > 0 {
					b.askAccess(id, 0, target, args[0], parseMinutes(args[2]), true)
					return
				}
			}
			b.sendText(id, "Для личного стола укажите ID участника и срок в минутах. Пример <code>/rdp desk 123456 60</code>.")
			return
		case "pass":
			if len(args) == 4 {
				target, err := strconv.ParseInt(args[2], 10, 64)
				if err == nil && target > 0 && target != id && b.studioCanUse(target) && (args[1] == "view" || args[1] == "control") && parseMinutes(args[3]) > 0 {
					b.askAccess(id, 0, target, args[1], parseMinutes(args[3]), true)
					return
				}
			}
			b.sendText(id, "Для повторных входов укажите режим, ID участника и срок в минутах. Пример <code>/rdp pass view 123456 60</code>.")
			return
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
		b.guestLink(id, args[1], duration, false)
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
		b.grantMember(id, target, args[0], duration, false)
		return
	}
	if !owner {
		if len(args) > 0 {
			b.sendText(id, "Напишите /rdp без параметров, чтобы получить свою ссылку.")
			return
		}
		b.memberLink(id, "")
		return
	}
	b.sendText(id, "<b>Рабочие столы</b>\nГость увидит ваши открытые окна. Управление даёт доступ к файлам и терминалу agent. Выдавайте его только доверенным людям.\n\n<code>/rdp me</code> — открыть самому\n<code>/rdp vpn</code> — только Tailscale\n<code>/rdp direct</code> — напрямую с ноутбука\n<code>/rdp desk ID 60</code> — отдельный стол на час\n<code>/rdp pass view ID 60</code> — повторные входы на час\n<code>/rdp view ID</code> — просмотр\n<code>/rdp control ID</code> — управление\n<code>/rdp link view</code> или <code>/rdp link control</code> — одноразовая ссылка для передачи гостю\n<code>/rdp revoke ID</code> — закрыть доступ\n<code>/rdp link view 60</code> — просмотр на час\n<code>/rdp default 60</code> — время новых подключений\n<code>/rdp extend ID 30</code> — добавить 30 минут\n<code>/rdp list</code> — состояние\n<code>/rdp close</code> — закрыть всем\n\n"+d.list())
}

func (b *Bot) guestLink(id int64, mode string, duration time.Duration, tailnet bool) {
	d := &b.desktops
	if !d.issueOn(id, mode, duration, false, tailnet) {
		b.sendText(id, "Проверьте режим и состояние /rdp.")
		return
	}
	link, mode := d.link(id)
	if link == "" {
		b.sendText(id, "Не удалось создать ссылку.")
		return
	}
	msg := tgbotapi.NewMessage(id, fmt.Sprintf("Гостевой вход · %s · %s. Передача файлов через буфер выключена. Для собственного входа с файлами отправьте /rdp me.\n\nГость сообщит вам число со страницы. Отправьте его Карите, только если ожидаете этого гостя. Вход в течение 5 минут, сеанс %s. В режиме control доступны терминал и файлы. Отозвать — /rdp revoke %d\n%s", modeLabel(mode), routeLabel(tailnet), durationLabel(duration), id, link))
	msg.DisableWebPagePreview = true
	msg.ReplyMarkup = tgbotapi.NewInlineKeyboardMarkup(row(tgbotapi.NewInlineKeyboardButtonURL("Гостевая ссылка", link)), row(btn("🖥 Мой экран с файлами", "k:self")))
	if _, err := b.api.Send(msg); err != nil {
		d.revoke(id)
	}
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
	// Only the dedicated loopback listener may consume private invitations.
	// Host, Origin and forwarding headers are controlled by the requester.
	var private net.Listener
	privateOrigin := ""
	if os.Getenv("KARITA_DESKTOP_TAILNET") == "1" && u.Port() != "11443" {
		private, err = net.Listen("tcp", tailnetListen)
		if err != nil {
			log.Print("[Desktop] private listener unavailable")
		} else {
			privateOrigin = "https://" + net.JoinHostPort(u.Hostname(), "11443")
		}
	}
	d := &b.desktops
	d.mu.Lock()
	d.settingsFile = "/opt/superbot/desktop-minutes"
	if raw, err := os.ReadFile(d.settingsFile); err == nil {
		d.defaultDuration = parseMinutes(strings.TrimSpace(string(raw)))
	}
	d.origin, d.tailnetOrigin = origin, privateOrigin
	d.grants = make(map[int64]*desktopGrant)
	d.mu.Unlock()
	slots := make(chan struct{}, 12)
	serve := func(listener net.Listener, address string) *http.Server {
		srv := b.desktopServer(address, slots)
		go func() {
			if err := srv.Serve(listener); err != nil && err != http.ErrServerClosed {
				log.Print("[Desktop] service stopped")
			}
		}()
		return srv
	}
	publicServer := serve(ln, origin)
	var privateServer *http.Server
	if private != nil {
		privateServer = serve(private, privateOrigin)
	}
	go func() {
		<-ctx.Done()
		publicServer.Close()
		if privateServer != nil {
			privateServer.Close()
		}
		d.mu.Lock()
		defer d.mu.Unlock()
		for _, g := range d.grants {
			g.close()
		}
		d.origin, d.tailnetOrigin = "", ""
		d.grants = nil
	}()
}

func (b *Bot) desktopServer(origin string, slots chan struct{}) *http.Server {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Robots-Tag", "noindex, nofollow")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'self' 'unsafe-inline'; connect-src 'self' wss://"+strings.TrimPrefix(origin, "https://")+"; img-src 'self' blob: data:; style-src 'unsafe-inline'; frame-ancestors 'none'; base-uri 'none'")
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
	return &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 30 * time.Second, WriteTimeout: 20 * time.Second, MaxHeaderBytes: 16384}
}

func (b *Bot) guestSocket(w http.ResponseWriter, r *http.Request, origin string) {
	b.serveGuest(w, r, origin, bridge)
}

func (b *Bot) serveGuest(w http.ResponseWriter, r *http.Request, origin, executable string) {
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
	reject := func(code int, reason string) {
		_ = ws.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(code, reason), time.Now().Add(time.Second))
	}
	id, mode, ctx := b.desktops.reserve(string(token), origin)
	if ctx == nil {
		reject(4001, "invalid")
		return
	}
	defer b.desktops.finish(id, ctx)
	account := id
	if id < 0 && b.cfg != nil && -id == b.cfg.TelegramAdminID {
		account = -id
	}
	if !b.studioCanUse(account) {
		b.desktops.stopRevision(id, "")
		reject(4001, "invalid")
		return
	}
	if !b.verifySocket(ws, id, account, ctx) {
		b.desktops.finish(id, ctx)
		reject(4004, "unconfirmed")
		return
	}
	ws.SetReadLimit(1 << 20)
	ws.SetReadDeadline(time.Time{})
	offline := func() {
		b.desktops.finish(id, ctx)
		reject(4002, "unavailable")
		log.Print("[Desktop] bridge unavailable before RFB handshake")
	}
	command := fmt.Sprintf("timeout %d python3 /workspace/.karita-rdp/guest.py %s", int(maxSession.Seconds())+10, mode)
	if mode == "desk" {
		command, mode = b.desktops.deskConnection(id, ctx, executable)
		if command == "" {
			offline()
			return
		}
	}
	cmd := exec.CommandContext(ctx, executable, command)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		offline()
		return
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		stdin.Close()
		offline()
		return
	}
	if err = cmd.Start(); err != nil {
		offline()
		return
	}
	defer func() {
		b.desktops.finish(id, ctx)
		cmd.Wait()
	}()
	// Keep the one-time link usable when Codex is offline or SSH times out.
	startup := time.AfterFunc(45*time.Second, func() { stdout.Close() })
	var banner [12]byte
	_, err = io.ReadFull(stdout, banner[:])
	if !startup.Stop() || err != nil || string(banner[:]) != "RFB 003.008\n" {
		offline()
		return
	}
	if !b.desktops.activate(id, ctx) {
		reject(4001, "expired")
		return
	}
	stop := context.AfterFunc(ctx, func() {
		reject(4003, "closed")
		ws.Close()
	})
	defer stop()
	var writeMu sync.Mutex
	write := func(kind int, data []byte) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		ws.SetWriteDeadline(time.Now().Add(12 * time.Second))
		return ws.WriteMessage(kind, data)
	}
	if write(websocket.TextMessage, []byte(mode)) != nil || write(websocket.BinaryMessage, banner[:]) != nil {
		return
	}
	if r.URL.Query().Get("clock") == "1" {
		go b.desktops.sendClock(id, ctx, write)
	}
	web := r.URL.Query().Get("web") == "1" && b.desktopSearchAllowed(id, mode)
	if web && write(websocket.TextMessage, []byte("web:ready")) != nil {
		return
	}
	log.Printf("[Desktop] start user=%d mode=%s", id, mode)
	go func() {
		defer stdin.Close()
		folder := b.transferFolder(id, mode)
		var search desktopSearch
		var clipboard io.WriteCloser
		defer func() {
			if clipboard != nil {
				clipboard.Close()
			}
		}()
		for {
			kind, r, err := ws.NextReader()
			if err == nil && kind == websocket.TextMessage {
				input, readErr := io.ReadAll(r)
				if web && readErr == nil && len(input) <= 2052 && strings.HasPrefix(string(input), "web:") {
					search.start(ctx, b, id, mode, string(input[4:]), write)
					continue
				}
				line := clipLine(input)
				if line == nil && folder != "" {
					line = uploadLine(input)
				}
				if readErr != nil || line == nil || mode == "view" {
					break
				}
				if clipboard == nil {
					clipboard = openClip(ctx, executable, b.desktops.clipCommand(id, ctx), folder, write)
				}
				if clipboard == nil {
					write(websocket.TextMessage, []byte("clip:offline"))
					continue
				}
				if _, err = clipboard.Write(line); err != nil {
					clipboard.Close()
					clipboard = nil
					// Only retry a watch on a closed pipe. Never replay a file chunk.
					if len(line) == 0 {
						clipboard = openClip(ctx, executable, b.desktops.clipCommand(id, ctx), folder, write)
						if clipboard != nil {
							continue
						}
					}
					write(websocket.TextMessage, []byte("clip:offline"))
				}
				continue
			}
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
	log.Printf("[Desktop] end user=%d", id)
}

func (d *desktopAccess) finish(id int64, ctx context.Context) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if g := d.grants[id]; g != nil && g.ctx == ctx && g.cancel != nil {
		g.cancel()
		g.ctx, g.cancel, g.login = nil, nil, nil
		if (!g.repeat && g.token == "") || !time.Now().Before(g.until) {
			g.close()
			delete(d.grants, id)
		}
	}
}
