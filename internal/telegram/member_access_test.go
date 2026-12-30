package telegram

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tg "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"github.com/gorilla/websocket"
)

func TestPassLifecycle(t *testing.T) {
	b := panelFixture(t)
	d := &b.desktops
	defer d.revokeAll()
	for _, pair := range [][2]int64{{2, 2}, {1, -5}, {2, 1}} {
		pressPanel(b, pair[0], pair[1], "k:pass:2:control:60")
	}
	if b.approval.token != "" {
		t.Fatal("untrusted actor opened access")
	}
	pressPanel(b, 1, 1, "k:pass:2:view:60")
	if d.durationFor(2) != 0 {
		t.Fatal("unconfirmed pass")
	}
	pressPanel(b, 1, 1, "k:yes:"+b.approval.token)
	g := d.grants[2]
	if g == nil || !g.repeat || g.mode != "view" || g.duration != time.Hour {
		t.Fatal("missing pass")
	}
	end := g.until
	for _, pair := range [][2]int64{{3, 3}, {2, -5}, {2, 3}} {
		pressPanel(b, pair[0], pair[1], "rdp:new")
	}
	if g.token != "" {
		t.Fatal("cross-user link")
	}
	pressPanel(b, 2, 2, "rdp:new")
	token := g.token
	if token == "" || time.Until(g.tokenUntil) > invitationTTL {
		t.Fatal("missing or long-lived link")
	}
	pressPanel(b, 2, 2, "rdp:new")
	if _, _, ctx := d.claim(token); ctx != nil {
		t.Fatal("old link worked")
	}
	token = g.token
	_, mode, first := d.claim(token)
	if first == nil || mode != "view" {
		t.Fatal("failed first entry")
	}
	if _, _, ctx := d.claim(token); ctx != nil {
		t.Fatal("token replay")
	}
	pressPanel(b, 2, 2, "rdp:new")
	if first.Err() != nil {
		t.Fatal("normal request kicked active connection")
	}
	rev := g.revision
	pressPanel(b, 2, 2, "rdp:switch:"+rev)
	if first.Err() == nil || g.token == "" {
		t.Fatal("switch failed")
	}
	_, _, second := d.claim(g.token)
	if second == nil || !g.until.Equal(end) {
		t.Fatal("new login extended deadline")
	}
	d.finish(2, first)
	pressPanel(b, 2, 2, "rdp:switch:"+rev)
	if second.Err() != nil {
		t.Fatal("stale connection interrupted current one")
	}
	d.finish(2, second)
	if _, _, ctx := d.claim(token); ctx != nil {
		t.Fatal("used URL survived logout")
	}
	if !d.extend(2, "", 30*time.Minute) || !g.until.Equal(end.Add(30*time.Minute)) {
		t.Fatal("idle extension")
	}
	pressPanel(b, 2, 2, "rdp:new")
	_, _, third := d.claim(g.token)
	if third == nil {
		t.Fatal("re-entry")
	}
	pressPanel(b, 1, 1, "k:set:2:access:false")
	if third.Err() == nil || d.durationFor(2) != 0 {
		t.Fatal("pause did not revoke pass")
	}
}

func TestPassTimeoutAndCommand(t *testing.T) {
	b := panelFixture(t)
	d := &b.desktops
	defer d.revokeAll()
	args := []string{"pass", "control", "2", "90"}
	for _, id := range []int64{2, 1} {
		b.accessCommand(&IncomingMessage{Message: tg.Message{From: &tg.User{ID: id}, Chat: &tg.Chat{ID: id, Type: "private"}}}, "/rdp", args)
		if id != 1 && b.approval.token != "" {
			t.Fatal("non-owner pass")
		}
	}
	pressPanel(b, 1, 1, "k:yes:"+b.approval.token)
	g := d.grants[2]
	if g == nil || !g.repeat || g.mode != "control" || g.duration != 90*time.Minute {
		t.Fatal("command")
	}
	d.link(2)
	g.tokenUntil = time.Now().Add(-time.Second)
	if _, _, ctx := d.claim(g.token); ctx != nil {
		t.Fatal("expired URL")
	}
	g.until = time.Now().Add(220 * time.Millisecond)
	d.link(2)
	if !g.tokenUntil.Equal(g.until) {
		t.Fatal("token outlives grant")
	}
	_, _, ctx := d.claim(g.token)
	if ctx == nil {
		t.Fatal("valid pass denied")
	}
	select {
	case <-ctx.Done():
	case <-time.After(time.Second):
		t.Fatal("still connected after expiry")
	}
	d.finish(2, ctx)
	if link, _ := d.link(2); link != "" || d.extend(2, "", time.Minute) {
		t.Fatal("expired pass restored")
	}
}

func TestDesktopOfflineRetry(t *testing.T) {
	b := panelFixture(t)
	d := &b.desktops
	defer d.revokeAll()
	executable := filepath.Join(t.TempDir(), "desktop")
	script := func(body string) {
		if err := os.WriteFile(executable, []byte("#!/bin/sh\n"+body+"\n"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	script("exit 255")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { b.serveGuest(w, r, d.origin, executable) }))
	defer srv.Close()
	dial := func(token string) *websocket.Conn {
		ws, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http"), http.Header{"Origin": []string{d.origin}})
		if err != nil {
			t.Fatal(err)
		}
		ws.SetReadDeadline(time.Now().Add(4 * time.Second))
		if err = ws.WriteMessage(websocket.TextMessage, []byte(token)); err != nil {
			t.Fatal(err)
		}
		return ws
	}
	d.invite(2, "view")
	link, _ := d.link(2)
	token := strings.Split(link, "#")[1]
	expired := d.grants[2].tokenUntil
	for _, code := range []int{4002, 4001} {
		tok := token
		if code == 4001 {
			tok = strings.Repeat("x", 48)
		}
		ws := dial(tok)
		if code == 4002 {
			approveLogin(t, b, ws, 2)
		}
		_, _, err := ws.ReadMessage()
		ws.Close()
		if !websocket.IsCloseError(err, code) {
			t.Fatalf("expected %d, got %v", code, err)
		}
	}
	if !d.grants[2].tokenUntil.Equal(expired) {
		t.Fatal("outage reset link TTL")
	}
	script("printf 'RFB 003.008\\n'; exec cat")
	ws := dial(token)
	approveLogin(t, b, ws, 2)
	defer ws.Close()
	for i, expected := range []string{"view", "RFB 003.008\n"} {
		typ, data, err := ws.ReadMessage()
		if err != nil || typ != i+1 || string(data) != expected {
			t.Fatalf("retry %d: %s %v", i, data, err)
		}
	}
	ws2 := dial(token)
	defer ws2.Close()
	if _, _, err := ws2.ReadMessage(); !websocket.IsCloseError(err, 4001) {
		t.Fatal("replay", err)
	}
	d.revoke(2)
}

func TestPassRejectsInFlightRevocation(t *testing.T) {
	d := testDesktop()
	d.issue(2, "view", time.Minute, true)
	link, _ := d.link(2)
	token := strings.Split(link, "#")[1]
	_, _, ctx := d.reserve(token, d.origin)
	if ctx == nil {
		t.Fatal("reserve")
	}
	if _, _, other := d.reserve(token, d.origin); other != nil {
		t.Fatal("double reservation")
	}
	d.revoke(2)
	if ctx.Err() != context.Canceled || d.activate(2, ctx) {
		t.Fatal("admitted after revoke")
	}
}

func TestOwnerPersonalSlot(t *testing.T) {
	b := panelFixture(t)
	d := &b.desktops
	defer d.revokeAll()
	d.invite(1, "view")
	shared, _ := d.link(1)
	for _, who := range [][2]int64{{2, 2}, {1, -2}, {1, 2}} {
		pressPanel(b, who[0], who[1], "k:self")
	}
	if d.grants[-1] != nil || d.grants[-2] != nil {
		t.Fatal("untrusted self button")
	}
	pressPanel(b, 1, 1, "k:self")
	if d.grants[-1] == nil || d.grants[-1].token == "" {
		t.Fatal("missing private login")
	}
	if id, mode, ctx := d.claim(d.grants[-1].token); ctx == nil || mode != "control" || id != -1 {
		t.Fatal("private login")
	}
	if id, mode, ctx := d.claim(strings.Split(shared, "#")[1]); ctx == nil || id != 1 || mode != "view" {
		t.Fatal("shared invitation disturbed")
	}
}

func TestRepeatedGuestAndOwnerLive(t *testing.T) {
	if os.Getenv("KARITA_LIVE_GUEST_TEST") != "1" {
		t.Skip("requires configured guest machine")
	}
	b := panelFixture(t)
	d := &b.desktops
	defer d.revokeAll()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { b.guestSocket(w, r, d.origin) }))
	defer srv.Close()
	open := func(token, mode string) *websocket.Conn {
		ws, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http"), http.Header{"Origin": []string{d.origin}})
		if err != nil {
			t.Fatal(err)
		}
		ws.SetReadDeadline(time.Now().Add(50 * time.Second))
		ws.WriteMessage(websocket.TextMessage, []byte(token))
		if mode == "control" {
			approveLogin(t, b, ws, 1)
		} else {
			approveLogin(t, b, ws, 2)
		}
		for _, expected := range []string{mode, "RFB 003.008\n"} {
			if _, v, err := ws.ReadMessage(); err != nil || string(v) != expected {
				ws.Close()
				t.Fatal("handshake", err)
			}
		}
		return ws
	}
	b.ownerLink(1)
	admin := open(d.grants[-1].token, "control")
	defer admin.Close()
	d.issue(2, "view", time.Hour, true)
	end := d.grants[2].until
	for i := 0; i < 2; i++ {
		link, _ := d.link(2)
		if link == "" {
			t.Fatal("missing member link")
		}
		ws := open(strings.Split(link, "#")[1], "view")
		ws.Close()
		limit := time.Now().Add(4 * time.Second)
		for {
			d.mu.Lock()
			g := d.grants[2]
			ready := g != nil && g.ctx == nil && g.until == end && d.grants[-1] != nil && d.grants[-1].ctx != nil
			d.mu.Unlock()
			if ready {
				break
			}
			if time.Now().After(limit) {
				t.Fatal("member did not return to idle pass or owner disconnected")
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
}

func TestDesktopOwnerStartLink(t *testing.T) {
	b := panelFixture(t)
	defer b.desktops.revokeAll()
	start := func(user, chat int64, kind string) {
		b.handleMessage(&IncomingMessage{Message: tg.Message{
			From: &tg.User{ID: user}, Chat: &tg.Chat{ID: chat, Type: kind}, Text: "/start rdpme",
		}})
	}
	start(2, 2, "private")
	start(1, -3, "group")
	if len(b.desktops.grants) != 0 {
		t.Fatal("untrusted owner link")
	}
	start(1, 1, "private")
	if g := b.desktops.grants[-1]; g == nil || g.token == "" || g.mode != "control" {
		t.Fatal("owner link unavailable")
	}
}
