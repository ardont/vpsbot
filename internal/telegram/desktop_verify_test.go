package telegram

import (
	"context"
	tg "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"github.com/gorilla/websocket"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func approveLogin(t *testing.T, b *Bot, ws *websocket.Conn, account int64) {
	t.Helper()
	_, msg, err := ws.ReadMessage()
	parts := strings.Split(string(msg), ":")
	if err != nil || len(parts) != 5 || parts[0] != "verify" || len(parts[1]) != 6 {
		t.Fatal("missing verification step", err)
	}
	if ok, _ := b.desktops.confirm(account, parts[1]); !ok {
		t.Fatal("approval rejected")
	}
	if _, msg, err = ws.ReadMessage(); err != nil || string(msg) != "verified" {
		t.Fatal("wrong verification response", err)
	}
}

func TestVerifyFromPrivateChat(t *testing.T) {
	b := panelFixture(t)
	d := &b.desktops
	defer d.revokeAll()
	d.issue(2, "desk2", time.Hour, true)
	if d.grants[2].seat != 2 || d.issue(3, "desk2", time.Hour, true) || !d.issue(3, "desk1", time.Hour, true) {
		t.Fatal("seat selection")
	}
	link, _ := d.link(2)
	_, _, ctx := d.reserve(strings.Split(link, "#")[1], d.origin)
	if d.clipCommand(2, ctx) != "" {
		t.Fatal("clipboard before activation")
	}
	c := d.challenge(2, ctx)
	msg := &IncomingMessage{Message: tg.Message{From: &tg.User{ID: 2}, Chat: &tg.Chat{ID: 2, Type: "group"}}}
	if b.verifyDesktopMessage(msg, c.code) {
		t.Fatal("group accepted")
	}
	if ok, _ := d.confirm(3, c.code); ok {
		t.Fatal("other user")
	}
	msg.Chat.Type = "private"
	msg.ForwardDate = 1
	b.verifyDesktopMessage(msg, c.code)
	if len(c.approved) != 0 {
		t.Fatal("forward approved")
	}
	msg.ForwardDate = 0
	if !b.verifyDesktopMessage(msg, c.code) || len(c.approved) != 1 || !<-c.approved {
		t.Fatal("private login rejected")
	}
	if ok, _ := d.confirm(2, c.code); ok {
		t.Fatal("code replay")
	}
	d.finish(2, ctx)
	link, _ = d.link(2)
	_, _, ctx = d.reserve(strings.Split(link, "#")[1], d.origin)
	c = d.challenge(2, ctx)
	c.until = time.Now().Add(-1 * time.Second)
	if ok, _ := d.confirm(2, c.code); ok {
		t.Fatal("expired code")
	}
	d.finish(2, ctx)
	d.issue(2, "view", time.Minute, true)
	link, _ = d.link(2)
	_, _, ctx = d.reserve(strings.Split(link, "#")[1], d.origin)
	c = d.challenge(2, ctx)
	for range 3 {
		d.confirm(2, "000000")
	}
	if ok, _ := d.confirm(2, c.code); ok || d.activate(2, ctx) {
		t.Fatal("attempt limit")
	}
	if d.clipCommand(2, context.Background()) != "" {
		t.Fatal("foreign context")
	}
}
func TestDesktopVerifyIsMandatory(t *testing.T) {
	b := panelFixture(t)
	d := &b.desktops
	defer d.revokeAll()
	d.invite(2, "view")
	link, _ := d.link(2)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { b.serveGuest(w, r, d.origin, "/bin/false") }))
	defer srv.Close()
	ws, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http"), http.Header{"Origin": []string{d.origin}})
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close()
	ws.SetReadDeadline(time.Now().Add(4 * time.Second))
	ws.WriteMessage(websocket.TextMessage, []byte(strings.Split(link, "#")[1]))
	_, msg, err := ws.ReadMessage()
	if err != nil || !strings.HasPrefix(string(msg), "verify:") {
		t.Fatal("no verification")
	}
	d.revoke(2)
	if _, _, err := ws.ReadMessage(); !websocket.IsCloseError(err, 4004) {
		t.Fatal("no cancellation", err)
	}
}
func TestClipSafety(t *testing.T) {
	if string(clipLine([]byte("clip:\"Привет 🌎\""))) != "\"Привет 🌎\"\n" {
		t.Fatal("unicode")
	}
	for _, bad := range []string{"test", "clip:1", "clip:true", "clip:\"a\"\nnull", "clip:\"" + strings.Repeat("x", 262145) + "\""} {
		if clipLine([]byte(bad)) != nil {
			t.Fatal("malformed frame")
		}
	}
	d := testDesktop()
	defer d.revokeAll()
	d.invite(2, "view")
	link, _ := d.link(2)
	_, _, ctx := d.claim(strings.Split(link, "#")[1])
	if d.clipCommand(2, ctx) != "" {
		t.Fatal("clipboard in view mode")
	}
}

func TestNewOwnerLinkCancelsConfirmation(t *testing.T) {
	b := panelFixture(t)
	d := &b.desktops
	defer d.revokeAll()
	b.ownerLink(1)
	_, _, ctx := d.reserve(d.grants[-1].token, d.origin)
	c := d.challenge(-1, ctx)
	b.ownerLink(1)
	if ok, _ := d.confirm(1, c.code); ok || ctx.Err() == nil {
		t.Fatal("stale confirmation")
	}
	_, _, ctx = d.reserve(d.grants[-1].token, d.origin)
	c = d.challenge(-1, ctx)
	if ok, _ := d.confirm(1, c.code); !ok {
		t.Fatal("owner confirmation")
	}
}

func TestDeskPickerAndGPT(t *testing.T) {
	b := panelFixture(t)
	defer b.desktops.revokeAll()
	pressPanel(b, 1, 1, "k:desk2:2")
	pressPanel(b, 1, 1, "k:pass:2:desk2:120")
	pressPanel(b, 1, 1, "k:yes:"+b.approval.token)
	g := b.desktops.grants[2]
	if g == nil || g.seat != 2 || g.duration != 2*time.Hour {
		t.Fatal("wrong seat or duration")
	}
	t.Setenv("KARITA_OWNER_IMAGES", "1")
	b.askGPTImage(1, 1)
	if b.userPending[1] != "st_gpt" {
		t.Fatal("owner prompt missing")
	}
	b.askGPTImage(-1, 2)
	if b.userPending[2] != "" {
		t.Fatal("group image access")
	}
}
