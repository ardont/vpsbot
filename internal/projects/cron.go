package projects

import (
	"bytes"
	"context"
	"crypto/rand"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const CronConfigFile = "/etc/cron.d/superbot-projects"
const CronRunnerScript = "/opt/superbot/scripts/cron_runner.sh"

// GenerateJobID generates a unique identifier for a cron job.
func GenerateJobID() string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return fmt.Sprintf("job_%x", b)
}

// AddSchedule adds a new scheduled task to a project and re-syncs crontab.
func (m *Manager) AddSchedule(projectName, cronExpr, command, description, taskType string) (*CronJob, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	proj, exists := m.data.Projects[projectName]
	if !exists {
		return nil, ErrProjectNotFound
	}

	cronExpr = strings.TrimSpace(cronExpr)
	command = strings.TrimSpace(command)
	if cronExpr == "" || command == "" {
		return nil, fmt.Errorf("cron_expr и command не могут быть пустыми")
	}

	if taskType == "" {
		taskType = "script"
	}

	job := CronJob{
		ID:          GenerateJobID(),
		CronExpr:    cronExpr,
		Command:     command,
		Description: description,
		Type:        taskType,
		Enabled:     true,
		CreatedAt:   time.Now(),
	}

	proj.Schedules = append(proj.Schedules, job)
	proj.LastActivity = time.Now()

	if err := m.save(); err != nil {
		return nil, err
	}

	_ = m.syncCrontabLocked()
	return &job, nil
}

// DeleteSchedule removes a schedule by ID.
func (m *Manager) DeleteSchedule(projectName, jobID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	proj, exists := m.data.Projects[projectName]
	if !exists {
		return ErrProjectNotFound
	}

	newScheds := make([]CronJob, 0, len(proj.Schedules))
	found := false
	for _, j := range proj.Schedules {
		if j.ID == jobID {
			found = true
			continue
		}
		newScheds = append(newScheds, j)
	}

	if !found {
		return ErrScheduleNotFound
	}

	proj.Schedules = newScheds
	proj.LastActivity = time.Now()

	if err := m.save(); err != nil {
		return err
	}

	_ = m.syncCrontabLocked()
	return nil
}

// ToggleSchedule enables or disables a scheduled job.
func (m *Manager) ToggleSchedule(projectName, jobID string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	proj, exists := m.data.Projects[projectName]
	if !exists {
		return false, ErrProjectNotFound
	}

	for i := range proj.Schedules {
		if proj.Schedules[i].ID == jobID {
			proj.Schedules[i].Enabled = !proj.Schedules[i].Enabled
			proj.LastActivity = time.Now()
			newVal := proj.Schedules[i].Enabled
			if err := m.save(); err != nil {
				return false, err
			}
			_ = m.syncCrontabLocked()
			return newVal, nil
		}
	}

	return false, ErrScheduleNotFound
}

// ListSchedules returns all schedules for a project.
func (m *Manager) ListSchedules(projectName string) ([]CronJob, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	proj, exists := m.data.Projects[projectName]
	if !exists {
		return nil, ErrProjectNotFound
	}

	return proj.Schedules, nil
}

// RecordJobRun updates the execution timestamp and status of a job.
func (m *Manager) RecordJobRun(projectName, jobID, status, errStr string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	proj, exists := m.data.Projects[projectName]
	if !exists {
		return ErrProjectNotFound
	}

	for i := range proj.Schedules {
		if proj.Schedules[i].ID == jobID {
			now := time.Now()
			proj.Schedules[i].LastRunAt = &now
			proj.Schedules[i].LastStatus = status
			proj.Schedules[i].LastError = errStr
			proj.LastActivity = now
			return m.save()
		}
	}

	return ErrScheduleNotFound
}

// SyncCrontab regenerates /etc/cron.d/superbot-projects from all active schedules.
func (m *Manager) SyncCrontab() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.syncCrontabLocked()
}

func (m *Manager) syncCrontabLocked() error {
	var sb strings.Builder
	sb.WriteString("# Managed by SuperBot Project Manager - DO NOT EDIT MANUALLY\n")
	sb.WriteString("SHELL=/bin/bash\n")
	sb.WriteString("PATH=/usr/local/sbin:/usr/local/bin:/sbin:/bin:/usr/sbin:/usr/bin\n\n")

	hasJobs := false
	for pName, proj := range m.data.Projects {
		for _, job := range proj.Schedules {
			if !job.Enabled {
				continue
			}
			hasJobs = true
			// Format: <cron_expr> <user> <command>
			sb.WriteString(fmt.Sprintf("# Project: %s | Task: %s\n", pName, job.Description))
			sb.WriteString(fmt.Sprintf("%s root %s %q %q\n\n",
				job.CronExpr, m.cronRunnerScript, pName, job.ID))
		}
	}

	if !hasJobs {
		// Clean up cron file if no active jobs exist
		_ = os.Remove(m.cronConfigFile)
		return nil
	}

	tmpFile := m.cronConfigFile + ".tmp"
	if err := os.WriteFile(tmpFile, []byte(sb.String()), 0644); err != nil {
		return err
	}
	return os.Rename(tmpFile, m.cronConfigFile)
}

// ExecuteScript runs a file inside the project directory, capturing output and enforcing timeout.
func (m *Manager) ExecuteScript(ctx context.Context, projectName, scriptName string, args []string) (string, time.Duration, error) {
	m.mu.RLock()
	proj, exists := m.data.Projects[projectName]
	m.mu.RUnlock()

	if !exists {
		return "", 0, ErrProjectNotFound
	}

	scriptPath := filepath.Join(proj.Path, filepath.Base(scriptName))
	if _, err := os.Stat(scriptPath); err != nil {
		return "", 0, fmt.Errorf("скрипт '%s' не найден в папке проекта", scriptName)
	}

	// Prepare interpreter based on file extension
	ext := strings.ToLower(filepath.Ext(scriptName))
	var cmdName string
	var cmdArgs []string

	switch ext {
	case ".py":
		cmdName = "python3"
		cmdArgs = append([]string{scriptPath}, args...)
	case ".sh":
		cmdName = "bash"
		cmdArgs = append([]string{scriptPath}, args...)
	case ".js":
		cmdName = "node"
		cmdArgs = append([]string{scriptPath}, args...)
	default:
		cmdName = scriptPath
		cmdArgs = args
	}

	cmd := exec.CommandContext(ctx, cmdName, cmdArgs...)
	cmd.Dir = proj.Path
	cmd.Env = append(os.Environ(),
		fmt.Sprintf("PROJECT_NAME=%s", projectName),
		fmt.Sprintf("PROJECT_DIR=%s", proj.Path),
	)

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	start := time.Now()
	err := cmd.Run()
	duration := time.Since(start)

	var out strings.Builder
	if stdout.Len() > 0 {
		out.WriteString(stdout.String())
	}
	if stderr.Len() > 0 {
		if out.Len() > 0 {
			out.WriteString("\n--- STDERR ---\n")
		}
		out.WriteString(stderr.String())
	}

	combinedOutput := strings.TrimSpace(out.String())
	if err != nil {
		return combinedOutput, duration, fmt.Errorf("завершился с ошибкой: %w", err)
	}

	return combinedOutput, duration, nil
}
