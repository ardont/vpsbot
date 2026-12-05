package telegram

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"time"
)

type hubSyncHealth struct {
	Sync struct {
		Mode        string `json:"mode"`
		LastSuccess string `json:"last_success"`
		Head        string `json:"head"`
		Error       string `json:"error"`
		RetryAt     string `json:"retry_at"`
	} `json:"sync"`
	Admin struct {
		Actions []struct {
			Status string `json:"status"`
		}
	} `json:"admin"`
}

func (b *Bot) readHubSyncHealth(ctx context.Context) (hubSyncHealth, error) {
	var view hubSyncHealth
	raw, err := b.hubAdmin.Dashboard(ctx)
	if err == nil {
		err = json.Unmarshal(raw, &view)
	}
	return view, err
}

func (v hubSyncHealth) text() string {
	conflicts, failed := 0, 0
	for _, a := range v.Admin.Actions {
		switch a.Status {
		case "conflict":
			conflicts++
		case "failed":
			failed++
		}
	}
	notice := fmt.Sprintf("Конфликтов в очереди: %d · ошибок: %d", conflicts, failed)
	if v.Sync.LastSuccess != "" {
		if date, err := time.Parse(time.RFC3339, v.Sync.LastSuccess); err == nil {
			notice += "\nПоследний успешный проход: " + date.In(time.FixedZone("МСК", 3*3600)).Format("02.01 15:04 MST")
		}
	}
	if v.Sync.Head != "" {
		notice += "\nВерсия: " + truncateRunes(v.Sync.Head, 12)
	}
	if v.Sync.RetryAt != "" {
		if date, err := time.Parse(time.RFC3339, v.Sync.RetryAt); err == nil {
			notice += "\nПовтор после " + date.In(time.FixedZone("МСК", 3*3600)).Format("02.01 15:04 MST")
		}
	}
	if v.Sync.Error != "" {
		notice += "\n" + v.Sync.Error
	}
	return notice
}

func (b *Bot) monitorHubSync(ctx context.Context, previous string) string {
	c, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	v, err := b.readHubSyncHealth(c)
	issue := ""
	if err != nil {
		issue = "SuperBot не получил состояние синхронизации Hub"
	} else if v.Sync.Mode != "github" {
		issue = "Hub работает без подключения к GitHub"
	} else if v.Sync.Error != "" {
		issue = v.Sync.Error
	} else if at, err := time.Parse(time.RFC3339, v.Sync.LastSuccess); err != nil || time.Since(at) > 20*time.Minute {
		issue = "Нет свежей успешной синхронизации GitHub"
	}
	if issue == "" {
		for _, a := range v.Admin.Actions {
			if a.Status == "conflict" {
				issue = "Есть конфликт в очереди GitHub"
				break
			}
		}
	}
	if previous == issue || b.cfg.TelegramAdminID == 0 {
		return issue
	}
	title := "⚠️ <b>Синхронизация GitHub требует внимания</b>"
	detail := issue
	if issue == "" {
		title = "✅ <b>Синхронизация GitHub восстановилась</b>"
		detail = v.text()
	} else if err == nil {
		detail += "\n" + v.text()
	}
	log.Printf("[Learning] GitHub sync status changed: %s", issue)
	b.sendText(b.cfg.TelegramAdminID, title+"\n"+esc(detail))
	return issue
}
