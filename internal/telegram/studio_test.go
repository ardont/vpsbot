package telegram

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"vpsbot/internal/antigravity"
	"vpsbot/internal/auth"
	"vpsbot/internal/cgroups"
	"vpsbot/internal/config"
	"vpsbot/internal/projects"
	"vpsbot/internal/sysinfo"
)

func makeTestPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 16, 16))
	for y := 0; y < 16; y++ {
		for x := 0; x < 16; x++ {
			img.Set(x, y, color.RGBA{R: 30, G: 144, B: 255, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func newTestStudioBot(t *testing.T, tgSrv *httptest.Server, adminID, regularUserID, learnerID int64) *Bot {
	t.Helper()
	tmp := t.TempDir()

	botAPI, err := tgbotapi.NewBotAPIWithAPIEndpoint("123:test", tgSrv.URL+"/bot%s/%s")
	if err != nil {
		t.Fatal(err)
	}
	authStore, err := auth.NewStore(filepath.Join(tmp, "users.json"), adminID)
	if err != nil {
		t.Fatal(err)
	}
	if regularUserID > 0 {
		if err := authStore.AddUser(regularUserID, "friend", auth.RoleUser); err != nil {
			t.Fatal(err)
		}
	}
	if learnerID > 0 {
		if err := authStore.AddUser(learnerID, "student", auth.RoleLearner); err != nil {
			t.Fatal(err)
		}
	}
	projMgr, err := projects.NewManager(filepath.Join(tmp, "projects.json"), tmp)
	if err != nil {
		t.Fatal(err)
	}
	b := New(
		botAPI,
		&config.Config{
			TelegramAdminID: adminID,
			OpenAIAPIKey:    "sk-test-openai",
			GroqAPIKey:      "gsk-test-groq",
		},
		authStore,
		&sysinfo.SysInfo{},
		&cgroups.Manager{},
		antigravity.NewClient("http://127.0.0.1:1"),
		projMgr,
		nil,
	)
	b.studioDir = filepath.Join(tmp, "studio")
	b.sessionsFile = filepath.Join(tmp, "sessions.json")
	return b
}

func TestSanitizeStudioHTML(t *testing.T) {
	allowed := map[string]bool{
		"assets/img1.png": true,
	}
	dirty := `<!DOCTYPE html><html><head><style>
body { background: url("file:///etc/passwd"); }
.ok { background-image: url("assets/img1.png"); }
</style><script>alert(1)</script><link rel="stylesheet" href="https://evil.test/x.css"></head>
<body onclick="steal()">
<img src="assets/img1.png">
<img src="/etc/shadow">
<img src="../secret.png">
<img src="https://evil.test/track.png">
<iframe src="http://127.0.0.1:8080"></iframe>
</body></html>`

	got := sanitizeStudioHTML(dirty, allowed)
	for _, bad := range []string{"<script", "alert(1)", "<iframe", "<link", "onclick", "/etc/passwd", "/etc/shadow", "../secret.png", "evil.test", "127.0.0.1"} {
		if strings.Contains(got, bad) {
			t.Fatalf("sanitized HTML still contains forbidden substring %q:\n%s", bad, got)
		}
	}
	if !strings.Contains(got, `src="assets/img1.png"`) {
		t.Fatalf("expected allowed asset img1.png to stay preserved:\n%s", got)
	}
	if !strings.Contains(got, `url("assets/img1.png")`) {
		t.Fatalf("expected allowed CSS url(assets/img1.png) to stay preserved:\n%s", got)
	}
}

func TestStudioGenerateAndReplyEditForGrantedUser(t *testing.T) {
	origOpenAI := openAIBaseURL
	origTick := studioTimerTick
	studioTimerTick = 20 * time.Millisecond
	defer func() {
		openAIBaseURL = origOpenAI
		studioTimerTick = origTick
	}()

	pngBytes := makeTestPNG(t)
	pngB64 := base64.StdEncoding.EncodeToString(pngBytes)

	var mu sync.Mutex
	var editCount int
	var nextMsgID = 100

	tgSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		if strings.HasSuffix(r.URL.Path, "/editMessageText") {
			editCount++
		}
		nextMsgID++
		id := nextMsgID
		mu.Unlock()
		if strings.HasSuffix(r.URL.Path, "/getMe") {
			_, _ = w.Write([]byte(`{"ok":true,"result":{"id":1,"is_bot":true,"first_name":"Karita","username":"karita_test_bot"}}`))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok": true,
			"result": map[string]any{
				"message_id": id,
			},
		})
	}))
	defer tgSrv.Close()

	var openAICalls []string
	var gotEditPrompt string
	openAISrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		openAICalls = append(openAICalls, r.URL.Path)
		mu.Unlock()

		if strings.HasSuffix(r.URL.Path, "/images/generations") {
			time.Sleep(55 * time.Millisecond) // allow timer ticker to tick at least once
			var req map[string]any
			_ = json.NewDecoder(r.Body).Decode(&req)
			if req["model"] != imageModel() {
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"error":{"message":"Your organization must be verified to use the model gpt-image-1"}}`))
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{{"b64_json": pngB64}},
			})
			return
		}
		if strings.HasSuffix(r.URL.Path, "/images/edits") {
			if err := r.ParseMultipartForm(10 << 20); err != nil {
				t.Fatalf("ParseMultipartForm: %v", err)
			}
			gotEditPrompt = r.FormValue("prompt")
			f, _, err := r.FormFile("image")
			if err != nil {
				t.Fatalf("missing image form file: %v", err)
			}
			rawImg, _ := io.ReadAll(f)
			_ = f.Close()
			if len(rawImg) == 0 {
				t.Fatal("empty uploaded edit image")
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{{"b64_json": pngB64}},
			})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer openAISrv.Close()
	openAIBaseURL = openAISrv.URL

	adminID := int64(5342950903)
	userID := int64(876850832)
	learnerID := int64(1217766070)
	b := newTestStudioBot(t, tgSrv, adminID, userID, learnerID)

	if err := b.auth.SetImageAccess(adminID, userID, "openai"); err != nil {
		t.Fatal(err)
	}
	// 1. Regular user runs /img
	b.handleMessage(&IncomingMessage{
		Message: tgbotapi.Message{
			MessageID: 10,
			From:      &tgbotapi.User{ID: userID, FirstName: "Friend"},
			Chat:      &tgbotapi.Chat{ID: userID, Type: "private"},
			Text:      "/img человек на электросамокате зимой в Казани",
		},
	})

	mu.Lock()
	if len(openAICalls) != 1 {
		t.Fatalf("expected one generation request, got %v", openAICalls)
	}
	if editCount == 0 {
		t.Fatalf("expected live timer to send at least 1 editMessageText tick, got %d", editCount)
	}
	mu.Unlock()

	s := b.loadStudioSession(userID)
	if len(s.Assets) != 1 || s.Assets[0].MsgID == 0 {
		t.Fatalf("expected 1 saved studio asset with MsgID, got %+v", s.Assets)
	}
	firstMsgID := s.Assets[0].MsgID

	// 2. Regular user replies directly to the bot's photo with an edit instruction
	b.handleMessage(&IncomingMessage{
		Message: tgbotapi.Message{
			MessageID: 20,
			From:      &tgbotapi.User{ID: userID, FirstName: "Friend"},
			Chat:      &tgbotapi.Chat{ID: userID, Type: "private"},
			ReplyToMessage: &tgbotapi.Message{
				MessageID: firstMsgID,
			},
			Text: "добавь вечерний свет и сильный снег",
		},
	})

	if gotEditPrompt != "добавь вечерний свет и сильный снег" {
		t.Fatalf("expected reply-to-photo edit prompt, got %q", gotEditPrompt)
	}
	s = b.loadStudioSession(userID)
	if len(s.Assets) != 2 {
		t.Fatalf("expected 2 assets after edit, got %d", len(s.Assets))
	}

	// 3. Learner must remain blocked from Studio callbacks
	var denied string
	b.handleCallback(&tgbotapi.CallbackQuery{
		ID:   "cb1",
		From: &tgbotapi.User{ID: learnerID},
		Message: &tgbotapi.Message{
			MessageID: 55,
			Chat:      &tgbotapi.Chat{ID: learnerID, Type: "private"},
		},
		Data: "st_home",
	})
	_ = denied
	if b.studioCanUse(learnerID) {
		t.Fatal("expected RoleLearner to be blocked from Studio")
	}
}

func TestStudioDiscussionAndRealWeasyPrintPDF(t *testing.T) {
	if _, err := exec.LookPath("weasyprint"); err != nil {
		t.Skip("weasyprint not installed")
	}

	origGroq := groqChatURL
	origTick := studioTimerTick
	studioTimerTick = 20 * time.Millisecond
	defer func() {
		groqChatURL = origGroq
		studioTimerTick = origTick
	}()

	var mu sync.Mutex
	var sentDoc bool
	tgSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/sendDocument") {
			mu.Lock()
			sentDoc = true
			mu.Unlock()
		}
		if strings.HasSuffix(r.URL.Path, "/getMe") {
			_, _ = w.Write([]byte(`{"ok":true,"result":{"id":1,"is_bot":true,"first_name":"Karita","username":"karita_test_bot"}}`))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":     true,
			"result": map[string]any{"message_id": 200},
		})
	}))
	defer tgSrv.Close()

	groqSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Messages []map[string]string `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		sys := body.Messages[0]["content"]
		content := "Отличная идея! Можем сделать тёплый закат над Кремлём.\nREADY_IMAGE_PROMPT: Kazan Kremlin winter sunset, person on electric scooter\nREADY_PDF_TOPIC: Зимняя прогулка по Казани"
		if strings.Contains(sys, "WeasyPrint") {
			content = `<!DOCTYPE html><html lang="ru"><head><meta charset="utf-8"><style>body{font-family:sans-serif;padding:20px;}</style></head><body><h1>Зимняя Казань</h1><img src="assets/img1.png"><script>alert(1)</script></body></html>`
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{
				{"message": map[string]any{"content": content}},
			},
		})
	}))
	defer groqSrv.Close()
	groqChatURL = groqSrv.URL

	adminID := int64(5342950903)
	userID := int64(876850832)
	b := newTestStudioBot(t, tgSrv, adminID, userID, 0)

	// Pre-seed one PNG asset and activate Studio
	userDir := b.studioUserDir(userID)
	_ = os.MkdirAll(filepath.Join(userDir, "assets"), 0o755)
	_ = os.WriteFile(filepath.Join(userDir, "assets", "img1.png"), makeTestPNG(t), 0o600)
	s := b.loadStudioSession(userID)
	b.studioLock()
	s.Active = true
	s.NextSeq = 1
	s.Assets = []studioAsset{{
		ID:             "img1",
		RelPath:        "assets/img1.png",
		Prompt:         "Самокат в Казани",
		SelectedForPDF: true,
		CreatedAt:      time.Now(),
	}}
	b.saveStudioSession(s)
	b.studioUnlock()

	// 1. Discuss in active Studio mode
	b.handleMessage(&IncomingMessage{
		Message: tgbotapi.Message{
			MessageID: 30,
			From:      &tgbotapi.User{ID: userID, FirstName: "Friend"},
			Chat:      &tgbotapi.Chat{ID: userID, Type: "private"},
			Text:      "Давай сделаем буклет про поездку в Казань с этой картинкой",
		},
	})
	s = b.loadStudioSession(userID)
	if s.ProposedPDF != "Зимняя прогулка по Казани" {
		t.Fatalf("expected ProposedPDF from discussion, got %q", s.ProposedPDF)
	}

	// 2. Build actual PDF with WeasyPrint + pdftoppm
	b.runStudioPDF(userID, userID, s.ProposedPDF, 30)

	mu.Lock()
	if !sentDoc {
		t.Fatal("expected sendDocument to deliver compiled PDF")
	}
	mu.Unlock()

	s = b.loadStudioSession(userID)
	if s.LastPDFRel == "" {
		t.Fatal("expected LastPDFRel to be recorded")
	}
	pdfBytes, err := os.ReadFile(filepath.Join(userDir, s.LastPDFRel))
	if err != nil || !bytes.HasPrefix(pdfBytes, []byte("%PDF-")) {
		t.Fatalf("expected valid PDF output, err=%v len=%d", err, len(pdfBytes))
	}
}
