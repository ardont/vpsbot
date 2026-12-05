package telegram

import (
	"strings"
	"sync"
	"testing"
	"vpsbot/internal/learninghub"
)

func TestLearningAlertAndVerifiedOnboardingRecovery(t *testing.T) {
	var calls int32
	var replies []string
	var mu sync.Mutex
	b, _ := newTestBot(t, &calls, &replies, &mu)
	result := &learninghub.AskResult{Reply: "private questionnaire answer", ToolDiagnostics: []learninghub.ToolDiagnostic{{Tool: "hub_save_onboarding", Code: "missing_goal"}}}
	incident, failed := b.handleLearningDiagnostics(100002, result, nil)
	if !strings.Contains(incident, "incident-") || !strings.Contains(failed, "Не удалось") {
		t.Fatalf("unexpected failure notification %s %s", incident, failed)
	}
	b.handleLearningDiagnostics(100002, result, nil)
	_, saved := b.handleLearningDiagnostics(100002, &learninghub.AskResult{ToolDiagnostics: []learninghub.ToolDiagnostic{{Tool: "hub_save_onboarding", Code: "saved"}}}, nil)
	if !strings.Contains(saved, "Ошибка исправлена") {
		t.Fatal(saved)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(replies) != 1 || !strings.Contains(replies[0], "missing_goal") || strings.Contains(replies[0], result.Reply) {
		t.Fatalf("unexpected admin alerts %v", replies)
	}
}
