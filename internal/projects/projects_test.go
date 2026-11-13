package projects

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestProjectsManager(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "proj_test_*")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tempDir)

	dbFile := filepath.Join(tempDir, "projects.json")
	rootDir := filepath.Join(tempDir, "projects")

	mgr, err := NewManager(dbFile, rootDir)
	if err != nil {
		t.Fatalf("NewManager error: %v", err)
	}
	mgr.cronConfigFile = filepath.Join(tempDir, "cron.d")

	// 1. Create project
	proj, err := mgr.CreateProject("Parser", "Тестовый парсер")
	if err != nil {
		t.Fatalf("CreateProject failed: %v", err)
	}
	if proj.Name != "Parser" {
		t.Errorf("expected name Parser, got %s", proj.Name)
	}

	// 2. Duplicate create should fail
	if _, err := mgr.CreateProject("Parser", "dup"); err != ErrProjectExists {
		t.Errorf("expected ErrProjectExists, got %v", err)
	}

	// 3. User active project
	userID := int64(5342950903)
	if p := mgr.GetUserActiveProject(userID); p != nil {
		t.Errorf("expected nil active project, got %v", p)
	}

	if err := mgr.SetUserActiveProject(userID, "Parser"); err != nil {
		t.Fatalf("SetUserActiveProject failed: %v", err)
	}

	active := mgr.GetUserActiveProject(userID)
	if active == nil || active.Name != "Parser" {
		t.Fatalf("expected Parser, got %v", active)
	}

	// 4. Conversation ID
	if err := mgr.SetProjectConversationID("Parser", "conv-12345"); err != nil {
		t.Fatalf("SetProjectConversationID failed: %v", err)
	}
	p, ok := mgr.GetProject("Parser")
	if !ok || p.ConversationID != "conv-12345" {
		t.Errorf("expected conv-12345, got %s", p.ConversationID)
	}

	// 5. Test Script Execution
	scriptPath := filepath.Join(proj.Path, "test.py")
	if err := os.WriteFile(scriptPath, []byte("print('HELLO_FROM_PROJECT')"), 0755); err != nil {
		t.Fatalf("failed to write script: %v", err)
	}

	out, _, err := mgr.ExecuteScript(context.Background(), "Parser", "test.py", nil)
	if err != nil {
		t.Fatalf("ExecuteScript failed: %v", err)
	}
	if out != "HELLO_FROM_PROJECT" {
		t.Errorf("expected HELLO_FROM_PROJECT, got %s", out)
	}

	// 6. Test Danger Checker
	isDanger, reason := CheckContentSafety("rm -rf /")
	if !isDanger {
		t.Errorf("expected rm -rf / to be flagged dangerous")
	}
	if reason == "" {
		t.Errorf("expected reason for dangerous command")
	}

	isSafe, _ := CheckContentSafety("python3 check.py")
	if isSafe {
		t.Errorf("expected python3 check.py to be safe")
	}

	// 7. Test Schedule
	job, err := mgr.AddSchedule("Parser", "0 */2 * * *", "python3 test.py", "Check prices", "script")
	if err != nil {
		t.Fatalf("AddSchedule failed: %v", err)
	}
	if job.CronExpr != "0 */2 * * *" {
		t.Errorf("expected 0 */2 * * *, got %s", job.CronExpr)
	}

	// 8. Reset Conversation
	if err := mgr.ResetProjectConversation("Parser"); err != nil {
		t.Fatalf("ResetProjectConversation failed: %v", err)
	}
	p, _ = mgr.GetProject("Parser")
	if p.ConversationID != "" {
		t.Errorf("expected empty conversationID, got %s", p.ConversationID)
	}

	// 9. Reset User Active Project (Global Mode)
	if err := mgr.SetUserActiveProject(userID, ""); err != nil {
		t.Fatalf("SetUserActiveProject empty failed: %v", err)
	}
	if p := mgr.GetUserActiveProject(userID); p != nil {
		t.Errorf("expected nil after exit, got %v", p)
	}
}
