package learninghub

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"
)

type mcpRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type mcpResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *mcpError       `json:"error,omitempty"`
}

type mcpError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// RunLearningMCPStdio serves a strictly scoped stdio MCP server for Antigravity Learning (Hydrogen).
// Refuses UID 0 and uses single-participant short-lived HUB_TURN_TOKEN (never shared HUB_OPERATOR_TOKEN).
func RunLearningMCPStdio(r io.Reader, w io.Writer) error {
	if os.Geteuid() == 0 {
		return fmt.Errorf("безопасность: --learning-mcp запрещено запускать от UID 0")
	}
	return serveLearningMCPStdio(r, w)
}

func serveLearningMCPStdio(r io.Reader, w io.Writer) error {
	hubURL := strings.TrimSpace(os.Getenv("HUB_BASE_URL"))
	turnTok := strings.TrimSpace(os.Getenv("HUB_TURN_TOKEN"))
	opTok := strings.TrimSpace(os.Getenv("HUB_OPERATOR_TOKEN"))
	participant := strings.TrimSpace(os.Getenv("LEARNING_PARTICIPANT"))

	var cli *Client
	if turnTok != "" {
		cli = NewTurnClient(hubURL, turnTok)
	} else {
		cli = NewClient(hubURL, opTok)
	}

	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)

	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var req mcpRequest
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			continue
		}
		if len(req.ID) == 0 || strings.HasPrefix(req.Method, "notifications/") {
			continue
		}

		resp := dispatchMCP(cli, participant, req)
		b, err := json.Marshal(resp)
		if err != nil {
			continue
		}
		_, _ = fmt.Fprintf(w, "%s\n", b)
	}
	return sc.Err()
}

func dispatchMCP(cli *Client, participant string, req mcpRequest) mcpResponse {
	switch req.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(req.Params, &p)
		ver := p.ProtocolVersion
		if ver == "" {
			ver = "2024-11-05"
		}
		return mcpResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"protocolVersion": ver,
				"capabilities":    map[string]any{"tools": map[string]any{}},
				"serverInfo":      map[string]any{"name": "learninghub", "version": "1.0.0"},
			},
		}
	case "ping":
		return mcpResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{}}
	case "tools/list":
		return mcpResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  map[string]any{"tools": mcpToolSpecs()},
		}
	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return mcpResponse{JSONRPC: "2.0", ID: req.ID, Error: &mcpError{Code: -32602, Message: "invalid params"}}
		}
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		text, isErr := execMCPTool(ctx, cli, participant, p.Name, string(p.Arguments))
		if isErr && p.Name != "hub_save_onboarding" && knownLearningTool(p.Name) && !strings.Contains(text, `"hub_request_failed"`) {
			appendToolDiagnostic(ToolDiagnostic{Tool: p.Name, Code: "tool_error"})
		}
		return mcpResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"content": []map[string]any{{"type": "text", "text": text}},
				"isError": isErr,
			},
		}
	default:
		return mcpResponse{JSONRPC: "2.0", ID: req.ID, Error: &mcpError{Code: -32601, Message: "method not found"}}
	}
}

func mcpToolSpecs() []map[string]any {
	t := func(name, desc string, props map[string]any, req []string) map[string]any {
		if props == nil {
			props = map[string]any{}
		}
		if req == nil {
			req = []string{}
		}
		return map[string]any{
			"name":        name,
			"description": desc,
			"inputSchema": map[string]any{
				"type":       "object",
				"properties": props,
				"required":   req,
			},
		}
	}
	return []map[string]any{
		t("hub_get_context", "Get the verified participant's compact Learning Hub context (goals, open tasks, approved plans, handbook progress, onboarding, schedule, proposals, cloud requests, reports).", map[string]any{}, nil),
		t("hub_search", "Search handbooks (knowledge/handbooks.md), curriculum docs, competencies, materials, GitHub mirror files, issues, PRs, and trusted reports.", map[string]any{
			"query": map[string]any{"type": "string", "description": "Search query (1-200 chars), e.g. Python 2.2, YH-PYTHON-2-2, #12, ML-REG-002"},
		}, []string{"query"}),
		t("hub_get_report", "Get exact original ChatGPT report JSON by 64-hex report SHA-256.", map[string]any{
			"report_id": map[string]any{"type": "string"},
		}, []string{"report_id"}),
		t("hub_rank_topics", "Get recommended next competencies/topics ranked by priorities and dependencies.", map[string]any{}, nil),
		t("hub_suggest_slots", "Suggest shared meeting time slots across active participants.", map[string]any{
			"participants": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
			"minutes":      map[string]any{"type": "integer"},
		}, []string{"participants"}),
		t("hub_mark_progress", "Record self-reported completion of a handbook paragraph or study topic privately (does NOT alter L0-L5 competency levels or approved plans).", map[string]any{
			"topic_id":        map[string]any{"type": "string", "description": "Topic/handbook ID e.g. YH-PYTHON-2-2"},
			"title":           map[string]any{"type": "string", "description": "Paragraph or topic title"},
			"source":          map[string]any{"type": "string", "description": "Source e.g. yandex-python, hse-ml, sql-academy"},
			"url":             map[string]any{"type": "string", "description": "Exact HTTPS link from knowledge/handbooks.md if known"},
			"part":            map[string]any{"type": "string", "enum": []string{"theory", "practice", "both"}},
			"status":          map[string]any{"type": "string", "enum": []string{"completed", "in_progress", "needs_review"}},
			"proof_type":      map[string]any{"type": "string", "enum": []string{"self_reported", "screenshot", "link"}},
			"solved_problems": map[string]any{"type": "string"},
			"statement":       map[string]any{"type": "string", "description": "Exact summary of what the participant completed or struggled with"},
		}, []string{"title", "statement"}),
		t("hub_save_onboarding", "Save confirmed private onboarding answers. Call with one top-level object, for example {\"goals\":\"Learn Python for data analysis\",\"weekly_hours\":5}. Do not read files to discover parameters. Does not alter L0-L5 or publish to GitHub.", map[string]any{
			"goals":              map[string]any{"type": "string", "minLength": 1, "maxLength": 1000, "description": "Confirmed learning goal, plain text. Required."},
			"target_timing":      map[string]any{"type": "string"},
			"interests":          map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
			"weekly_hours":       map[string]any{"type": "number"},
			"self_ratings":       map[string]any{"type": "object", "additionalProperties": map[string]any{"type": "string"}},
			"timezone":           map[string]any{"type": "string"},
			"schedule_notes":     map[string]any{"type": "string"},
			"completed_chapters": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
			"constraints":        map[string]any{"type": "string"},
			"preferred_format":   map[string]any{"type": "string"},
			"reminder_cadence":   map[string]any{"type": "string"},
		}, []string{"goals"}),
		t("hub_request_cloud", "Stage a new analysis request for cloud ChatGPT (server verifies confirmation via Telegram button before publishing).", map[string]any{
			"type":         map[string]any{"type": "string", "enum": []string{"participant_question", "research_topic", "analyze_course", "analyze_lecture", "select_exercises", "analyze_vacancy", "compare_work", "knowledge_check"}},
			"goal":         map[string]any{"type": "string"},
			"source_links": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
			"constraints":  map[string]any{"type": "string"},
			"completion":   map[string]any{"type": "string"},
			"priority":     map[string]any{"type": "string", "enum": []string{"normal", "high"}},
		}, []string{"type", "goal"}),
		t("hub_material_intake", "Stage an HTTPS study material for addition (server verifies confirmation via Telegram button).", map[string]any{
			"title":          map[string]any{"type": "string"},
			"url":            map[string]any{"type": "string"},
			"kind":           map[string]any{"type": "string", "enum": []string{"repository", "course", "lecture", "pdf", "text", "notebook", "exercise", "article", "book", "notes"}},
			"author":         map[string]any{"type": "string"},
			"source_version": map[string]any{"type": "string"},
			"skills":         map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
		}, []string{"title", "url", "kind"}),
		t("hub_report_reassess", "Stage a reassessment request for an existing report (server verifies confirmation via Telegram button).", map[string]any{
			"report_id": map[string]any{"type": "string"},
			"reason":    map[string]any{"type": "string"},
		}, []string{"report_id", "reason"}),
		t("hub_submit_work", "Stage a PR or HTTPS artifact submission for an assigned issue (server verifies confirmation via Telegram button).", map[string]any{
			"issue":    map[string]any{"type": "integer"},
			"revision": map[string]any{"type": "string"},
			"url":      map[string]any{"type": "string"},
			"summary":  map[string]any{"type": "string"},
		}, []string{"issue", "revision", "url"}),
		t("hub_update_profile", "Stage participant goals, weekly hours, or priorities update (server verifies confirmation via Telegram button).", map[string]any{
			"weekly_hours":        map[string]any{"type": "integer"},
			"career_goals":        map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
			"personal_priorities": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
		}, []string{"weekly_hours"}),
		t("hub_approve_plan", "Stage approval or rejection of a pending plan proposal (server verifies confirmation via Telegram button).", map[string]any{
			"id":       map[string]any{"type": "string"},
			"digest":   map[string]any{"type": "string"},
			"decision": map[string]any{"type": "string", "enum": []string{"approve", "decline"}},
			"reason":   map[string]any{"type": "string"},
		}, []string{"id", "digest", "decision"}),
	}
}

func execMCPTool(ctx context.Context, cli *Client, participant, name, rawArgs string) (string, bool) {
	if !cli.Enabled() {
		return `{"error":"Learning Hub API not configured"}`, true
	}
	if participant == "" {
		return `{"error":"participant identity is not set"}`, true
	}
	if strings.TrimSpace(rawArgs) == "" {
		rawArgs = "{}"
	}

	var out json.RawMessage
	var err error

	switch name {
	case "hub_get_context":
		out, err = cli.GetContext(ctx, participant)
	case "hub_search":
		var a struct {
			Query string `json:"query"`
		}
		if e := json.Unmarshal([]byte(rawArgs), &a); e != nil || strings.TrimSpace(a.Query) == "" {
			return `{"error":"query is required"}`, true
		}
		out, err = cli.Search(ctx, participant, a.Query)
	case "hub_get_report":
		var a struct {
			ReportID string `json:"report_id"`
		}
		if e := json.Unmarshal([]byte(rawArgs), &a); e != nil || strings.TrimSpace(a.ReportID) == "" {
			return `{"error":"report_id is required"}`, true
		}
		out, err = cli.GetReport(ctx, participant, a.ReportID)
	case "hub_rank_topics":
		out, err = cli.RankTopics(ctx, participant)
	case "hub_suggest_slots":
		var a map[string]any
		_ = json.Unmarshal([]byte(rawArgs), &a)
		out, err = cli.SuggestSlots(ctx, a)
	case "hub_mark_progress":
		var a map[string]any
		if e := json.Unmarshal([]byte(rawArgs), &a); e != nil {
			return `{"error":"invalid arguments"}`, true
		}
		out, err = cli.CommandParticipant(ctx, participant, "progress", NewIdempotencyKey("prog"), a)
	case "hub_save_onboarding":
		payload, code := onboardingPayload(rawArgs)
		if payload == nil {
			appendToolDiagnostic(ToolDiagnostic{Tool: name, Code: code})
			return onboardingArgumentError(code), true
		}
		// Client retries transient transport/502/503/504 failures with this same idempotency key.
		out, err = cli.CommandParticipant(ctx, participant, "onboarding", NewIdempotencyKey("onb"), payload)
		if err == nil {
			appendToolDiagnostic(ToolDiagnostic{Tool: name, Code: code})
		}
	case "hub_request_cloud":
		var a struct {
			Type        string   `json:"type"`
			Goal        string   `json:"goal"`
			SourceLinks []string `json:"source_links"`
			Constraints string   `json:"constraints"`
			Completion  string   `json:"completion"`
			Priority    string   `json:"priority"`
		}
		if e := json.Unmarshal([]byte(rawArgs), &a); e != nil || strings.TrimSpace(a.Goal) == "" {
			return `{"error":"invalid arguments"}`, true
		}
		return stagePendingAction("cloud_request", "Запрос в ChatGPT: "+a.Goal, map[string]any{
			"type":            a.Type,
			"goal":            a.Goal,
			"source_links":    a.SourceLinks,
			"constraints":     a.Constraints,
			"completion":      a.Completion,
			"priority":        a.Priority,
			"share_with_work": true,
		})
	case "hub_material_intake":
		var a struct {
			Title         string   `json:"title"`
			URL           string   `json:"url"`
			Kind          string   `json:"kind"`
			Author        string   `json:"author"`
			SourceVersion string   `json:"source_version"`
			Skills        []string `json:"skills"`
		}
		if e := json.Unmarshal([]byte(rawArgs), &a); e != nil || strings.TrimSpace(a.Title) == "" || strings.TrimSpace(a.URL) == "" {
			return `{"error":"invalid arguments"}`, true
		}
		return stagePendingAction("material_intake", fmt.Sprintf("Добавить материал: %s (%s)", a.Title, a.Kind), map[string]any{
			"title":           a.Title,
			"url":             a.URL,
			"kind":            a.Kind,
			"author":          a.Author,
			"source_version":  a.SourceVersion,
			"skills":          a.Skills,
			"share_with_work": true,
		})
	case "hub_report_reassess":
		var a struct {
			ReportID string `json:"report_id"`
			Reason   string `json:"reason"`
		}
		if e := json.Unmarshal([]byte(rawArgs), &a); e != nil || strings.TrimSpace(a.ReportID) == "" {
			return `{"error":"invalid arguments"}`, true
		}
		return stagePendingAction("report_reassess", "Пересмотр отчёта "+a.ReportID, map[string]any{
			"report_id":       a.ReportID,
			"reason":          a.Reason,
			"share_with_work": true,
		})
	case "hub_submit_work":
		var a map[string]any
		if e := json.Unmarshal([]byte(rawArgs), &a); e != nil {
			return `{"error":"invalid arguments"}`, true
		}
		return stagePendingAction("submission", fmt.Sprintf("Сдать работу по #%v", a["issue"]), a)
	case "hub_update_profile":
		var a map[string]any
		if e := json.Unmarshal([]byte(rawArgs), &a); e != nil {
			return `{"error":"invalid arguments"}`, true
		}
		a["confirmed"] = true
		return stagePendingAction("profile", "Обновить учебный профиль (часы/цели)", a)
	case "hub_approve_plan":
		var a map[string]any
		if e := json.Unmarshal([]byte(rawArgs), &a); e != nil {
			return `{"error":"invalid arguments"}`, true
		}
		if a["decision"] == "reject" {
			a["decision"] = "decline"
		}
		return stagePendingAction("approval", fmt.Sprintf("Решение по плану (%v)", a["decision"]), a)
	default:
		return fmt.Sprintf(`{"error":"unknown tool %s"}`, name), true
	}

	if err != nil {
		status := 0
		var httpErr *APIError
		if errors.As(err, &httpErr) {
			status = httpErr.Status
		}
		appendToolDiagnostic(ToolDiagnostic{Tool: name, Code: "hub_error", HTTP: status})
		b, _ := json.Marshal(map[string]any{"error": "hub_request_failed", "http_status": status})
		return string(b), true
	}
	if len(out) > 24000 {
		return string(out[:24000]), false
	}
	return string(out), false
}

// PendingAction represents a staged side-effecting Hub command awaiting server-side user button confirmation in Telegram.
type PendingAction struct {
	Command string         `json:"command"`
	Summary string         `json:"summary"`
	Payload map[string]any `json:"payload"`
}

func stagePendingAction(command, summary string, payload map[string]any) (string, bool) {
	pendingPath := strings.TrimSpace(os.Getenv("HYDROGEN_PENDING_FILE"))
	if pendingPath == "" {
		return `{"error":"confirmation_channel_unavailable","message":"Подтверждение на сервере недоступно; используйте меню Telegram для этого действия."}`, true
	}
	entry := PendingAction{
		Command: command,
		Summary: summary,
		Payload: payload,
	}
	line, err := json.Marshal(entry)
	if err != nil {
		return `{"error":"marshal_failed"}`, true
	}
	f, err := os.OpenFile(pendingPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		return `{"error":"stage_failed"}`, true
	}
	defer f.Close()
	if _, err := f.Write(append(line, '\n')); err != nil {
		return `{"error":"stage_write_failed"}`, true
	}
	return `{"status":"pending_server_confirmation","message":"Подготовлено для подтверждения участником в Telegram. Кратко объясни суть действия и попроси нажать кнопку подтверждения под твоим ответом."}`, false
}
