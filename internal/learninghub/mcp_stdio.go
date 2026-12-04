package learninghub

import (
	"bufio"
	"context"
	"encoding/json"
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
// Participant identity is bound solely from the process environment (LEARNING_PARTICIPANT) set by Go SuperBot.
func RunLearningMCPStdio(r io.Reader, w io.Writer) error {
	hubURL := strings.TrimSpace(os.Getenv("HUB_BASE_URL"))
	opTok := strings.TrimSpace(os.Getenv("HUB_OPERATOR_TOKEN"))
	participant := strings.TrimSpace(os.Getenv("LEARNING_PARTICIPANT"))

	cli := NewClient(hubURL, opTok)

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
		t("hub_get_context", "Get the verified participant's compact Learning Hub context (goals, open tasks, schedule, proposals, cloud requests, reports).", map[string]any{}, nil),
		t("hub_search", "Search competencies, materials, GitHub mirror files, issues, PRs, and trusted reports.", map[string]any{
			"query": map[string]any{"type": "string", "description": "Search query (1-200 chars), e.g. #12, ML-REG-002, or topic"},
		}, []string{"query"}),
		t("hub_get_report", "Get exact original ChatGPT report JSON by 64-hex report SHA-256.", map[string]any{
			"report_id": map[string]any{"type": "string"},
		}, []string{"report_id"}),
		t("hub_rank_topics", "Get recommended next competencies/topics ranked by priorities and dependencies.", map[string]any{}, nil),
		t("hub_suggest_slots", "Suggest shared meeting time slots across active participants.", map[string]any{
			"participants": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
			"minutes":      map[string]any{"type": "integer"},
		}, []string{"participants"}),
		t("hub_request_cloud", "Queue a new analysis request for cloud ChatGPT (requires explicit participant confirmation).", map[string]any{
			"type":                     map[string]any{"type": "string", "enum": []string{"participant_question", "research_topic", "analyze_course", "analyze_lecture", "select_exercises", "analyze_vacancy", "compare_work", "knowledge_check"}},
			"goal":                     map[string]any{"type": "string"},
			"source_links":             map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
			"constraints":              map[string]any{"type": "string"},
			"completion":               map[string]any{"type": "string"},
			"priority":                 map[string]any{"type": "string", "enum": []string{"normal", "high"}},
			"confirmed_by_participant": map[string]any{"type": "boolean"},
		}, []string{"type", "goal", "confirmed_by_participant"}),
		t("hub_material_intake", "Add an HTTPS study material and queue analysis (requires explicit participant confirmation).", map[string]any{
			"title":                    map[string]any{"type": "string"},
			"url":                      map[string]any{"type": "string"},
			"kind":                     map[string]any{"type": "string", "enum": []string{"repository", "course", "lecture", "pdf", "text", "notebook", "exercise", "article", "book", "notes"}},
			"author":                   map[string]any{"type": "string"},
			"source_version":           map[string]any{"type": "string"},
			"skills":                   map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
			"confirmed_by_participant": map[string]any{"type": "boolean"},
		}, []string{"title", "url", "kind", "confirmed_by_participant"}),
		t("hub_report_reassess", "Request reassessment of an existing report.", map[string]any{
			"report_id": map[string]any{"type": "string"},
			"reason":    map[string]any{"type": "string"},
		}, []string{"report_id", "reason"}),
		t("hub_submit_work", "Submit a PR or HTTPS artifact for an assigned issue.", map[string]any{
			"issue":    map[string]any{"type": "integer"},
			"revision": map[string]any{"type": "string"},
			"url":      map[string]any{"type": "string"},
			"summary":  map[string]any{"type": "string"},
		}, []string{"issue", "revision", "url"}),
		t("hub_update_profile", "Update participant goals, weekly hours, or priorities (requires confirmation).", map[string]any{
			"weekly_hours":        map[string]any{"type": "integer"},
			"career_goals":        map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
			"personal_priorities": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
			"confirmed":           map[string]any{"type": "boolean"},
		}, []string{"confirmed"}),
		t("hub_approve_plan", "Approve or reject a pending plan proposal.", map[string]any{
			"id":       map[string]any{"type": "string"},
			"digest":   map[string]any{"type": "string"},
			"decision": map[string]any{"type": "string", "enum": []string{"approve", "reject"}},
			"reason":   map[string]any{"type": "string"},
		}, []string{"id", "digest", "decision"}),
		t("hub_operator_actions", "Fetch pending quiz questions from Hub.", map[string]any{}, nil),
		t("hub_submit_quiz", "Record quiz completion result.", map[string]any{
			"issue":    map[string]any{"type": "integer"},
			"revision": map[string]any{"type": "string"},
			"passed":   map[string]any{"type": "boolean"},
			"summary":  map[string]any{"type": "string"},
		}, []string{"issue", "revision", "passed", "summary"}),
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
	case "hub_request_cloud":
		var a struct {
			Type                   string   `json:"type"`
			Goal                   string   `json:"goal"`
			SourceLinks            []string `json:"source_links"`
			Constraints            string   `json:"constraints"`
			Completion             string   `json:"completion"`
			Priority               string   `json:"priority"`
			ConfirmedByParticipant bool     `json:"confirmed_by_participant"`
		}
		if e := json.Unmarshal([]byte(rawArgs), &a); e != nil {
			return `{"error":"invalid arguments"}`, true
		}
		if !a.ConfirmedByParticipant {
			return `{"error":"confirmation_required","message":"Ask the participant to confirm before publishing request to private study GitHub."}`, true
		}
		out, err = cli.CommandParticipant(ctx, participant, "cloud_request", NewIdempotencyKey("cloudreq"), map[string]any{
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
			Title                  string   `json:"title"`
			URL                    string   `json:"url"`
			Kind                   string   `json:"kind"`
			Author                 string   `json:"author"`
			SourceVersion          string   `json:"source_version"`
			Skills                 []string `json:"skills"`
			ConfirmedByParticipant bool     `json:"confirmed_by_participant"`
		}
		if e := json.Unmarshal([]byte(rawArgs), &a); e != nil {
			return `{"error":"invalid arguments"}`, true
		}
		if !a.ConfirmedByParticipant {
			return `{"error":"confirmation_required","message":"Ask the participant to confirm before adding study material."}`, true
		}
		out, err = cli.CommandParticipant(ctx, participant, "material_intake", NewIdempotencyKey("mat"), map[string]any{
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
		if e := json.Unmarshal([]byte(rawArgs), &a); e != nil {
			return `{"error":"invalid arguments"}`, true
		}
		out, err = cli.CommandParticipant(ctx, participant, "report_reassess", NewIdempotencyKey("reassess"), map[string]any{
			"report_id":       a.ReportID,
			"reason":          a.Reason,
			"share_with_work": true,
		})
	case "hub_submit_work":
		var a map[string]any
		_ = json.Unmarshal([]byte(rawArgs), &a)
		out, err = cli.CommandParticipant(ctx, participant, "submission", NewIdempotencyKey("sub"), a)
	case "hub_update_profile":
		var a map[string]any
		_ = json.Unmarshal([]byte(rawArgs), &a)
		out, err = cli.CommandParticipant(ctx, participant, "profile", NewIdempotencyKey("prof"), a)
	case "hub_approve_plan":
		var a map[string]any
		_ = json.Unmarshal([]byte(rawArgs), &a)
		out, err = cli.CommandParticipant(ctx, participant, "approval", NewIdempotencyKey("appr"), a)
	case "hub_operator_actions":
		out, err = cli.GetOperatorActions(ctx)
	case "hub_submit_quiz":
		var a map[string]any
		_ = json.Unmarshal([]byte(rawArgs), &a)
		out, err = cli.CommandOperator(ctx, "quiz", NewIdempotencyKey("quiz"), a)
	default:
		return fmt.Sprintf(`{"error":"unknown tool %s"}`, name), true
	}

	if err != nil {
		b, _ := json.Marshal(map[string]string{"error": err.Error()})
		return string(b), true
	}
	if len(out) > 24000 {
		return string(out[:24000]), false
	}
	return string(out), false
}
