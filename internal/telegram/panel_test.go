package telegram

import (
	"bytes"
	"context"
	"encoding/json"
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

	tg "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"vpsbot/internal/auth"
)

func panelFixture(t *testing.T) *Bot {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/getMe") {
			fmt.Fprint(w, `{"ok":true,"result":{"id":100,"is_bot":true,"first_name":"Karita","username":"karita_test_bot"}}`)
			return
		}
		_ = r.ParseForm()
		if raw := r.FormValue("reply_markup"); strings.Contains(raw, "inline_keyboard") {
			var markup tg.InlineKeyboardMarkup
			if json.Unmarshal([]byte(raw), &markup) != nil {
				t.Error("bad keyboard")
			}
			for _, row := range markup.InlineKeyboard {
				if len(row) == 0 {
					t.Error("empty row")
				}
				for _, btn := range row {
					if btn.CallbackData != nil && len(*btn.CallbackData) > 64 {
						t.Error("callback too long", btn.Text)
					}
				}
			}
		}
		fmt.Fprint(w, `{"ok":true,"result":{"message_id":123}}`)
	}))
	t.Cleanup(srv.Close)
	b := newTestStudioBot(t, srv, 1, 2, 3)
	b.monitorsFile = filepath.Join(t.TempDir(), "monitors.json")
	b.desktops.origin = "https://guest.example"
	b.desktops.grants = map[int64]*desktopGrant{}
	return b
}
func pressPanel(b *Bot, from, chat int64, data string) {
	typ := "private"
	if chat < 0 {
		typ = "group"
	}
	b.handleCallback(&tg.CallbackQuery{Data: data, From: &tg.User{ID: from}, Message: &tg.Message{MessageID: 5, Chat: &tg.Chat{Type: typ, ID: chat}}})
}
func TestPanelIdentityAndOldButtons(t *testing.T) {
	b := panelFixture(t)
	if err := b.auth.AddUser(4, "other", auth.RoleAdmin); err != nil {
		t.Fatal(err)
	}
	for _, a := range [][2]int64{{1, -1}, {1, 2}, {2, 2}, {3, 3}, {4, 4}} {
		for _, code := range []string{"k:set:2:studio:false", "k:control:2", "k:model:2:both", "adm_role_2_admin", "k:deploy:guest-public"} {
			pressPanel(b, a[0], a[1], code)
		}
	}
	if b.approval.token != "" || !b.auth.Allows(2, "studio") || b.auth.IsAdmin(2) {
		t.Fatal("operator check failed")
	}
	for _, code := range []string{"k:people:99999999", "k:user:2", "k:models:2", "k:machine", "k:guests", "st_home", "pm_home"} {
		pressPanel(b, 1, 1, code)
	}
	pressPanel(b, 1, 1, "k:set:2:studio:false")
	if b.toolAllowed(2, 2, "st_ask_img") || b.toolAllowed(2, 2, "st_pdf") || b.toolAllowed(2, 2, "st_edit:img1") {
		t.Fatal("stale studio button")
	}
	pressPanel(b, 1, 1, "k:set:2:monitor:false")
	if b.toolAllowed(2, 2, "pm_sched:daily:09:00") || b.toolAllowed(2, 2, "pm_new_url") || !b.toolAllowed(2, 2, "pm_parse_url") {
		t.Fatal("monitor permission")
	}
	pressPanel(b, 1, 1, "k:model:2:gemini")
	token := b.approval.token
	pressPanel(b, 2, 2, "k:yes:"+token)
	if b.auth.ImageAccess(2) != "off" {
		t.Fatal("confirmation stolen")
	}
	pressPanel(b, 1, 1, "k:yes:"+token)
	if b.auth.ImageAccess(2) != "gemini" {
		t.Fatal("model grant failed")
	}
	pressPanel(b, 1, 1, "k:control:2")
	if len(b.desktops.grants) != 0 {
		t.Fatal("unconfirmed invite")
	}
	pressPanel(b, 1, 1, "k:yes:"+b.approval.token)
	link, _ := b.desktops.link(2)
	if link == "" {
		t.Fatal("missing invitation")
	}
	_, _, ctx := b.desktops.claim(strings.Split(link, "#")[1])
	pressPanel(b, 1, 1, "k:close")
	if ctx == nil || ctx.Err() == nil {
		t.Fatal("session survived revoke all")
	}
}
func TestApprovalOnce(t *testing.T) {
	var a approval
	old := a.issue(panelAction{kind: "old"})
	token := a.issue(panelAction{kind: "new"})
	if _, ok := a.consume(old); ok {
		t.Fatal("superseded")
	}
	var accepted atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if action, ok := a.consume(token); ok && action.kind == "new" {
				accepted.Add(1)
			}
		}()
	}
	wg.Wait()
	if accepted.Load() != 1 {
		t.Fatal("not single use")
	}
	token = a.issue(panelAction{kind: "old"})
	a.until = time.Now().Add(-time.Minute)
	if _, ok := a.consume(token); ok {
		t.Fatal("expired")
	}
}
func TestSuspendedMonitorAndPrivateTools(t *testing.T) {
	b := panelFixture(t)
	old := allowPrivateMonitorURLs
	allowPrivateMonitorURLs = true
	defer func() { allowPrivateMonitorURLs = old }()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1) }))
	defer srv.Close()
	b.loadMonitors()
	b.monitors["a"] = &webMonitor{ID: "a", UserID: 2, ChatID: 2, Kind: "url", TargetURL: srv.URL, Enabled: true, ScheduleMode: "interval"}
	if err := b.auth.SetFeature(1, 2, "monitor", false); err != nil {
		t.Fatal(err)
	}
	b.processDueMonitors(context.Background(), time.Now())
	if hits.Load() != 0 || len(b.listUserMonitors(2)) != 1 || b.findUserMonitor(3, "a") != nil {
		t.Fatal("monitor isolation")
	}
	if b.toolAllowed(-1, 2, "st_gallery") || b.toolAllowed(-1, 2, "pm_list") {
		t.Fatal("personal data in groups")
	}
	if err := b.auth.SetFeature(1, 2, "pdf", false); err != nil {
		t.Fatal(err)
	}
	if b.toolAllowed(2, 2, "st_make_pdf") || b.toolAllowed(2, 2, "st_album_pdf") || !b.toolAllowed(2, 2, "st_ocr") {
		t.Fatal("pdf policy")
	}
	if (photoKey{-1, 1}) == (photoKey{-1, 2}) {
		t.Fatal("different users combined")
	}
}
func TestWorkerProtocol(t *testing.T) {
	var out bytes.Buffer
	if Worker(strings.NewReader(`{"Kind":"unknown"}`), &out) == nil {
		t.Fatal("unknown operation")
	}
	data, _ := json.Marshal(jobRequest{Kind: "page", HTML: "<title>Концерт</title> от 2000 ₽", Code: 200})
	if Worker(bytes.NewReader(data), &out) != nil || !strings.Contains(out.String(), "Концерт") {
		t.Fatal(out.String())
	}
	if _, err := readAlbum(nil); err == nil {
		t.Fatal("empty album")
	}
	if _, err := readAlbum(make([]string, 13)); err == nil {
		t.Fatal("oversized album")
	}
	path := filepath.Join(t.TempDir(), "photo.png")
	if err := os.WriteFile(path, makeTestPNG(t), 0600); err != nil {
		t.Fatal(err)
	}
	if images, err := readAlbum([]string{path}); err != nil || len(images) != 1 {
		t.Fatal("valid album rejected", err)
	}
}
func TestWorkerPhotoPDF(t *testing.T) {
	if os.Getenv("KARITA_PHOTO_TEST") != "1" {
		t.Skip("requires Python and Pillow")
	}
	photo := makeTestPNG(t)
	data, _ := json.Marshal(jobRequest{Kind: "pdf", Photos: [][]byte{photo, photo}})
	var out bytes.Buffer
	if err := Worker(bytes.NewReader(data), &out); err != nil || !bytes.HasPrefix(out.Bytes(), []byte("%PDF-")) {
		t.Fatal(err)
	}
}

func TestLocalPhotoSandbox(t *testing.T) {
	if os.Getenv("KARITA_PRIVATE_PHOTOS") != "1" {
		t.Skip("requires configured systemd service")
	}
	b := panelFixture(t)
	path := filepath.Join(t.TempDir(), "photo.png")
	if err := os.WriteFile(path, makeTestPNG(t), 0600); err != nil {
		t.Fatal(err)
	}
	out, err := b.photoJob(2, "pdf", []string{path, path})
	if err != nil || !bytes.HasPrefix(out, []byte("%PDF-")) {
		t.Fatal("isolated photo job failed", err)
	}
}

func TestPanelResolvesAndPersistsUsername(t *testing.T) {
	var mu sync.Mutex
	var lastMarkup string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		switch {
		case strings.HasSuffix(r.URL.Path, "/getMe"):
			fmt.Fprint(w, `{"ok":true,"result":{"id":100,"is_bot":true,"first_name":"Karita","username":"karita_test_bot"}}`)
		case strings.HasSuffix(r.URL.Path, "/getChat"):
			fmt.Fprint(w, `{"ok":true,"result":{"id":777,"type":"private","first_name":"Example","username":"karita_fixture"}}`)
		default:
			if rm := r.FormValue("reply_markup"); rm != "" {
				mu.Lock()
				lastMarkup = rm
				mu.Unlock()
			}
			fmt.Fprint(w, `{"ok":true,"result":{"message_id":123}}`)
		}
	}))
	defer srv.Close()

	b := newTestStudioBot(t, srv, 1, 0, 0)
	b.monitorsFile = filepath.Join(t.TempDir(), "monitors.json")
	if err := b.auth.AddUser(777, "", auth.RoleUser); err != nil {
		t.Fatal(err)
	}

	b.people(1, 0, 0)

	mu.Lock()
	rm := lastMarkup
	mu.Unlock()
	if !strings.Contains(rm, "@karita_fixture") {
		t.Fatalf("expected people() keyboard to resolve @karita_fixture, got %s", rm)
	}
	u := b.auth.GetUser(777)
	if u == nil || u.Username != "karita_fixture" {
		t.Fatalf("expected username persisted in auth store, got %+v", u)
	}
}
