package learninghub

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestClientRetriesAndStops(t *testing.T) {
	var attempts int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer secret-op-key" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"bad token"}`))
			return
		}
		if r.URL.Path == "/api/context" {
			n := atomic.AddInt32(&attempts, 1)
			if n == 1 {
				w.WriteHeader(http.StatusBadGateway)
				_, _ = w.Write([]byte(`{"error":"temp 502"}`))
				return
			}
			if r.Header.Get("X-Learning-Participant") != "violettanesterova" {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			_, _ = w.Write([]byte(`{"participant":"violettanesterova","assignments":[]}`))
			return
		}
		if r.URL.Path == "/api/command/cloud_request" {
			if r.Header.Get("Idempotency-Key") != "idem-123456" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"error":"conflict"}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	cli := NewClient(srv.URL, "secret-op-key")
	raw, err := cli.GetContext(context.Background(), "violettanesterova")
	if err != nil {
		t.Fatalf("expected retry to succeed, got %v", err)
	}
	if atomic.LoadInt32(&attempts) != 2 {
		t.Fatalf("expected 2 attempts, got %d", attempts)
	}
	if string(raw) == "" {
		t.Fatal("expected context payload")
	}

	// 409 must not retry and must return APIError{Status: 409}
	_, err = cli.CommandParticipant(context.Background(), "violettanesterova", "cloud_request", "idem-123456", map[string]any{"goal": "test"})
	apiErr, ok := err.(*APIError)
	if !ok || apiErr.Status != 409 {
		t.Fatalf("expected APIError 409, got %v", err)
	}

	// Empty participant must fail locally without hitting server
	if _, err := cli.GetContext(context.Background(), ""); err == nil {
		t.Fatal("expected error for empty participant")
	}
}

func TestDeliveryJournalDeduplication(t *testing.T) {
	p := filepath.Join(t.TempDir(), "deliveries.json")
	j1 := NewDeliveryJournal(p)
	if j1.HasDelivered("rep1", 100002, "review") {
		t.Fatal("should not be delivered initially")
	}
	j1.MarkDelivered("rep1", 100002, "review")

	j2 := NewDeliveryJournal(p)
	if !j2.HasDelivered("rep1", 100002, "review") {
		t.Fatal("expected persisted delivery flag")
	}
	if j2.HasDelivered("rep1", 100003, "review") {
		t.Fatal("different peer must be tracked separately")
	}
}

func TestHydrogenModelPolicySandboxAndIsolation(t *testing.T) {
	tmp := t.TempDir()
	sandbox := filepath.Join(tmp, "sandbox")
	sessDir := filepath.Join(tmp, "sessions")
	settingsFile := filepath.Join(tmp, "hydrogen_settings.json")

	hubSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/operator/turn_token" {
			login := r.Header.Get("X-Learning-Participant")
			_, _ = w.Write([]byte(`{"ok":true,"token":"lht_turn_` + login + `"}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer hubSrv.Close()

	cli := NewClient(hubSrv.URL, "op-token-super-secret")
	h := NewHydrogen(HydrogenConfig{
		AgyBin:           "/bin/true",
		SandboxHome:      sandbox,
		RunAsUser:        "nobody",
		DefaultModel:     ModelHydrogenMedium,
		SettingsFile:     settingsFile,
		SessionsDir:      sessDir,
		MCPBin:           "/usr/local/bin/superbot",
		HubBaseURL:       hubSrv.URL,
		HubOperatorToken: "op-token-super-secret",
	}, cli)

	// Reject non-Hydrogen models and disabled XHigh
	if err := h.SetModel("gemini-3-flash"); err == nil {
		t.Fatal("expected gemini-3-flash to be rejected")
	}
	if err := h.SetModel(ModelHydrogenXHigh); err == nil {
		t.Fatal("expected xhigh to be rejected while disabled")
	}
	if !h.ToggleXHigh() {
		t.Fatal("expected ToggleXHigh to enable")
	}
	if err := h.SetModel(ModelHydrogenXHigh); err != nil {
		t.Fatalf("expected xhigh allowed after admin toggle: %v", err)
	}
	_ = h.SetModel(ModelHydrogenMedium)

	var seenArgs [][]string
	var seenEnvs [][]string
	var seenRunAs []string
	h.runner = func(ctx context.Context, runAsUser, bin string, args []string, env []string, cwd string) ([]byte, []byte, error) {
		seenRunAs = append(seenRunAs, runAsUser)
		seenArgs = append(seenArgs, args)
		seenEnvs = append(seenEnvs, env)
		resp := map[string]any{
			"conversation_id": "conv-violetta-1",
			"status":          "SUCCESS",
			"response":        "Ответ от Gemini 4 Hydrogen Medium",
		}
		b, _ := json.Marshal(resp)
		return b, nil, nil
	}

	reply, err := h.Ask(context.Background(), 100002, "violettanesterova", "Что изучать сегодня?", nil)
	if err != nil {
		t.Fatalf("Ask failed: %v", err)
	}
	if !strings.Contains(reply, "Gemini 4 Hydrogen") {
		t.Fatalf("unexpected reply: %q", reply)
	}
	if len(seenRunAs) == 0 || (seenRunAs[0] != "nobody" && seenRunAs[0] != "agy-l-violettanesterova") {
		t.Fatalf("expected isolated RunAsUser forwarded to runner, got %v", seenRunAs)
	}

	// Verify per-participant sandbox files (deny rules + PreToolUse hook + scoped MCP)
	vHome := filepath.Join(sandbox, "participants", "violettanesterova")
	settingsData, err := os.ReadFile(filepath.Join(vHome, ".gemini", "config", "settings.json"))
	if err != nil || !strings.Contains(string(settingsData), "command(*)") {
		t.Fatalf("expected deny command(*) in root-owned config/settings.json, got %v %s", err, string(settingsData))
	}
	hooksData, err := os.ReadFile(filepath.Join(vHome, "workspace", ".agents", "hooks.json"))
	if err != nil || !strings.Contains(string(hooksData), "PreToolUse") {
		t.Fatalf("expected PreToolUse hook, got %v", err)
	}

	// Turn 2 must resume conversation_id and NEVER leak HUB_OPERATOR_TOKEN
	_, err = h.Ask(context.Background(), 100002, "violettanesterova", "Дальше", nil)
	if err != nil {
		t.Fatalf("Turn 2 failed: %v", err)
	}
	joined2 := strings.Join(seenArgs[1], " ")
	if !strings.Contains(joined2, "--conversation conv-violetta-1") || !strings.Contains(joined2, "--model gemini-4-hydrogen-medium") {
		t.Fatalf("expected --conversation and --model medium, got %s", joined2)
	}
	env0 := strings.Join(seenEnvs[0], "\n")
	if !strings.Contains(env0, "LEARNING_PARTICIPANT=violettanesterova") {
		t.Fatalf("expected LEARNING_PARTICIPANT in env")
	}
	if !strings.Contains(env0, "HUB_TURN_TOKEN=lht_turn_violettanesterova") {
		t.Fatalf("expected short-lived HUB_TURN_TOKEN in env, got %s", env0)
	}
	if strings.Contains(env0, "HUB_OPERATOR_TOKEN") || strings.Contains(env0, "op-token-super-secret") {
		t.Fatalf("HUB_OPERATOR_TOKEN MUST NEVER be passed to agy/MCP env!")
	}

	// Verify unknown RunAsUser fails closed
	if _, _, _, err := resolveRunCredential("definitely_missing_user_xyz_999"); err == nil {
		t.Fatal("expected unknown RunAsUser to fail closed")
	}
	if uid, _, _, err := resolveRunCredential("nobody"); err != nil || uid == 0 {
		t.Fatalf("expected nobody UID > 0 cleanly resolved, got uid=%d err=%v", uid, err)
	}

	// Separate participant has empty session
	other := h.LoadSession(100003, "zaharoleynikov1")
	if other.ConversationID != "" {
		t.Fatalf("expected isolated session for other participant")
	}

	// Pause blocks Ask cleanly without fallback
	h.TogglePaused()
	if _, err := h.Ask(context.Background(), 100002, "violettanesterova", "Привет", nil); err == nil {
		t.Fatal("expected error while Hydrogen is paused")
	}
	h.TogglePaused()

	// Concurrent requests with MaxConcurrent=1 must serialize cleanly, minting distinct turn_tokens AFTER queue wait and revoking after turn
	var revokedCount int32
	var mintedSeq int32
	hubConcSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/operator/turn_token":
			n := atomic.AddInt32(&mintedSeq, 1)
			login := r.Header.Get("X-Learning-Participant")
			_, _ = w.Write([]byte(`{"ok":true,"token":"lht_` + login + `_` + string(rune('0'+n)) + `"}`))
		case "/api/operator/revoke_turn_token":
			atomic.AddInt32(&revokedCount, 1)
			_, _ = w.Write([]byte(`{"ok":true}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer hubConcSrv.Close()
	h.hub = NewClient(hubConcSrv.URL, "op-token-super-secret")
	h.SetMaxConcurrent(1)

	var concurrentInFlight int32
	var maxObservedConcurrent int32
	h.runner = func(ctx context.Context, runAsUser, bin string, args []string, env []string, cwd string) ([]byte, []byte, error) {
		cur := atomic.AddInt32(&concurrentInFlight, 1)
		if cur > atomic.LoadInt32(&maxObservedConcurrent) {
			atomic.StoreInt32(&maxObservedConcurrent, cur)
		}
		defer atomic.AddInt32(&concurrentInFlight, -1)
		resp, _ := json.Marshal(map[string]any{"conversation_id": "c-" + runAsUser, "status": "SUCCESS", "response": "ok " + runAsUser})
		return resp, nil, nil
	}

	errCh := make(chan error, 2)
	go func() {
		_, e := h.Ask(context.Background(), 100002, "violettanesterova", "Q1", nil)
		errCh <- e
	}()
	go func() {
		_, e := h.Ask(context.Background(), 100003, "zaharoleynikov1", "Q2", nil)
		errCh <- e
	}()
	for i := 0; i < 2; i++ {
		if e := <-errCh; e != nil {
			t.Fatalf("concurrent Ask %d failed: %v", i, e)
		}
	}
	if maxObservedConcurrent != 1 {
		t.Fatalf("expected MaxConcurrent=1 strictly serialized, saw %d", maxObservedConcurrent)
	}
	if atomic.LoadInt32(&revokedCount) != 2 {
		t.Fatalf("expected both turn tokens revoked cleanly, got %d", revokedCount)
	}
}

func TestLearningMCPStdioBindsTurnTokenAndStagesConfirmations(t *testing.T) {
	var cloudPostCalled int32
	var progressPostCalled int32
	hubSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer lht_scoped_zahar" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		// Scoped turn client must NOT send X-Learning-Participant
		if r.Header.Get("X-Learning-Participant") != "" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		switch r.URL.Path {
		case "/api/context":
			_, _ = w.Write([]byte(`{"participant":"zaharoleynikov1","progress":[]}`))
		case "/api/command/progress":
			atomic.AddInt32(&progressPostCalled, 1)
			_, _ = w.Write([]byte(`{"ok":true,"target":"YH-PYTHON-2-2"}`))
		case "/api/command/cloud_request":
			atomic.AddInt32(&cloudPostCalled, 1)
			_, _ = w.Write([]byte(`{"ok":true}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer hubSrv.Close()

	pendingPath := filepath.Join(t.TempDir(), "pending.jsonl")
	t.Setenv("HUB_BASE_URL", hubSrv.URL)
	t.Setenv("HUB_TURN_TOKEN", "lht_scoped_zahar")
	t.Setenv("HUB_OPERATOR_TOKEN", "")
	t.Setenv("LEARNING_PARTICIPANT", "zaharoleynikov1")
	t.Setenv("HYDROGEN_PENDING_FILE", pendingPath)

	in := strings.NewReader(
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}` + "\n" +
			`{"jsonrpc":"2.0","id":10,"method":"tools/list","params":{}}` + "\n" +
			`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"hub_get_context","arguments":{}}}` + "\n" +
			`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"hub_mark_progress","arguments":{"topic_id":"YH-PYTHON-2-2","title":"2.2 Условия","statement":"Прошёл 2.2"}}}` + "\n" +
			// Attempt to bypass confirmation via LLM argument confirmed_by_participant=true MUST ONLY STAGE, NEVER POST!
			`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"hub_request_cloud","arguments":{"type":"participant_question","goal":"Проверить тест","confirmed_by_participant":true}}}` + "\n",
	)
	var out bytes.Buffer
	if err := serveLearningMCPStdio(in, &out); err != nil {
		t.Fatalf("MCP stdio failed: %v", err)
	}
	if strings.Contains(out.String(), `"required":null`) {
		t.Fatalf("JSON Schema 2020-12 violation: tools/list must never emit required:null (disables tools in agy): %s", out.String())
	}
	if !strings.Contains(out.String(), `zaharoleynikov1`) {
		t.Fatalf("expected participant context in MCP output, got %s", out.String())
	}
	if atomic.LoadInt32(&progressPostCalled) != 1 {
		t.Fatalf("expected hub_mark_progress to save progress cleanly, got %d", progressPostCalled)
	}
	if atomic.LoadInt32(&cloudPostCalled) != 0 {
		t.Fatalf("SECURITY VIOLATION: hub_request_cloud posted to Hub directly from LLM call without server-side confirmation!")
	}
	staged := readPendingActions(pendingPath)
	if len(staged) != 1 || staged[0].Command != "cloud_request" {
		t.Fatalf("expected 1 staged cloud_request pending action, got %+v", staged)
	}
}

func TestDefaultAgyRunnerDropsRootUID(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("UID drop test applies when parent runs as root")
	}
	base, err := os.MkdirTemp("", "hydrogen-uid-test-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(base)
	_ = os.Chmod(base, 0755)

	h := NewHydrogen(HydrogenConfig{
		AgyBin:      "/usr/bin/id",
		SandboxHome: filepath.Join(base, "sandbox"),
		RunAsUser:   "nobody",
	}, NewClient("http://127.0.0.1:0", "op-secret"))

	expectedRunner := "nobody"
	if _, _, _, uErr := resolveParticipantCredential("", "violettanesterova"); uErr == nil {
		expectedRunner = "agy-l-violettanesterova"
	}

	_, wsDir, err := h.EnsureSandboxFor("violettanesterova")
	if err != nil {
		t.Fatalf("EnsureSandboxFor failed: %v", err)
	}
	stdout, stderr, err := defaultAgyRunner(context.Background(), expectedRunner, "/usr/bin/id", []string{"-u"}, []string{"PATH=/usr/bin:/bin"}, wsDir)
	if err != nil {
		t.Fatalf("defaultAgyRunner failed as %s: %v stderr=%s", expectedRunner, err, string(stderr))
	}
	got := strings.TrimSpace(string(stdout))
	if got == "0" || got == "" {
		t.Fatalf("SECURITY VIOLATION: child process still ran as UID %q", got)
	}
	// Cross-user isolation: another OS user MUST be denied entry to violettanesterova's wsDir (0750 root:agy-l-violettanesterova)
	if expectedRunner == "agy-l-violettanesterova" {
		if _, _, crossErr := defaultAgyRunner(context.Background(), "nobody", "/usr/bin/id", []string{"-u"}, []string{"PATH=/usr/bin:/bin"}, wsDir); crossErr == nil {
			t.Fatal("SECURITY VIOLATION: different OS UID entered violettanesterova sandbox wsDir!")
		}
	}
	if _, _, err := defaultAgyRunner(context.Background(), "", "/usr/bin/id", []string{"-u"}, []string{"PATH=/usr/bin:/bin"}, wsDir); err == nil {
		t.Fatal("expected fail-closed error when parent is root and RunAsUser is empty")
	}
	if _, _, _, err := resolveParticipantCredential("root", ""); err == nil {
		t.Fatal("SECURITY VIOLATION: UID 0 root must always be rejected for learning agent")
	}

	// Verify RunLearningMCPStdio refuses UID 0
	if err := RunLearningMCPStdio(strings.NewReader(""), &bytes.Buffer{}); err == nil {
		t.Fatal("SECURITY VIOLATION: RunLearningMCPStdio must refuse UID 0")
	}

	// Verify root-owned immutable parent dirs & symlink attack rejection
	hooksPath := filepath.Join(wsDir, ".agents", "hooks.json")
	info, err := os.Lstat(hooksPath)
	if err != nil || info.Mode().Perm() != 0640 {
		t.Fatalf("expected root-owned 0640 hooks.json, got err=%v mode=%v", err, info.Mode().Perm())
	}
	settingsPath := filepath.Join(filepath.Dir(wsDir), ".gemini", "config", "settings.json")
	_ = os.Remove(settingsPath)
	_ = os.Symlink("/etc/passwd", settingsPath)
	if _, _, err := h.EnsureSandboxFor("violettanesterova"); err == nil {
		t.Fatal("SECURITY VIOLATION: EnsureSandboxFor must fail closed when a managed config path is replaced with a symlink")
	}
}
