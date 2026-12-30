package telegram

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestSessionDurationAndOwnerOnly(t *testing.T) {
	b := panelFixture(t)
	d := &b.desktops
	d.settingsFile = filepath.Join(t.TempDir(), "minutes")
	if d.defaultTime() != 15*time.Minute || d.saveDefault(0) || d.saveDefault(maxSession+time.Minute) {
		t.Fatal("duration defaults")
	}
	for _, bad := range []string{"-7", "0", "1441", "99999999999999999999", "one"} {
		if parseMinutes(bad) != 0 {
			t.Fatal(bad)
		}
	}
	pressPanel(b, 2, 2, "k:default:60")
	pressPanel(b, 1, -1, "k:default:60")
	if d.defaultTime() != sessionTTL {
		t.Fatal("non-owner default change")
	}
	pressPanel(b, 1, 1, "k:default:60")
	raw, err := os.ReadFile(d.settingsFile)
	if err != nil || parseMinutes(string(raw)) != time.Hour {
		t.Fatal("not persisted", err)
	}
	pressPanel(b, 1, 1, "k:duration:2:control:120")
	pressPanel(b, 1, 1, "k:yes:"+b.approval.token)
	if d.durationFor(2) != 2*time.Hour || d.extend(2, "", time.Hour) {
		t.Fatal("wrong invite duration")
	}
	link, _ := d.link(2)
	_, mode, ctx := d.claim(strings.Split(link, "#")[1])
	if mode != "control" || ctx == nil {
		t.Fatal("control invite")
	}
	d.mu.Lock()
	rev := d.grants[2].revision
	d.mu.Unlock()
	code := "k:more:2:" + rev + ":30"
	pressPanel(b, 2, 2, code)
	pressPanel(b, 1, -2, code)
	if d.durationFor(2) != 2*time.Hour {
		t.Fatal("unauthorized extension")
	}
	pressPanel(b, 1, 1, code)
	pressPanel(b, 1, 1, code)
	if d.durationFor(2) != 150*time.Minute || ctx.Err() != nil {
		t.Fatal("stale button replay")
	}
	if d.extend(2, "", maxSession) {
		t.Fatal("time cap ignored")
	}
	pressPanel(b, 1, 1, "k:stop:2:"+rev)
	if ctx.Err() != nil {
		t.Fatal("stale stop")
	}
	pressPanel(b, 1, 1, "k:set:2:access:false")
	if !b.auth.Paused(2) || ctx.Err() == nil || b.studioCanUse(2) || b.monitorAllowed(2) {
		t.Fatal("pause did not revoke session")
	}
	pressPanel(b, 1, 1, "k:set:2:access:true")
	if b.auth.Paused(2) || d.durationFor(2) != 0 || !b.monitorAllowed(2) {
		t.Fatal("resume reissued a grant or left tools paused")
	}
	for _, right := range []string{"ocr", "edit", "chat"} {
		pressPanel(b, 1, 1, "k:set:2:"+right+":false")
	}
	if b.toolAllowed(2, 2, "st_edit:img2") || b.toolAllowed(2, 2, "st_ocr") || b.auth.Allows(2, "chat") || !b.toolAllowed(2, 2, "st_album_pdf") {
		t.Fatal("independent tools")
	}
}
func TestSessionExpiration(t *testing.T) {
	d := testDesktop()
	for _, extend := range []bool{false, true} {
		d.invite(2, "view")
		link, _ := d.link(2)
		d.grants[2].duration = 200 * time.Millisecond
		_, _, ctx := d.claim(strings.Split(link, "#")[1])
		if extend && !d.extend(2, "", time.Minute) {
			t.Fatal("extend")
		}
		select {
		case <-ctx.Done():
			if extend {
				t.Fatal("expired at old deadline")
			}
		case <-time.After(500 * time.Millisecond):
			if !extend {
				t.Fatal("not expired")
			}
		}
		d.revoke(2)
		if d.extend(2, "", time.Minute) {
			t.Fatal("expired grant recreated")
		}
	}
}

func TestSessionClockLive(t *testing.T) {
	if os.Getenv("KARITA_LIVE_GUEST_TEST") != "1" {
		t.Skip("requires configured guest machine")
	}
	b := panelFixture(t)
	origin := b.desktops.origin
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { b.guestSocket(w, r, origin) }))
	defer srv.Close()
	d := &b.desktops
	if !d.inviteFor(2, "view", 30*time.Minute) {
		t.Fatal("invite")
	}
	link, _ := d.link(2)
	ws, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http")+"/session?clock=1", http.Header{"Origin": []string{origin}})
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close()
	defer d.revoke(2)
	ws.SetReadDeadline(time.Now().Add(35 * time.Second))
	ws.WriteMessage(websocket.TextMessage, []byte(strings.Split(link, "#")[1]))
	approveLogin(t, b, ws, 2)
	_, mode, err := ws.ReadMessage()
	if err != nil || string(mode) != "view" {
		t.Fatal("mode", err)
	}
	clocks := 0
	banner := false
	for clocks < 2 || !banner {
		kind, data, err := ws.ReadMessage()
		if err != nil {
			t.Fatal(err)
		}
		if kind == websocket.BinaryMessage {
			if !strings.HasPrefix(string(data), "RFB ") {
				t.Fatal("unexpected RFB response")
			}
			banner = true
			continue
		}
		ms, err := strconv.ParseInt(strings.TrimPrefix(string(data), "clock:"), 10, 64)
		if err != nil || ms < int64((29+30*clocks)*60000) || ms > int64((30+30*clocks)*60000) {
			t.Fatal("clock not updated", ms)
		}
		clocks++
		if clocks == 1 && !d.extend(2, "", 30*time.Minute) {
			t.Fatal("extend")
		}
	}
}

func TestParserStockAndScriptIntent(t *testing.T) {
	raw := `<title>Концерт</title><p>Доставка 100 ₽</p><script type="application/ld+json">{"@graph":[{"@type":"Event","offers":[{"@type":"Offer","price":"99","priceCurrency":"USD"},{"@type":"Offer","price":150,"priceCurrency":"RUB","availability":"https://schema.org/SoldOut"},{"@type":"Offer","price":"2 500.00","priceCurrency":"RUB","availability":"https://schema.org/InStock"}]}]}</script>`
	snap := inspectPageSnapshot(raw, 200)
	if !snap.Available || snap.MinPrice != 2500 {
		t.Fatal(snap)
	}
	sold := inspectPageSnapshot(strings.ReplaceAll(raw, "InStock", "SoldOut"), 200)
	if sold.Available || sold.MinPrice != 0 {
		t.Fatal(sold)
	}
	if inspectPageSnapshot("<p>Билетов нет. Купить билет</p>", 200).Available {
		t.Fatal("sold out")
	}
	b := panelFixture(t)
	old := allowPrivateMonitorURLs
	allowPrivateMonitorURLs = true
	defer func() { allowPrivateMonitorURLs = old }()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(503); fmt.Fprint(w, "100 ₽") }))
	defer srv.Close()
	yes := true
	m := &webMonitor{ID: "one", ChatID: 2, UserID: 2, Kind: "url", TargetURL: srv.URL, LastAvailable: &yes, LastMinPrice: 2500}
	text, updated := b.executeMonitorCheck(context.Background(), m, false)
	if text != "" || !*updated.LastAvailable || updated.LastMinPrice != 2500 {
		t.Fatal("lost last reliable state")
	}
	for _, text := range []string{"запусти check.py", "Запусти скрипт check.py на машине"} {
		if name, ok := scriptRequest(text); !ok || name != "check.py" {
			t.Fatal(text)
		}
	}
	if _, ok := scriptRequest("запусти check.py аргумент"); ok {
		t.Fatal("unexpected arguments")
	}
}
