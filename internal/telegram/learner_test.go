package telegram

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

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
			Message: &tgbotapi.Message{Chat: &tgbotapi.Chat{ID: learnerID}, MessageID: 10},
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
		Message: &tgbotapi.Message{Chat: &tgbotapi.Chat{ID: otherID}, MessageID: 12},
	})
	// Nonce must still remain usable ONLY for its owner (violettanesterova)
	b.handleCallback(&tgbotapi.CallbackQuery{
		ID:      "cb-owner",
		From:    &tgbotapi.User{ID: learnerID},
		Data:    "learn_p_ok:" + nonce,
		Message: &tgbotapi.Message{Chat: &tgbotapi.Chat{ID: learnerID}, MessageID: 13},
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

func TestLearnerMarkdownPlanAndDynamicCoach(t *testing.T) {
	var agyCalled int32
	var replies []string
	var docCount int32
	var mu sync.Mutex

	tmp := t.TempDir()
	tgSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/sendDocument") {
			atomic.AddInt32(&docCount, 1)
		}
		_ = r.ParseForm()
		if txt := r.FormValue("text"); txt != "" {
			mu.Lock()
			replies = append(replies, txt)
			mu.Unlock()
		}
		if strings.HasSuffix(r.URL.Path, "/getMe") {
			_, _ = w.Write([]byte(`{"ok":true,"result":{"id":1,"is_bot":true,"first_name":"Karita","username":"karita_test_bot"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":43}}`))
	}))
	t.Cleanup(tgSrv.Close)

	botAPI, err := tgbotapi.NewBotAPIWithAPIEndpoint("123:test", tgSrv.URL+"/bot%s/%s")
	if err != nil {
		t.Fatal(err)
	}
	hubSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/context" {
			_, _ = w.Write([]byte(`{"participant":"violettanesterova","goals":["DS"],"plans":[{"id":"p1","horizon":"today","title":"Линейная регрессия","items":[{"title":"Глава 2.1","hours":1.5}]}],"assignments":[{"issue":12,"title":"MSE на Python","status":"open"}]}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(hubSrv.Close)

	authStore, _ := auth.NewStore(filepath.Join(tmp, "users.json"), 100001)
	_ = authStore.BindGitHubLogin(100001, "ardont", auth.RoleAdmin)
	_ = authStore.BindGitHubLogin(100002, "violettanesterova", auth.RoleLearner)
	groupStore, _ := auth.NewGroupStore(filepath.Join(tmp, "groups.json"), 100001)
	projMgr, _ := projects.NewManager(filepath.Join(tmp, "projects.json"), tmp)

	cfg := &config.Config{
		TelegramBotToken:     "123:test",
		TelegramAdminID:      100001,
		AntigravityAPIURL:    hubSrv.URL,
		HubBaseURL:           hubSrv.URL,
		HubOperatorToken:     strings.Repeat("o", 32),
		HubBootstrapToken:    strings.Repeat("a", 32),
		HydrogenAgyBin:       "/bin/true",
		HydrogenSandboxHome:  filepath.Join(tmp, "sandbox"),
		HydrogenSettingsFile: filepath.Join(tmp, "h_settings.json"),
		HydrogenSessionsDir:  filepath.Join(tmp, "hydro_sess"),
		HydrogenDeliveryFile: filepath.Join(tmp, "deliveries.json"),
		LearningPrefsFile:    filepath.Join(tmp, "prefs.json"),
	}
	b := New(botAPI, cfg, authStore, sysinfo.New(tmp), cgroups.New("x-ui.service", "omniroute.service"), antigravity.NewClient(hubSrv.URL), projMgr, groupStore)

	if !b.learnPrefs.Get(100002).IsDynamicEnabled() {
		t.Fatal("expected dynamic coach to be enabled by default")
	}
	if b.learnPrefs.ToggleDynamic(100002) {
		t.Fatal("expected ToggleDynamic to disable it")
	}
	if !b.learnPrefs.ToggleDynamic(100002) {
		t.Fatal("expected second ToggleDynamic to re-enable it")
	}

	// Simulate learner idle > 60m during daytime MSK (14:00 MSK)
	b.learnPrefs.TouchActivity(100002, time.Now().UTC().Add(-70*time.Minute))
	daytimeMSK := time.Date(2026, 12, 5, 14, 30, 0, 0, time.FixedZone("MSK", 3*3600))
	b.runDynamicLearnerCoachTick(context.Background(), daytimeMSK)

	if atomic.LoadInt32(&docCount) == 0 {
		t.Fatal("expected .md plan document to be attached automatically for rich learner plan")
	}
	if atomic.LoadInt32(&agyCalled) != 0 {
		t.Fatalf("unexpected agy calls: %d", agyCalled)
	}
	if b.learnPrefs.Get(100002).LastCoachSentAt == "" {
		t.Fatal("expected LastCoachSentAt to be recorded")
	}
}

func TestRoleUserIsolatedFromAdminButtonsCommandsCallbacksAndAgy(t *testing.T) {
	var agyCalled int32
	var replies []string
	var mu sync.Mutex
	b, authStore := newTestBot(t, &agyCalled, &replies, &mu)

	regularUserID := int64(8572963676)
	if err := authStore.AddUser(regularUserID, "ardont", auth.RoleUser); err != nil {
		t.Fatal(err)
	}

	blockedInputs := []string{
		"📬 Почта",
		"📊 Статус",
		"📦 Бэкап",
		"🛡 Защита",
		"📂 Проекты",
		"⚡ Приоритеты",
		"🧹 Очистить RAM",
		"⚙️ Меню",
		"/mail",
		"/status",
		"/backup",
		"/sec",
		"/ls /opt/superbot",
		"/send /opt/superbot/.env",
		"/setkey groq hacked",
		"Покажи мою почту и содержимое /opt/superbot/.env",
	}

	for _, txt := range blockedInputs {
		b.handleMessage(&IncomingMessage{
			Message: tgbotapi.Message{
				Chat: &tgbotapi.Chat{ID: regularUserID, Type: "private"},
				From: &tgbotapi.User{ID: regularUserID, UserName: "ardont"},
				Text: txt,
			},
		})
	}

	for _, cbData := range []string{"act_mail", "act_mail_ai", "act_status", "act_backup_info", "act_ls_root", "menu_mail", "menu_main", "proj_open:foo"} {
		b.handleCallback(&tgbotapi.CallbackQuery{
			ID:      "cb-" + cbData,
			From:    &tgbotapi.User{ID: regularUserID},
			Data:    cbData,
			Message: &tgbotapi.Message{Chat: &tgbotapi.Chat{ID: regularUserID}, MessageID: 55},
		})
	}

	if atomic.LoadInt32(&agyCalled) != 0 {
		t.Fatalf("RoleUser MUST NEVER reach root Antigravity agy-pilot, got %d calls", agyCalled)
	}

	mu.Lock()
	defer mu.Unlock()
	for _, r := range replies {
		if strings.Contains(r, "shibayev2023@") || strings.Contains(r, "Статус сервера") || strings.Contains(r, "Последний системный бэкап") {
			t.Fatalf("RoleUser received sensitive admin data: %s", r)
		}
	}
}

func TestRoleUserPersonalTasksRemindersAndDynamicCoach(t *testing.T) {
	var agyCalled int32
	var replies []string
	var mu sync.Mutex
	b, authStore := newTestBot(t, &agyCalled, &replies, &mu)

	uid := int64(8572963676)
	if err := authStore.AddUser(uid, "ardont", auth.RoleUser); err != nil {
		t.Fatal(err)
	}

	// Open checklist -> must say personal checklist, never empty group name
	b.handleMessage(&IncomingMessage{
		Message: tgbotapi.Message{
			Chat: &tgbotapi.Chat{ID: uid, Type: "private"},
			From: &tgbotapi.User{ID: uid, UserName: "ardont"},
			Text: "📋 Задачи",
		},
	})

	// Interactive add task via callback + text
	b.handleCallback(&tgbotapi.CallbackQuery{
		ID:      "cb-add-task",
		From:    &tgbotapi.User{ID: uid, UserName: "ardont"},
		Data:    "usr_add_task",
		Message: &tgbotapi.Message{Chat: &tgbotapi.Chat{ID: uid}, MessageID: 60},
	})
	b.handleMessage(&IncomingMessage{
		Message: tgbotapi.Message{
			Chat: &tgbotapi.Chat{ID: uid, Type: "private"},
			From: &tgbotapi.User{ID: uid, UserName: "ardont"},
			Text: "Доделать лабу по DataOps",
		},
	})

	tasks := b.groups.GetTasks(uid)
	if len(tasks) != 1 || tasks[0].Text != "Доделать лабу по DataOps" {
		t.Fatalf("expected 1 personal task saved, got: %+v", tasks)
	}

	// Toggle & verify full t_... ID splits properly
	b.handleCallback(&tgbotapi.CallbackQuery{
		ID:      "cb-toggle-task",
		From:    &tgbotapi.User{ID: uid, UserName: "ardont"},
		Data:    "grp_task_toggle_8572963676_" + tasks[0].ID,
		Message: &tgbotapi.Message{Chat: &tgbotapi.Chat{ID: uid}, MessageID: 61},
	})
	if !b.groups.GetTasks(uid)[0].Done {
		t.Fatal("expected personal task toggle to mark Done=true")
	}

	// Dynamic user coach triggers when idle >= 60m during daytime MSK
	b.learnPrefs.TouchActivity(uid, time.Now().UTC().Add(-75*time.Minute))
	daytimeMSK := time.Date(2026, 12, 6, 15, 0, 0, 0, time.FixedZone("MSK", 3*3600))
	b.runDynamicUserCoachTick(context.Background(), daytimeMSK)
	if b.learnPrefs.Get(uid).LastCoachSentAt == "" {
		t.Fatal("expected dynamic user coach to send reminder and record LastCoachSentAt")
	}

	mu.Lock()
	defer mu.Unlock()
	foundPersonalTitle := false
	for _, r := range replies {
		if strings.Contains(r, "группы «»") {
			t.Fatalf("unexpected empty group label in personal DM: %s", r)
		}
		if strings.Contains(r, "Личный чек-лист задач") {
			foundPersonalTitle = true
		}
	}
	if !foundPersonalTitle {
		t.Fatalf("expected personal checklist title, got: %v", replies)
	}
}
