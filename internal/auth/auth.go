package auth

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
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
	ID          int64     `json:"id"`
	Username    string    `json:"username,omitempty"`
	GitHubLogin string    `json:"github_login,omitempty"`
	Role        Role      `json:"role"`
	CreatedAt   time.Time `json:"created_at"`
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
	if data, err := os.ReadFile(cleanPath); err == nil {
		_ = json.Unmarshal(data, s)
	}

	if s.Users == nil {
		s.Users = make(map[int64]*User)
	}
	if s.Invites == nil {
		s.Invites = make(map[string]*InviteCode)
	}

	// Guarantee default admin is always present and active without wiping username or GitHub binding.
	if defaultAdminID > 0 {
		if existing, ok := s.Users[defaultAdminID]; ok && existing != nil {
			existing.ID = defaultAdminID
			existing.Role = RoleAdmin
			if existing.CreatedAt.IsZero() {
				existing.CreatedAt = time.Now()
			}
		} else {
			s.Users[defaultAdminID] = &User{
				ID:        defaultAdminID,
				Role:      RoleAdmin,
				CreatedAt: time.Now(),
			}
		}
	}

	_ = s.save()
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
			existing.Role = role
		}
	}
	return s.save()
}

// AddUser adds or updates a user in the whitelist while preserving existing bindings if omitted.
func (s *Store) AddUser(id int64, username string, role Role) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if role == "" {
		role = RoleUser
	}

	var ghLogin string
	createdAt := time.Now()
	if prev, ok := s.Users[id]; ok && prev != nil {
		ghLogin = prev.GitHubLogin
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
		Role:        role,
		CreatedAt:   createdAt,
	}

	return s.save()
}

// RemoveUser deletes a user from the whitelist.
func (s *Store) RemoveUser(id int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if id == s.adminID {
		return fmt.Errorf("нельзя удалить главного администратора системы")
	}

	delete(s.Users, id)
	return s.save()
}

// GetUser returns user info if present in whitelist.
func (s *Store) GetUser(userID int64) *User {
	s.mu.RLock()
	defer s.mu.RUnlock()

	if u, exists := s.Users[userID]; exists {
		return u
	}
	return nil
}

// ListUsers returns all currently registered users.
func (s *Store) ListUsers() []*User {
	s.mu.RLock()
	defer s.mu.RUnlock()

	list := make([]*User, 0, len(s.Users))
	for _, u := range s.Users {
		list = append(list, u)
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
		if prev.Role == RoleLearner || prev.Role == RoleJobseeker || prev.Role == RoleAdmin {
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
	dir := filepath.Dir(s.filePath)
	_ = os.MkdirAll(dir, 0750)

	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(s.filePath, data, 0600)
}

