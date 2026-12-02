package auth

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// GroupAccessMode determines who can interact with the bot inside a group.
type GroupAccessMode string

const (
	GroupModeAdminOnly  GroupAccessMode = "admin_only"  // Only bot admin can invoke commands
	GroupModeAuthorized GroupAccessMode = "authorized"  // Only authorized users / allowed users
	GroupModeAll        GroupAccessMode = "all"         // Anyone in the group can invoke bot
)

// GroupReminder represents a scheduled group notification.
type GroupReminder struct {
	ID           string `json:"id"`
	Text         string `json:"text"`
	TimeMSK      string `json:"time_msk"` // "HH:MM" in Moscow Time
	Enabled      bool   `json:"enabled"`
	LastSentDate string `json:"last_sent_date,omitempty"`
}

// GroupConfig holds authorization and settings for a specific Telegram group or supergroup.
type GroupConfig struct {
	ChatID       int64            `json:"chat_id"`
	Title        string           `json:"title"`
	AccessMode   GroupAccessMode  `json:"access_mode"`
	AllowedUsers []int64          `json:"allowed_users"`
	Reminders    []*GroupReminder `json:"reminders"`
	UpdatedAt    time.Time        `json:"updated_at"`
}

// DueReminder wraps a reminder ready to be dispatched.
type DueReminder struct {
	ChatID int64
	RemID  string
	Text   string
}

// GroupStore manages persistent group settings and reminders.
type GroupStore struct {
	filePath string
	adminID  int64
	mu       sync.RWMutex
	Groups   map[int64]*GroupConfig `json:"groups"`
}

// NewGroupStore loads or initializes groups.json.
func NewGroupStore(filePath string, adminID int64) (*GroupStore, error) {
	if filePath == "" {
		filePath = "/opt/superbot/groups.json"
	}
	cleanPath := filepath.Clean(filePath)
	gs := &GroupStore{
		filePath: cleanPath,
		adminID:  adminID,
		Groups:   make(map[int64]*GroupConfig),
	}

	if data, err := os.ReadFile(cleanPath); err == nil {
		_ = json.Unmarshal(data, gs)
	}

	if gs.Groups == nil {
		gs.Groups = make(map[int64]*GroupConfig)
	}

	return gs, nil
}

// GetOrCreateGroup returns existing group configuration or creates a new one with default admin_only mode.
func (gs *GroupStore) GetOrCreateGroup(chatID int64, title string) *GroupConfig {
	gs.mu.Lock()
	defer gs.mu.Unlock()

	g, exists := gs.Groups[chatID]
	if !exists {
		g = &GroupConfig{
			ChatID:       chatID,
			Title:        title,
			AccessMode:   GroupModeAdminOnly, // Safe default: only admin until configured
			AllowedUsers: []int64{gs.adminID},
			Reminders:    make([]*GroupReminder, 0),
			UpdatedAt:    time.Now(),
		}
		gs.Groups[chatID] = g
		_ = gs.save()
	} else if title != "" && g.Title != title {
		g.Title = title
		_ = gs.save()
	}
	return g
}

// GetGroup retrieves group config if present.
func (gs *GroupStore) GetGroup(chatID int64) *GroupConfig {
	gs.mu.RLock()
	defer gs.mu.RUnlock()
	return gs.Groups[chatID]
}

// SetGroupMode updates access mode for a group.
func (gs *GroupStore) SetGroupMode(chatID int64, title string, mode GroupAccessMode) error {
	gs.mu.Lock()
	defer gs.mu.Unlock()

	g, exists := gs.Groups[chatID]
	if !exists {
		g = &GroupConfig{
			ChatID:       chatID,
			Title:        title,
			AccessMode:   mode,
			AllowedUsers: []int64{gs.adminID},
			Reminders:    make([]*GroupReminder, 0),
			UpdatedAt:    time.Now(),
		}
		gs.Groups[chatID] = g
	} else {
		g.AccessMode = mode
		if title != "" {
			g.Title = title
		}
		g.UpdatedAt = time.Now()
	}
	return gs.save()
}

// IsUserAllowed checks if user has permission to invoke bot in this group.
func (gs *GroupStore) IsUserAllowed(chatID int64, userID int64, isAdmin bool, isUserAuth bool) bool {
	if isAdmin || userID == gs.adminID {
		return true
	}

	gs.mu.RLock()
	g, exists := gs.Groups[chatID]
	gs.mu.RUnlock()

	if !exists {
		// If group not explicitly configured yet, default to admin-only for safety
		return false
	}

	switch g.AccessMode {
	case GroupModeAll:
		return true
	case GroupModeAuthorized:
		if isUserAuth {
			return true
		}
		for _, u := range g.AllowedUsers {
			if u == userID {
				return true
			}
		}
		return false
	case GroupModeAdminOnly:
		fallthrough
	default:
		return isAdmin || userID == gs.adminID
	}
}

// AddAllowedUser grants specific user permission inside this group.
func (gs *GroupStore) AddAllowedUser(chatID int64, userID int64) error {
	gs.mu.Lock()
	defer gs.mu.Unlock()

	g, exists := gs.Groups[chatID]
	if !exists {
		return fmt.Errorf("группа не найдена")
	}

	for _, u := range g.AllowedUsers {
		if u == userID {
			return nil
		}
	}
	g.AllowedUsers = append(g.AllowedUsers, userID)
	g.UpdatedAt = time.Now()
	return gs.save()
}

// RemoveAllowedUser removes specific user permission from this group.
func (gs *GroupStore) RemoveAllowedUser(chatID int64, userID int64) error {
	gs.mu.Lock()
	defer gs.mu.Unlock()

	g, exists := gs.Groups[chatID]
	if !exists {
		return fmt.Errorf("группа не найдена")
	}

	newUsers := make([]int64, 0, len(g.AllowedUsers))
	for _, u := range g.AllowedUsers {
		if u != userID {
			newUsers = append(newUsers, u)
		}
	}
	g.AllowedUsers = newUsers
	g.UpdatedAt = time.Now()
	return gs.save()
}

// AddReminder creates a new scheduled reminder for this group.
func (gs *GroupStore) AddReminder(chatID int64, title string, timeMSK string, text string) (*GroupReminder, error) {
	gs.mu.Lock()
	defer gs.mu.Unlock()

	g, exists := gs.Groups[chatID]
	if !exists {
		g = &GroupConfig{
			ChatID:       chatID,
			Title:        title,
			AccessMode:   GroupModeAdminOnly,
			AllowedUsers: []int64{gs.adminID},
			Reminders:    make([]*GroupReminder, 0),
			UpdatedAt:    time.Now(),
		}
		gs.Groups[chatID] = g
	}

	remID := fmt.Sprintf("rem_%d", time.Now().Unix())
	rem := &GroupReminder{
		ID:      remID,
		Text:    text,
		TimeMSK: timeMSK,
		Enabled: true,
	}

	g.Reminders = append(g.Reminders, rem)
	g.UpdatedAt = time.Now()
	_ = gs.save()
	return rem, nil
}

// DeleteReminder removes a reminder by ID.
func (gs *GroupStore) DeleteReminder(chatID int64, remID string) error {
	gs.mu.Lock()
	defer gs.mu.Unlock()

	g, exists := gs.Groups[chatID]
	if !exists {
		return fmt.Errorf("группа не найдена")
	}

	newList := make([]*GroupReminder, 0, len(g.Reminders))
	for _, r := range g.Reminders {
		if r.ID != remID {
			newList = append(newList, r)
		}
	}
	g.Reminders = newList
	g.UpdatedAt = time.Now()
	return gs.save()
}

// ListGroups returns all configured groups.
func (gs *GroupStore) ListGroups() []*GroupConfig {
	gs.mu.RLock()
	defer gs.mu.RUnlock()

	list := make([]*GroupConfig, 0, len(gs.Groups))
	for _, g := range gs.Groups {
		list = append(list, g)
	}
	return list
}

// GetDueReminders checks if any group reminder is due at current MSK time.
func (gs *GroupStore) GetDueReminders(nowMSK time.Time) []DueReminder {
	gs.mu.Lock()
	defer gs.mu.Unlock()

	todayStr := nowMSK.Format("2006-01-02")
	timeStr := nowMSK.Format("15:04")

	var due []DueReminder
	changed := false

	for chatID, g := range gs.Groups {
		for _, r := range g.Reminders {
			if !r.Enabled {
				continue
			}
			if r.TimeMSK == timeStr && r.LastSentDate != todayStr {
				r.LastSentDate = todayStr
				due = append(due, DueReminder{
					ChatID: chatID,
					RemID:  r.ID,
					Text:   r.Text,
				})
				changed = true
			}
		}
	}

	if changed {
		_ = gs.save()
	}
	return due
}

func (gs *GroupStore) save() error {
	dir := filepath.Dir(gs.filePath)
	_ = os.MkdirAll(dir, 0750)

	data, err := json.MarshalIndent(gs, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(gs.filePath, data, 0600)
}
