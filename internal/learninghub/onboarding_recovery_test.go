package learninghub

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestOnboardingRecoveryThroughMCP(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pending")
	t.Setenv("HYDROGEN_PENDING_FILE", path)
	var requests int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		var body map[string]any
		if e := json.NewDecoder(r.Body).Decode(&body); e != nil {
			t.Error(e)
		}
		if r.URL.Path != "/api/command/onboarding" || body["goals"] != "Учить Python; Освоить SQL" || body["weekly_hours"] != 5.0 {
			t.Errorf("unexpected normalized payload %v", body)
		}
		if r.Header.Get("X-Learning-Participant") != "" || r.Header.Get("Idempotency-Key") == "" {
			t.Error("wrong request scope")
		}
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()
	client := NewTurnClient(srv.URL, strings.Repeat("x", 32))
	if text, failed := execMCPTool(context.Background(), client, "fixture", "hub_save_onboarding", `{"goals":" "}`); !failed || !strings.Contains(text, "missing_goal") {
		t.Fatal(text)
	}
	if text, failed := execMCPTool(context.Background(), client, "fixture", "hub_save_onboarding", `{"onboarding":{"goal":["Учить Python","Освоить SQL"],"weekly_hours":5}}`); failed {
		t.Fatal(text)
	}
	if requests != 1 {
		t.Fatalf("expected one write, saw %d", requests)
	}
	events := readToolDiagnostics(path)
	if len(events) != 2 || events[0].Code != "missing_goal" || events[1].Code != "normalized" {
		t.Fatalf("unexpected diagnostics %v", events)
	}
	for _, raw := range []string{`{"goals":"A","goal":"B"}`, `{"goals":42}`, `{"goals":"` + strings.Repeat("😀", 501) + `"}`} {
		if payload, _ := onboardingPayload(raw); payload != nil {
			t.Fatal("ambiguous or invalid input accepted")
		}
	}
}
