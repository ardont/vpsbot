package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/joho/godotenv"
)

// Config holds all configuration variables for SuperBot.
type Config struct {
	TelegramBotToken  string
	TelegramAdminID   int64
	AntigravityAPIURL string
	LocalAPIPort      string
	VPNServiceName    string
	AIServiceName     string
	AllowedBasePath   string
	UsersDBPath       string
	ProjectsDir       string
	ProjectsDBPath    string
	GroqAPIKey                 string
	OpenAIAPIKey               string
	HubBaseURL                 string
	HubOperatorToken           string
	HubBootstrapToken          string
	HubPublicOrigin            string
	HydrogenAgyBin             string
	HydrogenSandboxHome        string
	HydrogenRunAsUser          string
	HydrogenModel              string
	HydrogenSettingsFile       string
	HydrogenSessionsDir        string
	HydrogenDeliveryFile       string
	HydrogenMCPBin             string
	HydrogenTrustedPromptsDir  string
	LearningMirrorDir          string
	LearningPrefsFile          string
	GitHubStudyRepo            string
	GitHubStudyToken           string
}

// Load loads settings from .env and environment variables.
func Load() (*Config, error) {
	// Try loading from current dir, then standard /opt/superbot/.env (unless explicitly skipped in tests)
	_ = godotenv.Load(".env")
	if os.Getenv("SUPERBOT_SKIP_OPT_ENV") != "true" {
		_ = godotenv.Load("/opt/superbot/.env")
	}

	token := strings.TrimSpace(os.Getenv("TG_BOT_TOKEN"))
	if token == "" {
		return nil, fmt.Errorf("TG_BOT_TOKEN не задан в .env или переменных окружения")
	}

	adminIDStr := strings.TrimSpace(os.Getenv("TG_ADMIN_ID"))
	if adminIDStr == "" {
		return nil, fmt.Errorf("TG_ADMIN_ID не задан в .env или переменных окружения")
	}

	adminID, err := strconv.ParseInt(adminIDStr, 10, 64)
	if err != nil {
		return nil, fmt.Errorf("некорректный TG_ADMIN_ID '%s': должен быть целым числом", adminIDStr)
	}

	antigravityURL := strings.TrimSpace(os.Getenv("ANTIGRAVITY_API_URL"))
	if antigravityURL == "" {
		antigravityURL = "http://localhost:43430"
	}

	localPort := strings.TrimSpace(os.Getenv("LOCAL_API_PORT"))
	if localPort == "" {
		localPort = "43428"
	}

	vpnService := strings.TrimSpace(os.Getenv("VPN_SERVICE_NAME"))
	if vpnService == "" {
		vpnService = "x-ui.service"
	}

	aiService := strings.TrimSpace(os.Getenv("AI_SERVICE_NAME"))
	if aiService == "" {
		aiService = "omniroute.service"
	}

	allowedBase := strings.TrimSpace(os.Getenv("ALLOWED_BASE_PATH"))
	if allowedBase == "" {
		allowedBase = "/"
	}

	usersDB := strings.TrimSpace(os.Getenv("USERS_DB_PATH"))
	if usersDB == "" {
		usersDB = "/opt/superbot/users.json"
	}

	projectsDir := strings.TrimSpace(os.Getenv("PROJECTS_DIR"))
	if projectsDir == "" {
		projectsDir = "/root/projects"
	}

	projectsDB := strings.TrimSpace(os.Getenv("PROJECTS_DB_PATH"))
	if projectsDB == "" {
		projectsDB = "/opt/superbot/projects.json"
	}

	groqKey := strings.TrimSpace(os.Getenv("GROQ_API_KEY"))
	openaiKey := strings.TrimSpace(os.Getenv("OPENAI_API_KEY"))

	hubBaseURL := strings.TrimRight(strings.TrimSpace(os.Getenv("HUB_BASE_URL")), "/")
	if hubBaseURL == "" {
		hubBaseURL = "http://127.0.0.1:8787"
	}
	hubOpToken := strings.TrimSpace(os.Getenv("HUB_OPERATOR_TOKEN"))
	hubBootToken := strings.TrimSpace(os.Getenv("HUB_BOOTSTRAP_TOKEN"))
	hubOrigin := strings.TrimRight(strings.TrimSpace(os.Getenv("HUB_ORIGIN")), "/")

	agyBin := strings.TrimSpace(os.Getenv("HYDROGEN_AGY_BIN"))
	if agyBin == "" {
		agyBin = "/root/.gemini/bin/agy"
	}
	sandboxHome := strings.TrimSpace(os.Getenv("HYDROGEN_SANDBOX_HOME"))
	if sandboxHome == "" {
		sandboxHome = "/var/lib/agy-learner"
	}
	runAsUser := strings.TrimSpace(os.Getenv("HYDROGEN_RUN_AS_USER"))

	hydrogenModel := strings.TrimSpace(os.Getenv("HYDROGEN_MODEL"))
	if hydrogenModel == "" {
		hydrogenModel = "gemini-4-hydrogen-medium"
	}
	hydrogenSettings := strings.TrimSpace(os.Getenv("HYDROGEN_SETTINGS_FILE"))
	if hydrogenSettings == "" {
		hydrogenSettings = "/opt/superbot/hydrogen_settings.json"
	}
	hydrogenSessDir := strings.TrimSpace(os.Getenv("HYDROGEN_SESSIONS_DIR"))
	if hydrogenSessDir == "" {
		hydrogenSessDir = "/opt/superbot/hydrogen_sessions"
	}
	hydrogenDelivery := strings.TrimSpace(os.Getenv("HYDROGEN_DELIVERY_FILE"))
	if hydrogenDelivery == "" {
		hydrogenDelivery = "/opt/superbot/hydrogen_deliveries.json"
	}
	mcpBin := strings.TrimSpace(os.Getenv("HYDROGEN_MCP_BIN"))
	if mcpBin == "" {
		mcpBin = "/usr/local/bin/superbot"
	}
	trustedPromptsDir := strings.TrimSpace(os.Getenv("HYDROGEN_TRUSTED_PROMPTS_DIR"))
	if trustedPromptsDir == "" {
		trustedPromptsDir = "/opt/ds-learning-hub/trusted-prompts"
	}
	mirrorDir := strings.TrimSpace(os.Getenv("HUB_MIRROR_DIR"))
	if mirrorDir == "" {
		mirrorDir = "/var/lib/ds-learning-hub/repositories/tehpodderjka"
	}
	prefsFile := strings.TrimSpace(os.Getenv("LEARNING_PREFS_FILE"))
	if prefsFile == "" {
		prefsFile = "/opt/superbot/learning_prefs.json"
	}
	ghStudyRepo := strings.TrimSpace(os.Getenv("GITHUB_REPO"))
	if ghStudyRepo == "" {
		ghStudyRepo = "ardont/tehpodderjka"
	}
	ghStudyToken := strings.TrimSpace(os.Getenv("GITHUB_TOKEN"))

	return &Config{
		TelegramBotToken:          token,
		TelegramAdminID:           adminID,
		AntigravityAPIURL:         antigravityURL,
		LocalAPIPort:              localPort,
		VPNServiceName:            vpnService,
		AIServiceName:             aiService,
		AllowedBasePath:           allowedBase,
		UsersDBPath:               usersDB,
		ProjectsDir:               projectsDir,
		ProjectsDBPath:            projectsDB,
		GroqAPIKey:                groqKey,
		OpenAIAPIKey:              openaiKey,
		HubBaseURL:                hubBaseURL,
		HubOperatorToken:          hubOpToken,
		HubBootstrapToken:         hubBootToken,
		HubPublicOrigin:           hubOrigin,
		HydrogenAgyBin:            agyBin,
		HydrogenSandboxHome:       sandboxHome,
		HydrogenRunAsUser:         runAsUser,
		HydrogenModel:             hydrogenModel,
		HydrogenSettingsFile:      hydrogenSettings,
		HydrogenSessionsDir:       hydrogenSessDir,
		HydrogenDeliveryFile:      hydrogenDelivery,
		HydrogenMCPBin:            mcpBin,
		HydrogenTrustedPromptsDir: trustedPromptsDir,
		LearningMirrorDir:         mirrorDir,
		LearningPrefsFile:         prefsFile,
		GitHubStudyRepo:           ghStudyRepo,
		GitHubStudyToken:          ghStudyToken,
	}, nil
}
