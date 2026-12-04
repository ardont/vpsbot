package learninghub

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// APIError represents an HTTP error returned by DS Learning Hub.
type APIError struct {
	Status  int
	Message string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("Learning Hub HTTP %d: %s", e.Status, e.Message)
}

// Client is the narrow Bot Operator or single-turn Learner HTTP client for DS Learning Hub.
type Client struct {
	baseURL       string
	operatorToken string
	scopedTurn    bool
	http          *http.Client
}

// NewClient initializes a Bot Operator Learning Hub client.
func NewClient(baseURL, operatorToken string) *Client {
	return &Client{
		baseURL:       strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		operatorToken: strings.TrimSpace(operatorToken),
		http:          &http.Client{Timeout: 15 * time.Second},
	}
}

// NewTurnClient initializes a strictly single-participant short-lived client (no Bot Operator header or privileges).
func NewTurnClient(baseURL, turnToken string) *Client {
	return &Client{
		baseURL:       strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		operatorToken: strings.TrimSpace(turnToken),
		scopedTurn:    true,
		http:          &http.Client{Timeout: 15 * time.Second},
	}
}

// Enabled reports whether the Hub URL and operator token are configured.
func (c *Client) Enabled() bool {
	return c != nil && c.baseURL != "" && c.operatorToken != ""
}

// NewIdempotencyKey generates a random idempotency key safe for Hub headers.
func NewIdempotencyKey(prefix string) string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	p := strings.TrimSpace(prefix)
	if p == "" {
		p = "sb"
	}
	return fmt.Sprintf("%s-%d-%s", p, time.Now().Unix(), hex.EncodeToString(b))
}

func (c *Client) doJSON(ctx context.Context, method, path, participantLogin, idempotencyKey string, reqBody any) ([]byte, error) {
	if !c.Enabled() {
		return nil, errors.New("Learning Hub не настроен (проверьте HUB_BASE_URL и HUB_OPERATOR_TOKEN)")
	}
	var rawBody []byte
	if reqBody != nil {
		var err error
		rawBody, err = json.Marshal(reqBody)
		if err != nil {
			return nil, err
		}
	}

	backoffs := []time.Duration{300 * time.Millisecond, 900 * time.Millisecond}
	maxAttempts := 1
	if method == http.MethodGet || idempotencyKey != "" {
		maxAttempts = 3
	}

	var lastErr error
	for attempt := 0; attempt < maxAttempts; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(backoffs[attempt-1]):
			}
		}

		var bodyReader io.Reader
		if rawBody != nil {
			bodyReader = bytes.NewReader(rawBody)
		}
		req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, bodyReader)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+c.operatorToken)
		if rawBody != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if participantLogin != "" && !c.scopedTurn {
			req.Header.Set("X-Learning-Participant", participantLogin)
		}
		if idempotencyKey != "" {
			req.Header.Set("Idempotency-Key", idempotencyKey)
		}

		resp, err := c.http.Do(req)
		if err != nil {
			lastErr = err
			continue
		}

		respBytes, readErr := io.ReadAll(io.LimitReader(resp.Body, 2*1024*1024))
		resp.Body.Close()
		if readErr != nil {
			lastErr = readErr
			continue
		}

		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			return respBytes, nil
		}

		var errObj struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(respBytes, &errObj)
		msg := errObj.Error
		if msg == "" {
			msg = strings.TrimSpace(string(respBytes))
		}
		apiErr := &APIError{Status: resp.StatusCode, Message: msg}

		// Per SUPERBOT_ADAPTER_SPEC.md: stop immediately on 401/403/400/404/409; retry only transient 502/503/504.
		if resp.StatusCode == 502 || resp.StatusCode == 503 || resp.StatusCode == 504 {
			lastErr = apiErr
			continue
		}
		return nil, apiErr
	}
	return nil, lastErr
}

// GetContext returns compact learner context from GET /api/context.
func (c *Client) GetContext(ctx context.Context, participantLogin string) (json.RawMessage, error) {
	if strings.TrimSpace(participantLogin) == "" {
		return nil, errors.New("участник не привязан к GitHub-логину")
	}
	return c.doJSON(ctx, http.MethodGet, "/api/context", participantLogin, "", nil)
}

// Search queries the local FTS5 mirror via GET /api/search?q=...
func (c *Client) Search(ctx context.Context, participantLogin, query string) (json.RawMessage, error) {
	if strings.TrimSpace(participantLogin) == "" {
		return nil, errors.New("участник не привязан к GitHub-логину")
	}
	return c.doJSON(ctx, http.MethodGet, "/api/search?q="+url.QueryEscape(query), participantLogin, "", nil)
}

// GetReport fetches an original report from GET /api/cloud/report/<id>.
func (c *Client) GetReport(ctx context.Context, participantLogin, reportID string) (json.RawMessage, error) {
	if strings.TrimSpace(participantLogin) == "" {
		return nil, errors.New("участник не привязан к GitHub-логину")
	}
	return c.doJSON(ctx, http.MethodGet, "/api/cloud/report/"+url.PathEscape(reportID), participantLogin, "", nil)
}

// GetOperatorActions fetches pending quiz actions via GET /api/operator/actions.
func (c *Client) GetOperatorActions(ctx context.Context) (json.RawMessage, error) {
	return c.doJSON(ctx, http.MethodGet, "/api/operator/actions", "", "", nil)
}

// CommandParticipant executes a delegated learner command with Idempotency-Key.
func (c *Client) CommandParticipant(ctx context.Context, participantLogin, command, idempotencyKey string, payload any) (json.RawMessage, error) {
	if strings.TrimSpace(participantLogin) == "" {
		return nil, errors.New("участник не привязан к GitHub-логину")
	}
	if idempotencyKey == "" {
		idempotencyKey = NewIdempotencyKey(command)
	}
	return c.doJSON(ctx, http.MethodPost, "/api/command/"+url.PathEscape(command), participantLogin, idempotencyKey, payload)
}

// CommandOperator executes a Bot Operator command without X-Learning-Participant (e.g., quiz).
func (c *Client) CommandOperator(ctx context.Context, command, idempotencyKey string, payload any) (json.RawMessage, error) {
	if idempotencyKey == "" {
		idempotencyKey = NewIdempotencyKey(command)
	}
	return c.doJSON(ctx, http.MethodPost, "/api/command/"+url.PathEscape(command), "", idempotencyKey, payload)
}

// LoginLinkResponse holds the single-use Telegram login link generated by Hub.
type LoginLinkResponse struct {
	OK        bool   `json:"ok"`
	Login     string `json:"login"`
	Token     string `json:"token"`
	Path      string `json:"path"`
	URL       string `json:"url"`
	ExpiresAt string `json:"expires_at"`
}

// CreateLoginLink requests a single-use Telegram login URL for a verified participant.
func (c *Client) CreateLoginLink(ctx context.Context, participantLogin string) (*LoginLinkResponse, error) {
	if strings.TrimSpace(participantLogin) == "" {
		return nil, errors.New("участник не привязан к GitHub-логину")
	}
	raw, err := c.doJSON(ctx, http.MethodPost, "/api/operator/login_link", participantLogin, "", map[string]string{
		"login": participantLogin,
	})
	if err != nil {
		return nil, err
	}
	var out LoginLinkResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// CreateTurnToken mints a short-lived single-participant bearer token so Hydrogen/MCP never receives HUB_OPERATOR_TOKEN.
func (c *Client) CreateTurnToken(ctx context.Context, participantLogin string, ttlSeconds int) (string, error) {
	if strings.TrimSpace(participantLogin) == "" {
		return "", errors.New("участник не привязан к GitHub-логину")
	}
	if ttlSeconds <= 0 {
		ttlSeconds = 180
	}
	raw, err := c.doJSON(ctx, http.MethodPost, "/api/operator/turn_token", participantLogin, "", map[string]any{
		"login":       participantLogin,
		"ttl_seconds": ttlSeconds,
	})
	if err != nil {
		return "", err
	}
	var out struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(raw, &out); err != nil || strings.TrimSpace(out.Token) == "" {
		return "", errors.New("Hub не вернул одноразовый токен хода")
	}
	return out.Token, nil
}

// RevokeTurnToken immediately invalidates a single-turn bearer token after agy finishes.
func (c *Client) RevokeTurnToken(ctx context.Context, turnToken string) {
	if strings.TrimSpace(turnToken) == "" || !c.Enabled() {
		return
	}
	rCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	_, _ = c.doJSON(rCtx, http.MethodPost, "/api/operator/revoke_turn_token", "", "", map[string]string{
		"token": turnToken,
	})
}
