package telegram

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"log"
	"net/http"
	"os"

	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"vpsbot/internal/antigravity"
	"vpsbot/internal/auth"
	"vpsbot/internal/cgroups"
	"vpsbot/internal/config"
	"vpsbot/internal/formatter"
	"vpsbot/internal/learninghub"
	"vpsbot/internal/projects"
	"vpsbot/internal/sysinfo"
)

// Bot manages Telegram updates, user authorization, inline menus, and AI bridge.
type Bot struct {
	approval            approval
	jobs                workload
	deploy              deployment
	desktops            desktopAccess
	api                 *tgbotapi.BotAPI
	cfg                 *config.Config
	auth                *auth.Store
	groups              *auth.GroupStore
	sys                 *sysinfo.SysInfo
	cg                  *cgroups.Manager
	aiCli               *antigravity.Client
	projMgr             *projects.Manager
	hubCli              *learninghub.Client
	hubAdmin            *learninghub.AdminClient
	hydrogen            *learninghub.Hydrogen
	deliveries          *learninghub.DeliveryJournal
	learnPrefs          *learninghub.PrefsStore
	learnStateMu        sync.Mutex
	learnInputs         map[int64]*learnerPromptState
	learnPending        map[int64]map[string]string
	learnPendingActions map[string]*pendingHubAction
	adminReportRefs     map[string][2]string
	adminModeMu         sync.RWMutex
	adminMode           map[int64]string
	sessions            map[int64]string
	sessionsFile        string
	sessMu              sync.RWMutex
	userChatMu          sync.Mutex
	userChats           map[int64][]map[string]string
	userPending         map[int64]string
	studioDir           string
	studioMu            sync.Mutex
	studioSessions      map[int64]*studioSession
	monitorsFile        string
	monitorsInvalid     bool
	monitorsMu          sync.Mutex
	monitors            map[string]*webMonitor
	monitorDrafts       map[int64]*monitorWizardDraft
	lastKbSent          sync.Map // map[int64]time.Time — throttle persistent keyboard resend
	audioMu             sync.Mutex
	audioBatches        map[int64]*audioBatchState
	mediaGroups         map[string]*mediaGroupBuffer
	photoMu             sync.Mutex
	photoBatches        map[photoKey]*photoBatchBuffer
}

var photoBatchDebounce = 3500 * time.Millisecond

type photoKey struct{ chat, user int64 }
type photoBatchItem struct {
	MessageID int
	LocalPath string
	Caption   string
}

type photoBatchBuffer struct {
	ChatID       int64
	UserID       int64
	IsAdmin      bool
	ActiveProj   string
	ReplyToID    int
	ReplyCtx     string
	StatusMsgID  int
	LastStatusAt time.Time
	InFlight     int
	Items        []photoBatchItem
	Timer        *time.Timer
}

// New creates a new Telegram bot router.
func New(
	api *tgbotapi.BotAPI,
	cfg *config.Config,
	authStore *auth.Store,
	sys *sysinfo.SysInfo,
	cg *cgroups.Manager,
	aiCli *antigravity.Client,
	projMgr *projects.Manager,
	groupStore *auth.GroupStore,
) *Bot {
	if groupStore == nil {
		groupStore, _ = auth.NewGroupStore("/opt/superbot/groups.json", cfg.TelegramAdminID)
	}
	hubCli := learninghub.NewClient(cfg.HubBaseURL, cfg.HubOperatorToken)
	hubAdmin := learninghub.NewAdminClient(cfg.HubBaseURL, cfg.HubBootstrapToken)
	hydro := learninghub.NewHydrogen(learninghub.HydrogenConfig{
		AgyBin:            cfg.HydrogenAgyBin,
		SandboxHome:       cfg.HydrogenSandboxHome,
		RunAsUser:         cfg.HydrogenRunAsUser,
		DefaultModel:      cfg.HydrogenModel,
		SettingsFile:      cfg.HydrogenSettingsFile,
		SessionsDir:       cfg.HydrogenSessionsDir,
		MCPBin:            cfg.HydrogenMCPBin,
		HubBaseURL:        cfg.HubBaseURL,
		HubOperatorToken:  cfg.HubOperatorToken,
		TrustedPromptsDir: cfg.HydrogenTrustedPromptsDir,
	}, hubCli)
	deliveries := learninghub.NewDeliveryJournal(cfg.HydrogenDeliveryFile)
	learnPrefs := learninghub.NewPrefsStore(cfg.LearningPrefsFile)
	b := &Bot{
		api:          api,
		cfg:          cfg,
		auth:         authStore,
		groups:       groupStore,
		sys:          sys,
		cg:           cg,
		aiCli:        aiCli,
		projMgr:      projMgr,
		hubCli:       hubCli,
		hubAdmin:     hubAdmin,
		hydrogen:     hydro,
		deliveries:   deliveries,
		learnPrefs:   learnPrefs,
		adminMode:    make(map[int64]string),
		sessions:     make(map[int64]string),
		sessionsFile: "/opt/superbot/sessions.json",
	}
	b.loadSessions()
	return b
}

func (b *Bot) loadSessions() {
	if b.sessionsFile == "" {
		return
	}
	data, err := os.ReadFile(b.sessionsFile)
	if err != nil {
		return
	}
	var sess map[int64]string
	if err := json.Unmarshal(data, &sess); err == nil && sess != nil {
		b.sessMu.Lock()
		b.sessions = sess
		b.sessMu.Unlock()
	}
}

func (b *Bot) saveSessions() {
	if b.sessionsFile == "" {
		return
	}
	data, err := json.MarshalIndent(b.sessions, "", "  ")
	if err != nil {
		return
	}
	_ = os.WriteFile(b.sessionsFile, data, 0600)
}

func (b *Bot) getSession(userID int64) string {
	b.sessMu.RLock()
	defer b.sessMu.RUnlock()
	if b.sessions == nil {
		return ""
	}
	return b.sessions[userID]
}

func (b *Bot) setSession(userID int64, convID string) {
	b.sessMu.Lock()
	defer b.sessMu.Unlock()
	if b.sessions == nil {
		b.sessions = make(map[int64]string)
	}
	if convID == "" {
		delete(b.sessions, userID)
	} else {
		b.sessions[userID] = convID
	}
	b.saveSessions()
}

// StartPolling starts listening for Telegram updates in a loop with native quote & reply decoding.
func (b *Bot) StartPolling(ctx context.Context) error {
	b.startDesktop(ctx)
	log.Printf("[Telegram] Bot @%s started polling. Master Admin ID: %d", b.api.Self.UserName, b.cfg.TelegramAdminID)

	// Start background reminder worker for group and personal schedules
	go b.startReminderWorker(ctx)
	go b.startWebMonitorWorker(ctx)
	if cloudEnabled() && b.projMgr != nil {
		go b.cloudScheduler(ctx)
	}
	go b.startLearningWorkers(ctx)

	offset := 0
	for {
		select {
		case <-ctx.Done():
			log.Println("[Telegram] Stopping polling listener...")
			return nil
		default:
		}

		u := tgbotapi.NewUpdate(offset)
		u.Timeout = 30

		resp, err := b.api.Request(u)
		if err != nil {
			log.Printf("[Telegram] Polling error: %v, retrying in 3s...", err)
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(3 * time.Second):
				continue
			}
		}

		var updates []IncomingUpdate
		if err := json.Unmarshal(resp.Result, &updates); err != nil {
			log.Printf("[Telegram] Decode error: %v, retrying in 3s...", err)
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(3 * time.Second):
				continue
			}
		}

		for _, update := range updates {
			if update.UpdateID >= offset {
				offset = update.UpdateID + 1
			}

			if update.CallbackQuery != nil {
				go b.handleCallback(update.CallbackQuery)
				continue
			}

			if update.Message != nil {
				go b.handleMessage(update.Message)
			}
		}
	}
}

func (b *Bot) handleMessage(msg *IncomingMessage) {
	userID := msg.From.ID
	userName := msg.From.UserName
	text := strings.TrimSpace(msg.Text)

	isGroup := msg.Chat.IsGroup() || msg.Chat.IsSuperGroup() || msg.Chat.Type == "group" || msg.Chat.Type == "supergroup"

	if b.auth.Paused(userID) {
		if !isGroup {
			b.sendText(userID, "Доступ временно приостановлен владельцем. Ваши настройки сохранены.")
		}
		return
	}
	if !isGroup && b.verifyDesktopMessage(msg, text) {
		return
	}
	// 1. Group Message Handling
	if isGroup {
		// Register group in store (defaults to safe admin_only mode if new)
		_ = b.groups.GetOrCreateGroup(msg.Chat.ID, msg.Chat.Title)

		botName := ""
		if b.api.Self.UserName != "" {
			botName = b.api.Self.UserName
		}

		caption := strings.TrimSpace(msg.Caption)
		combined := strings.TrimSpace(text + "\n" + caption)
		isMentioned := botName != "" && (strings.Contains(combined, "@"+botName) || strings.Contains(strings.ToLower(combined), "@"+strings.ToLower(botName)))
		isReplyToBot := msg.ReplyToMessage != nil && msg.ReplyToMessage.From != nil && msg.ReplyToMessage.From.ID == b.api.Self.ID
		isCmd := strings.HasPrefix(text, "/") || strings.HasPrefix(caption, "/")

		// Ignore group chatter not addressed to bot
		if !isMentioned && !isReplyToBot && !isCmd {
			return
		}

		// Clean bot username from message text and caption
		if botName != "" {
			text = strings.ReplaceAll(text, "@"+botName, "")
			text = strings.ReplaceAll(text, "@"+strings.ToLower(botName), "")
			text = strings.TrimSpace(text)
			msg.Text = text

			caption = strings.ReplaceAll(caption, "@"+botName, "")
			caption = strings.ReplaceAll(caption, "@"+strings.ToLower(botName), "")
			msg.Caption = strings.TrimSpace(caption)
		}

		// Prevent restricted roles (learner/jobseeker) from leaking private context or accessing group AI
		if b.auth.IsLearner(userID) || b.auth.IsJobseeker(userID) {
			b.sendText(msg.Chat.ID, "🔒 Личный учебный кабинет доступен только в личных сообщениях с ботом.")
			return
		}

		// Check if user is allowed in this group
		if !b.groups.IsUserAllowed(msg.Chat.ID, userID, b.auth.IsAdmin(userID), b.auth.IsAuthorized(userID)) {
			accessDenied := "🔒 <b>Доступ ограничен</b>\nВ этой группе использование бота ограничено администратором."
			b.sendText(msg.Chat.ID, accessDenied)

			fullName := strings.TrimSpace(msg.From.FirstName + " " + msg.From.LastName)
			b.sendGroupAccessRequestToAdmin(msg.Chat.ID, msg.Chat.Title, userID, userName, fullName, text)
			return
		}
	} else {
		// 2. Private Message Handling: Check user authorization
		if !b.auth.IsAuthorized(userID) {
			if strings.HasPrefix(strings.ToLower(text), "/register") {
				parts := strings.Fields(text)
				if len(parts) < 2 {
					b.sendText(msg.Chat.ID, "Укажите инвайт-код: <code>/register ВАШ_КОД</code>")
					return
				}
				code := strings.ToLower(parts[1])
				if err := b.auth.RedeemInvite(code, userID, userName); err != nil {
					b.sendText(msg.Chat.ID, fmt.Sprintf("❌ <b>Ошибка регистрации:</b> %s", err.Error()))
					return
				}

				b.sendPersistentKeyboard(msg.Chat.ID, "<b>Карита · Добро пожаловать!</b>\nВыберите раздел или напишите вопрос. Смотрите свои права в /models.")

				adminNotice := fmt.Sprintf(
					"✅ <b>Новый пользователь зарегистрирован по инвайту:</b>\n• User: @%s\n• ID: <code>%d</code>",
					userName, userID,
				)
				b.sendText(b.cfg.TelegramAdminID, adminNotice)
				return
			}

			accessDeniedMsg := fmt.Sprintf(
				"🔒 <b>Доступ ожидает подтверждения</b>\n\n"+
					"Бот работает в приватном режиме для авторизованных пользователей сервера.\n"+
					"Ваш Telegram ID: <code>%d</code>\n\n"+
					"Запрос на предоставление доступа отправлен администратору сервера. Ожидайте подтверждения прав доступа.",
				userID,
			)
			b.sendText(msg.Chat.ID, accessDeniedMsg)

			fullName := strings.TrimSpace(msg.From.FirstName + " " + msg.From.LastName)
			b.sendUserAccessRequestToAdmin(userID, userName, fullName, "Личный диалог", text)
			return
		}
	}

	if userName != "" && b.auth.IsAuthorized(userID) {
		b.auth.TouchUsername(userID, userName)
	}

	// 3. Intercept Jobseeker (Strict job-radar-only role, no server access)
	if b.auth.IsJobseeker(userID) {
		b.handleJobseekerMessage(msg)
		return
	}

	// 3b. Intercept Learner (Strict DS Learning Hub + Hydrogen only, no Antigravity/server/VPN/keys)
	if b.auth.IsLearner(userID) {
		b.handleLearnerMessage(msg)
		return
	}

	if b.learnPrefs != nil && !b.auth.IsAdmin(userID) {
		b.learnPrefs.TouchActivity(userID, time.Now().UTC())
	}

	// 1. Handle incoming Photos
	if msg.Photo != nil && len(msg.Photo) > 0 {
		if b.auth.IsAuthorized(userID) && !b.auth.Allows(userID, "photos") {
			b.sendText(msg.Chat.ID, closedText)
			return
		}
		b.handleIncomingPhoto(msg)
		return
	}

	if b.auth.IsAuthorized(userID) && (msg.Document != nil || msg.Voice != nil || msg.Audio != nil || msg.Video != nil || msg.VideoNote != nil) && (!b.auth.Allows(userID, "media") || (msg.Document != nil && strings.HasPrefix(msg.Document.MimeType, "image/") && !b.auth.Allows(userID, "photos"))) {
		b.sendText(msg.Chat.ID, closedText)
		return
	}
	// 2. Handle incoming Documents
	if msg.Document != nil {
		if msg.Chat.ID == userID && b.isStudioActive(userID) {
			switch strings.ToLower(filepath.Ext(msg.Document.FileName)) {
			case ".jpg", ".jpeg", ".png", ".webp":
				if !b.auth.Allows(userID, "photos") {
					b.sendText(userID, closedText)
					return
				}
				if msg.Document.FileSize > 20<<20 {
					b.sendText(userID, "Лимит файла 20 МБ.")
					return
				}
				dir, err := os.MkdirTemp("", "studio-")
				if err != nil {
					return
				}
				defer os.RemoveAll(dir)
				path := filepath.Join(dir, "photo"+strings.ToLower(filepath.Ext(msg.Document.FileName)))
				if b.downloadTelegramFile(msg.Document.FileID, path) != nil {
					b.sendText(userID, "Не удалось получить фото.")
					return
				}
				b.saveStudioPhotoAssets(userID, userID, []photoBatchItem{{MessageID: msg.MessageID, LocalPath: path, Caption: msg.Caption}}, msg.MessageID)
				return
			}
		}
		b.handleIncomingDocument(msg)
		return
	}

	// 2b. Handle incoming Voice & Audio
	if msg.Voice != nil || msg.Audio != nil {
		b.handleIncomingVoice(msg)
		return
	}

	// 2c. Handle incoming Video & VideoNote
	if msg.Video != nil || msg.VideoNote != nil {
		b.handleIncomingVideo(msg)
		return
	}

	// 3. Handle Persistent Bottom Keyboard Buttons (Server/Admin actions strictly locked to RoleAdmin)
	switch strings.TrimSpace(text) {
	case "📂 Проекты", "проекты", "проект":
		if !b.checkAdmin(msg.Chat.ID, userID) {
			return
		}
		b.showProjectsMenu(msg.Chat.ID, 0, userID)
		return
	case "📬 Почта":
		if !b.checkAdmin(msg.Chat.ID, userID) {
			return
		}
		b.replyMail(msg.Chat.ID)
		return
	case "📊 Статус", "📊 Сервер":
		if !b.checkAdmin(msg.Chat.ID, userID) {
			return
		}
		b.replyQuickStatus(msg.Chat.ID)
		return
	case "⚡ Приоритеты", "⚡ Турбо Режим":
		if !b.checkAdmin(msg.Chat.ID, userID) {
			return
		}
		b.sendPriorityMenu(msg.Chat.ID)
		return
	case "🛡 Защита", "🛡 Безопасность", "🛡 Firewall":
		if !b.checkAdmin(msg.Chat.ID, userID) {
			return
		}
		b.showSecurityMenu(msg.Chat.ID, 0)
		return
	case "🧹 Очистить RAM", "🧹 Очистить кэш", "🧹 Очистка":
		if !b.checkAdmin(msg.Chat.ID, userID) {
			return
		}
		b.replyDropCaches(msg.Chat.ID)
		return
	case "🔄 Рестарт VPN", "рестарт vpn":
		if !b.checkAdmin(msg.Chat.ID, userID) {
			return
		}
		b.replyVPNRestart(msg.Chat.ID)
		return
	case "🌐 Сервисы", "🌐 Сервисы TS", "сервисы":
		if !b.checkAdmin(msg.Chat.ID, userID) {
			return
		}
		b.showServicesMenu(msg.Chat.ID, 0)
		return
	case "🌐 Сеть & VPN", "🌐 Сеть & TS", "🌍 Сеть & TS", "🌐 Сеть":
		if !b.checkAdmin(msg.Chat.ID, userID) {
			return
		}
		b.replyNetInfo(msg.Chat.ID)
		return
	case "📦 Бэкап", "📦 Бэкапы":
		if !b.checkAdmin(msg.Chat.ID, userID) {
			return
		}
		b.replyBackupInfo(msg.Chat.ID)
		return
	case "📋 Логи", "📋 Логи сервисов":
		if !b.checkAdmin(msg.Chat.ID, userID) {
			return
		}
		b.replyLogsMenu(msg.Chat.ID)
		return
	case "📋 Задачи":
		b.showGroupChecklist(msg.Chat.ID, 0, msg.Chat.ID)
		return
	case "🖥 Рабочий стол":
		b.accessCommand(msg, "/rdp", nil)
		return
	case "☁️ Машина", "👥 Права":
		if !b.ownerChat(userID, msg.Chat) {
			return
		}
		if text == "☁️ Машина" {
			b.machinePanel(userID, 0, false)
		} else {
			b.people(userID, 0, 0)
		}
		return
	case "🎨 Студия (Фото/PDF)", "🎨 Студия":
		if !b.studioCanUse(userID) {
			b.sendText(msg.Chat.ID, "🔒 Студия доступна авторизованным пользователям.")
			return
		}
		b.showStudioHome(msg.Chat.ID, userID, 0)
		return
	case "🔍 Поиск и Билеты", "🎭 Билеты", "🔍 Поиск":
		if !b.studioCanUse(userID) {
			b.sendText(msg.Chat.ID, "🔒 Поиск и мониторы доступны авторизованным пользователям.")
			return
		}
		b.showParserMonitorHome(msg.Chat.ID, userID, 0)
		return
	case "⏰ Напоминания":
		b.showGroupRemindersList(msg.Chat.ID, msg.Chat.ID)
		return
	case "❓ Помощь":
		b.replyHelp(msg.Chat.ID, userID)
		return
	case "🔄 Новый диалог", "🔄 Новый диалог ИИ", "🔄 Сброс контекста":
		if b.auth.IsAdmin(userID) {
			activeProj := b.projMgr.GetUserActiveProject(userID)
			if activeProj != nil {
				_ = b.projMgr.ResetProjectConversation(activeProj.Name)
				b.sendText(msg.Chat.ID, fmt.Sprintf("🔄 <b>Память проекта '%s' очищена!</b>\nНачат новый диалог в контексте этого проекта.", html.EscapeString(activeProj.Name)))
				return
			}
			b.setSession(userID, "")
			b.sendText(msg.Chat.ID, "🔄 <b>Контекст очищен!</b>\nНачат новый диалог с Antigravity. Задайте любой вопрос или отправьте файл.")
		} else {
			b.resetUserChat(userID)
			b.sendText(msg.Chat.ID, "🔄 <b>Контекст очищен!</b>\nНачат новый диалог с ИИ-ассистентом.")
		}
		return
	case "⚙️ Меню", "⚙️ Все функции":
		if !b.checkAdmin(msg.Chat.ID, userID) {
			return
		}
		b.clearUserPending(userID)
		b.sendMainMenu(msg.Chat.ID, panelTitle)
		return
	case "🎓 Обучение":
		if b.auth.IsAdmin(userID) {
			b.setAdminMode(userID, "cabinet")
			b.sendPersistentKeyboard(msg.Chat.ID, "🎓 <b>Учебный кабинет администратора</b>\nАктивный режим: <b>Выбор раздела обучения</b>\n\nВыберите «🎓 Моё обучение», управление командой, AI Control Center или вернитесь в обычный SuperBot.")
			return
		}
	case "🎓 Моё обучение":
		if b.auth.IsAdmin(userID) {
			b.setAdminMode(userID, "learning")
			b.sendLearnerKeyboard(msg.Chat.ID, true, "🎓 <b>Режим переключён: Antigravity Learning (Hydrogen)</b>\n\nВсе учебные сообщения теперь идут в <b>Hydrogen (Gemini 4)</b>. Для возврата нажмите «⬅️ Вернуться в SuperBot».")
			return
		}
	case "🛠 Antigravity", "⬅️ Вернуться в SuperBot":
		if b.auth.IsAdmin(userID) {
			b.setAdminMode(userID, "engineer")
			b.sendPersistentKeyboard(msg.Chat.ID, "🛠 <b>Режим переключён: Antigravity Engineer (SuperBot)</b>\n\nДоступен полный инженерный агент и управление VPS.")
			return
		}
	case "⬅️ Учебный кабинет":
		if b.auth.IsAdmin(userID) {
			b.setAdminMode(userID, "cabinet")
			b.sendPersistentKeyboard(msg.Chat.ID, "🎓 <b>Учебный кабинет администратора</b>\nАктивный режим: <b>Выбор раздела обучения</b>")
			return
		}
	case "👥 Управление обучением":
		if b.auth.IsAdmin(userID) {
			b.showAdminLearningManagement(msg.Chat.ID, 0)
			return
		}
	case "🤖 AI Control Center":
		if b.auth.IsAdmin(userID) {
			b.showAIControlCenter(msg.Chat.ID, 0)
			return
		}
	case "🌐 Дашборд":
		ghLogin := b.auth.GetGitHubLogin(userID)
		if ghLogin != "" {
			b.sendHubDashboardLink(msg.Chat.ID, ghLogin)
			return
		}
	case "🖥 Сервер":
		if b.auth.IsAdmin(userID) {
			b.showAllFunctionsMenu(msg.Chat.ID, 0)
			return
		}
	}

	// Do not forward explicit script requests to the general VPS assistant.
	if name, ok := scriptRequest(text); ok {
		if !b.ownerChat(userID, msg.Chat) {
			b.sendText(msg.Chat.ID, "Скрипты запускает владелец в личном чате.")
			return
		}
		active := b.projMgr.GetUserActiveProject(userID)
		if active == nil {
			b.sendText(userID, "Сначала выберите проект в /projects и загрузите файл.")
			return
		}
		b.handleRunScript(userID, userID, active.Name, name, false)
		return
	}
	// If Admin is currently in explicit Learning mode, route learning buttons & free text to Hydrogen (never Engineer!)
	if b.auth.IsAdmin(userID) && b.isAdminLearningMode(userID) && !strings.HasPrefix(text, "/") {
		b.handleLearningSessionMessage(msg, true)
		return
	}

	// 4. Handle Slash Commands
	if strings.HasPrefix(text, "/") {
		parts := strings.Fields(text)
		cmd := strings.ToLower(parts[0])
		var args []string
		if len(parts) > 1 {
			args = parts[1:]
		}

		if !b.commandAllowed(msg, cmd) {
			return
		}
		switch cmd {
		case "/panel", "/machine", "/rights":
			if !b.ownerChat(userID, msg.Chat) {
				b.sendText(msg.Chat.ID, "Раздел доступен владельцу в личном чате.")
				return
			}
			b.clearUserPending(userID)
			switch cmd {
			case "/machine":
				b.machinePanel(userID, 0, false)
			case "/rights":
				if len(args) == 1 {
					target, _ := strconv.ParseInt(args[0], 10, 64)
					b.person(userID, 0, target)
				} else {
					b.people(userID, 0, 0)
				}
			default:
				b.sendMainMenu(userID, panelTitle)
			}
			return
		case "/models", "/deploy", "/rdp":
			b.accessCommand(msg, cmd, args)
			return
		case "/gptimg":
			if len(args) == 0 {
				b.askGPTImage(msg.Chat.ID, userID)
			} else if b.studioCanUse(userID) && !isGroup && msg.Chat.ID == userID {
				b.runStudioImageGenerate(userID, userID, strings.Join(args, " "), studioModelOpenAI, msg.MessageID)
			}
			return
		case "/start", "/menu":
			if cmd == "/start" && len(args) == 1 && args[0] == "rdpme" {
				if b.ownerChat(userID, msg.Chat) {
					b.ownerLink(userID)
				} else if !isGroup && msg.Chat.ID == userID {
					b.sendText(userID, "Этот вход доступен владельцу. Для передачи файлов попросите личный стол и откройте /rdp.")
				}
				return
			}
			if cmd == "/start" && len(args) == 1 && args[0] == "image" {
				b.askGPTImage(msg.Chat.ID, userID)
				return
			}
			b.syncRoleCommands(msg.Chat.ID, userID)
			b.clearUserPending(userID)
			if b.auth.IsAdmin(userID) {
				b.sendPersistentKeyboard(msg.Chat.ID, "<b>Карита</b>  ·  Быстрые действия закреплены под полем ввода.")
				b.sendMainMenu(msg.Chat.ID, panelTitle)
			} else {
				b.sendPersistentKeyboard(msg.Chat.ID, "<b>Карита</b>  ·  Ваш помощник\n\nПришлите вопрос или откройте нужный раздел.\n🖥 /rdp — рабочий стол и новые ссылки\n🔍 /track — билеты, сайты и подписки\n🎨 /studio — фотографии и PDF\n📋 /todo — задачи на сегодня\n⏰ /remind — напоминания\n\nВаши возможности — /models")
			}
		case "/services", "/serv":
			if !b.checkAdmin(msg.Chat.ID, userID) {
				return
			}
			b.showServicesMenu(msg.Chat.ID, 0)

		case "/radar", "/jobradar":
			if !b.checkAdmin(msg.Chat.ID, userID) {
				return
			}
			b.showJobRadarMenu(msg.Chat.ID, 0)

		case "/dashboard", "/hub":
			ghLogin := b.auth.GetGitHubLogin(userID)
			if ghLogin == "" {
				b.sendText(msg.Chat.ID, "🔒 Ваш аккаунт не привязан к GitHub-логину Learning Hub.")
				return
			}
			b.sendHubDashboardLink(msg.Chat.ID, ghLogin)
			return

		case "/learn":
			ghLogin := b.auth.GetGitHubLogin(userID)
			if ghLogin == "" {
				b.sendText(msg.Chat.ID, "🔒 Ваш аккаунт не привязан к GitHub-логину Learning Hub.")
				return
			}
			if len(args) == 0 {
				b.setAdminMode(userID, "learning")
				b.sendLearnerKeyboard(msg.Chat.ID, true, "🎓 <b>Режим переключён: Antigravity Learning (Hydrogen)</b>")
				return
			}
			b.handleLearnerHydrogen(msg.Chat.ID, userID, ghLogin, strings.Join(args, " "), msg.MessageID)
			return

		case "/hub_assign":
			if !b.checkAdmin(msg.Chat.ID, userID) {
				return
			}
			if len(args) < 3 || b.hubAdmin == nil || !b.hubAdmin.Enabled() {
				b.sendText(msg.Chat.ID, "Использование: <code>/hub_assign &lt;Issue&gt; &lt;github_login&gt; &lt;Название&gt;</code>")
				return
			}
			issueNum, err := strconv.Atoi(strings.TrimPrefix(args[0], "#"))
			if err != nil || issueNum <= 0 {
				b.sendText(msg.Chat.ID, "❌ Некорректный номер Issue.")
				return
			}
			assignee := strings.ToLower(args[1])
			title := strings.Join(args[2:], " ")
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			_, err = b.hubAdmin.Command(ctx, "assignment", map[string]any{
				"issue":    issueNum,
				"assignee": assignee,
				"title":    title,
			})
			cancel()
			if err != nil {
				b.sendText(msg.Chat.ID, fmt.Sprintf("⚠️ Не удалось назначить задание: %s", html.EscapeString(err.Error())))
				return
			}
			b.sendText(msg.Chat.ID, fmt.Sprintf("✅ Задание #%d назначено участнику <code>%s</code>.", issueNum, html.EscapeString(assignee)))
			return

		case "/setkey":
			if msg.Chat.Type != "private" || msg.Chat.ID != userID || userID != b.cfg.TelegramAdminID {
				b.sendText(msg.Chat.ID, "Только в личном чате владельца.")
				return
			}
			if !b.checkAdmin(msg.Chat.ID, userID) {
				return
			}
			if len(args) < 2 {
				b.sendText(msg.Chat.ID, "Использование: <code>/setkey groq gsk_...</code>, <code>/setkey openai sk-...</code> или <code>/setkey gemini AIza...</code>")
				return
			}
			provider := strings.ToLower(args[0])
			key := strings.TrimSpace(args[1])
			if provider == "groq" {
				os.Setenv("GROQ_API_KEY", key)
				if b.cfg != nil {
					b.cfg.GroqAPIKey = key
				}
				_ = appendOrUpdateEnv("/opt/superbot/.env", "GROQ_API_KEY", key)
				b.sendText(msg.Chat.ID, "✅ <b>Ключ Groq API успешно сохранен!</b>\nТеперь голосовые сообщения расшифровываются автоматически через облачный Whisper (0.3с, 0% CPU на сервере).")
			} else if provider == "openai" {
				os.Setenv("OPENAI_API_KEY", key)
				if b.cfg != nil {
					b.cfg.OpenAIAPIKey = key
				}
				_ = appendOrUpdateEnv("/opt/superbot/.env", "OPENAI_API_KEY", key)
				b.sendText(msg.Chat.ID, "✅ <b>Ключ OpenAI API успешно сохранен!</b>\nТеперь доступны генерация/редактирование картинок (OpenAI Images) в Студии и расшифровка аудио.")
			} else if provider == "gemini" {
				os.Setenv("GEMINI_API_KEY", key)
				_ = appendOrUpdateEnv("/opt/superbot/.env", "GEMINI_API_KEY", key)
				b.sendText(msg.Chat.ID, "✅ <b>Ключ Gemini API успешно сохранен!</b>\nТеперь в Студии можно переключаться на модель генерации картинок Gemini.")
			} else {
				b.sendText(msg.Chat.ID, "Поддерживаемые провайдеры: <code>groq</code>, <code>openai</code>, <code>gemini</code>")
			}
			return

		case "/help":
			b.replyHelp(msg.Chat.ID, userID)

		case "/group_setup", "/group":
			if !b.checkAdmin(msg.Chat.ID, userID) {
				return
			}
			if isGroup {
				b.showGroupSetupCard(msg.Chat.ID, msg.Chat.ID)
			} else if len(args) > 0 {
				grpID, _ := strconv.ParseInt(args[0], 10, 64)
				b.showGroupSetupCard(msg.Chat.ID, grpID)
			} else {
				b.showGroupsListCard(msg.Chat.ID)
			}

		case "/groups":
			if !b.checkAdmin(msg.Chat.ID, userID) {
				return
			}
			b.showGroupsListCard(msg.Chat.ID)

		case "/user_setup":
			if !b.checkAdmin(msg.Chat.ID, userID) {
				return
			}
			if len(args) > 0 {
				targetID, _ := strconv.ParseInt(args[0], 10, 64)
				b.showUserSetupCard(msg.Chat.ID, targetID)
			} else {
				b.replyListUsers(msg.Chat.ID)
			}

		case "/remind":
			if len(args) < 2 {
				b.sendText(msg.Chat.ID, "Использование: <code>/remind &lt;ЧЧ:ММ&gt; &lt;текст&gt;</code>\nПример: <code>/remind 11:00 Стендап команды</code>")
				return
			}
			timeMSK := args[0]
			remText := strings.Join(args[1:], " ")
			parts := strings.Split(timeMSK, ":")
			if len(parts) != 2 {
				b.sendText(msg.Chat.ID, "❌ Укажите время в формате <code>ЧЧ:ММ</code> (по Москве).")
				return
			}
			h, errH := strconv.Atoi(parts[0])
			m, errM := strconv.Atoi(parts[1])
			if errH != nil || errM != nil || h < 0 || h > 23 || m < 0 || m > 59 {
				b.sendText(msg.Chat.ID, "❌ Неверное время. Часы: 0-23, минуты: 0-59.")
				return
			}
			timeFormatted := fmt.Sprintf("%02d:%02d", h, m)
			grpTitle := msg.Chat.Title
			if grpTitle == "" {
				grpTitle = "Личный диалог"
			}
			rem, err := b.groups.AddReminder(msg.Chat.ID, grpTitle, timeFormatted, remText)
			if err != nil {
				b.sendText(msg.Chat.ID, fmt.Sprintf("❌ Ошибка сохранения: %s", err.Error()))
				return
			}
			b.sendText(msg.Chat.ID, fmt.Sprintf("✅ <b>Напоминание сохранено!</b>\n\n⏰ <b>Время:</b> %s МСК (каждый день)\n📝 <b>Текст:</b> %s\n🆔 <b>ID:</b> <code>%s</code>", rem.TimeMSK, html.EscapeString(rem.Text), rem.ID))

		case "/reminders":
			b.showGroupRemindersList(msg.Chat.ID, msg.Chat.ID)

		case "/todo", "/checklist", "/tasks":
			b.showGroupChecklist(msg.Chat.ID, 0, msg.Chat.ID)

		case "/addtask", "/task":
			if len(args) == 0 {
				b.sendText(msg.Chat.ID, "Использование: <code>/addtask &lt;текст задачи&gt;</code>\nПример: <code>/addtask Подготовить драфт отчёта к 18:00</code>")
				return
			}
			author := msg.From.FirstName
			if msg.From.UserName != "" {
				author = "@" + msg.From.UserName
			}
			taskText := strings.Join(args, " ")
			grpTitle := msg.Chat.Title
			if grpTitle == "" {
				grpTitle = "Чат"
			}
			task, err := b.groups.AddTask(msg.Chat.ID, grpTitle, taskText, author)
			if err != nil {
				b.sendText(msg.Chat.ID, fmt.Sprintf("❌ Ошибка: %s", err.Error()))
				return
			}
			b.sendText(msg.Chat.ID, fmt.Sprintf("✅ <b>Задача добавлена в чек-лист!</b>\n\n📌 <b>%s</b> <i>(добавил %s)</i>\n🆔 <code>%s</code>\n\nПосмотреть все: /todo", html.EscapeString(task.Text), html.EscapeString(author), task.ID))

		case "/done":
			if len(args) == 0 && b.auth.IsAdmin(userID) && b.hasActiveAudioBatch(msg.Chat.ID) {
				b.runAudioBatch(msg.Chat.ID, userID)
				return
			}
			if len(args) == 0 {
				b.sendText(msg.Chat.ID, "Использование: <code>/done &lt;ID задачи&gt;</code>\nПример: <code>/done t_123456</code>\nСписок задач: /todo")
				return
			}
			done, err := b.groups.ToggleTask(msg.Chat.ID, args[0])
			if err != nil {
				b.sendText(msg.Chat.ID, fmt.Sprintf("❌ Ошибка: %s", err.Error()))
				return
			}
			statusWord := "отмечена как выполненная ✅"
			if !done {
				statusWord = "возвращена в работу ⬜"
			}
			b.sendText(msg.Chat.ID, fmt.Sprintf("Задача <code>%s</code> %s.\nЧек-лист: /todo", html.EscapeString(args[0]), statusWord))

		case "/pin":
			if msg.ReplyToMessage != nil {
				b.pinMessage(msg.Chat.ID, msg.ReplyToMessage.MessageID)
			} else if len(args) > 0 {
				pinnedText := fmt.Sprintf("📌 <b>Закрепленное объявление:</b>\n\n%s", html.EscapeString(strings.Join(args, " ")))
				pMsg := tgbotapi.NewMessage(msg.Chat.ID, pinnedText)
				pMsg.ParseMode = "HTML"
				sent, err := b.api.Send(pMsg)
				if err == nil {
					b.pinMessage(msg.Chat.ID, sent.MessageID)
				}
			} else {
				b.sendText(msg.Chat.ID, "Ответьте реплаем на сообщение, которое нужно закрепить: <code>/pin</code>, или отправьте текст: <code>/pin Текст объявления</code>")
			}

		case "/checkin", "/синк":
			b.showGroupCheckinPrompt(msg.Chat.ID)

		case "/summary", "/итоги":
			summaryPrompt := "Подведи краткие структурированные итоги текущего диалога и последних сообщений в этой группе. Выдели:\n1. 📌 Главные решения и договоренности\n2. 📋 Чек-лист конкретных задач\n3. ⏳ Дедлайны и ответственные лица."
			if isGroup {
				summaryPrompt = fmt.Sprintf("[Запрос итогов от %s в группе «%s»]: %s", msg.From.FirstName, msg.Chat.Title, summaryPrompt)
			}
			b.handleAIQuery(msg.Chat.ID, userID, summaryPrompt, msg.MessageID)

		case "/stats", "/status":
			if b.checkAdmin(msg.Chat.ID, userID) {
				b.replyQuickStatus(msg.Chat.ID)
			}

		case "/batch", "/audio_batch":
			if !b.checkAdmin(msg.Chat.ID, userID) {
				return
			}
			b.startAudioBatch(msg.Chat.ID, userID, strings.Join(args, " "))
			return

		case "/merge":
			if !b.checkAdmin(msg.Chat.ID, userID) {
				return
			}
			b.runAudioBatch(msg.Chat.ID, userID)
			return

		case "/cancel_batch":
			if !b.checkAdmin(msg.Chat.ID, userID) {
				return
			}
			b.cancelAudioBatch(msg.Chat.ID)
			return

		case "/split":
			if !b.checkAdmin(msg.Chat.ID, userID) {
				return
			}
			b.handleSplitCommand(msg.Chat.ID, args)
			return

		case "/transcribe":
			if !b.checkAdmin(msg.Chat.ID, userID) {
				return
			}
			b.handleTranscribeCommand(msg.Chat.ID, userID, args)
			return

		case "/sec", "/security", "/firewall", "/lockdown":
			if b.checkAdmin(msg.Chat.ID, userID) {
				b.showSecurityMenu(msg.Chat.ID, 0)
			}

		case "/verbose", "/debug", "/steps", "/details":
			if !b.checkAdmin(msg.Chat.ID, userID) {
				return
			}
			enabled := b.toggleVerboseMode(userID)
			if enabled {
				b.sendText(msg.Chat.ID, "🔬 <b>Подробный режим ВКЛЮЧЕН!</b>\nТеперь бот будет выводить промежуточные шаги, запускаемые команды и их результаты.")
			} else {
				b.sendText(msg.Chat.ID, "⚡ <b>Краткий режим ВКЛЮЧЕН!</b>\nБот будет выводить только чистый итоговый ответ.")
			}

		case "/top":
			if b.checkAdmin(msg.Chat.ID, userID) {
				b.replyTop(msg.Chat.ID)
			}

		case "/net":
			if b.checkAdmin(msg.Chat.ID, userID) {
				b.replyNet(msg.Chat.ID)
			}

		case "/mail", "/inbox":
			if b.checkAdmin(msg.Chat.ID, userID) {
				b.replyMail(msg.Chat.ID)
			}

		case "/drop_caches", "/clean":
			if b.checkAdmin(msg.Chat.ID, userID) {
				b.replyDropCaches(msg.Chat.ID)
			}

		case "/backup":
			if b.checkAdmin(msg.Chat.ID, userID) {
				b.replyBackupInfo(msg.Chat.ID)
			}

		case "/make_backup":
			if b.checkAdmin(msg.Chat.ID, userID) {
				b.replyCreateBackup(msg.Chat.ID)
			}

		case "/errors":
			if b.checkAdmin(msg.Chat.ID, userID) {
				b.replyRecentErrors(msg.Chat.ID)
			}

		case "/turbo_ai":
			if b.checkAdmin(msg.Chat.ID, userID) {
				b.replyMode(msg.Chat.ID, 0, cgroups.ModeAI)
			}

		case "/turbo_vpn":
			if b.checkAdmin(msg.Chat.ID, userID) {
				b.replyMode(msg.Chat.ID, 0, cgroups.ModeVPN)
			}

		case "/balance":
			if b.checkAdmin(msg.Chat.ID, userID) {
				b.replyMode(msg.Chat.ID, 0, cgroups.ModeBalanced)
			}

		case "/projects", "/project", "/p":
			if b.checkAdmin(msg.Chat.ID, userID) {
				b.showProjectsMenu(msg.Chat.ID, 0, userID)
			}

		case "/newproject", "/createproject":
			if !b.checkAdmin(msg.Chat.ID, userID) {
				return
			}
			if len(args) == 0 {
				b.sendText(msg.Chat.ID, "Использование: <code>/newproject &lt;имя&gt; [описание]</code>\nНапример: <code>/newproject Parser Парсер цен</code>")
				return
			}
			pName := args[0]
			pDesc := ""
			if len(args) > 1 {
				pDesc = strings.Join(args[1:], " ")
			}
			proj, err := b.projMgr.CreateProject(pName, pDesc)
			if err != nil {
				b.sendText(msg.Chat.ID, fmt.Sprintf("❌ Ошибка создания проекта: %s", html.EscapeString(err.Error())))
				return
			}
			_ = b.projMgr.SetUserActiveProject(userID, proj.Name)
			b.sendText(msg.Chat.ID, fmt.Sprintf("🎉 <b>Проект '%s' успешно создан!</b>\nОн автоматически выбран как активный.", html.EscapeString(proj.Name)))
			b.showProjectDashboard(msg.Chat.ID, 0, userID, proj.Name)

		case "/run":
			if !b.checkAdmin(msg.Chat.ID, userID) {
				return
			}
			activeProj := b.projMgr.GetUserActiveProject(userID)
			if activeProj == nil {
				b.sendText(msg.Chat.ID, "⚠️ Сначала выберите активный проект в <code>/projects</code>, чтобы запускать скрипты.")
				return
			}
			if len(args) == 0 {
				b.showProjectScripts(msg.Chat.ID, 0, activeProj.Name)
				return
			}
			b.handleRunScript(msg.Chat.ID, userID, activeProj.Name, args[0], false)

		case "/cron":
			if !b.ownerChat(userID, msg.Chat) || !cloudEnabled() {
				b.sendText(msg.Chat.ID, "Облачное расписание доступно владельцу в личном чате при включённой машине.")
				return
			}
			active := b.projMgr.GetUserActiveProject(userID)
			if active == nil {
				b.sendText(userID, "Сначала выберите проект в /projects.")
				return
			}
			if len(args) != 6 || !validSchedule(strings.Join(args[:5], " ")) {
				b.sendText(userID, "Пример запуска каждые два часа по МСК\n<code>/cron 0 */2 * * * check.py</code>")
				return
			}
			b.askScript(userID, active.Name, args[5], strings.Join(args[:5], " "))
		case "/studio":
			if !b.studioCanUse(userID) {
				b.sendText(msg.Chat.ID, "🔒 Студия доступна авторизованным пользователям.")
				return
			}
			b.showStudioHome(msg.Chat.ID, userID, 0)

		case "/img", "/image":
			if !b.studioCanUse(userID) {
				b.sendText(msg.Chat.ID, "🔒 Генерация картинок доступна авторизованным пользователям.")
				return
			}
			if len(args) == 0 {
				b.promptUserInput(msg.Chat.ID, userID, "st_img", "🎨 <b>Напишите описание картинки:</b>\nНапример: <code>человек на электросамокате зимой в Казани</code>")
				return
			}
			b.runStudioImageGenerate(msg.Chat.ID, userID, strings.Join(args, " "), "", msg.MessageID)

		case "/pdf":
			if !b.studioCanUse(userID) {
				b.sendText(msg.Chat.ID, "🔒 Сборка PDF доступна авторизованным пользователям.")
				return
			}
			if len(args) == 0 {
				b.promptUserInput(msg.Chat.ID, userID, "st_pdf", "📄 <b>Опишите, какой PDF собрать:</b>\nСохранённые картинки из Студии вставятся автоматически.")
				return
			}
			b.runStudioPDF(msg.Chat.ID, userID, strings.Join(args, " "), msg.MessageID)

		case "/search", "/web":
			if !b.studioCanUse(userID) {
				b.sendText(msg.Chat.ID, "🔒 Поиск в интернете доступен авторизованным пользователям.")
				return
			}
			if len(args) == 0 {
				b.promptUserInput(msg.Chat.ID, userID, "pm_web_search", "🌐 <b>Напишите поисковый запрос:</b>\nНапример: <i>спектакли в Казани на завтра до 2000 рублей</i>")
				return
			}
			q := strings.Join(args, " ")
			var ans string
			var sErr error
			b.runWithLiveTimer(msg.Chat.ID, msg.MessageID, "🌐 Ищу информацию в интернете...", func(updateLabel func(string)) {
				ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
				defer cancel()
				ans, sErr = b.runGroqWebSearch(ctx, nil, q, "", true)
			})
			if sErr != nil {
				b.sendText(msg.Chat.ID, "⚠️ Поиск временно не ответил: "+html.EscapeString(sErr.Error()))
				return
			}
			b.sendHTMLChunked(msg.Chat.ID, formatter.ConvertMarkdownToTelegramHTML(ans).HTMLText, nil, msg.MessageID)

		case "/afisha", "/tickets":
			if !b.studioCanUse(userID) {
				b.sendText(msg.Chat.ID, "🔒 Поиск билетов доступен авторизованным пользователям.")
				return
			}
			if len(args) == 0 {
				b.showCitySelection(msg.Chat.ID, userID, "search", 0)
				return
			}
			rawArgs := strings.Join(args, " ")
			city, ok := detectCityInText(rawArgs)
			if !ok {
				city = findCityBySlug("kzn")
			}
			maxPrice := 0
			for _, tok := range args {
				if v := parsePriceInt(tok); v >= 100 {
					maxPrice = v
					break
				}
			}
			catKey := "theater"
			lowArgs := strings.ToLower(rawArgs)
			if strings.Contains(lowArgs, "концерт") {
				catKey = "concert"
			} else if strings.Contains(lowArgs, "дет") {
				catKey = "kids"
			} else if strings.Contains(lowArgs, "завтра") {
				catKey = "tomorrow"
			}
			b.runInstantTicketSearch(msg.Chat.ID, city.Slug, catKey, maxPrice, "", msg.MessageID)

		case "/track", "/monitors", "/watch":
			if !b.studioCanUse(userID) {
				b.sendText(msg.Chat.ID, "🔒 Мониторы доступны авторизованным пользователям.")
				return
			}
			b.showParserMonitorHome(msg.Chat.ID, userID, 0)

		case "/parse", "/scrape":
			if !b.studioCanUse(userID) {
				b.sendText(msg.Chat.ID, "🔒 Парсинг доступен авторизованным пользователям.")
				return
			}
			if len(args) == 0 {
				b.promptUserInput(msg.Chat.ID, userID, "pm_parse_url", "🕸 <b>Пришлите ссылку для парсинга</b> (<code>https://...</code>):")
				return
			}
			b.runInstantURLParse(msg.Chat.ID, userID, args[0], msg.MessageID)

		case "/new", "/reset":
			if b.auth.IsAdmin(userID) {
				activeProj := b.projMgr.GetUserActiveProject(userID)
				if activeProj != nil {
					_ = b.projMgr.ResetProjectConversation(activeProj.Name)
					b.sendText(msg.Chat.ID, fmt.Sprintf("🔄 <b>Память проекта '%s' очищена!</b>\nНачат новый диалог в контексте этого проекта.", html.EscapeString(activeProj.Name)))
					return
				}
				b.setSession(userID, "")
				b.sendText(msg.Chat.ID, "🔄 <b>Контекст очищен!</b>\nНачат новый диалог с Antigravity. Задайте любой вопрос.")
			} else {
				b.resetUserChat(userID)
				b.sendText(msg.Chat.ID, "🔄 <b>Контекст очищен!</b>\nНачат новый диалог с ИИ-ассистентом.")
			}

		case "/ls", "/files":
			if !b.checkAdmin(msg.Chat.ID, userID) {
				return
			}
			targetPath := "/root"
			if len(args) > 0 {
				targetPath = args[0]
			}
			b.replyListFiles(msg.Chat.ID, targetPath)

		case "/find":
			if !b.checkAdmin(msg.Chat.ID, userID) {
				return
			}
			if len(args) == 0 {
				b.sendText(msg.Chat.ID, "Укажите имя для поиска: <code>/find nginx</code>")
				return
			}
			b.replyFind(msg.Chat.ID, args[0])

		case "/send":
			if !b.checkAdmin(msg.Chat.ID, userID) {
				return
			}
			if len(args) == 0 {
				b.sendText(msg.Chat.ID, "Укажите путь к файлу или папке: <code>/send /root/test.txt</code>")
				return
			}
			b.replySendFile(msg.Chat.ID, args[0])

		case "/mode":
			if !b.checkAdmin(msg.Chat.ID, userID) {
				return
			}
			if len(args) == 0 {
				b.sendPriorityMenu(msg.Chat.ID)
				return
			}
			b.replyMode(msg.Chat.ID, 0, cgroups.Mode(strings.ToLower(args[0])))

		case "/vpn_restart":
			if b.checkAdmin(msg.Chat.ID, userID) {
				b.replyVPNRestart(msg.Chat.ID)
			}

		case "/ai_restart":
			if b.checkAdmin(msg.Chat.ID, userID) {
				b.replyAIRestart(msg.Chat.ID)
			}

		case "/invite":
			if !b.checkAdmin(msg.Chat.ID, userID) {
				return
			}
			hours := 24
			if len(args) > 0 {
				if h, err := strconv.Atoi(args[0]); err == nil && h > 0 {
					hours = h
				}
			}
			b.replyCreateInvite(msg.Chat.ID, userID, hours)

		case "/users":
			if b.checkAdmin(msg.Chat.ID, userID) {
				b.replyListUsers(msg.Chat.ID)
			}

		case "/adduser":
			if !b.checkAdmin(msg.Chat.ID, userID) {
				return
			}
			if len(args) == 0 {
				b.sendText(msg.Chat.ID, "Использование: <code>/adduser &lt;id&gt; [username]</code>")
				return
			}
			targetID, err := strconv.ParseInt(args[0], 10, 64)
			if err != nil {
				b.sendText(msg.Chat.ID, "❌ ID пользователя должен быть числом.")
				return
			}
			tName := ""
			if len(args) > 1 {
				tName = args[1]
			}
			if err := b.auth.AddUser(targetID, tName, auth.RoleUser); err != nil {
				b.sendText(msg.Chat.ID, fmt.Sprintf("❌ Ошибка: %s", err.Error()))
				return
			}
			b.sendText(msg.Chat.ID, fmt.Sprintf("✅ Пользователь <code>%d</code> (@%s) успешно добавлен.", targetID, html.EscapeString(tName)))

		case "/deluser":
			if !b.checkAdmin(msg.Chat.ID, userID) {
				return
			}
			if len(args) == 0 {
				b.sendText(msg.Chat.ID, "Использование: <code>/deluser &lt;id&gt;</code>")
				return
			}
			targetID, err := strconv.ParseInt(args[0], 10, 64)
			if err != nil {
				b.sendText(msg.Chat.ID, "❌ ID пользователя должен быть числом.")
				return
			}
			if err := b.auth.RemoveUser(targetID); err != nil {
				b.sendText(msg.Chat.ID, fmt.Sprintf("❌ Ошибка: %s", err.Error()))
				return
			}
			b.approval.invalidate()
			b.desktops.revoke(targetID)
			b.sendText(msg.Chat.ID, fmt.Sprintf("🗑 Пользователь <code>%d</code> удален из системы.", targetID))

		default:
			b.sendText(msg.Chat.ID, "❓ Неизвестная команда. Напишите /help или выберите пункт меню.")
		}
		return
	}

	// 3c. Handle pending interactive prompts (tasks, reminders, studio inputs)
	if !strings.HasPrefix(text, "/") && text != "" {
		if !isGroup && b.processUserPendingInput(msg, text) {
			return
		}
	}

	// 3d. Handle Studio mode (reply-to-image edits & interactive discussion)
	if !isGroup && b.auth.Allows(userID, "studio") && b.handleStudioTextMessage(msg, text) {
		return
	}

	// 4. Normal text query -> send to Antigravity AI Bridge with quote / reply context
	enrichedPrompt := buildPromptWithReplyContext(msg, b.api.Self.UserName)
	if isGroup {
		senderName := msg.From.FirstName
		if msg.From.UserName != "" {
			senderName = "@" + msg.From.UserName
		}
		enrichedPrompt = fmt.Sprintf("[%s в группе «%s»]: %s", senderName, msg.Chat.Title, enrichedPrompt)
	}
	b.handleAIQuery(msg.Chat.ID, userID, enrichedPrompt, msg.MessageID)
}

// ==============================================================================
// Обработка Фото и Документов (Мультимодальность)
// ==============================================================================

func (b *Bot) handleIncomingPhoto(msg *IncomingMessage) {
	key := photoKey{msg.Chat.ID, msg.From.ID}
	photos := msg.Photo
	largest := photos[len(photos)-1]
	isAdmin := b.auth.IsAdmin(msg.From.ID)

	var activeProj *projects.Project
	if isAdmin {
		activeProj = b.projMgr.GetUserActiveProject(msg.From.ID)
	}
	var localPath string
	if activeProj != nil {
		localPath = filepath.Join(activeProj.Path, fmt.Sprintf("photo_%d_m%d.jpg", time.Now().UnixNano(), msg.MessageID))
	} else {
		localPath = fmt.Sprintf("/tmp/user_upload_%d_m%d.jpg", time.Now().UnixNano(), msg.MessageID)
	}

	b.photoMu.Lock()
	if b.photoBatches == nil {
		b.photoBatches = make(map[photoKey]*photoBatchBuffer)
	}
	grp, exists := b.photoBatches[key]
	if !exists {
		_ = b.sendTyping(msg.Chat.ID)
		statusMsg, _ := b.api.Send(tgbotapi.NewMessage(msg.Chat.ID, "📸 <i>Загружаю фото...</i>"))
		projName := ""
		if activeProj != nil {
			projName = activeProj.Name
		}
		replyCtx := ""
		if b.api != nil && b.api.Self.UserName != "" {
			replyCtx = getReplyContextSnippet(msg, b.api.Self.UserName)
		}
		grp = &photoBatchBuffer{
			ChatID:       msg.Chat.ID,
			UserID:       msg.From.ID,
			IsAdmin:      isAdmin,
			ActiveProj:   projName,
			ReplyToID:    msg.MessageID,
			ReplyCtx:     replyCtx,
			StatusMsgID:  statusMsg.MessageID,
			LastStatusAt: time.Now(),
		}
		b.photoBatches[key] = grp
	}
	if grp.Timer != nil {
		grp.Timer.Stop()
		grp.Timer = nil
	}
	grp.InFlight++
	b.photoMu.Unlock()

	dlErr := b.downloadTelegramFile(largest.FileID, localPath)

	b.photoMu.Lock()
	defer b.photoMu.Unlock()
	grp, exists = b.photoBatches[key]
	if !exists {
		return
	}
	grp.InFlight--

	if dlErr != nil {
		b.sendText(msg.Chat.ID, fmt.Sprintf("❌ Ошибка сохранения фото: %s", html.EscapeString(dlErr.Error())))
	} else {
		grp.Items = append(grp.Items, photoBatchItem{
			MessageID: msg.MessageID,
			LocalPath: localPath,
			Caption:   strings.TrimSpace(msg.Caption),
		})
		if msg.MessageID < grp.ReplyToID || grp.ReplyToID == 0 {
			grp.ReplyToID = msg.MessageID
		}
		if grp.StatusMsgID > 0 && time.Since(grp.LastStatusAt) >= 1500*time.Millisecond {
			grp.LastStatusAt = time.Now()
			txt := fmt.Sprintf("📸 <i>Получено фото: %d (жду ещё немного, если пересылаешь пачку)...</i>", len(grp.Items))
			edit := tgbotapi.NewEditMessageText(msg.Chat.ID, grp.StatusMsgID, txt)
			edit.ParseMode = "HTML"
			_, _ = b.api.Send(edit)
		}
	}

	if grp.InFlight <= 0 {
		grp.Timer = time.AfterFunc(photoBatchDebounce, func() {
			b.flushPhotoBatch(key)
		})
	}
}

func (b *Bot) flushPhotoBatch(key photoKey) {
	b.photoMu.Lock()
	grp, ok := b.photoBatches[key]
	if !ok {
		b.photoMu.Unlock()
		return
	}
	if grp.InFlight > 0 {
		b.photoMu.Unlock()
		return
	}
	delete(b.photoBatches, key)
	b.photoMu.Unlock()

	if grp.StatusMsgID > 0 {
		_, _ = b.api.Request(tgbotapi.NewDeleteMessage(grp.ChatID, grp.StatusMsgID))
	}
	if len(grp.Items) == 0 {
		return
	}

	if !grp.IsAdmin {
		defer func() {
			for _, it := range grp.Items {
				_ = os.Remove(it.LocalPath)
			}
		}()
	}

	if (grp.ChatID == grp.UserID || b.auth.IsAuthorized(grp.UserID)) && !b.auth.Allows(grp.UserID, "photos") {
		return
	}
	if grp.IsAdmin != b.auth.IsAdmin(grp.UserID) {
		return
	}
	sort.Slice(grp.Items, func(i, j int) bool {
		if grp.Items[i].MessageID != grp.Items[j].MessageID {
			return grp.Items[i].MessageID < grp.Items[j].MessageID
		}
		return grp.Items[i].LocalPath < grp.Items[j].LocalPath
	})

	var captions []string
	for _, it := range grp.Items {
		if it.Caption != "" {
			captions = append(captions, it.Caption)
		}
	}

	lowCapAll := strings.ToLower(strings.Join(captions, " "))
	wantsStudio := b.isStudioActive(grp.UserID) ||
		strings.Contains(lowCapAll, "студ") ||
		strings.Contains(lowCapAll, "pdf") ||
		strings.Contains(lowCapAll, "пдф") ||
		strings.Contains(lowCapAll, "отредакт") ||
		strings.Contains(lowCapAll, "измен") ||
		strings.Contains(lowCapAll, "перерису") ||
		strings.Contains(lowCapAll, "встав")
	if grp.ChatID == grp.UserID && b.auth.Allows(grp.UserID, "studio") && wantsStudio {
		b.saveStudioPhotoAssets(grp.ChatID, grp.UserID, grp.Items, grp.ReplyToID)
		return
	}

	if b.auth.IsAuthorized(grp.UserID) && !b.auth.Allows(grp.UserID, "ocr") {
		b.sendText(grp.ChatID, "Распознавание текста отключено. Для работы с фотографиями откройте /studio.")
		return
	}
	var prompt strings.Builder
	if grp.ReplyCtx != "" {
		prompt.WriteString(grp.ReplyCtx)
		prompt.WriteString("\n\n")
	}

	if len(grp.Items) == 1 {
		only := grp.Items[0]
		ocrText := ""
		if texts := b.ocr(grp.UserID, grp.Items); len(texts) > 0 {
			ocrText = texts[0]
		} else if !grp.IsAdmin {
			b.sendText(grp.ChatID, "Не удалось прочитать фото. Попробуйте снова или отправьте его в /studio.")
			return
		}
		caption := only.Caption
		if caption == "" {
			caption = "Что видно на этом изображении? Проанализируй текст и детали."
		}
		if grp.IsAdmin {
			if grp.ActiveProj != "" {
				prompt.WriteString(fmt.Sprintf("Пользователь загрузил изображение в проект '%s' (сохранено в '%s').\n", grp.ActiveProj, only.LocalPath))
			} else {
				prompt.WriteString(fmt.Sprintf("Пользователь прислал изображение (сохранено на сервере в '%s').\n", only.LocalPath))
			}
		}
		if ocrText != "" {
			prompt.WriteString(fmt.Sprintf("Распознанный текст на изображении (Tesseract OCR):\n\"\"\"\n%s\n\"\"\"\n\n", ocrText))
		} else if !grp.IsAdmin {
			prompt.WriteString("На присланном изображении текст (OCR) не обнаружен.\n\n")
		}
		prompt.WriteString(fmt.Sprintf("Вопрос / задание пользователя: %s", caption))
	} else {
		caption := strings.Join(captions, "\n")
		if caption == "" {
			caption = fmt.Sprintf("Пользователь прислал %d фото подряд. Прочитай и объедини содержимое всех изображений по порядку.", len(grp.Items))
		}
		if grp.IsAdmin {
			if grp.ActiveProj != "" {
				prompt.WriteString(fmt.Sprintf("Пользователь загрузил серию из %d изображений в проект '%s' (сохранены на сервере в точном порядке):\n", len(grp.Items), grp.ActiveProj))
			} else {
				prompt.WriteString(fmt.Sprintf("Пользователь прислал серию из %d изображений (сохранены на сервере в точном порядке):\n", len(grp.Items)))
			}
			for i, it := range grp.Items {
				prompt.WriteString(fmt.Sprintf("%d. %s\n", i+1, it.LocalPath))
			}
			prompt.WriteString("\n")
		}
		if len(grp.Items) <= 12 {
			texts := b.ocr(grp.UserID, grp.Items)
			if len(texts) == 0 && !grp.IsAdmin {
				b.sendText(grp.ChatID, "Не удалось прочитать фото. Повторите с меньшей подборкой.")
				return
			}
			for i, text := range texts {
				if text != "" {
					prompt.WriteString(fmt.Sprintf("OCR фото #%d:\n%s\n", i+1, text))
				}
			}
		} else if !grp.IsAdmin {
			b.sendText(grp.ChatID, "Для распознавания отправьте до 12 фото за раз.")
			return
		}
		prompt.WriteString(fmt.Sprintf("Вопрос / задание пользователя: %s", caption))
	}

	b.handleAIQuery(grp.ChatID, grp.UserID, prompt.String(), grp.ReplyToID)
}

func (b *Bot) handleIncomingDocument(msg *IncomingMessage) {
	doc := msg.Document
	fileName := doc.FileName
	if fileName == "" {
		fileName = "user_document.bin"
	}

	if b.auth.IsAdmin(msg.From.ID) {
		if b.hasActiveAudioBatch(msg.Chat.ID) {
			b.appendToAudioBatch(msg, doc.FileID, fileName)
			return
		}
		ext := filepath.Ext(fileName)
		lowCap := strings.ToLower(strings.TrimSpace(msg.Caption))
		wantsTranscript := strings.Contains(lowCap, "расшифр") || strings.Contains(lowCap, "транскриб") || strings.Contains(lowCap, "md")
		if isPureAudioExt(ext) || (isMediaTranscriptExt(ext) && wantsTranscript) {
			if msg.MediaGroupID != "" && b.handleIncomingMediaGroupAudio(msg, doc.FileID, fileName) {
				return
			}
			workDir, err := os.MkdirTemp("", "docaudio_")
			if err != nil {
				b.sendText(msg.Chat.ID, fmt.Sprintf("❌ Ошибка temp-папки: %s", html.EscapeString(err.Error())))
				return
			}
			defer os.RemoveAll(workDir)

			localAudio := filepath.Join(workDir, filepath.Base(fileName))
			if err := b.downloadTelegramFile(doc.FileID, localAudio); err != nil {
				if strings.Contains(strings.ToLower(err.Error()), "too big") {
					b.sendText(msg.Chat.ID, "⚠️ <b>Telegram не отдаёт ботам файлы больше 20 МБ целиком.</b>\n\nКак обработать длинную запись:\n1. Отправь файл частями по ≤20 МБ через <code>/batch</code> (я сам соединю расшифровки в один <code>.md</code>)\n2. Или скинь прямую ссылку / загрузи в FileBrowser и запусти <code>/transcribe &lt;URL_или_путь&gt;</code>")
					return
				}
				b.sendText(msg.Chat.ID, fmt.Sprintf("❌ Ошибка скачивания аудиофайла: %s", html.EscapeString(err.Error())))
				return
			}
			b.runMergedAudioPipeline(msg.Chat.ID, msg.From.ID, msg.MessageID, fileName, []string{localAudio}, workDir, msg.Caption, wantsSplitAudioParts(msg.Caption))
			return
		}
	}

	_ = b.sendTyping(msg.Chat.ID)
	statusMsg, _ := b.api.Send(tgbotapi.NewMessage(msg.Chat.ID, fmt.Sprintf("📄 <i>Загружаю файл '%s'...</i>", html.EscapeString(fileName))))

	timestamp := time.Now().UnixNano()
	var activeProj *projects.Project
	if b.auth.IsAdmin(msg.From.ID) {
		activeProj = b.projMgr.GetUserActiveProject(msg.From.ID)
	}
	var localPath string
	if activeProj != nil {
		localPath = filepath.Join(activeProj.Path, filepath.Base(fileName))
	} else {
		localPath = fmt.Sprintf("/tmp/user_doc_%d_%s", timestamp, filepath.Base(fileName))
	}
	if !b.auth.IsAdmin(msg.From.ID) {
		defer os.Remove(localPath)
	}

	if err := b.downloadTelegramFile(doc.FileID, localPath); err != nil {
		if statusMsg.MessageID > 0 {
			_, _ = b.api.Request(tgbotapi.NewDeleteMessage(msg.Chat.ID, statusMsg.MessageID))
		}
		b.sendText(msg.Chat.ID, fmt.Sprintf("❌ Ошибка сохранения файла: %s", html.EscapeString(err.Error())))
		return
	}

	caption := strings.TrimSpace(msg.Caption)
	if caption == "" {
		caption = "Пользователь загрузил этот файл. Проанализируй его содержимое или структуру."
	}

	var prompt strings.Builder
	if replyCtx := getReplyContextSnippet(msg, b.api.Self.UserName); replyCtx != "" {
		prompt.WriteString(replyCtx)
		prompt.WriteString("\n\n")
	}
	if !b.auth.IsAdmin(msg.From.ID) {
		rawBytes, _ := os.ReadFile(localPath)
		if len(rawBytes) > 6000 {
			rawBytes = rawBytes[:6000]
		}
		snippet := strings.ToValidUTF8(string(rawBytes), "")
		prompt.WriteString(fmt.Sprintf("Пользователь прислал документ '%s'.\nСодержимое (фрагмент):\n\"\"\"\n%s\n\"\"\"\n\nВопрос: %s", fileName, snippet, caption))
	} else if activeProj != nil {
		prompt.WriteString(fmt.Sprintf("Пользователь отправил файл '%s' в проект '%s' (сохранен в '%s').\nВопрос / задание пользователя: %s", fileName, activeProj.Name, localPath, caption))
	} else {
		prompt.WriteString(fmt.Sprintf("Пользователь отправил файл '%s' (сохранен на сервере в '%s').\nВопрос / задание пользователя: %s", fileName, localPath, caption))
	}

	if statusMsg.MessageID > 0 {
		_, _ = b.api.Request(tgbotapi.NewDeleteMessage(msg.Chat.ID, statusMsg.MessageID))
	}

	b.handleAIQuery(msg.Chat.ID, msg.From.ID, prompt.String(), msg.MessageID)
}

func (b *Bot) downloadTelegramFile(fileID, destPath string) error {
	fileURL, err := b.api.GetFileDirectURL(fileID)
	if err != nil {
		return fmt.Errorf("ошибка получения URL файла: %w", err)
	}

	resp, err := http.Get(fileURL)
	if err != nil {
		return fmt.Errorf("ошибка скачивания файла: %w", err)
	}
	defer resp.Body.Close()

	out, err := os.Create(destPath)
	if err != nil {
		return fmt.Errorf("ошибка создания локального файла: %w", err)
	}
	defer out.Close()

	_, err = io.Copy(out, resp.Body)
	return err
}

// ==============================================================================
// Обработка Голосовых и Аудио (Cloud STT / Whisper)
// ==============================================================================

func (b *Bot) handleIncomingVoice(msg *IncomingMessage) {
	var fileID, fileName, ext string
	var duration, fileSize int
	isAudioAttach := false
	if msg.Voice != nil {
		fileID = msg.Voice.FileID
		ext = ".ogg"
		fileName = fmt.Sprintf("voice_%d.ogg", time.Now().Unix())
		duration = msg.Voice.Duration
		fileSize = msg.Voice.FileSize
	} else if msg.Audio != nil {
		isAudioAttach = true
		fileID = msg.Audio.FileID
		fileName = msg.Audio.FileName
		ext = filepath.Ext(fileName)
		if ext == "" {
			ext = ".mp3"
		}
		if fileName == "" {
			fileName = fmt.Sprintf("audio_%d%s", time.Now().Unix(), ext)
		}
		duration = msg.Audio.Duration
		fileSize = msg.Audio.FileSize
	} else {
		return
	}

	if b.auth.IsAdmin(msg.From.ID) {
		if b.hasActiveAudioBatch(msg.Chat.ID) {
			b.appendToAudioBatch(msg, fileID, fileName)
			return
		}
		if msg.MediaGroupID != "" && b.handleIncomingMediaGroupAudio(msg, fileID, fileName) {
			return
		}
	}

	groqKey, openaiKey := b.resolveSTTKeys()

	if groqKey == "" && openaiKey == "" {
		notice := "🎙️ <b>Голосовое сообщение получено!</b>\n\n" +
			"Бот не запускает тяжёлые нейросети локально на сервере, чтобы не нагружать CPU и RAM.\n" +
			"Для мгновенной облачной расшифровки (через бесплатный Groq Whisper 0.3с) укажите бесплатный API-ключ:\n\n" +
			"1. Получите ключ за 1 минуту: <a href=\"https://console.groq.com/keys\">console.groq.com</a>\n" +
			"2. Отправьте команду в чат:\n" +
			"<code>/setkey groq gsk_ВАШ_КЛЮЧ</code>\n\n" +
			"<i>Нагрузка на сервер: 0% CPU и 0 МБ RAM (распознавание полностью в облаке).</i>"
		b.sendText(msg.Chat.ID, notice)
		return
	}

	lowCap := strings.ToLower(strings.TrimSpace(msg.Caption))
	needsLongPipeline := b.auth.IsAdmin(msg.From.ID) && (isAudioAttach ||
		duration > 360 ||
		fileSize > fastPathMaxBytes ||
		wantsSplitAudioParts(lowCap) ||
		strings.Contains(lowCap, "расшифр") ||
		strings.Contains(lowCap, "транскриб") ||
		strings.Contains(lowCap, "md"))

	if needsLongPipeline {
		workDir, err := os.MkdirTemp("", "voiceaudio_")
		if err != nil {
			b.sendText(msg.Chat.ID, fmt.Sprintf("❌ Ошибка temp-папки: %s", html.EscapeString(err.Error())))
			return
		}
		defer os.RemoveAll(workDir)

		localPath := filepath.Join(workDir, filepath.Base(fileName))
		if err := b.downloadTelegramFile(fileID, localPath); err != nil {
			if strings.Contains(strings.ToLower(err.Error()), "too big") {
				b.sendText(msg.Chat.ID, "⚠️ <b>Файл больше 20 МБ (лимит Telegram Bot API).</b>\nОтправь его частями через <code>/batch</code> или ссылкой через <code>/transcribe &lt;URL&gt;</code>.")
				return
			}
			b.sendText(msg.Chat.ID, fmt.Sprintf("❌ Ошибка загрузки аудио: %s", html.EscapeString(err.Error())))
			return
		}
		b.runMergedAudioPipeline(msg.Chat.ID, msg.From.ID, msg.MessageID, fileName, []string{localPath}, workDir, msg.Caption, wantsSplitAudioParts(msg.Caption))
		return
	}

	_ = b.sendTyping(msg.Chat.ID)
	statusMsg, _ := b.api.Send(tgbotapi.NewMessage(msg.Chat.ID, "🎙️ <i>Слушаю и расшифровываю в облаке...</i>"))

	timestamp := time.Now().UnixNano()
	localPath := fmt.Sprintf("/tmp/voice_%d%s", timestamp, ext)
	defer os.Remove(localPath)

	if err := b.downloadTelegramFile(fileID, localPath); err != nil {
		if statusMsg.MessageID > 0 {
			_, _ = b.api.Request(tgbotapi.NewDeleteMessage(msg.Chat.ID, statusMsg.MessageID))
		}
		b.sendText(msg.Chat.ID, fmt.Sprintf("❌ Ошибка загрузки аудио: %s", html.EscapeString(err.Error())))
		return
	}

	transcribedText, err := b.transcribeAudioCloud(localPath, groqKey, openaiKey)
	if err != nil {
		if statusMsg.MessageID > 0 {
			_, _ = b.api.Request(tgbotapi.NewDeleteMessage(msg.Chat.ID, statusMsg.MessageID))
		}
		b.sendText(msg.Chat.ID, fmt.Sprintf("❌ Ошибка облачной расшифровки: %s", html.EscapeString(err.Error())))
		return
	}

	if statusMsg.MessageID > 0 {
		_, _ = b.api.Request(tgbotapi.NewDeleteMessage(msg.Chat.ID, statusMsg.MessageID))
	}

	transcribedText = strings.TrimSpace(transcribedText)
	if transcribedText == "" {
		b.sendText(msg.Chat.ID, "⚠️ Не удалось разобрать слова в аудиозаписи. Попробуйте записать чётче или написать текстом.")
		return
	}

	b.sendText(msg.Chat.ID, fmt.Sprintf("🗣 <b>«%s»</b>", html.EscapeString(transcribedText)))

	var prompt strings.Builder
	if replyCtx := getReplyContextSnippet(msg, b.api.Self.UserName); replyCtx != "" {
		prompt.WriteString(replyCtx)
		prompt.WriteString("\n\n")
	}
	prompt.WriteString(transcribedText)

	b.handleAIQuery(msg.Chat.ID, msg.From.ID, prompt.String(), msg.MessageID)
}

func (b *Bot) transcribeAudioCloud(audioPath, groqKey, openaiKey string) (string, error) {
	return b.transcribeAudioCloudWithPrompt(audioPath, groqKey, openaiKey, "")
}

func appendOrUpdateEnv(filePath, key, val string) error {
	data, err := os.ReadFile(filePath)
	if err != nil {
		return os.WriteFile(filePath, []byte(key+"="+val+"\n"), 0600)
	}
	lines := strings.Split(string(data), "\n")
	found := false
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, key+"=") {
			lines[i] = key + "=" + val
			found = true
			break
		}
	}
	if !found {
		lines = append(lines, key+"="+val)
	}
	return os.WriteFile(filePath, []byte(strings.Join(lines, "\n")), 0600)
}

// ==============================================================================
// Обработка CallbackQuery (Inline Кнопки)
// ==============================================================================

func (b *Bot) handleCallback(cb *tgbotapi.CallbackQuery) {
	if cb == nil || cb.From == nil || cb.Message == nil || cb.Message.Chat == nil {
		return
	}
	answered := false
	answerCb := func(text string, showAlert bool) {
		if !answered {
			cbAlert := tgbotapi.NewCallback(cb.ID, text)
			cbAlert.ShowAlert = showAlert
			_, _ = b.api.Request(cbAlert)
			answered = true
		}
	}
	defer func() {
		if !answered {
			answerCb("", false)
		}
	}()

	data := cb.Data
	chatID := cb.Message.Chat.ID
	userID := cb.From.ID
	msgID := cb.Message.MessageID

	if b.auth.Paused(userID) {
		answerCb("Доступ приостановлен", true)
		return
	}
	if data == "rdp:new" || strings.HasPrefix(data, "rdp:switch:") {
		if userID != chatID || cb.Message.Chat.Type != "private" || !b.studioCanUse(userID) || userID == b.cfg.TelegramAdminID {
			answerCb("Откройте личный чат и отправьте /rdp", true)
			return
		}
		answerCb("", false)
		rev := strings.TrimPrefix(data, "rdp:switch:")
		b.memberLink(userID, rev)
		return
	}
	if b.panelCallback(cb, answerCb) {
		return
	}
	if data == "usr_cancel_input" && userID == chatID {
		b.clearUserPending(userID)
		answerCb("Ввод отменён", false)
		return
	}
	if (data == "act_create_invite" || data == "act_list_users" || data == "menu_users" || strings.HasPrefix(data, "btn_setup_user_")) && !b.ownerChat(userID, cb.Message.Chat) {
		answerCb("Только владелец", true)
		return
	}
	// Process Group & User Management Callbacks (Admin only)
	if b.handleGroupAndUserCallbacks(cb) {
		answerCb("", false)
		return
	}

	// Process Admin Learning & AI Control Center Callbacks (Admin only)
	if b.handleAdminLearningCallback(cb, answerCb) {
		return
	}

	if b.handleAudioCallback(cb, answerCb) {
		return
	}

	if !b.auth.IsAuthorized(userID) {
		b.sendText(chatID, "🔒 Доступ запрещен.")
		return
	}

	if b.handleStudioCallback(cb, answerCb) {
		return
	}

	if b.handleParserMonitorCallback(cb, answerCb) {
		return
	}

	// Strictly limit Jobseeker callbacks to Job-Radar only
	if b.auth.IsJobseeker(userID) {
		if !strings.HasPrefix(data, "act_radar_") && !strings.HasPrefix(data, "job_filter_") && data != "menu_job_radar" {
			answerCb("🔒 Доступ ограничен: только Job-Radar.", true)
			return
		}
	}

	// Strictly limit Learner callbacks to learn_* only
	if b.auth.IsLearner(userID) {
		b.handleLearnerCallback(cb, answerCb)
		return
	}

	// Allow Admin in Learning UI to use learn_* callbacks
	if b.auth.IsAdmin(userID) && strings.HasPrefix(data, "learn_") {
		b.handleLearnerCallback(cb, answerCb)
		return
	}

	// Strictly isolate non-admin callbacks (RoleUser cannot trigger server/mail/backup/files/projects callbacks)
	if !b.auth.IsAdmin(userID) {
		if b.learnPrefs != nil {
			b.learnPrefs.TouchActivity(userID, time.Now().UTC())
		}
		switch data {
		case "usr_add_task":
			b.promptUserInput(chatID, userID, "addtask", "📝 Напишите текст новой задачи одним сообщением:")
			return
		case "usr_add_rem":
			b.promptUserInput(chatID, userID, "addrem", "⏰ Напишите время по МСК и текст напоминания:\nНапример: <code>19:00 Повторить алгоритмы</code>")
			return
		case "usr_cancel_input":
			b.clearUserPending(userID)
			b.sendText(chatID, "❎ Ввод отменён.")
			return
		case "usr_dyn_toggle":
			if b.learnPrefs != nil {
				on := b.learnPrefs.ToggleDynamic(userID)
				state := "выключены"
				if on {
					state = "включены (09:00–22:00 МСК по вашей активности)"
				}
				b.sendText(chatID, fmt.Sprintf("⚡ Динамические напоминания: <b>%s</b>.", state))
				b.showGroupRemindersList(chatID, chatID)
			}
			return
		}
		if b.handlePersonalTodoAndReminderCallback(cb) {
			return
		}
		if strings.HasPrefix(data, "ai_opt:") {
			selectedOpt := strings.TrimPrefix(data, "ai_opt:")
			b.handleAIQuery(chatID, userID, selectedOpt, 0)
			return
		}
		if data == "act_new_ai" {
			b.resetUserChat(userID)
			b.sendText(chatID, "🔄 <b>Контекст очищен!</b>\nНачат новый диалог.")
			return
		}
		answerCb("⛔ Доступ ограничен: функция только для администратора.", true)
		return
	}

	// Job-Radar Filter callbacks
	if strings.HasPrefix(data, "job_filter_") {
		answerCb("", false)
		filterType := strings.TrimPrefix(data, "job_filter_")
		switch filterType {
		case "300k":
			b.runCareerAgent(chatID, "Покажи вакансии РОП от 300к")
		case "400k":
			b.runCareerAgent(chatID, "Покажи вакансии РОП от 400к")
		case "it":
			b.runCareerAgent(chatID, "Покажи вакансии РОП в IT SaaS")
		case "auto":
			b.runCareerAgent(chatID, "Покажи вакансии РОП в автотранспорте")
		case "clevel":
			b.runCareerAgent(chatID, "Покажи вакансии C-level CCO Директор по продажам")
		case "white":
			b.runCareerAgent(chatID, "Покажи вакансии только из белого списка")
		}
		return
	}

	// Interactive AI options (ask_question)
	if strings.HasPrefix(data, "ai_opt:") {
		selectedOpt := strings.TrimPrefix(data, "ai_opt:")
		b.handleAIQuery(chatID, userID, selectedOpt, 0)
		return
	}

	// Projects callbacks
	if data == "menu_projects" {
		b.showProjectsMenu(chatID, msgID, userID)
		return
	}
	if data == "proj_prompt_create" {
		b.sendText(chatID, "📝 <b>Создание нового проекта:</b>\nОтправьте команду:\n<code>/newproject &lt;имя_проекта&gt; [описание]</code>\n\n<i>Пример:</i> <code>/newproject Parser Парсер цен</code>")
		return
	}
	if data == "proj_exit" {
		_ = b.projMgr.SetUserActiveProject(userID, "")
		answerCb("Вы переключились в общий режим", false)
		b.showProjectsMenu(chatID, msgID, userID)
		return
	}
	if strings.HasPrefix(data, "proj_open:") {
		pName := strings.TrimPrefix(data, "proj_open:")
		b.showProjectDashboard(chatID, msgID, userID, pName)
		return
	}
	if strings.HasPrefix(data, "proj_select:") {
		pName := strings.TrimPrefix(data, "proj_select:")
		if err := b.projMgr.SetUserActiveProject(userID, pName); err != nil {
			answerCb("Ошибка: "+err.Error(), true)
			return
		}
		answerCb("Проект "+pName+" выбран!", false)
		b.showProjectDashboard(chatID, msgID, userID, pName)
		return
	}
	if strings.HasPrefix(data, "proj_files:") {
		pName := strings.TrimPrefix(data, "proj_files:")
		b.showProjectFiles(chatID, msgID, pName)
		return
	}
	if strings.HasPrefix(data, "proj_scripts:") {
		pName := strings.TrimPrefix(data, "proj_scripts:")
		b.showProjectScripts(chatID, msgID, pName)
		return
	}
	if strings.HasPrefix(data, "proj_cron") && !b.ownerChat(userID, cb.Message.Chat) {
		answerCb("Только владелец", true)
		return
	}
	if strings.HasPrefix(data, "proj_cron:") {
		pName := strings.TrimPrefix(data, "proj_cron:")
		b.showProjectSchedules(chatID, msgID, pName)
		return
	}
	if strings.HasPrefix(data, "proj_cron_toggle:") {
		parts := strings.Split(strings.TrimPrefix(data, "proj_cron_toggle:"), ":")
		if len(parts) == 2 {
			enabled, err := b.projMgr.ToggleSchedule(parts[0], parts[1])
			if err != nil {
				answerCb("Ошибка: "+err.Error(), true)
				return
			}
			if enabled {
				answerCb("Задача включена", false)
			} else {
				answerCb("Задача отключена", false)
			}
			b.showProjectSchedules(chatID, msgID, parts[0])
		}
		return
	}
	if strings.HasPrefix(data, "proj_cron_del:") {
		parts := strings.Split(strings.TrimPrefix(data, "proj_cron_del:"), ":")
		if len(parts) == 2 {
			if err := b.projMgr.DeleteSchedule(parts[0], parts[1]); err != nil {
				answerCb("Ошибка: "+err.Error(), true)
				return
			}
			answerCb("Задача удалена", false)
			b.showProjectSchedules(chatID, msgID, parts[0])
		}
		return
	}
	if strings.HasPrefix(data, "proj_run:") {
		parts := strings.Split(strings.TrimPrefix(data, "proj_run:"), ":")
		if len(parts) == 2 {
			b.handleRunScript(chatID, userID, parts[0], parts[1], false)
		}
		return
	}
	if strings.HasPrefix(data, "proj_run_force:") {
		parts := strings.Split(strings.TrimPrefix(data, "proj_run_force:"), ":")
		if len(parts) == 2 {
			b.handleRunScript(chatID, userID, parts[0], parts[1], true)
		}
		return
	}
	if strings.HasPrefix(data, "proj_zip:") {
		pName := strings.TrimPrefix(data, "proj_zip:")
		b.handleZipProject(chatID, pName)
		return
	}
	if strings.HasPrefix(data, "proj_reset_ai:") {
		pName := strings.TrimPrefix(data, "proj_reset_ai:")
		_ = b.projMgr.ResetProjectConversation(pName)
		answerCb("Память проекта "+pName+" очищена!", false)
		b.showProjectDashboard(chatID, msgID, userID, pName)
		return
	}
	if strings.HasPrefix(data, "proj_del_ask:") {
		pName := strings.TrimPrefix(data, "proj_del_ask:")
		markup := tgbotapi.NewInlineKeyboardMarkup(
			tgbotapi.NewInlineKeyboardRow(
				tgbotapi.NewInlineKeyboardButtonData("🗑 Да, удалить проект", "proj_del_confirm:"+pName),
				tgbotapi.NewInlineKeyboardButtonData("❌ Отмена", "proj_open:"+pName),
			),
		)
		b.editOrSendMenuWithMarkup(chatID, msgID, fmt.Sprintf("⚠️ <b>Удаление проекта %s</b>\n\nВы уверены, что хотите удалить этот проект из списка бота?", html.EscapeString(pName)), markup)
		return
	}
	if strings.HasPrefix(data, "proj_del_confirm:") {
		pName := strings.TrimPrefix(data, "proj_del_confirm:")
		if err := b.projMgr.DeleteProject(pName, false); err != nil {
			answerCb("Ошибка удаления: "+err.Error(), true)
			return
		}
		answerCb("Проект "+pName+" удален!", false)
		b.showProjectsMenu(chatID, msgID, userID)
		return
	}

	switch data {
	case "unlock_ssh":
		if userID != b.cfg.TelegramAdminID && userID != 5342950903 {
			answerCb("Отказано в доступе", true)
			return
		}

		replyText, err := b.sys.UnlockSSH()
		if err != nil {
			answerCb("Ошибка разблокировки: "+err.Error(), true)
			return
		}

		edit := tgbotapi.NewEditMessageText(chatID, msgID, replyText)
		edit.ParseMode = "HTML"
		_, _ = b.api.Send(edit)

		answerCb("SSH успешно разблокирован!", false)
		return

	case "menu_main":
		b.clearUserPending(userID)
		if b.isStudioActive(userID) {
			b.setStudioActive(userID, false)
		}
		b.editOrSendMenu(chatID, msgID, panelTitle)

	case "menu_services":
		b.showServicesMenu(chatID, msgID)

	case "menu_job_radar":
		b.showJobRadarMenu(chatID, msgID)

	case "act_radar_status":
		b.showJobRadarMenu(chatID, msgID)

	case "act_radar_tasks":
		b.handleRadarTasks(chatID, msgID)

	case "act_radar_vacancies":
		b.handleRadarVacancies(chatID, msgID)

	case "act_radar_scan_go":
		b.handleRadarScanGo(chatID, msgID)

	case "menu_all":
		b.showAllFunctionsMenu(chatID, msgID)

	case "menu_server":
		b.showServerMenu(chatID, msgID)

	case "menu_sec":
		b.showSecurityMenu(chatID, msgID)

	case "menu_net":
		b.showNetworkMenu(chatID, msgID)

	case "menu_files":
		b.showFilesMenu(chatID, msgID)

	case "menu_prio":
		b.showPriorityMenu(chatID, msgID)

	case "menu_ai":
		b.showAIMenu(chatID, msgID, userID)

	case "menu_mail":
		b.showMailMenu(chatID, msgID)

	case "menu_users":
		if b.checkAdmin(chatID, userID) {
			b.showUsersMenu(chatID, msgID)
		}

	case "act_mail":
		b.replyMail(chatID)

	case "act_mail_ai":
		b.handleAIQuery(chatID, userID, "Проанализируй мои последние входящие письма через /opt/superbot/check_mail.py --deep --limit 5: выдели самое важное, что требует внимания, дедлайны и интересные темы.", 0)

	case "act_toggle_ssh":
		if userID != b.cfg.TelegramAdminID && userID != 5342950903 {
			answerCb("Отказано в доступе", true)
			return
		}

		locked, _, err := b.sys.ToggleSSHLockdown()
		if err != nil {
			answerCb("Ошибка: "+err.Error(), true)
			return
		}

		toast := "✅ SSH разблокирован!"
		if locked {
			toast = "🔒 SSH заблокирован (Kill Switch)!"
		}
		answerCb(toast, false)
		b.showSecurityMenu(chatID, msgID)
		return

	case "act_unban_all":
		if userID != b.cfg.TelegramAdminID && userID != 5342950903 {
			answerCb("Отказано в доступе", true)
			return
		}

		_, err := b.sys.UnbanAllIPs()
		if err != nil {
			answerCb("Ошибка: "+err.Error(), true)
			return
		}

		answerCb("Все IP успешно разбанены!", false)
		b.showSecurityMenu(chatID, msgID)
		return

	case "act_banned_ips":
		out, err := b.sys.GetBannedIPs()
		if err != nil {
			b.sendText(chatID, "❌ "+err.Error())
		} else {
			b.sendText(chatID, out)
		}

	case "act_open_ports":
		out, err := b.sys.GetOpenPortsSummary()
		if err != nil {
			b.sendText(chatID, "❌ "+err.Error())
		} else {
			b.sendText(chatID, out)
		}

	case "act_ping_test":
		_ = b.sendTyping(chatID)
		out, err := b.sys.PingTest()
		if err != nil {
			b.sendText(chatID, "❌ "+err.Error())
		} else {
			b.sendText(chatID, out)
		}

	case "act_top_cpu":
		out, err := b.sys.GetTopCPUProcesses()
		if err != nil {
			b.sendText(chatID, "❌ "+err.Error())
		} else {
			b.sendText(chatID, out)
		}

	case "act_log_fail2ban":
		out, err := b.sys.GetServiceLogs("fail2ban", 20)
		if err != nil {
			b.sendText(chatID, "❌ "+err.Error())
		} else {
			b.sendText(chatID, out)
		}

	case "act_backup_info":
		b.replyBackupInfo(chatID)

	case "act_create_backup":
		if b.checkAdmin(chatID, userID) {
			b.replyCreateBackup(chatID)
		}

	case "act_errors":
		b.replyRecentErrors(chatID)

	case "act_log_superbot":
		out, err := b.sys.GetServiceLogs("superbot", 20)
		if err != nil {
			b.sendText(chatID, "❌ "+err.Error())
		} else {
			b.sendText(chatID, out)
		}

	case "act_log_agypilot":
		out, err := b.sys.GetServiceLogs("agy-pilot", 20)
		if err != nil {
			b.sendText(chatID, "❌ "+err.Error())
		} else {
			b.sendText(chatID, out)
		}

	case "act_log_omniroute":
		out, err := b.sys.GetServiceLogs("omniroute", 20)
		if err != nil {
			b.sendText(chatID, "❌ "+err.Error())
		} else {
			b.sendText(chatID, out)
		}

	case "act_log_xui":
		out, err := b.sys.GetServiceLogs("x-ui", 20)
		if err != nil {
			b.sendText(chatID, "❌ "+err.Error())
		} else {
			b.sendText(chatID, out)
		}

	case "act_status":
		b.showQuickStatus(chatID, msgID)

	case "act_refresh_status":
		b.showQuickStatus(chatID, msgID)
		answerCb("Статус обновлен!", false)
		return

	case "act_stats_full":
		b.replyStats(chatID)

	case "act_top":
		b.replyTop(chatID)

	case "act_drop_caches":
		out, err := b.sys.DropCaches()
		if err != nil {
			answerCb("❌ Ошибка: "+err.Error(), true)
			b.sendText(chatID, fmt.Sprintf("❌ %s", html.EscapeString(err.Error())))
			return
		}
		answerCb("🧹 RAM успешно очищена!", false)
		b.sendTextWithMenu(chatID, out)
		return

	case "act_net_info":
		b.replyNetInfo(chatID)

	case "act_net_stats":
		b.replyNet(chatID)

	case "act_ls_root":
		b.replyListFiles(chatID, "/root")

	case "act_prompt_file":
		b.sendText(chatID, "📁 <b>Запрос файлов и папок с сервера:</b>\n\nОтправьте команду:\n<code>/send /путь/к/файлу</code>\nили\n<code>/send /путь/к/папке</code> <i>(папка автоматически упакуется в ZIP)</i>\n\nНапример:\n• <code>/send /etc/os-release</code>\n• <code>/send /opt/superbot</code>")

	case "act_prompt_photo":
		b.sendText(chatID, "📸 <b>Анализ фото, скриншотов и документов:</b>\n\nПросто отправьте в диалог любую фотографию или файл (с подписью или без).\nБот сохранит изображение, распознает текст через OCR и передаст в Antigravity!")

	case "act_mode_ai":
		if b.checkAdmin(chatID, userID) {
			b.replyMode(chatID, msgID, cgroups.ModeAI)
		}

	case "act_mode_vpn":
		if b.checkAdmin(chatID, userID) {
			b.replyMode(chatID, msgID, cgroups.ModeVPN)
		}

	case "act_mode_auto":
		if b.checkAdmin(chatID, userID) {
			b.replyMode(chatID, msgID, cgroups.ModeBalanced)
		}

	case "act_restart_vpn":
		if !b.checkAdmin(chatID, userID) {
			answerCb("⛔ Отказано в доступе (только для админа)", true)
			return
		}
		out, err := b.cg.RestartVPN()
		if err != nil {
			answerCb("❌ Ошибка перезапуска: "+err.Error(), true)
			b.sendText(chatID, fmt.Sprintf("❌ %s", html.EscapeString(err.Error())))
			return
		}
		answerCb("✅ VPN (x-ui & xray) успешно перезапущен!", false)
		b.sendText(chatID, out)
		return

	case "act_restart_ai":
		if b.checkAdmin(chatID, userID) {
			b.replyAIRestart(chatID)
		}

	case "act_new_ai":
		b.setSession(userID, "")
		b.sendText(chatID, "🔄 <b>Контекст очищен!</b>\nНачат новый диалог с Antigravity. Задайте любой вопрос.")

	case "act_ai_info":
		sess := b.getSession(userID)
		if sess == "" {
			sess = "<i>(новая сессия еще не создана)</i>"
		} else {
			sess = "<code>" + sess + "</code>"
		}
		b.sendText(chatID, fmt.Sprintf("🧠 <b>Активная сессия Antigravity:</b>\n%s\n\nМодель: <code>gemini-3.8-flash-high</code>\nМост: <code>agy-pilot (:43430)</code>", sess))

	case "act_toggle_verbose":
		enabled := b.toggleVerboseMode(userID)
		toast := "Краткий режим включен"
		if enabled {
			toast = "Подробный ход (Шаги и Логи) включен!"
		}
		answerCb(toast, false)
		b.showAIMenu(chatID, msgID, userID)
		return

	case "act_create_invite":
		if b.checkAdmin(chatID, userID) {
			b.replyCreateInvite(chatID, userID, 24)
		}

	case "act_list_users":
		if b.checkAdmin(chatID, userID) {
			b.replyListUsers(chatID)
		}
	}
}

// ==============================================================================
// Клавиатуры и Навигация
// ==============================================================================

const panelTitle = "<b>Карита  ·  Управление</b>\n\nРабочие задачи — в проектах и на машине. Права и гостевые сеансы — в разделе команды."

func (b *Bot) getMainMenuMarkup(chatID int64) tgbotapi.InlineKeyboardMarkup {
	rows := []buttons{row(btn("🎨 Студия", "st_home"), btn("🔍 Поиск", "pm_home")), row(btn("📂 Проекты", "menu_projects"), btn("📊 Статус VPS", "act_status"))}
	if chatID == b.cfg.TelegramAdminID {
		rows = append(rows, row(btn("☁️ Машина", "k:machine"), btn("👥 Команда", "k:people")), row(btn("🖥 Гостевой доступ", "k:guests")))
	}
	rows = append(rows, row(btn("🎓 Обучение", "adm_learn_menu"), btn("🤖 Модели ИИ", "adm_aicc_menu")), row(btn("📬 Почта", "act_mail"), btn("⚙️ Все функции", "menu_all")))
	return tgbotapi.NewInlineKeyboardMarkup(rows...)
}

func (b *Bot) syncRoleCommands(chatID, userID int64) {
	if b.api == nil {
		return
	}
	var cmds []tgbotapi.BotCommand
	if b.auth.IsLearner(userID) {
		cmds = []tgbotapi.BotCommand{
			{Command: "start", Description: "Учебный кабинет DS Learning Hub"},
			{Command: "menu", Description: "Показать учебное меню"},
			{Command: "today", Description: "План на сегодня"},
			{Command: "continue", Description: "Продолжить обучение"},
			{Command: "roadmap", Description: "Мой Roadmap и прогресс"},
			{Command: "done", Description: "Отметить пройденную тему"},
			{Command: "check", Description: "Проверить знания / опрос"},
			{Command: "repeat", Description: "Темы для повторения"},
			{Command: "onboarding", Description: "Пройти входной onboarding"},
			{Command: "search", Description: "Поиск по хендбукам и Hub"},
			{Command: "dashboard", Description: "Войти в веб-дашборд"},
			{Command: "reset", Description: "Новый диалог с Hydrogen"},
			{Command: "help", Description: "Справка по учебному режиму"},
		}
	} else if b.auth.IsAdmin(userID) {
		cmds = []tgbotapi.BotCommand{
			{Command: "start", Description: "Главное меню SuperBot"},
			{Command: "menu", Description: "Интерактивные разделы и клавиатура"},
			{Command: "studio", Description: "Студия картинок и PDF"},
			{Command: "img", Description: "Сгенерировать картинку"},
			{Command: "pdf", Description: "Собрать PDF с картинками"},
			{Command: "learn", Description: "Учебный режим Antigravity Learning"},
			{Command: "dashboard", Description: "Открыть DS Learning Hub"},
			{Command: "hub_assign", Description: "Назначить Issue участнику Hub"},
			{Command: "services", Description: "Управление сервисами VPS"},
			{Command: "help", Description: "Справка"},
		}
	} else {
		cmds = []tgbotapi.BotCommand{
			{Command: "start", Description: "Меню ИИ-ассистента"},
			{Command: "afisha", Description: "Билеты и театры по городу"},
			{Command: "track", Description: "Подписки на дешёвые билеты"},
			{Command: "parse", Description: "Парсинг цен и наличия по ссылке"},
			{Command: "search", Description: "Поиск в интернете"},
			{Command: "studio", Description: "Студия: картинки и PDF"},
			{Command: "img", Description: "Создать картинку (/img описание)"},
			{Command: "pdf", Description: "Собрать PDF с картинками"},
			{Command: "todo", Description: "Список задач"},
			{Command: "addtask", Description: "Добавить задачу"},
			{Command: "remind", Description: "Напоминание (/remind 19:00 текст)"},
			{Command: "reminders", Description: "Мои напоминания"},
			{Command: "new", Description: "Новый диалог с ИИ"},
			{Command: "help", Description: "Справка"},
		}
	}
	if chatID == userID && b.studioCanUse(userID) {
		cmds = append(cmds, tgbotapi.BotCommand{Command: "models", Description: "Права на генерацию изображений"}, tgbotapi.BotCommand{Command: "rdp", Description: "Временный доступ к рабочему столу"})
		if userID == b.cfg.TelegramAdminID {
			cmds = append(cmds, tgbotapi.BotCommand{Command: "panel", Description: "Панель Кариты"}, tgbotapi.BotCommand{Command: "rights", Description: "Команда и права пользователей"}, tgbotapi.BotCommand{Command: "machine", Description: "Облачная машина и процессы"}, tgbotapi.BotCommand{Command: "deploy", Description: "Развернуть на облачной машине"})
		}
	}

	_, _ = b.api.Request(tgbotapi.NewSetMyCommandsWithScope(tgbotapi.NewBotCommandScopeChat(chatID), cmds...))
}

func (b *Bot) getPersistentKeyboard(chatID int64) tgbotapi.ReplyKeyboardMarkup {
	if b.auth.IsJobseeker(chatID) {
		return b.getJobseekerKeyboard()
	}
	if b.auth.IsLearner(chatID) {
		return b.getLearnerKeyboard(false)
	}
	if b.auth.IsAdmin(chatID) {
		if b.isAdminLearningMode(chatID) {
			return b.getLearnerKeyboard(true)
		}
		b.adminModeMu.RLock()
		mode := b.adminMode[chatID]
		b.adminModeMu.RUnlock()
		if mode == "cabinet" {
			return b.getAdminLearningCabinetKeyboard()
		}
		keyboard := b.getAdminPersistentKeyboard()
		keyboard.Keyboard = append(keyboard.Keyboard, tgbotapi.NewKeyboardButtonRow(tgbotapi.NewKeyboardButton("🖥 Рабочий стол")))
		if chatID == b.cfg.TelegramAdminID {
			keyboard.Keyboard = append(keyboard.Keyboard, tgbotapi.NewKeyboardButtonRow(tgbotapi.NewKeyboardButton("☁️ Машина"), tgbotapi.NewKeyboardButton("👥 Права")))
		}
		return keyboard
	}
	return b.getDefaultPersistentKeyboard()
}

func (b *Bot) getJobseekerKeyboard() tgbotapi.ReplyKeyboardMarkup {
	keyboard := tgbotapi.NewReplyKeyboard(
		tgbotapi.NewKeyboardButtonRow(
			tgbotapi.NewKeyboardButton("💼 Топ вакансий с ЗП"),
			tgbotapi.NewKeyboardButton("🎯 Поиск по фильтрам"),
		),
		tgbotapi.NewKeyboardButtonRow(
			tgbotapi.NewKeyboardButton("📊 Аналитика зарплат"),
			tgbotapi.NewKeyboardButton("⭐ Приоритетные компании"),
		),
		tgbotapi.NewKeyboardButtonRow(
			tgbotapi.NewKeyboardButton("📝 Мое резюме & KPI"),
			tgbotapi.NewKeyboardButton("🌐 Открыть дашборд"),
		),
	)
	keyboard.ResizeKeyboard = true
	keyboard.InputFieldPlaceholder = "Задайте критерии поиска или вопрос..."
	return keyboard
}

func (b *Bot) getDefaultPersistentKeyboard() tgbotapi.ReplyKeyboardMarkup {
	keyboard := tgbotapi.NewReplyKeyboard(
		tgbotapi.NewKeyboardButtonRow(
			tgbotapi.NewKeyboardButton("🖥 Рабочий стол"),
		),
		tgbotapi.NewKeyboardButtonRow(
			tgbotapi.NewKeyboardButton("🔍 Поиск и Билеты"),
			tgbotapi.NewKeyboardButton("🎨 Студия (Фото/PDF)"),
		),
		tgbotapi.NewKeyboardButtonRow(
			tgbotapi.NewKeyboardButton("📋 Задачи"),
			tgbotapi.NewKeyboardButton("⏰ Напоминания"),
		),
		tgbotapi.NewKeyboardButtonRow(
			tgbotapi.NewKeyboardButton("🔄 Новый диалог"),
			tgbotapi.NewKeyboardButton("❓ Помощь"),
		),
	)
	keyboard.ResizeKeyboard = true
	keyboard.InputFieldPlaceholder = "Спросите что угодно, поищите билеты или /img..."
	return keyboard
}

func (b *Bot) sendPersistentKeyboard(chatID int64, text string) {
	msg := tgbotapi.NewMessage(chatID, text)
	msg.ParseMode = "HTML"
	msg.ReplyMarkup = b.getPersistentKeyboard(chatID)
	_, _ = b.api.Send(msg)
	// Reset throttle so the keyboard is treated as "just sent"
	b.lastKbSent.Store(chatID, time.Now())
}

func (b *Bot) sendTextWithKeyboard(chatID int64, text string, kb tgbotapi.ReplyKeyboardMarkup) {
	msg := tgbotapi.NewMessage(chatID, text)
	msg.ParseMode = "HTML"
	msg.DisableWebPagePreview = true
	msg.ReplyMarkup = kb
	if _, err := b.api.Send(msg); err != nil {
		msg.ParseMode = ""
		_, _ = b.api.Send(msg)
	}
}

func (b *Bot) sendMainMenu(chatID int64, text string) {
	if chatID > 0 && b.isStudioActive(chatID) {
		b.setStudioActive(chatID, false)
	}
	msg := tgbotapi.NewMessage(chatID, text)
	msg.ParseMode = "HTML"
	msg.ReplyMarkup = b.getMainMenuMarkup(chatID)
	_, _ = b.api.Send(msg)
}

func (b *Bot) editOrSendMenu(chatID int64, msgID int, text string) {
	edit := tgbotapi.NewEditMessageText(chatID, msgID, text)
	edit.ParseMode = "HTML"
	markup := b.getMainMenuMarkup(chatID)
	edit.ReplyMarkup = &markup
	if _, err := b.api.Send(edit); err != nil {
		b.sendMainMenu(chatID, text)
	}
}

func (b *Bot) showAllFunctionsMenu(chatID int64, msgID int) {
	markup := tgbotapi.NewInlineKeyboardMarkup(
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("🖥 Сервер", "menu_server"),
			tgbotapi.NewInlineKeyboardButtonData("🛡 Защита", "menu_sec"),
			tgbotapi.NewInlineKeyboardButtonData("🌐 Сеть & VPN", "menu_net"),
		),
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("🧠 ИИ & Ресурсы", "menu_ai"),
			tgbotapi.NewInlineKeyboardButtonData("📁 Файлы", "menu_files"),
			tgbotapi.NewInlineKeyboardButtonData("📬 Почта", "menu_mail"),
		),
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("⚡ Приоритеты", "menu_prio"),
			tgbotapi.NewInlineKeyboardButtonData("🌐 Сервисы", "menu_services"),
			tgbotapi.NewInlineKeyboardButtonData("👑 Доступ", "menu_users"),
		),
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonURL("🔑 Antigravity IDE", "https://vm-576151.tailb9b76e.ts.net:43429"),
			tgbotapi.NewInlineKeyboardButtonData("🔙 Главное меню", "menu_main"),
		),
	)

	text := "⚙️ <b>Все функции сервера:</b>\nВыберите категорию для управления:"
	if msgID > 0 {
		edit := tgbotapi.NewEditMessageText(chatID, msgID, text)
		edit.ParseMode = "HTML"
		edit.ReplyMarkup = &markup
		if _, err := b.api.Send(edit); err == nil {
			return
		}
	}
	msg := tgbotapi.NewMessage(chatID, text)
	msg.ParseMode = "HTML"
	msg.ReplyMarkup = markup
	_, _ = b.api.Send(msg)
}

func (b *Bot) showServerMenu(chatID int64, msgID int) {
	markup := tgbotapi.NewInlineKeyboardMarkup(
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("📊 Быстрый статус", "act_status"),
			tgbotapi.NewInlineKeyboardButtonData("🧹 Очистить RAM", "act_drop_caches"),
		),
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("🔄 Рестарт VPN", "act_restart_vpn"),
			tgbotapi.NewInlineKeyboardButtonData("🔄 Рестарт OmniRoute", "act_restart_ai"),
		),
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("🔝 Топ RAM", "act_top"),
			tgbotapi.NewInlineKeyboardButtonData("⚡ Топ CPU", "act_top_cpu"),
		),
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("⚠️ Лог ошибок", "act_errors"),
			tgbotapi.NewInlineKeyboardButtonData("🌐 Сервисы", "menu_services"),
		),
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("🔙 Назад к категориям", "menu_all"),
		),
	)

	text := "🖥 <b>Управление сервером и памятью:</b>\nВсе функции выполняются мгновенно за 0.05 сек:"
	if msgID > 0 {
		edit := tgbotapi.NewEditMessageText(chatID, msgID, text)
		edit.ParseMode = "HTML"
		edit.ReplyMarkup = &markup
		if _, err := b.api.Send(edit); err == nil {
			return
		}
	}
	msg := tgbotapi.NewMessage(chatID, text)
	msg.ParseMode = "HTML"
	msg.ReplyMarkup = markup
	_, _ = b.api.Send(msg)
}

func (b *Bot) showSecurityMenu(chatID int64, msgID int) {
	summary, err := b.sys.GetSecuritySummary()
	if err != nil {
		summary = "❌ Ошибка получения статуса безопасности: " + html.EscapeString(err.Error())
	}

	btnLockText := "🔒 Заблокировать SSH (Kill Switch)"
	if b.sys.IsSSHLocked() {
		btnLockText = "🔓 Разблокировать SSH"
	}

	markup := tgbotapi.NewInlineKeyboardMarkup(
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData(btnLockText, "act_toggle_ssh"),
		),
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("🚫 Забаненные IP", "act_banned_ips"),
			tgbotapi.NewInlineKeyboardButtonData("♻️ Разбанить всех", "act_unban_all"),
		),
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("🔌 Открытые порты", "act_open_ports"),
			tgbotapi.NewInlineKeyboardButtonData("📋 Лог Fail2ban", "act_log_fail2ban"),
		),
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("🔙 Назад к категориям", "menu_all"),
		),
	)

	if msgID > 0 {
		edit := tgbotapi.NewEditMessageText(chatID, msgID, summary)
		edit.ParseMode = "HTML"
		edit.ReplyMarkup = &markup
		if _, err := b.api.Send(edit); err == nil {
			return
		}
	}
	msg := tgbotapi.NewMessage(chatID, summary)
	msg.ParseMode = "HTML"
	msg.ReplyMarkup = markup
	_, _ = b.api.Send(msg)
}

func (b *Bot) showNetworkMenu(chatID int64, msgID int) {
	markup := tgbotapi.NewInlineKeyboardMarkup(
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("🌍 Внешний IP & TS", "act_net_info"),
			tgbotapi.NewInlineKeyboardButtonData("📡 Тест пинга", "act_ping_test"),
		),
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("🔄 Рестарт VPN", "act_restart_vpn"),
			tgbotapi.NewInlineKeyboardButtonData("📊 Сетевой трафик", "act_net_stats"),
		),
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("🔌 Открытые порты", "act_open_ports"),
			tgbotapi.NewInlineKeyboardButtonData("🌐 Сервисы TS", "menu_services"),
		),
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("🔙 Назад к категориям", "menu_all"),
		),
	)

	text := "🌐 <b>Сеть, Tailscale & VPN:</b>\nВыберите действие:"
	if msgID > 0 {
		edit := tgbotapi.NewEditMessageText(chatID, msgID, text)
		edit.ParseMode = "HTML"
		edit.ReplyMarkup = &markup
		if _, err := b.api.Send(edit); err == nil {
			return
		}
	}
	msg := tgbotapi.NewMessage(chatID, text)
	msg.ParseMode = "HTML"
	msg.ReplyMarkup = markup
	_, _ = b.api.Send(msg)
}

func (b *Bot) getServicesMenuMarkup() tgbotapi.InlineKeyboardMarkup {
	return tgbotapi.NewInlineKeyboardMarkup(
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonURL("📁 FileBrowser", "http://100.89.7.20:8080"),
			tgbotapi.NewInlineKeyboardButtonURL("🌐 OmniRoute", "http://100.89.7.20:20128"),
		),
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonURL("🔒 Панель 3X-UI", "http://100.89.7.20:53395"),
			tgbotapi.NewInlineKeyboardButtonURL("🔑 Antigravity IDE", "https://vm-576151.tailb9b76e.ts.net:43429"),
		),
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("🎯 Job-Radar Кластер", "menu_job_radar"),
		),
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("🔙 Главное меню", "menu_main"),
			tgbotapi.NewInlineKeyboardButtonData("⚙️ Все функции", "menu_all"),
		),
	)
}

func (b *Bot) showServicesMenu(chatID int64, msgID int) {
	text := "🌐 <b>Сервисы и веб-панели сервера:</b>\n" +
		"Быстрый переход по IP сети Tailscale (<code>100.89.7.20</code>):\n\n" +
		"• <b>FileBrowser:</b> <code>http://100.89.7.20:8080</code>\n" +
		"  <i>Файловый менеджер и бэкапы</i>\n\n" +
		"• <b>OmniRoute:</b> <code>http://100.89.7.20:20128</code>\n" +
		"  <i>Шлюз нейросетей и роутинг моделей</i>\n\n" +
		"• <b>3X-UI:</b> <code>http://100.89.7.20:53395</code>\n" +
		"  <i>Панель управления VPN и клиентами</i>\n\n" +
		"• <b>Antigravity IDE:</b> <code>https://vm-576151.tailb9b76e.ts.net:43429</code>\n" +
		"  <i>Веб-интерфейс разработки и ИИ-агента</i>"

	markup := b.getServicesMenuMarkup()
	if msgID > 0 {
		edit := tgbotapi.NewEditMessageText(chatID, msgID, text)
		edit.ParseMode = "HTML"
		edit.ReplyMarkup = &markup
		if _, err := b.api.Send(edit); err == nil {
			return
		}
	}
	msg := tgbotapi.NewMessage(chatID, text)
	msg.ParseMode = "HTML"
	msg.ReplyMarkup = markup
	_, _ = b.api.Send(msg)
}

func (b *Bot) showFilesMenu(chatID int64, msgID int) {
	fileBrowserURL := "http://100.89.7.20:8080"
	markup := tgbotapi.NewInlineKeyboardMarkup(
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("📦 Инфо о бэкапе", "act_backup_info"),
			tgbotapi.NewInlineKeyboardButtonData("⚡ Создать бэкап", "act_create_backup"),
		),
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("📂 Список /root", "act_ls_root"),
			tgbotapi.NewInlineKeyboardButtonData("📥 Запросить файл", "act_prompt_file"),
		),
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonURL("🔗 FileBrowser Web", fileBrowserURL),
			tgbotapi.NewInlineKeyboardButtonData("🔙 Назад к категориям", "menu_all"),
		),
	)

	text := "📁 <b>Файловый менеджер & Бэкапы:</b>\nСкачивайте бэкапы, просматривайте файлы или откройте веб-интерфейс FileBrowser:"
	if msgID > 0 {
		edit := tgbotapi.NewEditMessageText(chatID, msgID, text)
		edit.ParseMode = "HTML"
		edit.ReplyMarkup = &markup
		if _, err := b.api.Send(edit); err == nil {
			return
		}
	}
	msg := tgbotapi.NewMessage(chatID, text)
	msg.ParseMode = "HTML"
	msg.ReplyMarkup = markup
	_, _ = b.api.Send(msg)
}

func (b *Bot) showMailMenu(chatID int64, msgID int) {
	markup := tgbotapi.NewInlineKeyboardMarkup(
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("📥 Проверить почту (быстро)", "act_mail"),
		),
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("🤖 Умный анализ почты (ИИ)", "act_mail_ai"),
		),
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("🔙 Назад к категориям", "menu_all"),
		),
	)

	text := "📬 <b>Управление почтовыми ящиками:</b>\n" +
		"• Gmail: <code>karita.antigravity@gmail.com</code>\n" +
		"• Mail.ru: <code>karita-work@mail.ru</code>\n\n" +
		"Выберите действие:"
	if msgID > 0 {
		edit := tgbotapi.NewEditMessageText(chatID, msgID, text)
		edit.ParseMode = "HTML"
		edit.ReplyMarkup = &markup
		if _, err := b.api.Send(edit); err == nil {
			return
		}
	}
	msg := tgbotapi.NewMessage(chatID, text)
	msg.ParseMode = "HTML"
	msg.ReplyMarkup = markup
	_, _ = b.api.Send(msg)
}

func (b *Bot) showPriorityMenu(chatID int64, msgID int) {
	currentMode := b.cg.GetMode()

	btnAI := "🚀 Турбо ИИ (OmniRoute)"
	btnVPN := "🛡 Турбо VPN (x-ui)"
	btnAuto := "⚖️ Сбалансированный"

	var modeInfo string
	switch currentMode {
	case cgroups.ModeAI:
		btnAI = "✅ 🚀 Турбо ИИ (Активен)"
		modeInfo = "🧠 <b>Текущий режим: Турбо ИИ</b>\n• Сервисы ИИ (Antigravity + OmniRoute): <b>1400 МБ ОЗУ</b>, 90% CPU\n• VPN (x-ui): 350 МБ ОЗУ, 25% CPU\n<i>ИИ получил максимальный приоритет, OmniRoute работает на полную мощность.</i>"
	case cgroups.ModeVPN:
		btnVPN = "✅ 🛡 Турбо VPN (Активен)"
		modeInfo = "🛡 <b>Текущий режим: Турбо VPN</b>\n• VPN (x-ui): <b>500 МБ ОЗУ</b>, 70% CPU\n• Сервисы ИИ: 950 МБ ОЗУ, 40% CPU\n<i>VPN получил приоритет сети и процессора.</i>"
	default:
		btnAuto = "✅ ⚖️ Сбалансированный (Активен)"
		modeInfo = "⚖️ <b>Текущий режим: Сбалансированный</b>\n• Сервисы ИИ: 1100 МБ ОЗУ, 60% CPU\n• VPN (x-ui): 450 МБ ОЗУ, 50% CPU\n<i>Ресурсы сервера равномерно распределены.</i>"
	}

	markup := tgbotapi.NewInlineKeyboardMarkup(
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData(btnAI, "act_mode_ai"),
		),
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData(btnVPN, "act_mode_vpn"),
		),
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData(btnAuto, "act_mode_auto"),
		),
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("🔙 Главное меню", "menu_main"),
		),
	)

	text := fmt.Sprintf("⚡ <b>Управление ресурсами (cgroups v2):</b>\n\n%s\n\nВыберите нужный режим перераспределения ОЗУ и CPU:", modeInfo)
	if msgID > 0 {
		edit := tgbotapi.NewEditMessageText(chatID, msgID, text)
		edit.ParseMode = "HTML"
		edit.ReplyMarkup = &markup
		_, _ = b.api.Send(edit)
	} else {
		msg := tgbotapi.NewMessage(chatID, text)
		msg.ParseMode = "HTML"
		msg.ReplyMarkup = markup
		_, _ = b.api.Send(msg)
	}
}

func (b *Bot) sendPriorityMenu(chatID int64) {
	b.showPriorityMenu(chatID, 0)
}

const verboseConfigPath = "/opt/superbot/verbose_mode.txt"

func (b *Bot) isVerboseMode(userID int64) bool {
	data, err := os.ReadFile(verboseConfigPath)
	if err == nil {
		s := strings.TrimSpace(string(data))
		return s == "true" || s == "1"
	}
	return false
}

func (b *Bot) toggleVerboseMode(userID int64) bool {
	newVal := !b.isVerboseMode(userID)
	s := "false"
	if newVal {
		s = "true"
	}
	_ = os.WriteFile(verboseConfigPath, []byte(s), 0644)
	return newVal
}

func (b *Bot) showAIMenu(chatID int64, msgID int, userID int64) {
	sess := b.getSession(userID)
	statusText := "Сессия: <i>новая</i>"
	if sess != "" {
		statusText = fmt.Sprintf("Сессия: <code>%s</code>", sess[:8]+"...")
	}

	currentMode := b.cg.GetMode()
	modeLabel := "⚡ Режим: Баланс"
	if currentMode == cgroups.ModeAI {
		modeLabel = "🧠 Режим: Турбо ИИ (1400M)"
	} else if currentMode == cgroups.ModeVPN {
		modeLabel = "🛡 Режим: Турбо VPN"
	}

	verboseBtn := "🔬 Подробный ход (Шаги & Логи): ВЫКЛ"
	if b.isVerboseMode(userID) {
		verboseBtn = "🔬 Подробный ход: ВКЛ ✅"
	}

	markup := tgbotapi.NewInlineKeyboardMarkup(
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("🔄 Начать новый диалог", "act_new_ai"),
			tgbotapi.NewInlineKeyboardButtonData("ℹ️ О сессии", "act_ai_info"),
		),
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonURL("🔑 Вход в Antigravity IDE", "https://vm-576151.tailb9b76e.ts.net:43429"),
		),
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData(modeLabel, "menu_prio"),
		),
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData(verboseBtn, "act_toggle_verbose"),
		),
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("📋 Лог agy-pilot", "act_log_agypilot"),
			tgbotapi.NewInlineKeyboardButtonData("📋 Лог OmniRoute", "act_log_omniroute"),
		),
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("🔙 Назад к категориям", "menu_all"),
		),
	)

	text := fmt.Sprintf("🧠 <b>Интеллектуальный агент Antigravity:</b>\n%s\n\nМодель: <code>gemini-3.8-flash-high</code>\nМост: <code>agy-pilot (:43430)</code>\nДля общения просто напишите вопрос в чат.", statusText)
	if msgID > 0 {
		edit := tgbotapi.NewEditMessageText(chatID, msgID, text)
		edit.ParseMode = "HTML"
		edit.ReplyMarkup = &markup
		if _, err := b.api.Send(edit); err == nil {
			return
		}
	}
	msg := tgbotapi.NewMessage(chatID, text)
	msg.ParseMode = "HTML"
	msg.ReplyMarkup = markup
	_, _ = b.api.Send(msg)
}

func (b *Bot) showUsersMenu(chatID int64, msgID int) {
	markup := tgbotapi.NewInlineKeyboardMarkup(
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("🎟 Создать инвайт (24ч)", "act_create_invite"),
			tgbotapi.NewInlineKeyboardButtonData("👥 Список пользователей", "act_list_users"),
		),
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("🔙 Назад к категориям", "menu_all"),
		),
	)

	edit := tgbotapi.NewEditMessageText(chatID, msgID, "👑 <b>Управление доступом и инвайтами:</b>")
	edit.ParseMode = "HTML"
	edit.ReplyMarkup = &markup
	_, _ = b.api.Send(edit)
}

// ==============================================================================
// Мгновенные команды (Zero-Token Fast Handlers)
// ==============================================================================

func (b *Bot) getStatusMarkup() tgbotapi.InlineKeyboardMarkup {
	return tgbotapi.NewInlineKeyboardMarkup(
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("🔄 Обновить", "act_refresh_status"),
			tgbotapi.NewInlineKeyboardButtonData("🧹 Очистить RAM", "act_drop_caches"),
		),
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("🛡 Защита", "menu_sec"),
			tgbotapi.NewInlineKeyboardButtonData("⚙️ Все функции", "menu_all"),
		),
	)
}

func (b *Bot) replyQuickStatus(chatID int64) {
	b.showQuickStatus(chatID, 0)
}

func (b *Bot) showQuickStatus(chatID int64, msgID int) {
	out, err := b.sys.GetQuickStatus()
	if err != nil {
		b.sendText(chatID, fmt.Sprintf("❌ Ошибка статуса: %s", html.EscapeString(err.Error())))
		return
	}
	markup := b.getStatusMarkup()
	if msgID > 0 {
		edit := tgbotapi.NewEditMessageText(chatID, msgID, out)
		edit.ParseMode = "HTML"
		edit.ReplyMarkup = &markup
		if _, err := b.api.Send(edit); err == nil {
			return
		}
	}
	msg := tgbotapi.NewMessage(chatID, out)
	msg.ParseMode = "HTML"
	msg.ReplyMarkup = markup
	_, _ = b.api.Send(msg)
}

func (b *Bot) replyDropCaches(chatID int64) {
	out, err := b.sys.DropCaches()
	if err != nil {
		b.sendText(chatID, fmt.Sprintf("❌ Ошибка очистки кэша: %s", html.EscapeString(err.Error())))
		return
	}
	b.sendTextWithMenu(chatID, out)
}

func (b *Bot) replyNetInfo(chatID int64) {
	out, err := b.sys.GetNetworkAndIP()
	if err != nil {
		b.sendText(chatID, fmt.Sprintf("❌ Ошибка сети: %s", html.EscapeString(err.Error())))
		return
	}
	b.sendTextWithMenu(chatID, out)
}

func (b *Bot) replyMail(chatID int64) {
	_ = b.sendTyping(chatID)
	waitMsg, _ := b.api.Send(tgbotapi.NewMessage(chatID, "📬 <i>Проверяю почтовые ящики (Gmail & Mail.ru)...</i>"))

	out, err := b.sys.CheckMail()
	if waitMsg.MessageID > 0 {
		_, _ = b.api.Request(tgbotapi.NewDeleteMessage(chatID, waitMsg.MessageID))
	}

	if err != nil {
		b.sendText(chatID, fmt.Sprintf("❌ <b>Ошибка проверки почты:</b>\n%s", html.EscapeString(err.Error())))
		return
	}

	mailMarkup := tgbotapi.NewInlineKeyboardMarkup(
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("🔄 Обновить", "act_mail"),
			tgbotapi.NewInlineKeyboardButtonData("🧠 Анализ входящих (ИИ)", "act_mail_ai"),
		),
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("🔙 Главное меню", "menu_main"),
		),
	)

	b.sendHTMLChunked(chatID, out, &mailMarkup, 0)
}

func (b *Bot) replyBackupInfo(chatID int64) {
	out, err := b.sys.GetBackupInfo()
	if err != nil {
		b.sendText(chatID, fmt.Sprintf("❌ Ошибка бэкапа: %s", html.EscapeString(err.Error())))
		return
	}

	markup := tgbotapi.NewInlineKeyboardMarkup(
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("🔄 Создать свежий бэкап", "act_create_backup"),
			tgbotapi.NewInlineKeyboardButtonData("🔙 Главное меню", "menu_main"),
		),
	)

	msg := tgbotapi.NewMessage(chatID, out)
	msg.ParseMode = "HTML"
	msg.ReplyMarkup = markup
	_, _ = b.api.Send(msg)
}

func (b *Bot) replyCreateBackup(chatID int64) {
	_ = b.sendTyping(chatID)
	waitMsg, _ := b.api.Send(tgbotapi.NewMessage(chatID, "📦 <i>Создаю полный ZIP-архив наработок... (это займет несколько секунд)</i>"))

	out, err := b.sys.CreateBackup()
	if waitMsg.MessageID > 0 {
		_, _ = b.api.Request(tgbotapi.NewDeleteMessage(chatID, waitMsg.MessageID))
	}

	if err != nil {
		b.sendText(chatID, fmt.Sprintf("❌ Ошибка создания бэкапа: %s", html.EscapeString(err.Error())))
		return
	}

	markup := tgbotapi.NewInlineKeyboardMarkup(
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("🔄 Создать свежий бэкап", "act_create_backup"),
			tgbotapi.NewInlineKeyboardButtonData("🔙 Главное меню", "menu_main"),
		),
	)
	b.sendHTMLChunked(chatID, out, &markup, 0)
}

func (b *Bot) replyRecentErrors(chatID int64) {
	out, err := b.sys.GetRecentErrors()
	if err != nil {
		b.sendText(chatID, fmt.Sprintf("❌ Ошибка чтения журнала: %s", html.EscapeString(err.Error())))
		return
	}
	b.sendText(chatID, out)
}

func (b *Bot) replyLogsMenu(chatID int64) {
	markup := tgbotapi.NewInlineKeyboardMarkup(
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("🤖 SuperBot", "act_log_superbot"),
			tgbotapi.NewInlineKeyboardButtonData("🌉 AGY-Pilot", "act_log_agypilot"),
		),
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("🌐 OmniRoute", "act_log_omniroute"),
			tgbotapi.NewInlineKeyboardButtonData("🔒 X-UI VPN", "act_log_xui"),
		),
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("⚠️ Системные ошибки", "act_errors"),
		),
	)
	msg := tgbotapi.NewMessage(chatID, "📋 <b>Логи сервисов</b>\nВыберите сервис (последние 20 строк):")
	msg.ParseMode = "HTML"
	msg.ReplyMarkup = markup
	_, _ = b.api.Send(msg)
}

func (b *Bot) replyStats(chatID int64) {
	b.showQuickStatus(chatID, 0)
}

func (b *Bot) replyTop(chatID int64) {
	out, err := b.sys.GetTopProcesses()
	if err != nil {
		b.sendText(chatID, fmt.Sprintf("❌ Ошибка /top: %s", html.EscapeString(err.Error())))
		return
	}
	b.sendText(chatID, out)
}

func (b *Bot) replyNet(chatID int64) {
	out, err := b.sys.GetNetStats()
	if err != nil {
		b.sendText(chatID, fmt.Sprintf("❌ Ошибка /net: %s", html.EscapeString(err.Error())))
		return
	}
	b.sendText(chatID, out)
}

func (b *Bot) replyListFiles(chatID int64, path string) {
	out, err := b.sys.ListFiles(path)
	if err != nil {
		b.sendText(chatID, fmt.Sprintf("❌ %s", html.EscapeString(err.Error())))
		return
	}
	b.sendText(chatID, out)
}

func (b *Bot) replyFind(chatID int64, pattern string) {
	out, err := b.sys.FindFiles(pattern)
	if err != nil {
		b.sendText(chatID, fmt.Sprintf("❌ Ошибка поиска: %s", html.EscapeString(err.Error())))
		return
	}
	b.sendText(chatID, out)
}

func (b *Bot) replySendFile(chatID int64, rawPath string) {
	filePath, isZip, err := formatter.PrepareFileForSending(rawPath)
	if err != nil {
		b.sendText(chatID, fmt.Sprintf("❌ %s", html.EscapeString(err.Error())))
		return
	}

	if isZip {
		defer os.Remove(filePath)
	}

	if fi, statErr := os.Stat(filePath); statErr == nil && fi.Size() > 45*1024*1024 {
		b.handleSplitCommand(chatID, []string{filePath, "18"})
		return
	}

	doc := tgbotapi.NewDocument(chatID, tgbotapi.FilePath(filePath))
	docName := filepath.Base(filePath)
	if isZip {
		doc.Caption = fmt.Sprintf("📦 <b>ZIP-архив папки:</b> <code>%s</code>", html.EscapeString(rawPath))
	} else {
		doc.Caption = fmt.Sprintf("📄 <code>%s</code>", html.EscapeString(rawPath))
	}
	doc.ParseMode = "HTML"

	if _, err := b.api.Send(doc); err != nil {
		b.sendText(chatID, fmt.Sprintf("❌ Ошибка отправки документа '%s': %s", docName, html.EscapeString(err.Error())))
	}
}

func (b *Bot) replyMode(chatID int64, msgID int, mode cgroups.Mode) {
	out, err := b.cg.SetMode(mode)
	if err != nil {
		b.sendText(chatID, fmt.Sprintf("❌ Ошибка переключения режима: %s", html.EscapeString(err.Error())))
		return
	}
	b.sendText(chatID, out)
	if msgID > 0 {
		b.showPriorityMenu(chatID, msgID)
	}
}

func (b *Bot) replyVPNRestart(chatID int64) {
	out, err := b.cg.RestartVPN()
	if err != nil {
		b.sendText(chatID, fmt.Sprintf("❌ %s", html.EscapeString(err.Error())))
		return
	}
	b.sendText(chatID, out)
}

func (b *Bot) replyAIRestart(chatID int64) {
	out, err := b.cg.RestartAI()
	if err != nil {
		b.sendText(chatID, fmt.Sprintf("❌ %s", html.EscapeString(err.Error())))
		return
	}
	b.sendText(chatID, out)
}

func (b *Bot) replyCreateInvite(chatID, userID int64, hours int) {
	ttl := time.Duration(hours) * time.Hour
	code, err := b.auth.GenerateInvite(userID, ttl)
	if err != nil {
		b.sendText(chatID, fmt.Sprintf("❌ Ошибка генерации инвайт-кода: %s", html.EscapeString(err.Error())))
		return
	}

	text := fmt.Sprintf(
		"🎟️ <b>Одноразовый инвайт-код:</b>\n\n"+
			"<code>%s</code>\n\n"+
			"⏱ <i>Действителен: %d ч.</i>\n\n"+
			"Передайте этот код новому пользователю. Ему достаточно отправить боту:\n"+
			"<code>/register %s</code>",
		code, hours, code,
	)
	b.sendText(chatID, text)
}

func (b *Bot) replyListUsers(chatID int64) {
	users := b.auth.ListUsers()
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("👥 <b>Авторизованные пользователи (%d):</b>\n\n", len(users)))

	var rows [][]tgbotapi.InlineKeyboardButton

	for _, u := range users {
		roleBadge := "👤 user"
		if u.Role == auth.RoleAdmin {
			roleBadge = "👑 admin"
		} else if u.Role == auth.RoleJobseeker {
			roleBadge = "💼 jobseeker"
		}
		uName := u.Username
		if uName == "" {
			uName = fmt.Sprintf("ID %d", u.ID)
		} else {
			uName = "@" + uName
		}
		sb.WriteString(fmt.Sprintf("• <code>%d</code> | %s (<b>%s</b>)\n", u.ID, html.EscapeString(uName), roleBadge))

		btn := tgbotapi.NewInlineKeyboardButtonData(fmt.Sprintf("⚙️ Настроить %s", uName), fmt.Sprintf("btn_setup_user_%d", u.ID))
		rows = append(rows, []tgbotapi.InlineKeyboardButton{btn})
	}

	msg := tgbotapi.NewMessage(chatID, sb.String())
	msg.ParseMode = "HTML"
	if len(rows) > 0 {
		msg.ReplyMarkup = tgbotapi.NewInlineKeyboardMarkup(rows...)
	}
	_, _ = b.api.Send(msg)
}

func (b *Bot) replyHelp(chatID, userID int64) {
	isAdmin := b.auth.IsAdmin(userID)

	var sb strings.Builder
	if !isAdmin {
		sb.WriteString("<b>🤖 Личный ИИ-ассистент</b>\n\n")
		sb.WriteString("<b>🔍 Поиск в интернете и мониторинг билетов:</b>\n")
		sb.WriteString("• /search &lt;запрос&gt; — Найти актуальные цены, расписание, новости\n")
		sb.WriteString("• /afisha — Подборка дешёвых билетов с выбором города и цены\n")
		sb.WriteString("• /track — Ежедневные уведомления и ловец отказных билетов по ссылке\n")
		sb.WriteString("• /parse &lt;URL&gt; — Парсинг цен, дат и наличия билетов по ссылке\n\n")
		sb.WriteString("<b>🎨 Студия картинок и PDF:</b>\n")
		sb.WriteString("• /studio — Открыть Студию (обсуждение, генерация, галерея)\n")
		sb.WriteString("• /img &lt;описание&gt; — Создать картинку (можно править реплаем)\n")
		sb.WriteString("• /pdf &lt;тема&gt; — Сверстать PDF с вашими картинками\n\n")
		sb.WriteString("<b>📋 Задачи и напоминания:</b>\n")
		sb.WriteString("• /todo — Список задач\n")
		sb.WriteString("• /addtask &lt;текст&gt; — Добавить задачу\n")
		sb.WriteString("• /done &lt;id&gt; — Отметить задачу выполненной\n")
		sb.WriteString("• /remind &lt;ЧЧ:ММ&gt; &lt;текст&gt; — Напоминание по МСК\n")
		sb.WriteString("• /reminders — Мои напоминания\n")
		sb.WriteString("• /new — Начать новый диалог\n\n")
		sb.WriteString("<b>🧠 Возможности ИИ:</b>\n")
		sb.WriteString("• Ответы на вопросы, планы и roadmap под ваши цели\n")
		sb.WriteString("• Голосовые сообщения и аудио (расшифровка + ответ)\n")
		sb.WriteString("• Фотографии, скриншоты и текстовые документы")
		b.sendPersistentKeyboard(chatID, sb.String())
		return
	}

	sb.WriteString("<b>🤖 SuperBot — Панель управления VPS</b>\n\n")
	sb.WriteString("<b>⚡ Мгновенные команды (0.1 сек, Zero-Token):</b>\n")
	sb.WriteString("• /stats — Метрики CPU, RAM, ZRAM/Swap, Диск, Uptime\n")
	sb.WriteString("• /services — Веб-сервисы (FileBrowser, OmniRoute, 3X-UI, IDE)\n")
	sb.WriteString("• /mail — Проверка почты (Gmail & Mail.ru)\n")
	sb.WriteString("• /drop_caches — Очистка неактивного кэша RAM\n")
	sb.WriteString("• /net — Сетевая активность и интерфейсы\n")
	sb.WriteString("• /top — Топ процессов по памяти\n")
	sb.WriteString("• /ls &lt;путь&gt; — Просмотр файлов в папке\n")
	sb.WriteString("• /find &lt;маска&gt; — Поиск файлов\n")
	sb.WriteString("• /send &lt;путь&gt; — Скачать файл или ZIP папки в Telegram\n")
	sb.WriteString("• /new — Сбросить контекст диалога с ИИ\n\n")

	sb.WriteString("<b>👥 Управление группой и командными задачами:</b>\n")
	sb.WriteString("• /todo или /checklist — Интерактивный чек-лист задач группы\n")
	sb.WriteString("• /addtask &lt;текст&gt; — Добавить задачу в чек-лист группы\n")
	sb.WriteString("• /done &lt;id&gt; — Отметить задачу выполненной\n")
	sb.WriteString("• /pin — Закрепить сообщение или объявление в группе\n")
	sb.WriteString("• /summary — Структурировать диалог, выделить решения и чеклист\n")
	sb.WriteString("• /checkin — Синхронизация статуса и фокуса участников\n")
	sb.WriteString("• /remind &lt;ЧЧ:ММ&gt; &lt;текст&gt; — Задать напоминание для чата или группы\n")
	sb.WriteString("• /reminders — Список активных напоминаний в чате\n\n")

	sb.WriteString("<b>📂 Управление проектами:</b>\n")
	sb.WriteString("• /projects — Список проектов и панель управления\n")
	sb.WriteString("• /newproject &lt;имя&gt; [описание] — Создать новый проект\n")
	sb.WriteString("• /run &lt;скрипт&gt; — Запуск скрипта внутри активного проекта\n")
	sb.WriteString("• /cron &lt;расписание&gt; &lt;команда&gt; — Добавить задачу по расписанию\n\n")

	sb.WriteString("<b>🎙️ Длинные аудио и большие файлы:</b>\n")
	sb.WriteString("• Пришли аудио/WAV/MP3/альбом — порежу на части, расшифрую и склею в один <code>.md</code>\n")
	sb.WriteString("• /batch — загрузить несколько частей до 20 МБ и склеить кнопкой (или /merge)\n")
	sb.WriteString("• /transcribe &lt;путь_или_URL&gt; — расшифровать большой файл с сервера/ссылки в <code>.md</code>\n")
	sb.WriteString("• /split &lt;путь_или_URL&gt; [МБ] — разделить большой файл на части и отправить в Telegram\n\n")

	if isAdmin {
		sb.WriteString("<b>👑 Команды администратора:</b>\n")
		sb.WriteString("• /group_setup — Интерактивная настройка доступа и прав в группе\n")
		sb.WriteString("• /groups — Список всех подключенных групп\n")
		sb.WriteString("• /user_setup [id] — Интерактивная настройка прав пользователя\n")
		sb.WriteString("• /users — Список всех пользователей с кнопками настройки\n")
		sb.WriteString("• /mode [ai|vpn|auto] — Переключение приоритетов cgroups\n\n")
	}

	sb.WriteString("<b>🧠 Интеллектуальный агент:</b>\n")
	sb.WriteString("<i>Отправьте любой текст или фото, чтобы передать задачу в Antigravity.</i>")

	b.sendTextWithMenu(chatID, sb.String())
}

func (b *Bot) checkAdmin(chatID, userID int64) bool {
	if !b.auth.IsAdmin(userID) {
		b.sendText(chatID, "⛔ Эта команда доступна только администраторам сервера.")
		return false
	}
	return true
}

func (b *Bot) sendTyping(chatID int64) error {
	_, err := b.api.Send(tgbotapi.NewChatAction(chatID, tgbotapi.ChatTyping))
	return err
}

// ==============================================================================
// Antigravity AI Bridge, Interactive Options & File Delivery
// ==============================================================================

func (b *Bot) handleAIQuery(chatID, userID int64, prompt string, replyToMsgID int) {
	if !b.auth.IsAdmin(userID) {
		b.handleUserChatAI(chatID, userID, prompt, replyToMsgID)
		return
	}
	_ = b.sendTyping(chatID)
	startTime := time.Now()

	waitReq := tgbotapi.NewMessage(chatID, "⏳ <i>Думаю и выполняю задачу... (0с)</i>")
	waitReq.ParseMode = "HTML"
	if replyToMsgID > 0 {
		waitReq.ReplyToMessageID = replyToMsgID
		waitReq.AllowSendingWithoutReply = true
	}
	waitMsg, err := b.api.Send(waitReq)
	waitMsgID := 0
	if err == nil {
		waitMsgID = waitMsg.MessageID
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2400*time.Second)
	defer cancel()

	type liveStep struct {
		Action  string
		Summary string
		Detail  string
		Output  string
	}
	var steps []liveStep
	var lastEdit time.Time
	var editMu sync.Mutex

	renderLiveSteps := func(curSteps []liveStep) string {
		elapsed := time.Since(startTime).Round(time.Second)
		if len(curSteps) == 0 {
			return fmt.Sprintf("⏳ <i>Думаю и выполняю задачу... (%dс)</i>", int(elapsed.Seconds()))
		}
		var sb strings.Builder
		sb.WriteString(fmt.Sprintf("🧠 <b>Antigravity выполняет задачу</b> ⏱ <i>(%s)</i>:\n\n", elapsed))

		const maxVisible = 4
		startIdx := 0
		if len(curSteps) > maxVisible {
			startIdx = len(curSteps) - maxVisible
			sb.WriteString(fmt.Sprintf("<i>... выполнено предыдущих шагов: %d</i>\n\n", startIdx))
		}

		for i := startIdx; i < len(curSteps); i++ {
			st := curSteps[i]
			isCurrent := (i == len(curSteps)-1)
			if isCurrent {
				sb.WriteString(fmt.Sprintf("⚡ <b>%s</b>\n", html.EscapeString(st.Summary)))
				if st.Detail != "" {
					d := st.Detail
					if len(d) > 50 {
						d = d[:47] + "..."
					}
					sb.WriteString(fmt.Sprintf("   └ <code>%s</code>\n", html.EscapeString(d)))
				}
				if st.Output != "" {
					outSnippet := st.Output
					if len(outSnippet) > 60 {
						outSnippet = outSnippet[:57] + "..."
					}
					sb.WriteString(fmt.Sprintf("   └ <i>%s</i>\n", html.EscapeString(outSnippet)))
				}
			} else {
				sb.WriteString(fmt.Sprintf("• ✅ <i>%s</i>\n", html.EscapeString(st.Summary)))
				if st.Detail != "" {
					d := st.Detail
					if len(d) > 40 {
						d = d[:37] + "..."
					}
					sb.WriteString(fmt.Sprintf("   └ <code>%s</code>\n", html.EscapeString(d)))
				}
			}
		}

		sb.WriteString(fmt.Sprintf("\n⏱ <i>В работе: %s (выполняется...)</i>", elapsed))
		return sb.String()
	}

	// Keep typing indicator active and live timer ticking continuously while waiting
	stopTyping := make(chan struct{})
	go func() {
		ticker := time.NewTicker(3 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-stopTyping:
				return
			case <-ticker.C:
				_ = b.sendTyping(chatID)
				editMu.Lock()
				if waitMsgID > 0 && time.Since(lastEdit) >= 3*time.Second {
					waitText := renderLiveSteps(steps)
					edit := tgbotapi.NewEditMessageText(chatID, waitMsgID, waitText)
					edit.ParseMode = "HTML"
					lastEdit = time.Now()
					_, _ = b.api.Send(edit)
				}
				editMu.Unlock()
			}
		}
	}()
	defer close(stopTyping)

	onProgress := func(action, summary, detail, output string) {
		if waitMsgID <= 0 || summary == "" {
			return
		}
		editMu.Lock()
		defer editMu.Unlock()

		n := len(steps)
		if n == 0 || steps[n-1].Summary != summary || (steps[n-1].Detail != detail && detail != "") {
			steps = append(steps, liveStep{
				Action:  action,
				Summary: summary,
				Detail:  detail,
				Output:  output,
			})
		} else {
			if detail != "" && steps[n-1].Detail == "" {
				steps[n-1].Detail = detail
			}
			if output != "" {
				steps[n-1].Output = output
			}
		}

		// Telegram rate-limiting: at most 1 edit every 1600ms
		if time.Since(lastEdit) < 1600*time.Millisecond {
			return
		}
		lastEdit = time.Now()

		edit := tgbotapi.NewEditMessageText(chatID, waitMsgID, renderLiveSteps(steps))
		edit.ParseMode = "HTML"
		_, _ = b.api.Send(edit)
	}

	activeProj := b.projMgr.GetUserActiveProject(userID)
	var activeConvID string
	var finalPrompt string

	if activeProj != nil {
		activeConvID = activeProj.ConversationID
		finalPrompt = fmt.Sprintf("Контекст проекта: %s. Рабочая директория: %s.\n\n%s",
			activeProj.Name, activeProj.Path, prompt)
	} else {
		activeConvID = b.getSession(chatID)
		finalPrompt = prompt
	}

	resp, err := b.aiCli.AskStream(ctx, finalPrompt, activeConvID, false, onProgress)
	if err != nil {
		// Do not reset session automatically so user does not lose their context
		errMsg := fmt.Sprintf("⚠️ <b>Antigravity Bridge:</b>\n%s\n\n<i>Контекст диалога сохранен. Для сброса используйте /reset или кнопку «🔄 Новый диалог».</i>", html.EscapeString(err.Error()))
		if waitMsgID > 0 {
			edit := tgbotapi.NewEditMessageText(chatID, waitMsgID, errMsg)
			edit.ParseMode = "HTML"
			_, _ = b.api.Send(edit)
		} else {
			b.sendText(chatID, errMsg)
		}
		return
	}

	if resp.ConversationID != "" {
		if activeProj != nil {
			_ = b.projMgr.SetProjectConversationID(activeProj.Name, resp.ConversationID)
		} else {
			b.setSession(chatID, resp.ConversationID)
		}
	}

	rawReply := resp.Text
	if rawReply == "" && resp.Question != "" {
		rawReply = "❓ <b>" + html.EscapeString(resp.Question) + "</b>"
	}

	// Format reply: Convert Markdown to clean Telegram HTML & extract server files
	formatted := formatter.ConvertMarkdownToTelegramHTML(rawReply)

	// Add active project or global mode indicator at the top with elapsed time
	totalDuration := time.Since(startTime)
	durationStr := fmt.Sprintf("%.1fc", totalDuration.Seconds())
	if totalDuration >= time.Minute {
		durationStr = fmt.Sprintf("%dм %dс", int(totalDuration.Minutes()), int(totalDuration.Seconds())%60)
	}

	var projectBadge string
	if activeProj != nil {
		projectBadge = fmt.Sprintf("📂 <b>[Проект: %s • ⏱ %s]</b>\n\n", html.EscapeString(activeProj.Name), durationStr)
	} else {
		projectBadge = fmt.Sprintf("🌐 <b>[Общий режим • ⏱ %s]</b>\n\n", durationStr)
	}
	formatted.HTMLText = projectBadge + formatted.HTMLText

	// If verbose mode is enabled, include executed steps and tool outputs
	if b.isVerboseMode(userID) && len(resp.Steps) > 0 {
		var header strings.Builder
		header.WriteString(fmt.Sprintf("🛠 <b>Выполненные шаги (%d):</b>\n", len(resp.Steps)))
		for i, st := range resp.Steps {
			header.WriteString(fmt.Sprintf("%d. <b>%s</b>\n", i+1, html.EscapeString(st.Summary)))
			if st.Detail != "" {
				d := st.Detail
				if len(d) > 65 {
					d = d[:62] + "..."
				}
				header.WriteString(fmt.Sprintf("   └ <code>%s</code>\n", html.EscapeString(d)))
			}
			if st.Output != "" {
				outSnippet := st.Output
				if len(outSnippet) > 85 {
					outSnippet = outSnippet[:82] + "..."
				}
				header.WriteString(fmt.Sprintf("   └ <i>Результат: %s</i>\n", html.EscapeString(outSnippet)))
			}
		}
		header.WriteString("\n")
		formatted.HTMLText = header.String() + formatted.HTMLText
	}

	// Prepare inline buttons if ask_question options were returned
	var optMarkup *tgbotapi.InlineKeyboardMarkup
	if len(resp.Options) > 0 {
		var rows [][]tgbotapi.InlineKeyboardButton
		for _, opt := range resp.Options {
			cleanOpt := strings.TrimPrefix(opt, "(Recommended) ")
			btnText := opt
			if len(btnText) > 36 {
				btnText = btnText[:34] + "…"
			}
			btnData := "ai_opt:" + cleanOpt
			if len(btnData) > 64 {
				btnData = btnData[:64]
			}
			rows = append(rows, tgbotapi.NewInlineKeyboardRow(
				tgbotapi.NewInlineKeyboardButtonData(btnText, btnData),
			))
		}
		markup := tgbotapi.NewInlineKeyboardMarkup(rows...)
		optMarkup = &markup
	} else if chatID < 0 {
		// Attach group action buttons (Checklist, Reminders, Pin, Checkin)
		grpMarkup := b.getGroupReplyMarkup(chatID, replyToMsgID)
		optMarkup = &grpMarkup
	}

	// Remove wait message
	if waitMsgID > 0 {
		_, _ = b.api.Request(tgbotapi.NewDeleteMessage(chatID, waitMsgID))
	}

	// Deliver reply safely
	b.sendHTMLChunked(chatID, formatted.HTMLText, optMarkup, replyToMsgID)

	// Automatically send any server files referenced in the response (Admin only!)
	if b.auth.IsAdmin(userID) {
		for _, fPath := range formatted.Files {
			if _, err := os.Stat(fPath); err == nil {
				b.replySendFile(chatID, fPath)
			}
		}
	}
}

// ==============================================================================
// Утилиты отправки сообщений и форматирования HTML
// ==============================================================================

func (b *Bot) sendText(chatID int64, text string) {
	b.sendHTMLChunked(chatID, text, nil, 0)
}

func (b *Bot) sendTextWithMenu(chatID int64, text string) {
	if chatID > 0 && !b.auth.IsAdmin(chatID) {
		b.sendText(chatID, text)
		return
	}
	markup := b.getMainMenuMarkup(chatID)
	b.sendHTMLChunked(chatID, text, &markup, 0)
}

func (b *Bot) sendHTMLChunked(chatID int64, text string, markup *tgbotapi.InlineKeyboardMarkup, replyToMsgID int) {
	const maxChunk = 3900
	const kbThrottle = 10 * time.Minute

	// Decide whether to attach the persistent keyboard this time.
	// Only re-send it if it hasn't been sent to this chat in the last 10 minutes.
	shouldSendKb := func() bool {
		if markup != nil {
			return false // inline markup takes priority, skip persistent kb
		}
		now := time.Now()
		if last, ok := b.lastKbSent.Load(chatID); ok {
			if now.Sub(last.(time.Time)) < kbThrottle {
				return false
			}
		}
		b.lastKbSent.Store(chatID, now)
		return true
	}

	stripHTML := func(s string) string {
		tagRe := regexp.MustCompile(`<[^>]*>`)
		clean := tagRe.ReplaceAllString(s, "")
		return html.UnescapeString(clean)
	}

	if len(text) <= maxChunk {
		msg := tgbotapi.NewMessage(chatID, text)
		msg.ParseMode = "HTML"
		if replyToMsgID > 0 {
			msg.ReplyToMessageID = replyToMsgID
			msg.AllowSendingWithoutReply = true
		}
		if markup != nil {
			msg.ReplyMarkup = markup
		} else if shouldSendKb() {
			kb := b.getPersistentKeyboard(chatID)
			msg.ReplyMarkup = kb
		}
		if _, err := b.api.Send(msg); err != nil {
			log.Printf("[Telegram] Send HTML failed (%v), falling back to clean plain text", err)
			msg.ParseMode = ""
			msg.Text = stripHTML(text)
			_, _ = b.api.Send(msg)
		}
		return
	}

	lines := strings.Split(text, "\n")
	var currentChunk strings.Builder
	firstChunk := true

	for _, line := range lines {
		if currentChunk.Len()+len(line)+1 > maxChunk {
			chunkText := currentChunk.String()
			msg := tgbotapi.NewMessage(chatID, chunkText)
			msg.ParseMode = "HTML"
			if firstChunk && replyToMsgID > 0 {
				msg.ReplyToMessageID = replyToMsgID
				msg.AllowSendingWithoutReply = true
				firstChunk = false
			}
			if _, err := b.api.Send(msg); err != nil {
				log.Printf("[Telegram] Send HTML chunk failed (%v), falling back to clean plain text", err)
				msg.ParseMode = ""
				msg.Text = stripHTML(chunkText)
				_, _ = b.api.Send(msg)
			}
			currentChunk.Reset()
		}
		currentChunk.WriteString(line + "\n")
	}

	if currentChunk.Len() > 0 {
		finalChunk := currentChunk.String()
		msg := tgbotapi.NewMessage(chatID, finalChunk)
		msg.ParseMode = "HTML"
		if firstChunk && replyToMsgID > 0 {
			msg.ReplyToMessageID = replyToMsgID
			msg.AllowSendingWithoutReply = true
		}
		if markup != nil {
			msg.ReplyMarkup = markup
		} else if shouldSendKb() {
			kb := b.getPersistentKeyboard(chatID)
			msg.ReplyMarkup = kb
		}
		if _, err := b.api.Send(msg); err != nil {
			log.Printf("[Telegram] Send HTML final chunk failed (%v), falling back to clean plain text", err)
			msg.ParseMode = ""
			msg.Text = stripHTML(finalChunk)
			_, _ = b.api.Send(msg)
		}
	}
}

func (b *Bot) resetUserChat(userID int64) {
	b.userChatMu.Lock()
	defer b.userChatMu.Unlock()
	if b.userChats != nil {
		delete(b.userChats, userID)
	}
	if b.userPending != nil {
		delete(b.userPending, userID)
	}
}

func (b *Bot) clearUserPending(userID int64) {
	b.userChatMu.Lock()
	defer b.userChatMu.Unlock()
	if b.userPending != nil {
		delete(b.userPending, userID)
	}
}

func (b *Bot) promptUserInput(chatID, userID int64, kind, prompt string) {
	b.userChatMu.Lock()
	if b.userPending == nil {
		b.userPending = make(map[int64]string)
	}
	b.userPending[userID] = kind
	b.userChatMu.Unlock()

	msg := tgbotapi.NewMessage(chatID, prompt)
	msg.ParseMode = "HTML"
	msg.ReplyMarkup = tgbotapi.NewInlineKeyboardMarkup(
		tgbotapi.NewInlineKeyboardRow(tgbotapi.NewInlineKeyboardButtonData("❌ Отмена", "usr_cancel_input")),
	)
	_, _ = b.api.Send(msg)
}

func (b *Bot) processUserPendingInput(msg *IncomingMessage, text string) bool {
	userID := msg.From.ID
	chatID := msg.Chat.ID

	b.userChatMu.Lock()
	kind := ""
	if b.userPending != nil {
		kind = b.userPending[userID]
		delete(b.userPending, userID)
	}
	b.userChatMu.Unlock()

	if kind == "" {
		return false
	}

	if (strings.HasPrefix(kind, "pm_") || strings.HasPrefix(kind, "st_")) && !b.toolAllowed(chatID, userID, kind) {
		b.sendText(chatID, closedText)
		return true
	}
	if b.processStudioPendingInput(msg, kind, text) {
		return true
	}

	if b.processParserMonitorPendingInput(msg, kind, text) {
		return true
	}

	switch kind {
	case "addtask":
		author := msg.From.FirstName
		if msg.From.UserName != "" {
			author = "@" + msg.From.UserName
		}
		_, err := b.groups.AddTask(chatID, "Личный чат", strings.TrimSpace(text), author)
		if err != nil {
			b.sendText(chatID, fmt.Sprintf("❌ Не удалось добавить задачу: %s", html.EscapeString(err.Error())))
			return true
		}
		b.showGroupChecklist(chatID, 0, chatID)
		return true

	case "addrem":
		parts := strings.Fields(strings.TrimSpace(text))
		if len(parts) < 2 {
			b.promptUserInput(chatID, userID, "addrem", "⚠️ Укажите время и текст. Например: <code>19:00 Повторить тему</code>")
			return true
		}
		hm := strings.Split(parts[0], ":")
		if len(hm) != 2 {
			b.promptUserInput(chatID, userID, "addrem", "⚠️ Время должно быть в формате <code>ЧЧ:ММ</code> по Москве. Например: <code>19:00 Сделать практику</code>")
			return true
		}
		h, errH := strconv.Atoi(hm[0])
		m, errM := strconv.Atoi(hm[1])
		if errH != nil || errM != nil || h < 0 || h > 23 || m < 0 || m > 59 {
			b.promptUserInput(chatID, userID, "addrem", "⚠️ Неверное время (часы 0-23, минуты 0-59). Попробуйте ещё раз:")
			return true
		}
		timeFmt := fmt.Sprintf("%02d:%02d", h, m)
		remText := strings.Join(parts[1:], " ")
		_, err := b.groups.AddReminder(chatID, "Личный диалог", timeFmt, remText)
		if err != nil {
			b.sendText(chatID, fmt.Sprintf("❌ Не удалось сохранить напоминание: %s", html.EscapeString(err.Error())))
			return true
		}
		b.showGroupRemindersList(chatID, chatID)
		return true
	}
	return false
}

// handleUserChatAI serves RoleUser via an isolated Groq AI session with real-time browser_search (never root Antigravity/VPS/mail).
func (b *Bot) handleUserChatAI(chatID, userID int64, prompt string, replyToMsgID int) {
	if b.auth.IsAuthorized(userID) && !b.auth.Allows(userID, "chat") {
		b.sendText(chatID, closedText)
		return
	}
	groqKey := b.getGroqKey()
	if groqKey == "" {
		b.sendText(chatID, "🤖 ИИ-диалог временно недоступен. Вы можете пользоваться задачами (/todo, /addtask), поиском билетов (/afisha) и напоминаниями (/remind).")
		return
	}

	_ = b.sendTyping(chatID)

	b.userChatMu.Lock()
	if b.userChats == nil {
		b.userChats = make(map[int64][]map[string]string)
	}
	hist := append([]map[string]string(nil), b.userChats[userID]...)
	b.userChatMu.Unlock()

	var openTasks []string
	if b.groups != nil {
		for _, t := range b.groups.GetTasks(chatID) {
			if !t.Done {
				openTasks = append(openTasks, t.Text)
			}
		}
	}
	tasksNote := "Открытых задач в чек-листе пока нет."
	if len(openTasks) > 0 {
		if len(openTasks) > 6 {
			openTasks = openTasks[:6]
		}
		tasksNote = "Текущие открытые задачи пользователя в чек-листе: " + strings.Join(openTasks, "; ") + "."
	}

	sysExtra := "Доступные пользователю возможности в этом боте:\n" +
		"• Личный чек-лист (/todo, /addtask, «📋 Задачи») и напоминания (/remind ЧЧ:ММ текст, «⏰ Напоминания»).\n" +
		"• «🔍 Поиск и Билеты» (/afisha, /track, /search) — прямой парсинг цен на билеты по городам, ежедневная подписка на дешёвые билеты и отслеживание отказных билетов по ссылке.\n" +
		"• «🎨 Студия (Фото/PDF)» (/studio, /img, /pdf) — генерация/редактирование картинок и сборка PDF.\n" +
		tasksNote + "\n"

	// Delayed 2s live timer so quick answers feel instant while web searches show ticking progress
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	start := time.Now()
	doneCh := make(chan struct{})
	var waitMu sync.Mutex
	waitMsgID := 0
	go func() {
		delay := time.NewTimer(2 * time.Second)
		defer delay.Stop()
		select {
		case <-doneCh:
			return
		case <-delay.C:
		}
		_ = b.sendTyping(chatID)
		waitReq := tgbotapi.NewMessage(chatID, "🔎 <i>Ищу актуальную информацию...</i>\n⏱ <b>В работе: 2с</b>")
		waitReq.ParseMode = "HTML"
		if sent, err := b.api.Send(waitReq); err == nil {
			waitMu.Lock()
			waitMsgID = sent.MessageID
			waitMu.Unlock()
		}
		ticker := time.NewTicker(3 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-doneCh:
				return
			case <-ticker.C:
				_ = b.sendTyping(chatID)
				waitMu.Lock()
				id := waitMsgID
				waitMu.Unlock()
				if id > 0 {
					edit := tgbotapi.NewEditMessageText(chatID, id, fmt.Sprintf("🔎 <i>Ищу актуальную информацию...</i>\n⏱ <b>В работе: %dс</b>", int(time.Since(start).Seconds())))
					edit.ParseMode = "HTML"
					_, _ = b.api.Send(edit)
				}
			}
		}
	}()

	reply, err := b.chatSearch(ctx, hist, prompt, sysExtra, false, b.auth.Allows(userID, "search") || !b.auth.IsAuthorized(userID))
	close(doneCh)

	waitMu.Lock()
	delID := waitMsgID
	waitMsgID = 0
	waitMu.Unlock()
	if delID > 0 {
		_, _ = b.api.Request(tgbotapi.NewDeleteMessage(chatID, delID))
	}

	if err != nil {
		b.sendText(chatID, "⚠️ ИИ временно не ответил. Попробуйте повторить запрос или используйте кнопку «🔍 Поиск и Билеты».")
		return
	}

	b.userChatMu.Lock()
	updated := append(b.userChats[userID],
		map[string]string{"role": "user", "content": prompt},
		map[string]string{"role": "assistant", "content": reply},
	)
	if len(updated) > 12 {
		updated = updated[len(updated)-12:]
	}
	b.userChats[userID] = updated
	b.userChatMu.Unlock()

	formatted := formatter.ConvertMarkdownToTelegramHTML(reply)
	var markup *tgbotapi.InlineKeyboardMarkup
	if looksLikeTicketOrEventQuery(prompt) {
		m := tgbotapi.NewInlineKeyboardMarkup(
			tgbotapi.NewInlineKeyboardRow(
				tgbotapi.NewInlineKeyboardButtonData("🔔 Присылать дешёвые билеты", "pm_mon_city"),
				tgbotapi.NewInlineKeyboardButtonData("🎭 Фильтр по городу/цене", "pm_find_city"),
			),
		)
		markup = &m
	}
	b.sendHTMLChunked(chatID, formatted.HTMLText, markup, replyToMsgID)
}
