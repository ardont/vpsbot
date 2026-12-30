package telegram

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestDesktopTailnetApproval(t *testing.T) {
	b := panelFixture(t)
	d := &b.desktops
	defer d.revokeAll()
	pressPanel(b, 1, 1, "k:selfvpn")
	if len(d.grants) != 0 || d.issueOn(2, "control", time.Hour, true, true) {
		t.Fatal("private access fell back to the public endpoint")
	}
	d.tailnetOrigin = "https://guest.example:11443"
	pressPanel(b, 2, 2, "k:selfvpn")
	pressPanel(b, 1, -3, "k:selfvpn")
	if len(d.grants) != 0 {
		t.Fatal("owner login from another chat")
	}
	pressPanel(b, 1, 1, "k:selfvpn")
	if g := d.grants[-1]; g == nil || !g.tailnet || g.token == "" {
		t.Fatal("no private owner link")
	}
	pressPanel(b, 1, 1, "k:pass:2:desk1:60")
	token := b.approval.token
	pressPanel(b, 2, 2, "k:yesvpn:"+token)
	if d.grants[2] != nil {
		t.Fatal("non-owner approved")
	}
	pressPanel(b, 1, 1, "k:yesvpn:"+token)
	pressPanel(b, 1, 1, "k:yes:"+token)
	g := d.grants[2]
	if g == nil || !g.tailnet || !g.repeat || g.seat != 1 {
		t.Fatal("private desk not issued or changed via replay")
	}
	until := g.until
	for i := 0; i < 2; i++ {
		link, _ := d.link(2)
		if !strings.HasPrefix(link, d.tailnetOrigin+"/#") || g.until != until {
			t.Fatal("wrong origin or changed deadline")
		}
		if _, _, ctx := d.reserve(g.token, d.origin); ctx != nil {
			t.Fatal("private credential accepted by public listener")
		}
		_, _, ctx := d.reserve(g.token, d.tailnetOrigin)
		if ctx == nil || !d.activate(2, ctx) {
			t.Fatal("private login")
		}
		d.finish(2, ctx)
	}
	d.revoke(2)
	if _, _, ctx := d.reserve(g.token, d.tailnetOrigin); ctx != nil {
		t.Fatal("revocation ignored")
	}
	pressPanel(b, 1, 1, "k:linkview")
	pressPanel(b, 1, 1, "k:yesvpn:"+b.approval.token)
	if g := d.grants[1]; g == nil || !g.tailnet || g.mode != "view" || g.token == "" {
		t.Fatal("private invitation unavailable")
	}
}

func TestDesktopRouteWebSocket(t *testing.T) {
	b := panelFixture(t)
	d := &b.desktops
	defer d.revokeAll()
	d.tailnetOrigin = "https://guest.example:11443"
	slots := make(chan struct{}, 2)
	public := httptest.NewServer(b.desktopServer(d.origin, slots).Handler)
	defer public.Close()
	private := httptest.NewServer(b.desktopServer(d.tailnetOrigin, slots).Handler)
	defer private.Close()
	if !d.issueOn(2, "view", time.Minute, false, true) {
		t.Fatal("issue")
	}
	link, _ := d.link(2)
	token := strings.Split(link, "#")[1]
	dial := func(endpoint *httptest.Server, origin string) *websocket.Conn {
		ws, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(endpoint.URL, "http")+"/session",
			http.Header{"Origin": {origin}, "X-Forwarded-Host": {"guest.example:11443"}, "Host": {"guest.example:11443"}})
		if err != nil {
			t.Fatal(err)
		}
		ws.SetReadDeadline(time.Now().Add(4 * time.Second))
		if err := ws.WriteMessage(websocket.TextMessage, []byte(token)); err != nil {
			t.Fatal(err)
		}
		return ws
	}
	ws := dial(public, d.origin)
	_, _, err := ws.ReadMessage()
	ws.Close()
	if !websocket.IsCloseError(err, 4001) {
		t.Fatal("forged host allowed", err)
	}
	ws = dial(private, d.tailnetOrigin)
	defer ws.Close()
	_, msg, err := ws.ReadMessage()
	if err != nil || !strings.HasPrefix(string(msg), "verify:") {
		t.Fatal("private login must still require Telegram")
	}
	d.revoke(2)
	if _, _, err := ws.ReadMessage(); !websocket.IsCloseError(err, 4004) {
		t.Fatal("active challenge not revoked")
	}
}
