package telegram

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestScriptScheduleAndChanges(t *testing.T) {
	b := panelFixture(t)
	p, err := b.projMgr.CreateProject("demo", "")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(p.Path, "check.py")
	if err = os.WriteFile(path, []byte("print(42)"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = os.Symlink(path, filepath.Join(p.Path, "link.py")); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"../check.py", "link.py", "no.py", "other.bin"} {
		if _, err = b.readScript(p.Name, name); err == nil {
			t.Fatal(name)
		}
	}
	for _, expr := range []string{"* * * *", "* * 40 * *", "@daily", "0 00 * * * extra"} {
		if validSchedule(expr) {
			t.Fatal(expr)
		}
	}
	script, err := b.readScript(p.Name, "check.py")
	if err != nil {
		t.Fatal(err)
	}
	const expr = "0 */2 * * *"
	if err = b.projMgr.AddCloudSchedule(p.Name, expr, script.Name, script.digest()); err != nil {
		t.Fatal(err)
	}
	jobs, _ := b.projMgr.ListSchedules(p.Name)
	if len(jobs) != 1 {
		t.Fatal("missing job")
	}
	j := jobs[0]
	m := time.Date(2035, 1, 1, 12, 0, 0, 0, moscow)
	if !dueCloudJob(j, m) || dueCloudJob(j, m.Add(time.Hour)) {
		t.Fatal("wrong schedule")
	}
	j.LastRunAt = &m
	if dueCloudJob(j, m) {
		t.Fatal("duplicate")
	}
	if err = os.WriteFile(path, []byte("print(43)"), 0600); err != nil {
		t.Fatal(err)
	}
	b.scheduledScript(context.Background(), p.Name, j)
	jobs, _ = b.projMgr.ListSchedules(p.Name)
	if jobs[0].LastStatus != "файл изменён или недоступен" || b.jobs.success+b.jobs.failed != 0 {
		t.Fatal("executed changed file")
	}
}

func TestToolCorruptFilePreserved(t *testing.T) {
	b := panelFixture(t)
	if err := os.WriteFile(b.monitorsFile, []byte("["), 0600); err != nil {
		t.Fatal(err)
	}
	if b.toolAllowed(2, 2, "pm_new_url") {
		t.Fatal("accepted monitor on damaged data")
	}
	b.monitorsMu.Lock()
	b.saveMonitorsLocked()
	b.monitorsMu.Unlock()
	data, _ := os.ReadFile(b.monitorsFile)
	if string(data) != "[" {
		t.Fatal("monitor list replaced")
	}
	path := filepath.Join(b.studioUserDir(2), "state.json")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if b.toolAllowed(2, 2, "st_home") {
		t.Fatal("invalid session")
	}
	b.setStudioActive(2, false)
	data, _ = os.ReadFile(path)
	if string(data) != "{" {
		t.Fatal("session overwritten")
	}
}
