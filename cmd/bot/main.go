package main

import (
	"context"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"vpsbot/internal/antigravity"
	"vpsbot/internal/auth"
	"vpsbot/internal/cgroups"
	"vpsbot/internal/config"
	"vpsbot/internal/learninghub"
	"vpsbot/internal/projects"
	"vpsbot/internal/server"
	"vpsbot/internal/sysinfo"
	"vpsbot/internal/telegram"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "--learning-mcp" {
		if err := learninghub.RunLearningMCPStdio(os.Stdin, os.Stdout); err != nil {
			log.Fatalf("[learning-mcp] %v", err)
		}
		return
	}

	log.Println("==================================================")
	log.Println("           SuperBot (VPS Hybrid Daemon)           ")
	log.Println("==================================================")

	// 1. Load config
	cfg, err := config.Load()
	if err != nil {
		log.Fatalf("[FATAL] Configuration error: %v", err)
	}

	// 2. Initialize Telegram Bot API
	botAPI, err := tgbotapi.NewBotAPI(cfg.TelegramBotToken)
	if err != nil {
		log.Fatalf("[FATAL] Failed to connect to Telegram Bot API: %v", err)
	}
	log.Printf("[Init] Connected to Telegram as @%s", botAPI.Self.UserName)

	// 3. Initialize Authentication Store (Persistent Whitelist & Invites)
	authStore, err := auth.NewStore(cfg.UsersDBPath, cfg.TelegramAdminID)
	if err != nil {
		log.Fatalf("[FATAL] Failed to initialize auth store: %v", err)
	}
	log.Printf("[Init] Auth database loaded from %s (Master Admin: %d)", cfg.UsersDBPath, cfg.TelegramAdminID)

	// 4. Initialize core modules
	sysMgr := sysinfo.New(cfg.AllowedBasePath)
	cgMgr := cgroups.New(cfg.VPNServiceName, cfg.AIServiceName)
	aiClient := antigravity.NewClient(cfg.AntigravityAPIURL)
	projMgr, err := projects.NewManager(cfg.ProjectsDBPath, cfg.ProjectsDir)
	if err != nil {
		log.Fatalf("[FATAL] Failed to initialize projects manager: %v", err)
	}
	log.Printf("[Init] Projects manager loaded (Database: %s, Root: %s)", cfg.ProjectsDBPath, cfg.ProjectsDir)

	// 5. Initialize Local HTTP Server (:43428)
	localServer := server.New(cfg.LocalAPIPort, cfg.TelegramAdminID, botAPI)

	// 5b. Initialize Group Store (/opt/superbot/groups.json)
	groupStore, err := auth.NewGroupStore("/opt/superbot/groups.json", cfg.TelegramAdminID)
	if err != nil {
		log.Fatalf("[FATAL] Failed to initialize group store: %v", err)
	}
	log.Printf("[Init] Group store loaded (File: /opt/superbot/groups.json)")

	// 6. Initialize Telegram Router with Auth Store & Projects Manager
	tgRouter := telegram.New(botAPI, cfg, authStore, sysMgr, cgMgr, aiClient, projMgr, groupStore)

	// Context for graceful shutdown
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Start local HTTP server
	go func() {
		if err := localServer.Start(); err != nil {
			log.Printf("[Local API] Error: %v", err)
		}
	}()

	// Start Telegram polling
	go func() {
		if err := tgRouter.StartPolling(ctx); err != nil {
			log.Printf("[Telegram] Polling error: %v", err)
		}
	}()

	log.Println("[Ready] SuperBot successfully initialized and running.")

	// Listen for shutdown signals
	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, os.Interrupt, syscall.SIGTERM)

	sig := <-sigChan
	log.Printf("[Shutdown] Received signal: %v. Initiating graceful shutdown...", sig)

	cancel() // Stop telegram polling

	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer shutdownCancel()

	if err := localServer.Shutdown(shutdownCtx); err != nil {
		log.Printf("[Local API] Shutdown error: %v", err)
	}

	log.Println("[Exit] SuperBot stopped cleanly.")
}
