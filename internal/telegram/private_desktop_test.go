package telegram

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"vpsbot/internal/auth"
)

func TestPrivateDeskPermissions(t *testing.T) {
	b := panelFixture(t)
	d := &b.desktops
	defer d.revokeAll()
	for _, pair := range [][2]int64{{2, 2}, {1, -5}, {2, 1}} {
		pressPanel(b, pair[0], pair[1], "k:desk:2")
	}
	if b.approval.token != "" || d.invite(2, "desk") {
		t.Fatal("untrusted grant")
	}
	pressPanel(b, 1, 1, "k:pass:1:desk:60")
	if b.approval.token != "" {
		t.Fatal("desk for bearer link")
	}
	pressPanel(b, 1, 1, "k:desk:2")
	if len(d.grants) != 0 {
		t.Fatal("missing confirmation")
	}
	pressPanel(b, 1, 1, "k:yes:"+b.approval.token)
	if d.grants[2] == nil || d.grants[2].seat != 1 {
		t.Fatal("missing seat 1")
	}
	if !d.issue(3, "desk", time.Hour, true) || d.grants[3].seat != 2 {
		t.Fatal("missing seat 2")
	}
	start := func(id int64) context.Context {
		link, _ := d.link(id)
		_, mode, ctx := d.claim(strings.Split(link, "#")[1])
		if ctx == nil || mode != "desk" {
			t.Fatal("login")
		}
		return ctx
	}
	first, second := start(2), start(3)
	if d.issue(4, "desk", time.Hour, true) || first.Err() != nil || second.Err() != nil {
		t.Fatal("desk taken from another member")
	}
	d.finish(2, first)
	if d.issue(4, "desk", time.Hour, true) {
		t.Fatal("stole idle reservation")
	}
	if !d.extend(2, "", time.Minute) {
		t.Fatal("could not extend")
	}
	d.revoke(2)
	if !d.issue(4, "desk", time.Hour, true) || d.grants[4].seat != 1 || second.Err() != nil {
		t.Fatal("wrong seat released")
	}
	d.revokeAll()
	if second.Err() == nil {
		t.Fatal("revoke all")
	}
}

func TestDeskExpiresWhileDisconnected(t *testing.T) {
	d := testDesktop()
	defer d.revokeAll()
	d.issue(2, "desk", time.Minute, true)
	d.mu.Lock()
	g := d.grants[2]
	g.until = time.Now().Add(60 * time.Millisecond)
	g.expiry.Reset(time.Until(g.until))
	d.mu.Unlock()
	limit := time.Now().Add(2 * time.Second)
	for d.durationFor(2) > 0 && time.Now().Before(limit) {
		time.Sleep(10 * time.Millisecond)
	}
	if d.durationFor(2) > 0 {
		t.Fatal("idle desk not released")
	}
}

func TestPrivateDesksLive(t *testing.T) {
	if os.Getenv("KARITA_LIVE_DESKS_TEST") != "1" {
		t.Skip("requires desk.py on the cloud desktop")
	}
	b := panelFixture(t)
	d := &b.desktops
	defer d.revokeAll()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { b.guestSocket(w, r, d.origin) }))
	defer srv.Close()
	const a, bid int64 = 900000000000000001, 900000000000000002
	for _, id := range []int64{a, bid} {
		if err := b.auth.AddUser(id, "", auth.RoleUser); err != nil {
			t.Fatal(err)
		}
		if !d.issue(id, "desk", time.Hour, true) {
			t.Fatal("seat")
		}
	}
	open := func(id int64, seat int) *websocket.Conn {
		link, _ := d.link(id)
		if link == "" {
			t.Fatal("link unavailable")
		}
		ws, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http"), http.Header{"Origin": []string{d.origin}})
		if err != nil {
			t.Fatal(err)
		}
		ws.SetReadDeadline(time.Now().Add(50 * time.Second))
		ws.WriteMessage(websocket.TextMessage, []byte(strings.Split(link, "#")[1]))
		approveLogin(t, b, ws, id)
		for _, expected := range []string{fmt.Sprintf("desk%d", seat), "RFB 003.008\n"} {
			if _, v, err := ws.ReadMessage(); err != nil || string(v) != expected {
				ws.Close()
				t.Fatal("handshake", err)
			}
		}
		return ws
	}
	verify := func(ws *websocket.Conn) {
		ws.WriteMessage(websocket.BinaryMessage, []byte("RFB 003.008\n"))
		if _, v, err := ws.ReadMessage(); err != nil || len(v) < 2 || v[0] != 1 || v[1] != 1 {
			t.Fatal("RFB handshake", err)
		}
	}
	first := open(a, 1)
	defer first.Close()
	second := open(bid, 2)
	defer second.Close()
	verify(first)
	d.mu.Lock()
	server := d.grants[a].desk
	d.mu.Unlock()
	first.Close()
	timeout := time.Now().Add(4 * time.Second)
	for {
		d.mu.Lock()
		ok := d.grants[a].ctx == nil
		d.mu.Unlock()
		if ok {
			break
		}
		if time.Now().After(timeout) {
			t.Fatal("did not release viewer")
		}
		time.Sleep(40 * time.Millisecond)
	}
	next := open(a, 1)
	defer next.Close()
	verify(next)
	d.mu.Lock()
	same := d.grants[a].desk == server && server != nil
	d.mu.Unlock()
	if !same {
		t.Fatal("desk restarted on reconnect")
	}
	d.revoke(a)
	verify(second)
}
