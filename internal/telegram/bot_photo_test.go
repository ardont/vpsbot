package telegram

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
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

func TestHandleIncomingPhotoBurstNoOverwrite(t *testing.T) {
	origDebounce := photoBatchDebounce
	photoBatchDebounce = 120 * time.Millisecond
	defer func() { photoBatchDebounce = origDebounce }()

	tmp := t.TempDir()
	projDir := ""

	var mu sync.Mutex
	var agyPrompts []string

	tgSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/getMe") {
			_, _ = w.Write([]byte(`{"ok":true,"result":{"id":1,"is_bot":true,"first_name":"Karita","username":"karita_test_bot"}}`))
			return
		}
		if strings.HasSuffix(r.URL.Path, "/getFile") {
			_ = r.ParseForm()
			fid := r.FormValue("file_id")
			_, _ = w.Write([]byte(fmt.Sprintf(`{"ok":true,"result":{"file_id":"%s","file_unique_id":"u_%s","file_path":"photos/%s.jpg"}}`, fid, fid, fid)))
			return
		}
		if strings.HasPrefix(r.URL.Path, "/file/bot") {
			_, _ = w.Write([]byte("FAKEJPEG_" + filepath.Base(r.URL.Path)))
			return
		}
		_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":99}}`))
	}))
	t.Cleanup(tgSrv.Close)

	botAPI, err := tgbotapi.NewBotAPIWithAPIEndpoint("123:test", tgSrv.URL+"/bot%s/%s")
	if err != nil {
		t.Fatal(err)
	}

	agySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if p, ok := body["prompt"].(string); ok {
			mu.Lock()
			agyPrompts = append(agyPrompts, p)
			mu.Unlock()
		}
		w.Header().Set("Content-Type", "application/x-ndjson")
		_, _ = w.Write([]byte(`{"type":"done","reply":"ok"}` + "\n"))
	}))
	t.Cleanup(agySrv.Close)

	adminID := int64(5342950903)
	authStore, err := auth.NewStore(filepath.Join(tmp, "users.json"), adminID)
	if err != nil {
		t.Fatal(err)
	}
	projMgr, err := projects.NewManager(filepath.Join(tmp, "projects.json"), tmp)
	if err != nil {
		t.Fatal(err)
	}
	proj, err := projMgr.CreateProject("finlit", "finlit notes")
	if err != nil {
		t.Fatal(err)
	}
	projDir = proj.Path
	if err := projMgr.SetUserActiveProject(adminID, "finlit"); err != nil {
		t.Fatal(err)
	}

	b := New(
		botAPI,
		&config.Config{TelegramAdminID: adminID, AntigravityAPIURL: agySrv.URL},
		authStore,
		&sysinfo.SysInfo{},
		&cgroups.Manager{},
		antigravity.NewClient(agySrv.URL),
		projMgr,
		nil,
	)
	b.studioDir = filepath.Join(tmp, "studio")
	b.monitorsFile = filepath.Join(tmp, "monitors.json")
	b.sessionsFile = filepath.Join(tmp, "sessions.json")

	const totalPhotos = 12
	var wg sync.WaitGroup
	for i := 1; i <= totalPhotos; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			capTxt := ""
			if idx == totalPhotos {
				capTxt = "Объедини все фото в конспект"
			}
			b.handleIncomingPhoto(&IncomingMessage{
				Message: tgbotapi.Message{
					MessageID:    1000 + idx,
					MediaGroupID: fmt.Sprintf("album_%d", (idx-1)/5),
					Chat:         &tgbotapi.Chat{ID: adminID, Type: "private"},
					From:         &tgbotapi.User{ID: adminID, UserName: "ardont"},
					Caption:      capTxt,
					Photo:        []tgbotapi.PhotoSize{{FileID: fmt.Sprintf("f_%d", idx), FileUniqueID: fmt.Sprintf("u_%d", idx), Width: 100, Height: 100}},
				},
			})
		}(i)
	}
	wg.Wait()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(agyPrompts)
		mu.Unlock()
		if n > 0 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	entries, err := os.ReadDir(projDir)
	if err != nil {
		t.Fatal(err)
	}
	photoCount := 0
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "photo_") && strings.HasSuffix(e.Name(), ".jpg") {
			photoCount++
		}
	}
	if photoCount != totalPhotos {
		t.Fatalf("expected %d distinct saved photos, got %d", totalPhotos, photoCount)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(agyPrompts) != 1 {
		t.Fatalf("expected 1 batched AI prompt for 12 photos, got %d", len(agyPrompts))
	}
	prompt := agyPrompts[0]
	for idx := 1; idx <= totalPhotos; idx++ {
		needle := fmt.Sprintf("_m%d.jpg", 1000+idx)
		if !strings.Contains(prompt, needle) {
			t.Fatalf("expected prompt to contain photo %s, got:\n%s", needle, prompt)
		}
	}
	if !strings.Contains(prompt, "Объедини все фото в конспект") {
		t.Fatalf("expected merged caption in prompt, got:\n%s", prompt)
	}
}
