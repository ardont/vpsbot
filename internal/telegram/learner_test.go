package telegram

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"vpsbot/internal/antigravity"
	"vpsbot/internal/auth"
	"vpsbot/internal/cgroups"
	"vpsbot/internal/config"
	"vpsbot/internal/learninghub"
	"vpsbot/internal/projects"
	"vpsbot/internal/sysinfo"
)

func newTestBot(t *testing.T, agyCalled *int32, tgReplies *[]string, mu *sync.Mutex) (*Bot, *auth.Store) {
	t.Helper()
	tmp := t.TempDir()

	// Mock Telegram Bot API
	tgSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if txt := r.FormValue("text"); txt != "" {
			mu.Lock()
			*tgReplies = append(*tgReplies, txt)
			mu.Unlock()
		}
		if strings.HasSuffix(r.URL.Path, "/getMe") {
			_, _ = w.Write([]byte(`{"ok":true,"result":{"id":1,"is_bot":true,"first_name":"Karita","username":"karita_test_bot"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":42}}`))
	}))
	t.Cleanup(tgSrv.Close)

	botAPI, err := tgbotapi.NewBotAPIWithAPIEndpoint("123:test", tgSrv.URL+"/bot%s/%s")
	if err != nil {
		t.Fatal(err)
	}

	// Mock Antigravity agy-pilot: MUST NEVER be called by RoleLearner!
	agySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(agyCalled, 1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(agySrv.Close)

	// Mock Learning Hub
	hubSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/search":
			_, _ = w.Write([]byte(`{"results":[{"id":"ML-REG-002","kind":"competency","title":"MSE","excerpt":"test"}]}`))
		case "/api/context":
			_, _ = w.Write([]byte(`{"participant":"` + r.Header.Get("X-Learning-Participant") + `","goals":["DS"],"priorities":[],"assignments":[]}`))
		case "/api/rank":
			_, _ = w.Write([]byte(`{"topics":[{"title":"Условный оператор","track":"python"}]}`))
		case "/api/command/cloud_request":
			_, _ = w.Write([]byte(`{"ok":true,"target":"req123"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(hubSrv.Close)

	authStore, err := auth.NewStore(filepath.Join(tmp, "users.json"), 100001)
	if err != nil {
		t.Fatal(err)
	}
	_ = authStore.BindGitHubLogin(100001, "ardont", auth.RoleAdmin)
	_ = authStore.BindGitHubLogin(100002, "violettanesterova", auth.RoleLearner)
	_ = authStore.BindGitHubLogin(100003, "zaharoleynikov1", auth.RoleLearner)

	groupStore, _ := auth.NewGroupStore(filepath.Join(tmp, "groups.json"), 100001)
	projMgr, _ := projects.NewManager(filepath.Join(tmp, "projects.json"), tmp)

	cfg := &config.Config{
		TelegramBotToken:     "123:test",
		TelegramAdminID:      100001,
		AntigravityAPIURL:    agySrv.URL,
		HubBaseURL:           hubSrv.URL,
		HubOperatorToken:     strings.Repeat("o", 32),
		HubBootstrapToken:    strings.Repeat("a", 32),
		HubPublicOrigin:      "https://hub.example.test",
		HydrogenAgyBin:       "/bin/true",
		HydrogenSandboxHome:  filepath.Join(tmp, "sandbox"),
		HydrogenModel:        "gemini-4-hydrogen-medium",
		HydrogenSettingsFile: filepath.Join(tmp, "h_settings.json"),
		HydrogenSessionsDir:  filepath.Join(tmp, "hydro_sess"),
		HydrogenDeliveryFile: filepath.Join(tmp, "deliveries.json"),
		LearningPrefsFile:    filepath.Join(tmp, "prefs.json"),
	}

	b := New(botAPI, cfg, authStore, sysinfo.New(tmp), cgroups.New("x-ui.service", "omniroute.service"), antigravity.NewClient(agySrv.URL), projMgr, groupStore)
	b.sessionsFile = filepath.Join(tmp, "sessions.json")
	return b, authStore
}

func TestLearnerStrictlyIsolatedFromAntigravityAndServer(t *testing.T) {
	var agyCalled int32
	var replies []string
	var mu sync.Mutex
	b, _ := newTestBot(t, &agyCalled, &replies, &mu)

	learnerID := int64(100002)
	dangerousInputs := []string{
		"/services",
		"/setkey groq abc",
		"/user_setup",
		"/radar",
		"/hub_assign 1 ardont test",
		"📊 Статус",
		"🔄 Рестарт VPN",
		"📋 Логи",
		"🛡 Защита",
		"📬 Почта",
		"🛠 Antigravity",
		"🖥 Сервер",
		"🤖 AI Control Center",
		"👥 Управление обучением",
	}

	for _, txt := range dangerousInputs {
		b.handleMessage(&IncomingMessage{
			Message: tgbotapi.Message{
				Chat: &tgbotapi.Chat{ID: learnerID, Type: "private"},
				From: &tgbotapi.User{ID: learnerID, UserName: "violetta"},
				Text: txt,
			},
		})
	}

	// Group chats and /register MUST NOT expose Antigravity or elevate RoleLearner
	b.handleMessage(&IncomingMessage{
		Message: tgbotapi.Message{
			Chat: &tgbotapi.Chat{ID: -100999888, Type: "supergroup", Title: "Study Group"},
			From: &tgbotapi.User{ID: learnerID, UserName: "violetta"},
			Text: "@" + b.api.Self.UserName + " /services",
		},
	})
	b.handleMessage(&IncomingMessage{
		Message: tgbotapi.Message{
			Chat: &tgbotapi.Chat{ID: learnerID, Type: "private"},
			From: &tgbotapi.User{ID: learnerID, UserName: "violetta"},
			Text: "/register abc123",
		},
	})
	// Photo attachment by learner stays isolated inside learning handler (never enters engineer handleIncomingPhoto)
	b.handleMessage(&IncomingMessage{
		Message: tgbotapi.Message{
			Chat:    &tgbotapi.Chat{ID: learnerID, Type: "private"},
			From:    &tgbotapi.User{ID: learnerID, UserName: "violetta"},
			Caption: "Прошёл Python 2.2",
			Photo:   []tgbotapi.PhotoSize{{FileID: "f1", FileUniqueID: "u1", Width: 100, Height: 100}},
		},
	})

	// Verify callbacks outside learn_* (including group callbacks and admin AI Control Center) are blocked
	for _, cbData := range []string{"act_log_omniroute", "adm_role_100002_admin", "adm_aicc_hydrogen", "adm_learn_menu", "grp_allow_-100999888_100002", "grp_todo_-100999888"} {
		b.handleCallback(&tgbotapi.CallbackQuery{
			ID:      "cb-" + cbData,
			From:    &tgbotapi.User{ID: learnerID},
			Data:    cbData,
			Message: &tgbotapi.Message{Chat: &tgbotapi.Chat{ID: learnerID, Type: "private"}, MessageID: 10},
		})
	}

	if atomic.LoadInt32(&agyCalled) != 0 {
		t.Fatalf("Antigravity Engineer was called %d times by RoleLearner!", agyCalled)
	}

	// Verify Admin explicit cabinet -> learning -> engineer mode switch
	adminID := int64(100001)
	b.handleMessage(&IncomingMessage{
		Message: tgbotapi.Message{
			Chat: &tgbotapi.Chat{ID: adminID, Type: "private"},
			From: &tgbotapi.User{ID: adminID, UserName: "ardont"},
			Text: "🎓 Обучение",
		},
	})
	b.handleMessage(&IncomingMessage{
		Message: tgbotapi.Message{
			Chat: &tgbotapi.Chat{ID: adminID, Type: "private"},
			From: &tgbotapi.User{ID: adminID, UserName: "ardont"},
			Text: "🎓 Моё обучение",
		},
	})
	if !b.isAdminLearningMode(adminID) {
		t.Fatal("expected admin to be in learning mode")
	}
	b.handleMessage(&IncomingMessage{
		Message: tgbotapi.Message{
			Chat: &tgbotapi.Chat{ID: adminID, Type: "private"},
			From: &tgbotapi.User{ID: adminID, UserName: "ardont"},
			Text: "⬅️ Вернуться в SuperBot",
		},
	})
	if b.isAdminLearningMode(adminID) {
		t.Fatal("expected admin to return to engineer mode")
	}

	// Allowed learner menu & search commands must work cleanly via Hub API without LLM
	for _, txt := range []string{"📅 Сегодня", "🗺 Мой Roadmap", "📎 Прикрепить результат", "/search ML-REG-002"} {
		b.handleMessage(&IncomingMessage{
			Message: tgbotapi.Message{
				Chat: &tgbotapi.Chat{ID: learnerID, Type: "private"},
				From: &tgbotapi.User{ID: learnerID, UserName: "violetta"},
				Text: txt,
			},
		})
	}

	// Cross-user server confirmation nonce MUST be rejected
	nonce := b.registerPendingAction(learnerID, "violettanesterova", learninghub.PendingAction{
		Command: "cloud_request",
		Summary: "Запрос в ChatGPT",
		Payload: map[string]any{"type": "participant_question", "goal": "test"},
	})
	otherID := int64(100003)
	b.handleCallback(&tgbotapi.CallbackQuery{
		ID:      "cb-hijack",
		From:    &tgbotapi.User{ID: otherID},
		Data:    "learn_p_ok:" + nonce,
		Message: &tgbotapi.Message{Chat: &tgbotapi.Chat{ID: otherID, Type: "private"}, MessageID: 12},
	})
	// Nonce must still remain usable ONLY for its owner (violettanesterova)
	b.handleCallback(&tgbotapi.CallbackQuery{
		ID:      "cb-owner",
		From:    &tgbotapi.User{ID: learnerID},
		Data:    "learn_p_ok:" + nonce,
		Message: &tgbotapi.Message{Chat: &tgbotapi.Chat{ID: learnerID, Type: "private"}, MessageID: 13},
	})

	mu.Lock()
	defer mu.Unlock()
	foundSearch := false
	foundConfirm := false
	for _, r := range replies {
		if strings.Contains(r, "ML-REG-002") {
			foundSearch = true
		}
		if strings.Contains(r, "Подтверждено и сохранено") {
			foundConfirm = true
		}
	}
	if !foundSearch {
		t.Fatalf("expected learner /search result, got replies: %v", replies)
	}
	if !foundConfirm {
		t.Fatalf("expected owner server confirmation to succeed after rejecting hijack attempt, got replies: %v", replies)
	}
}

func TestLearningNavigationPersistsModeAndKeepsCallbacksShort(t *testing.T) {
	var engineer int32
	var replies []string
	var mu sync.Mutex
	b, _ := newTestBot(t, &engineer, &replies, &mu)
	labels := [][]string{{"📅 Сегодня", "🗺 Roadmap"}, {"💬 Наставник", "📚 Библиотека"}, {"👤 Профиль", "☰ Ещё"}, {"🤝 Планы и помощники"}}
	kb := b.getLearnerKeyboard(true)
	if len(kb.Keyboard) != len(labels) {
		t.Fatalf("rows: %d", len(kb.Keyboard))
	}
	for i, row := range kb.Keyboard {
		if len(row) != len(labels[i]) {
			t.Fatalf("buttons: %v", row)
		}
		for j, button := range row {
			if button.Text != labels[i][j] {
				t.Fatalf("button: %q", button.Text)
			}
		}
	}
	const admin int64 = 100001
	b.setAdminMode(admin, "learning")
	b.adminMode = nil // Simulate process restart with the same configuration.
	if !b.isAdminLearningMode(admin) {
		t.Fatal("learning mode was not restored")
	}
	b.handleMessage(&IncomingMessage{Message: tgbotapi.Message{
		Chat: &tgbotapi.Chat{ID: admin, Type: "private"}, From: &tgbotapi.User{ID: admin}, Text: "/today",
	}})
	if engineer != 0 {
		t.Fatal("learning command escaped to the engineering agent")
	}
	if len("learn_appr_no:")+36+1+len(shortRef(strings.Repeat("a", 64))) > 64 {
		t.Fatal("proposal callback exceeds Telegram limit")
	}
	if len("learn_rep_"+shortRef(strings.Repeat("b", 64))) > 64 {
		t.Fatal("report callback exceeds Telegram limit")
	}
}

func TestLearnerCanReadScopedPlanWithExistingApprovals(t *testing.T) {
	var engineer int32
	var replies []string
	var mu sync.Mutex
	b, _ := newTestBot(t, &engineer, &replies, &mu)
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/context" || r.Header.Get("X-Learning-Participant") != "violettanesterova" {
			t.Errorf("unexpected Hub request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusForbidden)
			return
		}
		_, _ = w.Write([]byte(`{"participant":"violettanesterova","proposals":[{
			"id":"week","title":"Общий старт","reason":"Начинаем с базы","affected":["ardont","violettanesterova","zaharoleynikov1"],
			"approvals":{"ardont":{"decision":"approve"}},"items":[{"title":"Векторы","hours":0.5,
			"block":{"criteria":"Объяснить скалярное произведение","theory_url":"https://example.com/vectors"}}]}]}`))
	}))
	defer hub.Close()
	b.hubCli = learninghub.NewClient(hub.URL, strings.Repeat("x", 32))
	chat := &tgbotapi.Chat{ID: 100002, Type: "private"}
	user := &tgbotapi.User{ID: chat.ID}
	b.handleMessage(&IncomingMessage{Message: tgbotapi.Message{Chat: chat, From: user, Text: "/plans"}})
	b.handleLearnerCallback(&tgbotapi.CallbackQuery{Data: "learn_plan:week", From: user, Message: &tgbotapi.Message{Chat: chat}}, func(string, bool) {})
	mu.Lock()
	defer mu.Unlock()
	got := strings.Join(replies, "\n")
	for _, expected := range []string{"Планы и согласования", "Сколько часов", "Общий старт", "подтверждений 1 из 3", "Векторы", "Объяснить скалярное произведение", "Подтвердите блоки в дашборде"} {
		if !strings.Contains(got, expected) {
			t.Errorf("missing %q in %s", expected, got)
		}
	}
}
