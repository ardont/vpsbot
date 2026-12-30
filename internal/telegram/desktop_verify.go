package telegram

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/gorilla/websocket"
)

// The number only identifies this particular socket. Only the matching
// Telegram account can approve it, including for a forwarded invitation.
type loginChallenge struct {
	code     string
	until    time.Time
	approved chan bool
	errors   int
}

func (d *desktopAccess) challenge(id int64, ctx context.Context) *loginChallenge {
	d.mu.Lock()
	defer d.mu.Unlock()
	g := d.grants[id]
	if g == nil || g.ctx != ctx || ctx.Err() != nil || g.token == "" {
		return nil
	}
	n, err := rand.Int(rand.Reader, big.NewInt(900000))
	if err != nil {
		return nil
	}
	code := fmt.Sprint(n.Int64() + 100000)
	if other := d.grants[-id]; other != nil && other.login != nil && other.login.code == code {
		return nil
	}
	until := time.Now().Add(90 * time.Second)
	if g.tokenUntil.Before(until) {
		until = g.tokenUntil
	}
	if !time.Now().Before(until) {
		return nil
	}
	c := &loginChallenge{code: code, until: until, approved: make(chan bool, 1)}
	g.login = c
	return c
}

func (d *desktopAccess) confirm(account int64, code string) (bool, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	pending := false
	for _, slot := range []int64{account, -account} {
		g := d.grants[slot]
		if g == nil || g.login == nil || g.ctx == nil || g.ctx.Err() != nil || !time.Now().Before(g.login.until) {
			continue
		}
		pending = true
		if code == g.login.code {
			g.login.approved <- true
			g.login = nil
			return true, true
		}
	}
	if pending {
		for _, slot := range []int64{account, -account} {
			if g := d.grants[slot]; g != nil && g.login != nil {
				g.login.errors++
				if g.login.errors >= 3 {
					g.login.approved <- false
					g.login = nil
					g.token = ""
				}
			}
		}
	}
	return false, pending
}

func (b *Bot) verifyDesktopMessage(m *IncomingMessage, text string) bool {
	if m.Chat.Type != "private" || m.Chat.ID != m.From.ID || m.From.ID <= 0 || m.From.IsBot {
		return false
	}
	explicit := strings.HasPrefix(text, "/confirm ")
	code := strings.TrimSpace(strings.TrimPrefix(text, "/confirm "))
	if len(code) != 6 || strings.Trim(code, "0123456789") != "" {
		return false
	}
	if !b.studioCanUse(m.From.ID) || m.ForwardOrigin != nil || m.ForwardFrom != nil || m.ForwardFromChat != nil || m.ForwardDate != 0 {
		return true
	}
	ok, pending := b.desktops.confirm(m.From.ID, code)
	if ok {
		b.sendText(m.From.ID, "Вход подтверждён. Вернитесь в браузер. Если вы не открывали стол, немедленно закройте доступ через /rdp.")
	} else if pending || explicit {
		b.sendText(m.From.ID, "Число не подошло или время истекло. Проверьте страницу подключения. Для нового входа отправьте /rdp.")
	} else {
		return false
	}
	return true
}

func (b *Bot) verifySocket(ws *websocket.Conn, id, account int64, ctx context.Context) bool {
	c := b.desktops.challenge(id, ctx)
	if c == nil {
		return false
	}
	name, kind := "", "member"
	if b.api != nil {
		name = b.api.Self.UserName
	}
	if b.cfg != nil && id == b.cfg.TelegramAdminID {
		kind = "invite"
	}
	if id < 0 {
		kind = "owner"
	}
	ws.SetWriteDeadline(time.Now().Add(5 * time.Second))
	if ws.WriteMessage(websocket.TextMessage, []byte(fmt.Sprintf("verify:%s:%s:%s:%d", c.code, kind, name, int(time.Until(c.until).Seconds())+1))) != nil {
		return false
	}
	timer := time.NewTimer(time.Until(c.until))
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return false
	case ok := <-c.approved:
		if !ok || ctx.Err() != nil || !b.studioCanUse(account) {
			return false
		}
		ws.SetWriteDeadline(time.Now().Add(5 * time.Second))
		return ws.WriteMessage(websocket.TextMessage, []byte("verified")) == nil
	}
}

// Clipboard traffic uses a separate stream tied to the authenticated display.
func (d *desktopAccess) clipCommand(id int64, ctx context.Context) string {
	d.mu.Lock()
	defer d.mu.Unlock()
	g := d.grants[id]
	if g == nil || g.ctx != ctx || ctx.Err() != nil || g.token != "" || !time.Now().Before(g.until) {
		return ""
	}
	if g.mode == "control" {
		return "cd /workspace/.karita-rdp && DISPLAY=:77 XAUTHORITY=$PWD/Xauthority python3 -I clipboard.py --remote"
	}
	if g.mode == "desk" && g.desk != nil {
		return deskProgram + "clip " + g.desk.name
	}
	return ""
}

var folderName = regexp.MustCompile("^[A-Za-z0-9_]{1,40}$")

// Anonymous or shared guests never participate in automatic file transfers.
func (b *Bot) transferFolder(id int64, mode string) string {
	account := id
	if id < 0 && b.cfg != nil && -id == b.cfg.TelegramAdminID && mode == "control" {
		account = -id
	} else if id <= 0 || (mode != "desk1" && mode != "desk2") {
		return ""
	}
	label := "user"
	if u := b.auth.GetUser(account); u != nil && folderName.MatchString(u.Username) {
		label = u.Username
	}
	return label + "-" + strconv.FormatInt(account, 10)
}

// Only the desktop picker may choose a source. Never accept a path over the wire.
// Profile assignment is written once by the gateway and cannot be changed by JS.
func uploadLine(raw []byte) []byte {
	if !strings.HasPrefix(string(raw), "clip:{") || len(raw) > 67000 {
		return nil
	}
	var op struct {
		F    string
		Name string
		Size int64
		Data string
	}
	if json.Unmarshal(raw[5:], &op) != nil {
		return nil
	}
	var frame map[string]any
	switch op.F {
	case "start":
		if op.Name == "" || len(op.Name) > 210 || op.Size < 0 || op.Size > 32<<20 || strings.HasPrefix(op.Name, ".") || strings.ContainsAny(op.Name, "/\\\x00") {
			return nil
		}
		frame = map[string]any{"f": "start", "name": op.Name, "size": op.Size}
	case "chunk":
		if len(op.Data) == 0 || len(op.Data) > 65536 {
			return nil
		}
		frame = map[string]any{"f": "chunk", "data": op.Data}
	case "pick", "open":
		if string(raw) != `clip:{"f":"`+op.F+`"}` {
			return nil
		}
		frame = map[string]any{"f": op.F}
	case "end", "abort":
		frame = map[string]any{"f": op.F}
	default:
		return nil
	}
	out, _ := json.Marshal(frame)
	return append(out, '\n')
}

func openClip(ctx context.Context, executable, command, folder string, write func(int, []byte) error) io.WriteCloser {
	if command == "" {
		return nil
	}
	cmd := exec.CommandContext(ctx, executable, command)
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil
	}
	out, err := cmd.StdoutPipe()
	if err != nil || cmd.Start() != nil {
		in.Close()
		return nil
	}
	go func() {
		sc := bufio.NewScanner(out)
		sc.Buffer(nil, 2<<20)
		for sc.Scan() {
			if !json.Valid(sc.Bytes()) || write(websocket.TextMessage, append([]byte("clip:"), sc.Bytes()...)) != nil {
				break
			}
		}
		in.Close()
		cmd.Wait()
		if ctx.Err() == nil {
			write(websocket.TextMessage, []byte("clip:offline"))
		}
	}()
	if folder != "" {
		if err := json.NewEncoder(in).Encode(map[string]string{"f": "profile", "name": folder}); err != nil {
			in.Close()
			return nil
		}
	}
	return in
}

func clipLine(raw []byte) []byte {
	if !strings.HasPrefix(string(raw), "clip:") {
		return nil
	}
	payload := raw[5:]
	if string(payload) == "watch" {
		return []byte{}
	}
	if string(payload) == "null" {
		return []byte("null\n")
	}
	var text string
	if json.Unmarshal(payload, &text) != nil || len(text) > 256*1024 || strings.ContainsRune(text, 0) {
		return nil
	}
	line, _ := json.Marshal(text)
	return append(line, '\n')
}
