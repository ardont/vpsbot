package projects

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCloudNeverUsesSystemCron(t *testing.T) {
	dir := t.TempDir()
	m, err := NewManager(filepath.Join(dir, "projects.json"), dir)
	if err != nil {
		t.Fatal(err)
	}
	m.cronConfigFile = filepath.Join(dir, "local-cron")
	p, err := m.CreateProject("cloud", "")
	if err != nil {
		t.Fatal(err)
	}
	if err = m.AddCloudSchedule(p.Name, "* * * * *", "check.py", "test"); err != nil {
		t.Fatal(err)
	}
	if err = m.SyncCrontab(); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(m.cronConfigFile); !os.IsNotExist(err) {
		t.Fatal("cloud script registered with root cron")
	}
	jobs, _ := m.ListSchedules(p.Name)
	if _, err = m.ToggleSchedule(p.Name, jobs[0].ID); err != nil {
		t.Fatal(err)
	}
	if !jobs[0].Enabled {
		t.Fatal("schedule snapshot mutated")
	}
	if err = m.DeleteSchedule(p.Name, jobs[0].ID); err != nil {
		t.Fatal(err)
	}
}
