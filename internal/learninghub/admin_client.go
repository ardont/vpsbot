package learninghub

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// RankTopics queries POST /api/rank for the participant.
func (c *Client) RankTopics(ctx context.Context, participantLogin string) (json.RawMessage, error) {
	if strings.TrimSpace(participantLogin) == "" {
		return nil, errors.New("участник не привязан к GitHub-логину")
	}
	return c.doJSON(ctx, http.MethodPost, "/api/rank", participantLogin, "", map[string]any{
		"login": participantLogin,
	})
}

// SuggestSlots queries POST /api/suggest for available shared windows.
func (c *Client) SuggestSlots(ctx context.Context, payload any) (json.RawMessage, error) {
	return c.doJSON(ctx, http.MethodPost, "/api/suggest", "", "", payload)
}

// AdminClient performs Administrator-only calls to Hub using HUB_BOOTSTRAP_TOKEN session cookie.
// Must ONLY be invoked after b.auth.IsAdmin(userID) check in Telegram handlers.
type AdminClient struct {
	baseURL        string
	bootstrapToken string
	http           *http.Client
	mu             sync.Mutex
	loggedIn       bool
}

func NewAdminClient(baseURL, bootstrapToken string) *AdminClient {
	jar, _ := cookiejar.New(nil)
	return &AdminClient{
		baseURL:        strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		bootstrapToken: strings.TrimSpace(bootstrapToken),
		http:           &http.Client{Timeout: 20 * time.Second, Jar: jar},
	}
}

func (a *AdminClient) Enabled() bool {
	return a != nil && a.baseURL != "" && a.bootstrapToken != ""
}

func (a *AdminClient) ensureLogin(ctx context.Context) error {
	if a.loggedIn {
		return nil
	}
	body, _ := json.Marshal(map[string]string{"token": a.bootstrapToken})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.baseURL+"/api/login", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := a.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return fmt.Errorf("admin login HTTP %d: %s", resp.StatusCode, string(b))
	}
	a.loggedIn = true
	return nil
}

func (a *AdminClient) Call(ctx context.Context, method, path string, payload any) (json.RawMessage, error) {
	if !a.Enabled() {
		return nil, errors.New("HUB_BOOTSTRAP_TOKEN не настроен")
	}
	a.mu.Lock()
	defer a.mu.Unlock()

	for attempt := 0; attempt < 2; attempt++ {
		if err := a.ensureLogin(ctx); err != nil {
			return nil, err
		}
		var reader io.Reader
		if payload != nil {
			b, _ := json.Marshal(payload)
			reader = bytes.NewReader(b)
		}
		req, err := http.NewRequestWithContext(ctx, method, a.baseURL+path, reader)
		if err != nil {
			return nil, err
		}
		if payload != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := a.http.Do(req)
		if err != nil {
			return nil, err
		}
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 2*1024*1024))
		resp.Body.Close()

		if resp.StatusCode == http.StatusUnauthorized && attempt == 0 {
			a.loggedIn = false
			continue
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return nil, fmt.Errorf("Hub admin HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(data)))
		}
		return data, nil
	}
	return nil, errors.New("admin session expired")
}

func (a *AdminClient) Dashboard(ctx context.Context) (json.RawMessage, error) {
	return a.Call(ctx, http.MethodGet, "/api/dashboard", nil)
}

func (a *AdminClient) CloudQueue(ctx context.Context) (json.RawMessage, error) {
	return a.Call(ctx, http.MethodGet, "/api/cloud/queue", nil)
}

func (a *AdminClient) Sync(ctx context.Context) (json.RawMessage, error) {
	return a.Call(ctx, http.MethodPost, "/api/sync", map[string]any{})
}

func (a *AdminClient) Command(ctx context.Context, command string, payload any) (json.RawMessage, error) {
	return a.Call(ctx, http.MethodPost, "/api/command/"+command, payload)
}

// NotificationPrefs stores per-user morning plan, evening check-in & dynamic coach settings locally (never in GitHub).
type UserNotifPref struct {
	MorningPlan     bool   `json:"morning_plan"`
	EveningCheckin  bool   `json:"evening_checkin"`
	DynamicCoach    *bool  `json:"dynamic_coach,omitempty"` // defaults to true when nil
	LastMorningDay  string `json:"last_morning_day,omitempty"`
	LastEveningDay  string `json:"last_evening_day,omitempty"`
	LastActivityAt  string `json:"last_activity_at,omitempty"`
	LastCoachSentAt string `json:"last_coach_sent_at,omitempty"`
	LastCoachFocus  string `json:"last_coach_focus,omitempty"`
}

// IsDynamicEnabled returns true unless the learner explicitly turned dynamic nudges off.
func (p UserNotifPref) IsDynamicEnabled() bool {
	if p.DynamicCoach == nil {
		return true
	}
	return *p.DynamicCoach
}

type PrefsStore struct {
	filePath string
	mu       sync.Mutex
	Users    map[int64]*UserNotifPref `json:"users"`
}

func NewPrefsStore(filePath string) *PrefsStore {
	s := &PrefsStore{
		filePath: filePath,
		Users:    make(map[int64]*UserNotifPref),
	}
	s.load()
	return s
}

func (s *PrefsStore) load() {
	if s.filePath == "" {
		return
	}
	data, err := os.ReadFile(s.filePath)
	if err != nil {
		return
	}
	_ = json.Unmarshal(data, s)
	if s.Users == nil {
		s.Users = make(map[int64]*UserNotifPref)
	}
}

func (s *PrefsStore) saveLocked() {
	if s.filePath == "" {
		return
	}
	_ = os.MkdirAll(filepath.Dir(s.filePath), 0700)
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return
	}
	_ = os.WriteFile(s.filePath, data, 0600)
}

func (s *PrefsStore) Get(userID int64) UserNotifPref {
	s.mu.Lock()
	defer s.mu.Unlock()
	if p, ok := s.Users[userID]; ok && p != nil {
		return *p
	}
	return UserNotifPref{MorningPlan: false, EveningCheckin: false}
}

func (s *PrefsStore) ToggleMorning(userID int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.Users[userID]
	if p == nil {
		p = &UserNotifPref{}
		s.Users[userID] = p
	}
	p.MorningPlan = !p.MorningPlan
	s.saveLocked()
	return p.MorningPlan
}

func (s *PrefsStore) ToggleEvening(userID int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.Users[userID]
	if p == nil {
		p = &UserNotifPref{}
		s.Users[userID] = p
	}
	p.EveningCheckin = !p.EveningCheckin
	s.saveLocked()
	return p.EveningCheckin
}

func (s *PrefsStore) MarkSent(userID int64, kind, day string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.Users[userID]
	if p == nil {
		p = &UserNotifPref{}
		s.Users[userID] = p
	}
	if kind == "morning" {
		p.LastMorningDay = day
	} else if kind == "evening" {
		p.LastEveningDay = day
	}
	s.saveLocked()
}

func (s *PrefsStore) ToggleDynamic(userID int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.Users[userID]
	if p == nil {
		p = &UserNotifPref{}
		s.Users[userID] = p
	}
	next := !p.IsDynamicEnabled()
	p.DynamicCoach = &next
	s.saveLocked()
	return next
}

func (s *PrefsStore) TouchActivity(userID int64, at time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.Users[userID]
	if p == nil {
		p = &UserNotifPref{}
		s.Users[userID] = p
	}
	prev := ParsePrefTime(p.LastActivityAt)
	p.LastActivityAt = at.UTC().Format(time.RFC3339)
	if prev.IsZero() || at.Sub(prev) >= 2*time.Minute {
		s.saveLocked()
	}
}

func (s *PrefsStore) MarkDynamicCoachSent(userID int64, focus string, at time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.Users[userID]
	if p == nil {
		p = &UserNotifPref{}
		s.Users[userID] = p
	}
	p.LastCoachSentAt = at.UTC().Format(time.RFC3339)
	p.LastCoachFocus = focus
	s.saveLocked()
}

func ParsePrefTime(raw string) time.Time {
	if strings.TrimSpace(raw) == "" {
		return time.Time{}
	}
	t, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return time.Time{}
	}
	return t
}
