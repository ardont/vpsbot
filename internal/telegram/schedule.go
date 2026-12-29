package telegram

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/robfig/cron/v3"
	"vpsbot/internal/projects"
)

var moscow = time.FixedZone("MSK", 3*3600)

func validSchedule(expr string) bool {
	if len(strings.Fields(expr)) != 5 || len(expr) > 100 || strings.ContainsAny(expr, "=@\r\n") {
		return false
	}
	_, err := cron.ParseStandard(expr)
	return err == nil
}
func (j scriptJob) digest() string { return fmt.Sprintf("%x", sha256.Sum256(j.Data)) }
func (b *Bot) readScript(projectName, scriptName string) (scriptJob, error) {
	var zero scriptJob
	p, ok := b.projMgr.GetProject(projectName)
	ext := strings.ToLower(filepath.Ext(scriptName))
	if !ok || filepath.Base(scriptName) != scriptName || interpreters[ext] == "" {
		return zero, errors.New("Выберите .py, .sh или .js в папке проекта.")
	}
	path := filepath.Join(p.Path, scriptName)
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 1<<20 {
		return zero, errors.New("Нужен обычный файл до 1 МБ.")
	}
	f, err := os.Open(path)
	if err != nil {
		return zero, errors.New("Не удалось открыть скрипт.")
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return zero, errors.New("Файл изменился, повторите запрос.")
	}
	data, err := io.ReadAll(io.LimitReader(f, (1<<20)+1))
	if err != nil || len(data) > 1<<20 {
		return zero, errors.New("Не удалось прочитать скрипт.")
	}
	return scriptJob{Name: scriptName, Project: projectName, Ext: ext, Data: data}, nil
}

func (b *Bot) runCloudScript(parent context.Context, job scriptJob) ([]byte, error) {
	if !cloudEnabled() || interpreters[job.Ext] == "" {
		return nil, errors.New("исполнитель недоступен")
	}
	ctx, cancel := context.WithTimeout(parent, 60*time.Second)
	defer cancel()
	// Only the fixed interpreter reaches the SSH command. Code is sent via stdin.
	command := "umask 077; cd /workspace && exec /usr/bin/timeout -k 3 50 /usr/bin/env -i HOME=/home/agent PATH=/usr/local/bin:/usr/bin:/bin LANG=C.UTF-8 " + interpreters[job.Ext] + " 2>&1"
	return b.jobs.run(ctx, "скрипт", command, job.Data, 64<<10)
}

func dueCloudJob(j projects.CronJob, minute time.Time) bool {
	if j.Type != "cloud" || !j.Enabled || j.ScriptDigest == "" || !j.CreatedAt.Before(minute) || (j.LastRunAt != nil && !j.LastRunAt.Before(minute)) {
		return false
	}
	if !validSchedule(j.CronExpr) {
		return false
	}
	spec, _ := cron.ParseStandard(j.CronExpr)
	return spec.Next(minute.Add(-time.Minute)).Equal(minute)
}
func (b *Bot) cloudScheduler(ctx context.Context) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	var last time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			minute := now.In(moscow).Truncate(time.Minute)
			if !minute.After(last) {
				continue
			}
			last = minute
			for _, project := range b.projMgr.ListProjects() {
				for _, j := range project.Schedules {
					if dueCloudJob(j, minute) {
						go b.scheduledScript(ctx, project.Name, j)
					}
				}
			}
		}
	}
}

func (b *Bot) scheduledScript(ctx context.Context, project string, j projects.CronJob) {
	job, err := b.readScript(project, j.Command)
	status := "ok"
	if err != nil || job.digest() != j.ScriptDigest {
		status = "файл изменён или недоступен"
	} else {
		if b.projMgr.RecordJobRun(project, j.ID, "выполняется", "") != nil {
			return
		}
		if _, err = b.runCloudScript(ctx, job); err != nil {
			status = "ошибка запуска"
		}
	}
	_ = b.projMgr.RecordJobRun(project, j.ID, status, "")
}
