package telegram

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"html"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

func newSecret() string {
	var buf [24]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return ""
	}
	return hex.EncodeToString(buf[:])
}

func (b *Bot) accessCommand(msg *IncomingMessage, cmd string, args []string) {
	id := msg.From.ID
	if id <= 0 || msg.Chat.ID != id || msg.Chat.Type != "private" || !b.auth.IsAuthorized(id) {
		return
	}
	owner := id == b.cfg.TelegramAdminID
	switch cmd {
	case "/models":
		if len(args) == 0 {
			info := fmt.Sprintf("Ваш доступ к изображениям: <b>%s</b>\nOpenAI (%s) %s · Gemini %s\n/studio — выбрать модель, /img — создать изображение.", html.EscapeString(b.auth.ImageAccess(id)), html.EscapeString(imageModel()), keyStatus(b.getOpenAIKey()), keyStatus(b.getGeminiKey()))
			if b.ownerImages(id) {
				info = "<b>ChatGPT · доступ владельца</b>\nСоздание и правки через Codex включены. Расходуется лимит аккаунта.\n/img — создать · /studio — открыть галерею\n\n<b>Ключи API для команды</b>\nOpenAI " + keyStatus(b.getOpenAIKey()) + " · Gemini " + keyStatus(b.getGeminiKey())
			}
			if !owner {
				info += "\n\n<b>Ваши инструменты</b>"
				for _, f := range toolsList {
					info += "\n" + mark(b.auth.Allows(id, f.key)) + f.label
				}
			}
			if owner {
				info += "\n\n<code>/models ID openai</code> — только OpenAI\n<code>/models ID gemini</code> — только Gemini\n<code>/models ID both</code> — обе\n<code>/models ID off</code> — отключить\n<code>/models ID</code> — проверить"
			}
			b.sendText(id, info)
			return
		}
		target, err := strconv.ParseInt(args[0], 10, 64)
		if !owner || err != nil || target <= 0 || !b.auth.IsAuthorized(target) || len(args) > 2 {
			b.sendText(id, "Только владелец может управлять доступом зарегистрированного пользователя. Справка /models")
			return
		}
		if len(args) == 2 {
			b.approval.invalidate()
			if err = b.auth.SetImageAccess(id, target, args[1]); err != nil {
				b.sendText(id, "Не удалось изменить доступ. Проверьте ID, роль и режим в /models.")
				return
			}
		}
		b.sendText(id, fmt.Sprintf("Пользователь <code>%d</code> · изображения <b>%s</b>", target, html.EscapeString(b.auth.ImageAccess(target))))
	case "/deploy":
		if !owner {
			b.sendText(id, "Только для владельца.")
			return
		}
		b.sendText(id, b.deploy.command(args))
	case "/rdp":
		if !b.studioCanUse(id) {
			return
		}
		if owner && len(args) > 0 && (args[0] == "close" || args[0] == "revoke") {
			b.approval.invalidate()
		}
		if owner && (len(args) == 2 || len(args) == 3) {
			duration := b.desktops.defaultTime()
			if len(args) == 3 {
				duration = parseMinutes(args[2])
				if duration == 0 {
					b.sendText(id, "Укажите от 1 до 1440 минут.")
					return
				}
			}
			if args[0] == "control" {
				target, err := strconv.ParseInt(args[1], 10, 64)
				if err != nil || target <= 0 || target == id || !b.studioCanUse(target) {
					b.sendText(id, "Проверьте ID и роль гостя.")
					return
				}
				b.askGuest(id, 0, target, "control", duration)
				return
			}
			if args[0] == "link" && args[1] == "control" {
				b.askGuest(id, 0, id, "control", duration)
				return
			}
		}
		if owner && len(args) == 0 {
			b.guestPanel(id, 0)
			return
		}
		b.desktopCommand(id, owner, args)
	}
}

func keyStatus(k string) string {
	if k == "" {
		return "— нет ключа"
	}
	return "— ключ задан"
}

const deployDir = "/opt/karita-cloud/deploy.d"

var recipeName = regexp.MustCompile("^[a-z][a-z0-9_-]{0,40}$")

type deployment struct {
	mu           sync.Mutex
	recipe, code string
	expires      time.Time
	running      bool
}

func (d *deployment) command(args []string) string {
	return d.run(deployDir, args)
}

func (d *deployment) run(dir string, args []string) string {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.running {
		return "Уже идёт развёртывание."
	}
	if len(args) == 0 {
		files, _ := os.ReadDir(dir)
		names := []string{}
		for _, f := range files {
			if recipeName.MatchString(f.Name()) && f.Type().IsRegular() {
				names = append(names, f.Name())
			}
		}
		if len(names) == 0 {
			return "Нет подготовленных сценариев."
		}
		return "Развёртывание на облачной машине. Выберите сценарий и подтвердите запуск.\n<code>/deploy " + strings.Join(names, "</code>\n<code>/deploy ") + "</code>"
	}
	if len(args) == 1 && args[0] == "cancel" {
		d.code = ""
		return "Запуск отменён."
	}
	if len(args) == 1 && recipeName.MatchString(args[0]) {
		file, err := os.Lstat(filepath.Join(dir, args[0]))
		if err != nil || !file.Mode().IsRegular() || file.Mode().Perm()&0122 != 0100 {
			return "Сценарий недоступен. Список /deploy"
		}
		token := newSecret()
		if token == "" {
			return "Не удалось создать код."
		}
		d.recipe, d.code, d.expires = args[0], token[:12], time.Now().Add(2*time.Minute)
		return fmt.Sprintf("Запустить <b>%s</b> на облачной машине? Для подтверждения в течение двух минут отправьте\n<code>/deploy confirm %s</code>\nОтмена — /deploy cancel.", d.recipe, d.code)
	}
	if len(args) != 2 || args[0] != "confirm" || args[1] != d.code || d.code == "" || time.Now().After(d.expires) {
		d.code = ""
		return "Запуск отменён или код устарел. Список /deploy"
	}
	d.code = ""
	return d.executeLocked(dir)
}

// confirmed is called only after consuming an owner-only, single-use approval.
func (d *deployment) confirmed(recipe string) string {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.running || machineRecipes[recipe] == "" {
		return "Сценарий недоступен или машина занята."
	}
	d.recipe = recipe
	d.code = ""
	return d.executeLocked(deployDir)
}

func (d *deployment) executeLocked(dir string) string {
	path := filepath.Join(dir, d.recipe)
	file, err := os.Lstat(path)
	if err != nil || !file.Mode().IsRegular() || file.Mode().Perm()&0122 != 0100 {
		return "Сценарий недоступен. Список /deploy"
	}
	d.running = true
	d.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, path)
	cmd.Env = []string{"PATH=/usr/local/bin:/usr/bin:/bin", "HOME=/root", "LANG=C.UTF-8"}
	err = cmd.Run()
	d.mu.Lock()
	d.running = false
	if err != nil {
		return "Сценарий не завершился успешно. Проверьте состояние машины перед повтором."
	}
	return "✅ Выполнено: " + d.recipe
}
