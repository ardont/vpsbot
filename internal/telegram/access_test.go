package telegram

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"vpsbot/internal/auth"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"github.com/gorilla/websocket"
)

func testDesktop() *desktopAccess {
	return &desktopAccess{origin: "https://guest.example", grants: map[int64]*desktopGrant{}}
}

func (d *desktopAccess) claim(token string) (int64, string, context.Context) {
	id, mode, ctx := d.reserve(token, d.origin)
	if ctx == nil || !d.activate(id, ctx) {
		return 0, "", nil
	}
	return id, mode, ctx
}

func TestGuestOneTimeAndRevoke(t *testing.T) {
	d := testDesktop()
	if d.invite(2, "shell") || !d.invite(2, "view") {
		t.Fatal("mode")
	}
	if link, _ := d.link(3); link != "" {
		t.Fatal("cross user access")
	}
	link, _ := d.link(2)
	token := strings.TrimPrefix(link, d.origin+"/#")
	var count atomic.Int32
	var wg sync.WaitGroup
	claimed := make(chan context.Context, 20)
	for n := 0; n < 20; n++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			id, mode, ctx := d.claim(token)
			if ctx != nil {
				if id != 2 || mode != "view" {
					t.Error("wrong role")
				}
				count.Add(1)
				claimed <- ctx
			}
		}()
	}
	wg.Wait()
	if count.Load() != 1 {
		t.Fatal("one token must admit exactly one connection")
	}
	ctx := <-claimed
	if link, _ := d.link(2); link != "" {
		t.Fatal("reissue during session")
	}
	d.revoke(2)
	if ctx.Err() == nil {
		t.Fatal("revoke did not terminate active guest")
	}
}

func TestGuestExpiredAndReplaced(t *testing.T) {
	d := testDesktop()
	d.invite(2, "control")
	old, _ := d.link(2)
	newLink, _ := d.link(2)
	if _, _, ctx := d.claim(strings.Split(old, "#")[1]); ctx != nil {
		t.Fatal("old link worked")
	}
	d.grants[2].until = time.Now().Add(-time.Minute)
	if _, _, ctx := d.claim(strings.Split(newLink, "#")[1]); ctx != nil {
		t.Fatal("expired link worked")
	}
}

func TestGuestSocketRejectsWrongOriginAndToken(t *testing.T) {
	b := &Bot{}
	origin := "https://guest.example"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { b.guestSocket(w, r, origin) }))
	defer srv.Close()
	url := "ws" + strings.TrimPrefix(srv.URL, "http")
	if c, _, err := websocket.DefaultDialer.Dial(url, http.Header{"Origin": []string{"https://unrelated.example"}}); err == nil {
		c.Close()
		t.Fatal("origin accepted")
	}
	c, _, err := websocket.DefaultDialer.Dial(url, http.Header{"Origin": []string{origin}})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetReadDeadline(time.Now().Add(2 * time.Second))
	c.WriteMessage(websocket.TextMessage, []byte(strings.Repeat("a", 48)))
	if _, _, err = c.ReadMessage(); err == nil {
		t.Fatal("invalid token accepted")
	}
}

func TestOwnerOnlyAccessAndImageIsolation(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"ok":true,"result":{"id":1,"is_bot":true,"first_name":"test","message_id":1}}`)
	}))
	defer srv.Close()
	b := newTestStudioBot(t, srv, 1, 2, 3)
	b.desktops.origin = "https://guest.example"
	b.desktops.grants = map[int64]*desktopGrant{}
	call := func(sender int64, chat int64, kind, cmd string, args ...string) {
		msg := &IncomingMessage{Message: tgbotapi.Message{Chat: &tgbotapi.Chat{ID: chat, Type: kind}, From: &tgbotapi.User{ID: sender}}}
		b.accessCommand(msg, cmd, args)
	}
	for _, who := range []int64{2, 3, 4} {
		call(who, who, "private", "/models", "2", "both")
		call(who, who, "private", "/rdp", "control", "2")
	}
	call(1, -1, "group", "/models", "2", "both")
	call(1, -1, "group", "/rdp", "control", "2")
	if b.auth.ImageAccess(2) != "off" || len(b.desktops.grants) != 0 {
		t.Fatal("non-owner or group changed access")
	}
	call(1, 1, "private", "/rdp", "view", "2")
	if link, mode := b.desktops.link(2); link == "" || mode != "view" {
		t.Fatal("owner invite failed")
	}
	call(1, 1, "private", "/rdp", "revoke", "2")
	if len(b.desktops.grants) != 0 {
		t.Fatal("revoke failed")
	}
	call(1, 1, "private", "/models", "2", "openai")
	t.Setenv("GEMINI_API_KEY", "fake")
	if _, _, err := b.pickStudioProvider(2, "gemini"); err == nil {
		t.Fatal("provider escalation")
	}
	if p, _, err := b.pickStudioProvider(2, "openai"); err != nil || p != "openai" {
		t.Fatal("grant ignored")
	}
	call(1, 1, "private", "/models", "2", "off")
	if _, _, err := b.pickStudioProvider(2, "openai"); err == nil {
		t.Fatal("revocation ignored")
	}
}

func TestDeployRejectsUnconfirmedOrExpired(t *testing.T) {
	d := deployment{recipe: "never", code: "one", expires: time.Now().Add(-time.Second)}
	for _, args := range [][]string{{"confirm", "one"}, {"confirm", ""}, {"../shell"}, {"x;id"}, {"confirm", "one", "more"}} {
		if result := d.command(args); strings.Contains(result, "✅") || d.code != "" {
			t.Fatal("invalid deployment accepted")
		}
	}
}

// Opt in only on the gateway. No real bot token, users, public listener or screenshots.
func TestGuestGatewayLive(t *testing.T) {
	if os.Getenv("KARITA_LIVE_GUEST_TEST") != "1" {
		t.Skip("requires configured karita-cloud")
	}
	store, err := auth.NewStore(filepath.Join(t.TempDir(), "users.json"), 1)
	if err != nil {
		t.Fatal(err)
	}
	b := &Bot{auth: store}
	b.desktops.origin = "https://guest.example"
	b.desktops.grants = map[int64]*desktopGrant{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { b.guestSocket(w, r, b.desktops.origin) }))
	defer srv.Close()
	dial := func(token string) *websocket.Conn {
		ws, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http"), http.Header{"Origin": []string{b.desktops.origin}})
		if err != nil {
			t.Fatal(err)
		}
		ws.SetReadDeadline(time.Now().Add(45 * time.Second))
		if err = ws.WriteMessage(websocket.TextMessage, []byte(token)); err != nil {
			t.Fatal(err)
		}
		return ws
	}
	for _, mode := range []string{"view", "control"} {
		if !b.desktops.invite(1, mode) {
			t.Fatal("invite failed")
		}
		link, _ := b.desktops.link(1)
		token := strings.Split(link, "#")[1]
		ws := dial(token)
		approveLogin(t, b, ws, 1)
		defer ws.Close()
		if _, v, err := ws.ReadMessage(); err != nil || string(v) != mode {
			t.Fatal("mode", err)
		}
		_, banner, err := ws.ReadMessage()
		if err != nil || string(banner) != "RFB 003.008\n" {
			t.Fatal("no RFB banner", err)
		}
		if err = ws.WriteMessage(websocket.BinaryMessage, banner); err != nil {
			t.Fatal(err)
		}
		if _, v, err := ws.ReadMessage(); err != nil || len(v) < 2 || v[0] != 1 || v[1] != 1 {
			t.Fatal("RFB version negotiation", err)
		}
		second := dial(token)
		if _, _, err := second.ReadMessage(); err == nil {
			t.Fatal("replay accepted")
		}
		second.Close()
		b.desktops.revoke(1)
		ws.SetReadDeadline(time.Now().Add(4 * time.Second))
		if _, _, err := ws.ReadMessage(); !websocket.IsCloseError(err, websocket.CloseAbnormalClosure, websocket.CloseNormalClosure, 4003) {
			t.Fatalf("expected prompt revocation: %v", err)
		}
		ws.Close()
	}
}

func TestDeploymentConfirmsOnlyOnce(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "desktop")
	if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 0\n"), 0700); err != nil {
		t.Fatal(err)
	}
	var d deployment
	d.run(dir, []string{"desktop"})
	code := d.code
	if len(code) != 12 {
		t.Fatal("no code")
	}
	if !strings.HasPrefix(d.run(dir, []string{"confirm", code}), "✅") {
		t.Fatal("confirmed recipe failed")
	}
	if strings.HasPrefix(d.run(dir, []string{"confirm", code}), "✅") {
		t.Fatal("code replay")
	}
	d.run(dir, []string{"desktop"})
	code = d.code
	if err := os.Chmod(path, 0777); err != nil {
		t.Fatal(err)
	}
	if strings.HasPrefix(d.run(dir, []string{"confirm", code}), "✅") {
		t.Fatal("writable file allowed")
	}
}
