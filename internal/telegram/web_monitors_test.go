package telegram

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

func TestValidatePublicMonitorURLBlocksSSRF(t *testing.T) {
	badURLs := []string{
		"http://127.0.0.1:43428/api/send",
		"http://localhost:8080/files",
		"http://100.64.10.20:8080",
		"http://169.254.169.254/latest/meta-data/",
		"http://192.168.1.1",
		"file:///etc/passwd",
	}
	for _, u := range badURLs {
		if _, err := validatePublicMonitorURL(u); err == nil {
			t.Fatalf("expected SSRF URL %q to be rejected", u)
		}
	}
}

func TestParseKassirHTMLAndPriceFilter(t *testing.T) {
	sampleHTML := `
<div class="recommendation-item_text-block compilation-tile__text-block">
  <div class="badge">от 850&nbsp;₽</div>
  <a href="/teatr/po-schuchemu-veleniyu-28">
    <h2 class="recommendation-item_title">По щучьему велению</h2>
    <time class="recommendation-item_date" datetime="2026-12-30T16:00:00+03:00">30 декабря 2026</time>
  </a>
  <a class="recommendation-item_venue" href="/teatry/ekiyat">Театр кукол ЭКИЯТ</a>
</div>
<div class="recommendation-item_text-block compilation-tile__text-block">
  <div class="badge">от 3 500 ₽</div>
  <a href="/teatr/shchelkunchik-vip">
    <h2 class="recommendation-item_title">Щелкунчик</h2>
    <time class="recommendation-item_date" datetime="2026-12-30T19:00:00+03:00">30 декабря 2026</time>
  </a>
  <a class="recommendation-item_venue" href="/teatry/opera">ТАГТОиБ им. Джалиля</a>
</div>`

	events := parseKassirHTML(sampleHTML, "https://kzn.kassir.ru")
	if len(events) != 2 {
		t.Fatalf("expected 2 parsed events, got %d", len(events))
	}
	filtered := filterKassirEvents(events, 2000, "")
	if len(filtered) != 1 || filtered[0].PriceMin != 850 || filtered[0].Title != "По щучьему велению" {
		t.Fatalf("unexpected filtered events: %+v", filtered)
	}
	if filtered[0].URL != "https://kzn.kassir.ru/teatr/po-schuchemu-veleniyu-28" {
		t.Fatalf("unexpected URL: %s", filtered[0].URL)
	}
}

func TestUserChatAIUsesBrowserSearchAndNoFalseRefusal(t *testing.T) {
	origGroq := groqChatURL
	defer func() { groqChatURL = origGroq }()

	var mu sync.Mutex
	var sentMessages []string
	var sentPayloads []map[string]any

	tgSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/getMe") {
			_, _ = w.Write([]byte(`{"ok":true,"result":{"id":1,"is_bot":true,"first_name":"Karita","username":"karita_test_bot"}}`))
			return
		}
		if strings.HasSuffix(r.URL.Path, "/sendMessage") {
			_ = r.ParseForm()
			mu.Lock()
			sentMessages = append(sentMessages, r.FormValue("text"))
			mu.Unlock()
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":     true,
			"result": map[string]any{"message_id": 300},
		})
	}))
	defer tgSrv.Close()

	groqSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		sentPayloads = append(sentPayloads, body)
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{
				{"message": map[string]any{"content": "• **По щучьему велению** — ЭКИЯТ, от **850 ₽**【7†L9-L10】"}},
			},
		})
	}))
	defer groqSrv.Close()
	groqChatURL = groqSrv.URL

	adminID := int64(100001)
	userID := int64(100002)
	b := newTestStudioBot(t, tgSrv, adminID, userID, 0)

	b.handleMessage(&IncomingMessage{
		Message: tgbotapi.Message{
			MessageID: 42,
			From:      &tgbotapi.User{ID: userID, FirstName: "Mom"},
			Chat:      &tgbotapi.Chat{ID: userID, Type: "private"},
			Text:      "Покажи все постановки театров Казань на завтра, по цене 2000 рублей",
		},
	})

	mu.Lock()
	defer mu.Unlock()
	if len(sentPayloads) != 1 {
		t.Fatalf("expected 1 Groq call, got %d", len(sentPayloads))
	}
	tools, ok := sentPayloads[0]["tools"].([]any)
	if !ok || len(tools) == 0 {
		t.Fatalf("expected browser_search tool in Groq payload, got %#v", sentPayloads[0]["tools"])
	}
	if len(sentMessages) == 0 || strings.Contains(sentMessages[len(sentMessages)-1], "【") {
		t.Fatalf("expected clean citation-free Telegram message, got %#v", sentMessages)
	}
	if !strings.Contains(sentMessages[len(sentMessages)-1], "850") {
		t.Fatalf("expected ticket output in message, got %s", sentMessages[len(sentMessages)-1])
	}
}

func TestReturnedTicketURLMonitorDetectsAppearedTicketsAndPriceDrop(t *testing.T) {
	origAllow := allowPrivateMonitorURLs
	allowPrivateMonitorURLs = true
	defer func() { allowPrivateMonitorURLs = origAllow }()

	var mu sync.Mutex
	var alerts []string
	pageMode := "sold_out"

	tgSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/getMe") {
			_, _ = w.Write([]byte(`{"ok":true,"result":{"id":1,"is_bot":true,"first_name":"Karita","username":"karita_test_bot"}}`))
			return
		}
		if strings.HasSuffix(r.URL.Path, "/sendMessage") {
			_ = r.ParseForm()
			mu.Lock()
			alerts = append(alerts, r.FormValue("text"))
			mu.Unlock()
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":     true,
			"result": map[string]any{"message_id": 400},
		})
	}))
	defer tgSrv.Close()

	ticketSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		mode := pageMode
		mu.Unlock()
		switch mode {
		case "sold_out":
			_, _ = w.Write([]byte(`<html><title>Спектакль Тест</title><body><h1>Спектакль</h1><p>Билетов нет</p></body></html>`))
		case "returned":
			_, _ = w.Write([]byte(`<html><title>Спектакль Тест</title><body><h1>Спектакль</h1><p>30 декабря 2026 от 2 500 ₽ Купить билет</p></body></html>`))
		case "cheaper":
			_, _ = w.Write([]byte(`<html><title>Спектакль Тест</title><body><h1>Спектакль</h1><p>30 декабря 2026 от 1 400 ₽ Купить билет</p></body></html>`))
		}
	}))
	defer ticketSrv.Close()

	adminID := int64(100001)
	userID := int64(100002)
	b := newTestStudioBot(t, tgSrv, adminID, userID, 0)
	b.monitorsFile = filepath.Join(t.TempDir(), "monitors.json")
	b.loadMonitors()

	m := &webMonitor{
		ID:           "m_test_url",
		UserID:       userID,
		ChatID:       userID,
		Kind:         "url",
		Enabled:      true,
		TargetURL:    ticketSrv.URL + "/event",
		MaxPrice:     2000,
		ScheduleMode: "interval",
		IntervalMin:  60,
		CreatedAt:    time.Now(),
	}
	b.monitorsMu.Lock()
	b.monitors[m.ID] = m
	b.saveMonitorsLocked()
	b.monitorsMu.Unlock()

	msk := time.FixedZone("MSK", 3*3600)
	baseNow := time.Date(2026, 12, 29, 10, 0, 0, 0, msk)

	// Run 1: sold out -> records unavailable, no alert
	b.processDueMonitors(context.Background(), baseNow)
	if len(alerts) != 0 {
		t.Fatalf("expected 0 alerts on initial sold_out check, got %v", alerts)
	}

	// Run 2: ticket returned at 2500 ₽ -> triggers appeared alert!
	mu.Lock()
	pageMode = "returned"
	mu.Unlock()
	b.processDueMonitors(context.Background(), baseNow.Add(65*time.Minute))
	if len(alerts) != 1 || !strings.Contains(alerts[0], "Появились билеты") {
		t.Fatalf("expected appeared-ticket alert, got %v", alerts)
	}

	// Run 3: price drops to 1400 ₽ (<= 2000 limit) -> triggers price drop alert!
	mu.Lock()
	pageMode = "cheaper"
	mu.Unlock()
	b.processDueMonitors(context.Background(), baseNow.Add(130*time.Minute))
	if len(alerts) != 2 || !strings.Contains(alerts[1], "Цена снизилась") {
		t.Fatalf("expected price-drop alert, got %v", alerts)
	}
}

func TestLooksLikeEmptyJSAppAndBloodBrowserCLI(t *testing.T) {
	if !looksLikeEmptyJSApp(`<html><body><div id="app"></div><noscript>Please enable JavaScript</noscript></body></html>`) {
		t.Fatal("expected JS SPA shell to be detected")
	}
	rich := "<html><body><p>" + strings.Repeat("Театр оперы и балета билеты на спектакль 30 декабря. ", 12) + "</p></body></html>"
	if looksLikeEmptyJSApp(rich) {
		t.Fatal("did not expect rich server-rendered HTML to look like empty JS shell")
	}
}

func TestNeedsWebSearchAnd429FallbackChain(t *testing.T) {
	if needsWebSearch("Привет, как дела?") {
		t.Fatal("casual greeting should not trigger browser_search")
	}
	if !needsWebSearch("Покажи спектакли в Казани на завтра до 2000 рублей") {
		t.Fatal("ticket query should enable browser_search")
	}

	origGroq := groqChatURL
	defer func() { groqChatURL = origGroq }()

	var modelsTried []string
	groqSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		m, _ := body["model"].(string)
		modelsTried = append(modelsTried, m)
		if m == "openai/gpt-oss-120b" {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"message":"Rate limit reached"}}`))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{
				{"message": map[string]any{"content": "Ответ от запасной модели " + m}},
			},
		})
	}))
	defer groqSrv.Close()
	groqChatURL = groqSrv.URL

	tgSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"ok":true,"result":{"id":1,"is_bot":true,"username":"karita_test_bot"}}`))
	}))
	defer tgSrv.Close()

	b := newTestStudioBot(t, tgSrv, 100001, 100002, 0)
	ans, err := b.runGroqWebSearch(context.Background(), nil, "Какая погода в Казани сегодня?", "", false)
	if err != nil {
		t.Fatalf("expected 429 fallback to succeed, got err=%v", err)
	}
	if !strings.Contains(ans, "openai/gpt-oss-20b") {
		t.Fatalf("expected fallback to openai/gpt-oss-20b, got %q (tried %v)", ans, modelsTried)
	}
}
