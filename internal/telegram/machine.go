package telegram

import (
	"context"
	"fmt"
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
		status = "Нет ответа. Машина занята или недоступна."
		if err == nil && string(out) == "karita-worker/1" {
			status = fmt.Sprintf("🟢 Машина отвечает   ·   %.1f с", time.Since(start).Seconds())
		}
	}
	b.card(id, mid, "<b>Облачная машина</b>   ·   agent\n"+status+"\n\n"+b.jobs.summary()+"\n\nСчётчики с запуска бота. Для отдельного скрипта выберите проект и отправьте /run.", row(btn("Проверить", "k:probe"), btn("Проекты", "menu_projects")), row(btn("Запустить стол", "k:deploy:desktop"), btn("Гости", "k:guests")), row(btn("Развернуть VPSBot", "k:deploy:vpsbot")), row(btn("Вход без VPN…", "k:deploy:guest-public"), btn("Только VPN…", "k:deploy:guest-private")), row(btn("‹ В меню", "menu_main")))
}
