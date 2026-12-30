package telegram

import (
	"context"
	"fmt"
	"strings"
	"time"
)

var machineRecipes = map[string]string{
	"desktop":       "Запустить графический рабочий стол на облачной машине?",
	"vpsbot":        "Развернуть проверенные исходники VPSBot в новой папке и переключить ярлык? Старые версии сохранятся.",
	"guest-public":  "Открыть в интернете только гостевую страницу и её WebSocket на порту 8443? Вход по одноразовой ссылке.",
	"guest-private": "Оставить гостевой вход только через Tailscale?",
}

func (b *Bot) machinePanel(id int64, mid int, probe bool) {
	status := "Нажмите «Проверить», чтобы связаться с машиной."
	if !cloudEnabled() {
		status = "Облачные процессы выключены."
	} else if probe {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		start := time.Now()
		out, err := b.cloudJob(ctx, jobRequest{Kind: "ping"})
		status = "Нет ответа от облака. Проверьте запуск машины и SSH в исходном чате Codex. После запуска нажмите «Проверить» снова."
		if err == errCloudHostKey {
			status = "SSH-ключ машины изменился. Сверьте новый отпечаток в исходном чате Codex. До проверки подключение приостановлено."
		} else if err == nil && string(out) == "karita-worker/1" {
			status = fmt.Sprintf("🟢 Машина отвечает   ·   %.1f с", time.Since(start).Seconds())
		}
	}
	b.card(id, mid, "<b>Облачная машина</b>   ·   agent\n"+status+"\n\n"+b.jobs.summary()+"\n\nСчётчики с запуска бота. Выберите проект и напишите «запусти check.py». Перед стартом я покажу имя файла и попрошу подтверждение.", row(btn("↻ Проверить", "k:probe"), btn("Проекты", "menu_projects")), row(btn("▷ Запуск файла", "k:scripts"), btn("Расписание", "k:plans")), row(btn("Запустить стол", "k:deploy:desktop"), btn("Гости", "k:guests")), row(btn("Развернуть VPSBot", "k:deploy:vpsbot")), row(btn("Вход без VPN…", "k:deploy:guest-public"), btn("Только VPN…", "k:deploy:guest-private")), row(btn("‹ В меню", "menu_main")))
}

// Recognise just one file, never interpret shell syntax or extra arguments.
func scriptRequest(text string) (string, bool) {
	fields := strings.Fields(text)
	if len(fields) < 2 || !strings.EqualFold(fields[0], "запусти") {
		return "", false
	}
	if len(fields) > 2 && strings.EqualFold(fields[1], "скрипт") {
		fields = append(fields[:1], fields[2:]...)
	}
	if len(fields) == 4 && strings.EqualFold(fields[2]+" "+fields[3], "на машине") {
		fields = fields[:2]
	}
	if len(fields) != 2 {
		return "", false
	}
	file := fields[1]
	for ext := range interpreters {
		if strings.HasSuffix(strings.ToLower(file), ext) {
			return file, true
		}
	}
	return "", false
}
