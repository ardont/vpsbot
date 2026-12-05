package learninghub

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"syscall"
	"unicode/utf16"
)

// Tool diagnostics contain categories and HTTP status only, never prompts or API response bodies.
type ToolDiagnostic struct {
	Tool string `json:"tool"`
	Code string `json:"code"`
	HTTP int    `json:"http,omitempty"`
}

var goalKeys = []string{"goals", "goal", "learning_goal", "learning_goals", "primary_goal", "target_goal"}

func onboardingPayload(raw string) (map[string]any, string) {
	var outer map[string]any
	if json.Unmarshal([]byte(raw), &outer) != nil || outer == nil {
		return nil, "invalid_arguments"
	}
	payload := outer
	normalized := false
	if val, has := outer["onboarding"]; has {
		if len(outer) != 1 {
			return nil, "conflicting_goals"
		}
		inner, ok := val.(map[string]any)
		if !ok {
			return nil, "invalid_arguments"
		}
		payload = inner
		normalized = true
	}
	var goal string
	for _, key := range goalKeys {
		value, present := payload[key]
		if !present || value == nil {
			continue
		}
		var candidate string
		switch v := value.(type) {
		case string:
			candidate = strings.TrimSpace(v)
		case []any:
			parts := make([]string, 0, len(v))
			for _, item := range v {
				s, ok := item.(string)
				if !ok {
					return nil, "invalid_goal_type"
				}
				if trimmed := strings.TrimSpace(s); trimmed != "" {
					parts = append(parts, trimmed)
				}
			}
			candidate = strings.Join(parts, "; ")
			normalized = true
		default:
			return nil, "invalid_goal_type"
		}
		if candidate == "" {
			continue
		}
		if goal != "" && goal != candidate {
			return nil, "conflicting_goals"
		}
		goal = candidate
		if key != "goals" {
			normalized = true
		}
	}
	if goal == "" {
		return nil, "missing_goal"
	}
	if len(utf16.Encode([]rune(goal))) > 1000 {
		return nil, "goal_too_long"
	}
	for _, key := range goalKeys {
		delete(payload, key)
	}
	payload["goals"] = goal
	if normalized {
		return payload, "normalized"
	}
	return payload, "saved"
}

func appendToolDiagnostic(d ToolDiagnostic) {
	path := strings.TrimSpace(os.Getenv("HYDROGEN_PENDING_FILE"))
	if path == "" {
		return
	}
	fd, err := syscall.Open(path+".diagnostics", syscall.O_WRONLY|syscall.O_APPEND|syscall.O_CREAT|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0600)
	if err != nil {
		return
	}
	f := os.NewFile(uintptr(fd), path)
	defer f.Close()
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() || info.Size() >= 8192 {
		return
	}
	_ = json.NewEncoder(f).Encode(d)
}

func readToolDiagnostics(path string) []ToolDiagnostic {
	fd, err := syscall.Open(path+".diagnostics", syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil
	}
	f := os.NewFile(uintptr(fd), path)
	defer f.Close()
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
		return nil
	}
	sc := bufio.NewScanner(io.LimitReader(f, 8192))
	var events []ToolDiagnostic
	for sc.Scan() {
		var d ToolDiagnostic
		if json.Unmarshal(sc.Bytes(), &d) != nil {
			continue
		}
		if !knownLearningTool(d.Tool) {
			continue
		}
		switch d.Code {
		case "invalid_arguments", "invalid_goal_type", "missing_goal", "conflicting_goals", "goal_too_long", "saved", "normalized", "tool_error", "hub_error":
			if d.HTTP != 0 && (d.HTTP < 400 || d.HTTP > 599) {
				continue
			}
			events = append(events, d)
		}
	}
	return events
}

func knownLearningTool(name string) bool {
	for _, spec := range mcpToolSpecs() {
		if spec["name"] == name {
			return true
		}
	}
	return false
}

func onboardingArgumentError(code string) string {
	return fmt.Sprintf(`{"error":"%s","message":"Use top-level goals as one non-empty string, at most 1000 characters. Use the already confirmed answers in this conversation. Do not read files or ask the full questionnaire again."}`, code)
}
