package projects

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

var (
	ErrProjectNotFound  = errors.New("проект не найден")
	ErrProjectExists    = errors.New("проект с таким именем уже существует")
	ErrInvalidName      = errors.New("недопустимое имя проекта (допустимы латинские буквы, цифры, дефис и подчеркивание)")
	ErrScheduleNotFound = errors.New("задача расписания не найдена")
	projectNameRegex    = regexp.MustCompile(`^[a-zA-Z0-9_\-\.]+$`)
)

// FileInfo represents a file within the project directory.
type FileInfo struct {
	Name    string    `json:"name"`
	Size    int64     `json:"size"`
	ModTime time.Time `json:"mod_time"`
	IsDir   bool      `json:"is_dir"`
	Ext     string    `json:"ext"`
}

// CronJob represents a scheduled task for a project.
type CronJob struct {
	ScriptDigest string     `json:"script_digest,omitempty"`
	ID           string     `json:"id"`
	CronExpr     string     `json:"cron_expr"`
	Command      string     `json:"command"`
	Description  string     `json:"description"`
	Type         string     `json:"type"` // "script" or "ai"
	Enabled      bool       `json:"enabled"`
	CreatedAt    time.Time  `json:"created_at"`
	LastRunAt    *time.Time `json:"last_run_at,omitempty"`
	LastStatus   string     `json:"last_status,omitempty"` // "ok", "error"
	LastError    string     `json:"last_error,omitempty"`
}

// Project stores all metadata, files path, and Antigravity conversation binding.
type Project struct {
	Name           string    `json:"name"`
	Path           string    `json:"path"`
	ConversationID string    `json:"conversation_id,omitempty"`
	Description    string    `json:"description,omitempty"`
	CreatedAt      time.Time `json:"created_at"`
	LastActivity   time.Time `json:"last_activity"`
	Schedules      []CronJob `json:"schedules,omitempty"`
}

// StoreData represents the persistent schema of projects.json.
type StoreData struct {
	Projects          map[string]*Project `json:"projects"`
	UserActiveProject map[string]string   `json:"user_active_project"` // string(userID) -> projectName
}

// Manager coordinates all project operations, directory management, and persistence.
type Manager struct {
	mu               sync.RWMutex
	filePath         string
	rootDir          string
	cronConfigFile   string
	cronRunnerScript string
	data             StoreData
}

// NewManager initializes the project manager, ensures the root directory exists, and loads projects.json.
func NewManager(filePath, rootDir string) (*Manager, error) {
	if filePath == "" {
		filePath = "/opt/superbot/projects.json"
	}
	if rootDir == "" {
		rootDir = "/root/projects"
	}

	if err := os.MkdirAll(rootDir, 0755); err != nil {
		return nil, fmt.Errorf("failed to create projects root directory %s: %w", rootDir, err)
	}

	m := &Manager{
		filePath:         filePath,
		rootDir:          rootDir,
		cronConfigFile:   "/etc/cron.d/superbot-projects",
		cronRunnerScript: "/opt/superbot/scripts/cron_runner.sh",
		data: StoreData{
			Projects:          make(map[string]*Project),
			UserActiveProject: make(map[string]string),
		},
	}

	if err := m.load(); err != nil {
		// If file doesn't exist, create an empty one
		if os.IsNotExist(err) {
			_ = m.save()
		} else {
			return nil, err
		}
	}

	return m, nil
}

func (m *Manager) load() error {
	data, err := os.ReadFile(m.filePath)
	if err != nil {
		return err
	}
	var store StoreData
	if err := json.Unmarshal(data, &store); err != nil {
		return fmt.Errorf("failed to parse projects json: %w", err)
	}
	if store.Projects == nil {
		store.Projects = make(map[string]*Project)
	}
	if store.UserActiveProject == nil {
		store.UserActiveProject = make(map[string]string)
	}
	m.data = store
	return nil
}

func (m *Manager) save() error {
	dir := filepath.Dir(m.filePath)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}

	data, err := json.MarshalIndent(m.data, "", "  ")
	if err != nil {
		return err
	}

	tmpFile := m.filePath + ".tmp"
	if err := os.WriteFile(tmpFile, data, 0600); err != nil {
		return err
	}
	return os.Rename(tmpFile, m.filePath)
}

// CreateProject registers a new project, creates its folder, and updates projects.json.
func (m *Manager) CreateProject(name, description string) (*Project, error) {
	name = strings.TrimSpace(name)
	if name == "" || name == "." || !projectNameRegex.MatchString(name) || strings.Contains(name, "..") {
		return nil, ErrInvalidName
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if _, exists := m.data.Projects[name]; exists {
		return nil, ErrProjectExists
	}

	projPath := filepath.Join(m.rootDir, name)
	if err := os.MkdirAll(projPath, 0755); err != nil {
		return nil, fmt.Errorf("failed to create project directory: %w", err)
	}

	// Create a basic README.md in the project directory if it doesn't exist
	readmePath := filepath.Join(projPath, "README.md")
	if _, err := os.Stat(readmePath); os.IsNotExist(err) {
		initialContent := fmt.Sprintf("# Проект: %s\n\n%s\n\nСоздан: %s\n",
			name, description, time.Now().Format("2006-01-02 15:04:05"))
		_ = os.WriteFile(readmePath, []byte(initialContent), 0644)
	}

	now := time.Now()
	proj := &Project{
		Name:         name,
		Path:         projPath,
		Description:  description,
		CreatedAt:    now,
		LastActivity: now,
		Schedules:    make([]CronJob, 0),
	}

	m.data.Projects[name] = proj
	if err := m.save(); err != nil {
		return nil, err
	}

	return proj, nil
}

// GetProject returns a project by name.
func (m *Manager) GetProject(name string) (*Project, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	p, ok := m.data.Projects[name]
	return snapshot(p), ok
}

// ListProjects returns all registered projects sorted by last activity (most recent first).
func (m *Manager) ListProjects() []*Project {
	m.mu.RLock()
	defer m.mu.RUnlock()

	list := make([]*Project, 0, len(m.data.Projects))
	for _, p := range m.data.Projects {
		list = append(list, snapshot(p))
	}

	sort.Slice(list, func(i, j int) bool {
		return list[i].LastActivity.After(list[j].LastActivity)
	})
	return list
}

// DeleteProject deletes a project from registry and optionally removes its directory from disk.
func (m *Manager) DeleteProject(name string, deleteFiles bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	proj, exists := m.data.Projects[name]
	if !exists {
		return ErrProjectNotFound
	}

	if deleteFiles && proj.Path != "" && strings.HasPrefix(proj.Path, m.rootDir) {
		_ = os.RemoveAll(proj.Path)
	}

	delete(m.data.Projects, name)

	// Clear active project for any users currently inside this project
	for uID, pName := range m.data.UserActiveProject {
		if pName == name {
			delete(m.data.UserActiveProject, uID)
		}
	}

	return m.save()
}

// GetUserActiveProject returns the project currently selected by user, or nil if user is in global mode.
func (m *Manager) GetUserActiveProject(userID int64) *Project {
	m.mu.RLock()
	defer m.mu.RUnlock()

	uKey := fmt.Sprintf("%d", userID)
	pName, exists := m.data.UserActiveProject[uKey]
	if !exists || pName == "" {
		return nil
	}

	return snapshot(m.data.Projects[pName])
}

// SetUserActiveProject sets the current active project for a user. If projectName is empty, sets to global mode.
func (m *Manager) SetUserActiveProject(userID int64, projectName string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	uKey := fmt.Sprintf("%d", userID)
	if projectName == "" {
		delete(m.data.UserActiveProject, uKey)
		return m.save()
	}

	proj, exists := m.data.Projects[projectName]
	if !exists {
		return ErrProjectNotFound
	}

	proj.LastActivity = time.Now()
	m.data.UserActiveProject[uKey] = projectName
	return m.save()
}

// SetProjectConversationID updates the Antigravity conversation ID associated with the project.
func (m *Manager) SetProjectConversationID(name, convID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	proj, exists := m.data.Projects[name]
	if !exists {
		return ErrProjectNotFound
	}

	proj.ConversationID = convID
	proj.LastActivity = time.Now()
	return m.save()
}

// ResetProjectConversation clears the conversation ID for the project so the next query starts a fresh session.
func (m *Manager) ResetProjectConversation(name string) error {
	return m.SetProjectConversationID(name, "")
}

// ListFiles returns files and directories inside the project directory.
func (m *Manager) ListFiles(name string) ([]FileInfo, error) {
	m.mu.RLock()
	proj, exists := m.data.Projects[name]
	m.mu.RUnlock()

	if !exists {
		return nil, ErrProjectNotFound
	}

	entries, err := os.ReadDir(proj.Path)
	if err != nil {
		return nil, err
	}

	var files []FileInfo
	for _, e := range entries {
		info, err := e.Info()
		if err != nil {
			continue
		}
		files = append(files, FileInfo{
			Name:    e.Name(),
			Size:    info.Size(),
			ModTime: info.ModTime(),
			IsDir:   e.IsDir(),
			Ext:     strings.ToLower(filepath.Ext(e.Name())),
		})
	}

	// Sort directories first, then alphabetically
	sort.Slice(files, func(i, j int) bool {
		if files[i].IsDir != files[j].IsDir {
			return files[i].IsDir
		}
		return files[i].Name < files[j].Name
	})

	return files, nil
}

// ListRunnableScripts returns all .py, .sh, .js, .go files inside the project folder.
func (m *Manager) ListRunnableScripts(name string) ([]string, error) {
	files, err := m.ListFiles(name)
	if err != nil {
		return nil, err
	}

	var scripts []string
	validExts := map[string]bool{
		".py": true,
		".sh": true,
		".js": true,
		".go": true,
		".rb": true,
	}

	for _, f := range files {
		if !f.IsDir && validExts[f.Ext] {
			scripts = append(scripts, f.Name)
		}
	}
	return scripts, nil
}

func snapshot(p *Project) *Project {
	if p == nil {
		return nil
	}
	cp := *p
	cp.Schedules = append([]CronJob(nil), p.Schedules...)
	return &cp
}
