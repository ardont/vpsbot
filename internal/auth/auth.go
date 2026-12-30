package auth

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Role defines user permission level.
type Role string

const (
	RoleAdmin     Role = "admin"
	RoleUser      Role = "user"
	RoleLearner   Role = "learner"
	RoleJobseeker Role = "jobseeker"
)

// User represents an authorized user in the system.
type User struct {
	Features    FeaturePolicy `json:"features,omitempty"`
	ImageAccess string        `json:"image_access,omitempty"`
	ID          int64         `json:"id"`
	Username    string        `json:"username,omitempty"`
	GitHubLogin string        `json:"github_login,omitempty"`
	Role        Role          `json:"role"`
	CreatedAt   time.Time     `json:"created_at"`
}

// InviteCode represents a temporary access token for registration.
type InviteCode struct {
	Code      string    `json:"code"`
	CreatedBy int64     `json:"created_by"`
	CreatedAt time.Time `json:"created_at"`
	ExpiresAt time.Time `json:"expires_at"`
}

// Store holds the persistent list of authorized users and active invite codes.
type Store struct {
	filePath string
	adminID  int64
	mu       sync.RWMutex
	Users    map[int64]*User        `json:"users"`
	Invites  map[string]*InviteCode `json:"invites"`
}

// NewStore loads or initializes the authorization database.
func NewStore(filePath string, defaultAdminID int64) (*Store, error) {
	if filePath == "" {
		filePath = "/opt/superbot/users.json"
	}

	cleanPath := filepath.Clean(filePath)
	s := &Store{
		filePath: cleanPath,
		adminID:  defaultAdminID,
		Users:    make(map[int64]*User),
		Invites:  make(map[string]*InviteCode),
	}

	// Try reading existing file
	data, err := os.ReadFile(cleanPath)
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	needsSave := os.IsNotExist(err)
	if !needsSave {
		s.Users = nil
		if err = json.Unmarshal(data, s); err != nil {
			return nil, fmt.Errorf("read %s: %w", cleanPath, err)
		}
		if s.Users == nil {
			return nil, fmt.Errorf("missing Users in %s", cleanPath)
		}
		for id, entry := range s.Users {
			if entry == nil {
				return nil, fmt.Errorf("null record %d in %s", id, cleanPath)
			}
		}
	}
	if s.Invites == nil {
		s.Invites = make(map[string]*InviteCode)
	}
	// Guarantee default admin is always present and active without wiping username or GitHub binding.
	if defaultAdminID > 0 {
		if existing, ok := s.Users[defaultAdminID]; ok && existing != nil {
			needsSave = needsSave || existing.ID != defaultAdminID || existing.Role != RoleAdmin || existing.CreatedAt.IsZero()
			existing.ID = defaultAdminID
			existing.Role = RoleAdmin
			if existing.CreatedAt.IsZero() {
				existing.CreatedAt = time.Now()
			}
		} else {
			needsSave = true
			s.Users[defaultAdminID] = &User{
				ID:        defaultAdminID,
				Role:      RoleAdmin,
				CreatedAt: time.Now(),
			}
		}
	}

	if needsSave {
		if err = s.save(); err != nil {
			return nil, err
		}
	}
	return s, nil
}

// IsAuthorized checks if the user is in the whitelist.
func (s *Store) IsAuthorized(userID int64) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()

	if userID == s.adminID {
		return true
	}
	_, exists := s.Users[userID]
	return exists
}

// IsAdmin checks if the user has administrative privileges.
func (s *Store) IsAdmin(userID int64) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()

	if userID == s.adminID {
		return true
	}
	u, exists := s.Users[userID]
	return exists && u.Role == RoleAdmin
}

// IsJobseeker checks if the user has restricted job-radar-only role.
func (s *Store) IsJobseeker(userID int64) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()

	u, exists := s.Users[userID]
	return exists && u.Role == RoleJobseeker
}

// IsLearner checks if the user has restricted learning-hub-only role.
func (s *Store) IsLearner(userID int64) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()

	u, exists := s.Users[userID]
	return exists && u.Role == RoleLearner
}

// GetGitHubLogin returns the verified GitHub login bound to this Telegram user ID.
func (s *Store) GetGitHubLogin(userID int64) string {
	s.mu.RLock()
	defer s.mu.RUnlock()

	u, exists := s.Users[userID]
	if !exists || u == nil {
		return ""
	}
	return u.GitHubLogin
}

// BindGitHubLogin binds a verified GitHub login (and optionally updates role) for a Telegram user ID.
func (s *Store) BindGitHubLogin(id int64, githubLogin string, role Role) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	existing := s.Users[id]
	if existing == nil {
		if role == "" {
			role = RoleLearner
		}
		s.Users[id] = &User{
			ID:          id,
			GitHubLogin: githubLogin,
			Role:        role,
			CreatedAt:   time.Now(),
		}
	} else {
		existing.GitHubLogin = githubLogin
		if role != "" && id != s.adminID {
			if existing.Role != role {
				existing.ImageAccess = ""
				existing.Features = FeaturePolicy{}
			}
			existing.Role = role
		}
	}
	return s.save()
}

// AddUser adds or updates a user in the whitelist while preserving existing bindings if omitted.
func (s *Store) AddUser(id int64, username string, role Role) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if id <= 0 || (id == s.adminID && role != RoleAdmin) {
		return fmt.Errorf("недопустимый ID или роль владельца")
	}
	if role == "" {
		role = RoleUser
	}

	original := s.Users[id]
	var ghLogin string
	var access string
	var features FeaturePolicy
	createdAt := time.Now()
	if prev, ok := s.Users[id]; ok && prev != nil {
		ghLogin = prev.GitHubLogin
		if role == RoleUser && prev.Role == role {
			access = prev.ImageAccess
			features = prev.Features
		}
		if username == "" {
			username = prev.Username
		}
		if !prev.CreatedAt.IsZero() {
			createdAt = prev.CreatedAt
		}
	}

	s.Users[id] = &User{
		ID:          id,
		Username:    username,
		GitHubLogin: ghLogin,
		ImageAccess: access, Features: features,
		Role:      role,
		CreatedAt: createdAt,
	}

	if err := s.save(); err != nil {
		if original == nil {
			delete(s.Users, id)
		} else {
			s.Users[id] = original
		}
		return err
	}
	return nil
}

// TouchUsername updates a user's Telegram username in memory and on disk when changed.
func (s *Store) TouchUsername(id int64, username string) {
	username = strings.TrimPrefix(strings.TrimSpace(username), "@")
	if id <= 0 || username == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	u, ok := s.Users[id]
	if !ok || u == nil || u.Username == username {
		return
	}
	u.Username = username
	_ = s.save()
}

// RemoveUser deletes a user from the whitelist.
func (s *Store) RemoveUser(id int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if id == s.adminID {
		return fmt.Errorf("нельзя удалить главного администратора системы")
	}

	old := s.Users[id]
	delete(s.Users, id)
	if err := s.save(); err != nil {
		if old != nil {
			s.Users[id] = old
		}
		return err
	}
	return nil
}

// GetUser returns user info if present in whitelist.
func (s *Store) GetUser(userID int64) *User {
	s.mu.RLock()
	defer s.mu.RUnlock()

	if u, exists := s.Users[userID]; exists {
		copy := *u
		return &copy
	}
	return nil
}

// ListUsers returns all currently registered users.
func (s *Store) ListUsers() []*User {
	s.mu.RLock()
	defer s.mu.RUnlock()

	list := make([]*User, 0, len(s.Users))
	for _, u := range s.Users {
		copy := *u
		list = append(list, &copy)
	}
	return list
}

// GenerateInvite creates a 6-character hex invite code valid for a given duration.
func (s *Store) GenerateInvite(adminID int64, ttl time.Duration) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	b := make([]byte, 3) // 6 hex chars, e.g. "a3f89c"
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	code := hex.EncodeToString(b)

	if ttl <= 0 {
		ttl = 24 * time.Hour
	}

	s.Invites[code] = &InviteCode{
		Code:      code,
		CreatedBy: adminID,
		CreatedAt: time.Now(),
		ExpiresAt: time.Now().Add(ttl),
	}

	_ = s.save()
	return code, nil
}

// RedeemInvite validates an invite code and grants the user access.
func (s *Store) RedeemInvite(code string, userID int64, username string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if prev, ok := s.Users[userID]; ok && prev != nil {
		if prev.Role != "" {
			return fmt.Errorf("для роли %s активация обычного инвайта запрещена", prev.Role)
		}
	}

	inv, exists := s.Invites[code]
	if !exists {
		return fmt.Errorf("инвайт-код не найден или уже использован")
	}

	if time.Now().After(inv.ExpiresAt) {
		delete(s.Invites, code)
		_ = s.save()
		return fmt.Errorf("срок действия инвайт-кода истек")
	}

	// Grant access
	s.Users[userID] = &User{
		ID:        userID,
		Username:  username,
		Role:      RoleUser,
		CreatedAt: time.Now(),
	}

	// Invalidate used code
	delete(s.Invites, code)
	return s.save()
}

func (s *Store) save() error {
	return saveJSON(s.filePath, s)
}

// ImageAccess is independent of permission to manage the server.
func (s *Store) ImageAccess(id int64) string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if id > 0 && id == s.adminID {
		return "both"
	}
	u := s.Users[id]
	if u != nil && u.Role == RoleUser && u.ImageAccess != "" {
		return u.ImageAccess
	}
	return "off"
}

func (s *Store) SetImageAccess(actor, id int64, access string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	u := s.Users[id]
	if actor <= 0 || actor != s.adminID || u == nil || u.Role != RoleUser {
		return fmt.Errorf("нужен владелец и зарегистрированный обычный пользователь")
	}
	switch access {
	case "openai", "gemini", "both", "off":
	default:
		return fmt.Errorf("выберите openai, gemini, both или off")
	}
	next := *u
	next.ImageAccess = access
	s.Users[id] = &next
	if err := s.save(); err != nil {
		s.Users[id] = u
		return err
	}
	return nil
}
