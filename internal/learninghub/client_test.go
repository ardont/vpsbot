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

	cli := NewClient("http://127.0.0.1:0", "op-token")
	h := NewHydrogen(HydrogenConfig{
		AgyBin:           "/bin/true",
		SandboxHome:      sandbox,
		DefaultModel:     ModelHydrogenMedium,
		SettingsFile:     settingsFile,
		SessionsDir:      sessDir,
		MCPBin:           "/usr/local/bin/superbot",
		HubBaseURL:       "http://127.0.0.1:8787",
		HubOperatorToken: "op-token",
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
	h.runner = func(ctx context.Context, bin string, args []string, env []string, cwd string) ([]byte, []byte, error) {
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

	// Verify sandbox files (deny rules + PreToolUse hook + scoped MCP)
	settingsData, err := os.ReadFile(filepath.Join(sandbox, ".gemini", "antigravity-cli", "settings.json"))
	if err != nil || !strings.Contains(string(settingsData), "command(*)") {
		t.Fatalf("expected deny command(*) in settings.json, got %v %s", err, string(settingsData))
	}
	hooksData, err := os.ReadFile(filepath.Join(sandbox, "workspace", ".agents", "hooks.json"))
	if err != nil || !strings.Contains(string(hooksData), "PreToolUse") {
		t.Fatalf("expected PreToolUse hook, got %v", err)
	}

	// Turn 2 must resume conversation_id and bind LEARNING_PARTICIPANT
	_, err = h.Ask(context.Background(), 100002, "violettanesterova", "Дальше", nil)
	if err != nil {
		t.Fatalf("Turn 2 failed: %v", err)
	}
	joined2 := strings.Join(seenArgs[1], " ")
	if !strings.Contains(joined2, "--conversation conv-violetta-1") || !strings.Contains(joined2, "--model gemini-4-hydrogen-medium") {
		t.Fatalf("expected --conversation and --model medium, got %s", joined2)
	}
	if !strings.Contains(strings.Join(seenEnvs[0], " "), "LEARNING_PARTICIPANT=violettanesterova") {
		t.Fatalf("expected LEARNING_PARTICIPANT in env")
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
}

func TestLearningMCPStdioBindsParticipantFromEnv(t *testing.T) {
	hubSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/context" {
			_, _ = w.Write([]byte(`{"participant":"` + r.Header.Get("X-Learning-Participant") + `"}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer hubSrv.Close()

	t.Setenv("HUB_BASE_URL", hubSrv.URL)
	t.Setenv("HUB_OPERATOR_TOKEN", "op-secret")
	t.Setenv("LEARNING_PARTICIPANT", "zaharoleynikov1")

	in := strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}` + "\n" +
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"hub_get_context","arguments":{}}}` + "\n")
	var out bytes.Buffer
	if err := RunLearningMCPStdio(in, &out); err != nil {
		t.Fatalf("MCP stdio failed: %v", err)
	}
	if !strings.Contains(out.String(), `zaharoleynikov1`) || !strings.Contains(out.String(), `"isError":false`) {
		t.Fatalf("expected bound participant in MCP output, got %s", out.String())
	}
}
