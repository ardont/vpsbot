package telegram

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"vpsbot/internal/formatter"
)

var (
	webMonitorTick          = 60 * time.Second
	kassirBaseFmt           = "https://%s.kassir.ru%s"
	allowPrivateMonitorURLs = false
)

type cityPreset struct {
	Slug string
	Name string
}

var kassirCities = []cityPreset{
	{Slug: "kzn", Name: "Казань"},
	{Slug: "msk", Name: "Москва"},
	{Slug: "spb", Name: "Санкт-Петербург"},
	{Slug: "ekb", Name: "Екатеринбург"},
	{Slug: "nsk", Name: "Новосибирск"},
	{Slug: "nn", Name: "Нижний Новгород"},
	{Slug: "ufa", Name: "Уфа"},
	{Slug: "smr", Name: "Самара"},
	{Slug: "sochi", Name: "Сочи"},
	{Slug: "krd", Name: "Краснодар"},
}

type categoryPreset struct {
	Key   string
	Label string
	Path  string
}

var kassirCategories = []categoryPreset{
	{Key: "theater", Label: "🎭 Театры", Path: "/bilety-v-teatr"},
	{Key: "concert", Label: "🎵 Концерты", Path: "/bilety-na-koncert"},
	{Key: "kids", Label: "🧸 Детям", Path: "/detskaya-afisha"},
	{Key: "show", Label: "🎪 Шоу и цирк", Path: "/bilety-na-shou"},
	{Key: "tomorrow", Label: "📅 На завтра", Path: "/selection/na-zavtra"},
	{Key: "today", Label: "📅 На сегодня", Path: "/selection/kuda-shodit-segodnya-i-zavtra"},
}

type kassirEvent struct {
	Title    string
	Venue    string
	DateText string
	DateISO  string
	PriceMin int
	URL      string
}

type pageSnapshot struct {
	Title     string
	Available bool
	MinPrice  int
	Prices    []int
	Blocked   bool
	Status    string
	Digest    string
	Sessions  []string
}

type webMonitor struct {
	ID            string    `json:"id"`
	UserID        int64     `json:"user_id"`
	ChatID        int64     `json:"chat_id"`
	Kind          string    `json:"kind"` // "tickets", "url", "web"
	Enabled       bool      `json:"enabled"`
	CitySlug      string    `json:"city_slug,omitempty"`
	CityName      string    `json:"city_name,omitempty"`
	Category      string    `json:"category,omitempty"`
	Keyword       string    `json:"keyword,omitempty"`
	MaxPrice      int       `json:"max_price,omitempty"`
	TargetURL     string    `json:"target_url,omitempty"`
	Query         string    `json:"query,omitempty"`
	ScheduleMode  string    `json:"schedule_mode"` // "daily" or "interval"
	TimeMSK       string    `json:"time_msk,omitempty"`
	IntervalMin   int       `json:"interval_min,omitempty"`
	LastSentDay   string    `json:"last_sent_day,omitempty"`
	LastCheckAt   time.Time `json:"last_check_at,omitempty"`
	LastAlertAt   time.Time `json:"last_alert_at,omitempty"`
	LastMinPrice  int       `json:"last_min_price,omitempty"`
	LastAvailable *bool     `json:"last_available,omitempty"`
	LastDigest    string    `json:"last_digest,omitempty"`
	SeenKeys      []string  `json:"seen_keys,omitempty"`
	LastStatus    string    `json:"last_status,omitempty"`
	CreatedAt     time.Time `json:"created_at"`
}

type monitorWizardDraft struct {
	ParsedURL, Reference string
	ValidUntil           time.Time
	Flow                 string // "search" or "monitor"
	CitySlug             string
	CityName             string
	Category             string
	MaxPrice             int
	Keyword              string
	TimeMSK              string
}

func (b *Bot) monitorsFilePath() string {
	if b.monitorsFile != "" {
		return b.monitorsFile
	}
	return "/opt/superbot/monitors.json"
}

func (b *Bot) loadMonitors() {
	b.monitorsMu.Lock()
	defer b.monitorsMu.Unlock()
	if b.monitors != nil {
		return
	}
	b.monitors = make(map[string]*webMonitor)
	data, err := os.ReadFile(b.monitorsFilePath())
	if err != nil {
		b.monitorsInvalid = !os.IsNotExist(err)
		return
	}
	var list []*webMonitor
	if err := json.Unmarshal(data, &list); err != nil {
		b.monitorsInvalid = true
		return
	} else {
		for _, m := range list {
			if m != nil && m.ID != "" {
				b.monitors[m.ID] = m
			}
		}
	}
}

func (b *Bot) saveMonitorsLocked() {
	if b.monitorsInvalid {
		return
	}
	var list []*webMonitor
	for _, m := range b.monitors {
		if m != nil {
			list = append(list, m)
		}
	}
	sort.Slice(list, func(i, j int) bool {
		return list[i].CreatedAt.Before(list[j].CreatedAt)
	})
	_ = os.MkdirAll(filepath.Dir(b.monitorsFilePath()), 0o755)
	if raw, err := json.MarshalIndent(list, "", "  "); err == nil {
		_ = saveToolState(b.monitorsFilePath(), raw)
	}
}

func (b *Bot) listUserMonitors(userID int64) []*webMonitor {
	b.loadMonitors()
	b.monitorsMu.Lock()
	defer b.monitorsMu.Unlock()
	var out []*webMonitor
	for _, m := range b.monitors {
		if m != nil && m.UserID == userID {
			cp := *m
			out = append(out, &cp)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].CreatedAt.Before(out[j].CreatedAt)
	})
	return out
}

func (b *Bot) setDraft(userID int64, d *monitorWizardDraft) {
	b.monitorsMu.Lock()
	if b.monitorDrafts == nil {
		b.monitorDrafts = make(map[int64]*monitorWizardDraft)
	}
	b.monitorDrafts[userID] = d
	b.monitorsMu.Unlock()
}

func (b *Bot) getDraft(userID int64) *monitorWizardDraft {
	b.monitorsMu.Lock()
	defer b.monitorsMu.Unlock()
	if b.monitorDrafts == nil {
		return nil
	}
	if d, ok := b.monitorDrafts[userID]; ok && d != nil {
		cp := *d
		return &cp
	}
	return nil
}

// startWebMonitorWorker periodically checks daily cheap-ticket, URL, and web search monitors.
func (b *Bot) startWebMonitorWorker(ctx context.Context) {
	b.loadMonitors()
	ticker := time.NewTicker(webMonitorTick)
	defer ticker.Stop()

	mskLoc := time.FixedZone("MSK", 3*3600)
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			b.processDueMonitors(ctx, time.Now().In(mskLoc))
		}
	}
}

func (b *Bot) processDueMonitors(ctx context.Context, nowMSK time.Time) {
	b.loadMonitors()
	dayKey := nowMSK.Format("2006-01-02")
	hhmm := nowMSK.Format("15:04")

	b.monitorsMu.Lock()
	var due []*webMonitor
	for _, m := range b.monitors {
		if m == nil || !m.Enabled || !b.monitorAllowed(m.UserID) || m.ChatID != m.UserID {
			continue
		}
		if m.ScheduleMode == "interval" {
			iv := m.IntervalMin
			if iv < 15 {
				iv = 60
			}
			if m.LastCheckAt.IsZero() || nowMSK.Sub(m.LastCheckAt) >= time.Duration(iv)*time.Minute {
				cp := *m
				due = append(due, &cp)
			}
			continue
		}
		// Daily monitor at TimeMSK
		target := m.TimeMSK
		if target == "" {
			target = "09:00"
		}
		if m.LastSentDay != dayKey && hhmm >= target {
			cp := *m
			due = append(due, &cp)
		}
	}
	b.monitorsMu.Unlock()

	for _, m := range due {
		if !b.monitorAllowed(m.UserID) {
			continue
		}
		checkCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
		msg, updated := b.executeMonitorCheck(checkCtx, m, false)
		cancel()

		b.monitorsMu.Lock()
		if cur, ok := b.monitors[m.ID]; ok && cur != nil && cur.UserID == m.UserID && cur.Enabled && b.monitorAllowed(m.UserID) {
			cur.LastCheckAt = nowMSK
			cur.LastStatus = updated.LastStatus
			cur.LastMinPrice = updated.LastMinPrice
			cur.LastAvailable = updated.LastAvailable
			cur.LastDigest = updated.LastDigest
			if len(updated.SeenKeys) > 0 {
				cur.SeenKeys = updated.SeenKeys
			}
			if m.ScheduleMode != "interval" {
				cur.LastSentDay = dayKey
			}
			if msg != "" {
				cur.LastAlertAt = nowMSK
			}
			b.saveMonitorsLocked()
		} else {
			msg = ""
		}
		b.monitorsMu.Unlock()

		if msg != "" && b.monitorAllowed(m.UserID) {
			b.sendHTMLChunked(m.ChatID, msg, nil, 0)
		}
	}
}

type groqCandidate struct {
	Model     string
	UseSearch bool
}

func needsWebSearch(prompt string) bool {
	low := strings.ToLower(prompt)
	triggers := []string{
		"найди", "поищи", "погугли", "интернет", "ссылк", "сайт",
		"погод", "курс", "доллар", "евро", "новост", "расписан",
		"сегодня", "завтра", "послезавтра", "выходн", "2026", "2027",
		"театр", "спектакл", "билет", "афиш", "концерт", "выставк", "постановк", "балет", "опера", "цирк",
		"цена", "стоим", "стоит", "почем", "руб", "скидк", "акци",
		"авиабилет", "поезд", "сапсан", "маршрут", "работает ли", "во сколько",
	}
	for _, t := range triggers {
		if strings.Contains(low, t) {
			return true
		}
	}
	return false
}

func callGroqWithFallback(ctx context.Context, groqKey string, candidates []groqCandidate, msgs []map[string]string, maxTokens int, temp float64) (string, error) {
	if groqKey == "" {
		return "", fmt.Errorf("GROQ_API_KEY не задан")
	}
	var lastErr error
	allRateLimited := true

	for _, cand := range candidates {
		bodyMap := map[string]any{
			"model":       cand.Model,
			"messages":    msgs,
			"max_tokens":  maxTokens,
			"temperature": temp,
		}
		if strings.HasPrefix(cand.Model, "openai/gpt-oss") {
			bodyMap["reasoning_effort"] = "low"
		}
		if cand.UseSearch {
			bodyMap["tools"] = []map[string]string{{"type": "browser_search"}}
		}
		payload, _ := json.Marshal(bodyMap)

		req, err := http.NewRequestWithContext(ctx, http.MethodPost, groqChatURL, bytes.NewReader(payload))
		if err != nil {
			lastErr = err
			allRateLimited = false
			continue
		}
		req.Header.Set("Authorization", "Bearer "+groqKey)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("User-Agent", "SuperBot-Groq/1.0")

		resp, err := (&http.Client{Timeout: 55 * time.Second}).Do(req)
		if err != nil {
			lastErr = err
			allRateLimited = false
			continue
		}
		bodyBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		resp.Body.Close()

		if resp.StatusCode != http.StatusOK {
			if resp.StatusCode != http.StatusTooManyRequests && resp.StatusCode < 500 {
				allRateLimited = false
			}
			lastErr = fmt.Errorf("Groq %s HTTP %d", cand.Model, resp.StatusCode)
			continue
		}

		var out struct {
			Choices []struct {
				Message struct {
					Content string `json:"content"`
				} `json:"message"`
			} `json:"choices"`
		}
		if err := json.Unmarshal(bodyBytes, &out); err != nil || len(out.Choices) == 0 {
			allRateLimited = false
			lastErr = fmt.Errorf("некорректный ответ %s", cand.Model)
			continue
		}
		reply := strings.TrimSpace(thinkTagRe.ReplaceAllString(out.Choices[0].Message.Content, ""))
		reply = reGroqCitation.ReplaceAllString(reply, "")
		reply = strings.TrimSpace(reply)
		if reply == "" {
			allRateLimited = false
			lastErr = fmt.Errorf("пустой ответ от %s", cand.Model)
			continue
		}
		return reply, nil
	}

	if allRateLimited && lastErr != nil {
		return "", fmt.Errorf("временный лимит запросов ИИ — подождите 1–2 минуты или откройте афишу напрямую через /afisha")
	}
	if lastErr != nil {
		return "", lastErr
	}
	return "", fmt.Errorf("не удалось получить ответ ИИ")
}

// runGroqWebSearch executes a Groq chat or web search query with automatic 429 model fallback.
func (b *Bot) runGroqWebSearch(ctx context.Context, history []map[string]string, userPrompt string, sysExtra string, forceSearch bool) (string, error) {
	return b.chatSearch(ctx, history, userPrompt, sysExtra, forceSearch, true)
}
func (b *Bot) chatSearch(ctx context.Context, history []map[string]string, userPrompt, sysExtra string, forceSearch, allowed bool) (string, error) {
	groqKey := b.getGroqKey()
	if groqKey == "" {
		return "", fmt.Errorf("GROQ_API_KEY не задан")
	}

	mskLoc := time.FixedZone("MSK", 3*3600)
	nowMSK := time.Now().In(mskLoc)
	tomorrowMSK := nowMSK.AddDate(0, 0, 1)

	useSearch := allowed && (forceSearch || needsWebSearch(userPrompt))

	// Zero-token pre-fetch from Kassir when user asks about city tickets/theaters
	ticketPrefetch := ""
	if allowed && looksLikeTicketOrEventQuery(userPrompt) {
		if city, ok := detectCityInText(userPrompt); ok {
			catKey := "theater"
			lowP := strings.ToLower(userPrompt)
			if strings.Contains(lowP, "концерт") {
				catKey = "concert"
			} else if strings.Contains(lowP, "дет") {
				catKey = "kids"
			} else if strings.Contains(lowP, "завтра") {
				catKey = "tomorrow"
			}
			maxPrice := 0
			for _, tok := range strings.Fields(userPrompt) {
				if v := parsePriceInt(tok); v >= 200 {
					maxPrice = v
					break
				}
			}
			if evs, srcURL, err := b.fetchKassirCityEvents(ctx, city.Slug, catKey, maxPrice, ""); err == nil && len(evs) > 0 {
				var lines []string
				for i, ev := range evs {
					if i >= 10 {
						break
					}
					lines = append(lines, fmt.Sprintf("- %s | %s | %s | от %d ₽ | %s", ev.Title, ev.Venue, ev.DateText, ev.PriceMin, ev.URL))
				}
				ticketPrefetch = fmt.Sprintf("\nСвежие данные с %s:\n%s", srcURL, strings.Join(lines, "\n"))
			}
		}
	}

	sys := fmt.Sprintf(
		"Ты — дружелюбный, точный и полезный личный ИИ-ассистент в Telegram.\n"+
			"Текущие дата и время: %s (МСК), завтра: %s.\n"+
			"У тебя НЕТ доступа к серверу VPS, SSH, файлам администратора и его личной почте — на запросы про админ-функции сервера вежливо отвечай, что это доступно только администратору.\n"+
			"НА ЛЮБЫЕ обычные и публичные вопросы (афиша, театры, билеты, цены, расписания, погода, новости, курсы, товары, маршруты, рецепты, учёба) ТЫ ОБЯЗАН отвечать по существу — при необходимости используй browser_search и приведённые данные.\n"+
			"Никогда не отвечай, что афиша/цены/спектакли «доступны только администратору».\n"+
			"Форматирование для Telegram на телефоне:\n"+
			"• НЕ используй markdown-таблицы с символами | (пиши списком с буллетами •).\n"+
			"• Указывай конкретные цены, даты, время, площадки и прямые ссылки.\n"+
			"• Отвечай на русском кратко и структурированно.",
		nowMSK.Format("02.01.2006 15:04 (Mon)"),
		tomorrowMSK.Format("02.01.2006"),
	)
	if sysExtra != "" {
		sys += "\n" + sysExtra
	}
	if ticketPrefetch != "" {
		sys += ticketPrefetch
	}

	msgs := []map[string]string{{"role": "system", "content": sys}}
	msgs = append(msgs, history...)
	msgs = append(msgs, map[string]string{"role": "user", "content": userPrompt})

	var candidates []groqCandidate
	if useSearch {
		candidates = []groqCandidate{
			{Model: "openai/gpt-oss-120b", UseSearch: true},
			{Model: "openai/gpt-oss-20b", UseSearch: true},
			{Model: "qwen/qwen3.8-27b", UseSearch: false},
			{Model: "openai/gpt-oss-20b", UseSearch: false},
		}
	} else {
		candidates = []groqCandidate{
			{Model: "openai/gpt-oss-20b", UseSearch: false},
			{Model: "qwen/qwen3.8-27b", UseSearch: false},
			{Model: "openai/gpt-oss-120b", UseSearch: false},
		}
	}
	return callGroqWithFallback(ctx, groqKey, candidates, msgs, 2000, 0.5)
}

var (
	reGroqCitation = regexp.MustCompile(`【[^】]*】`)
	reKassirCard   = regexp.MustCompile(`(?is)<div[^>]+class="[^"]*recommendation-item_text-block[^"]*"[^>]*>(.*?)</a>\s*(?:<!--\[-->\s*)*(<a[^>]+recommendation-item_venue[^>]*>.*?</a>)?`)
	rePriceVal     = regexp.MustCompile(`(?:от\s*)?(\d[\d\s\x{00a0}]{0,8})\s*(?:₽|руб\.?)`)
	reH2Title      = regexp.MustCompile(`(?is)<h2[^>]*>(.*?)</h2>`)
	reHrefMain     = regexp.MustCompile(`(?is)<a[^>]+href="([^"]+)"[^>]*>\s*<h2`)
	reTimeTag      = regexp.MustCompile(`(?is)<time[^>]*datetime="([^"]*)"[^>]*>(.*?)</time>`)
	reVenueTag     = regexp.MustCompile(`(?is)<a[^>]+recommendation-item_venue[^>]*>(.*?)</a>`)
	reHTMLTags     = regexp.MustCompile(`(?is)<[^>]+>`)
	reTitleTag     = regexp.MustCompile(`(?is)<title[^>]*>(.*?)</title>`)
	reSpaceRun     = regexp.MustCompile(`\s+`)
)

func stripTagsAndNorm(s string) string {
	s = hiddenHTML.ReplaceAllString(s, " ")
	s = reHTMLTags.ReplaceAllString(s, " ")
	s = html.UnescapeString(s)
	return strings.TrimSpace(reSpaceRun.ReplaceAllString(s, " "))
}

func parsePriceInt(raw string) int {
	clean := strings.Map(func(r rune) rune {
		if r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, raw)
	if clean == "" {
		return 0
	}
	v, _ := strconv.Atoi(clean)
	return v
}

func findCityBySlug(slug string) cityPreset {
	low := strings.ToLower(strings.TrimSpace(slug))
	for _, c := range kassirCities {
		if c.Slug == low || strings.EqualFold(c.Name, low) {
			return c
		}
	}
	return cityPreset{Slug: "kzn", Name: "Казань"}
}

func findCategoryByKey(key string) categoryPreset {
	low := strings.ToLower(strings.TrimSpace(key))
	for _, c := range kassirCategories {
		if c.Key == low {
			return c
		}
	}
	return kassirCategories[0]
}

// detectCityInText maps common Russian city names in natural user queries to Kassir slugs.
func detectCityInText(text string) (cityPreset, bool) {
	low := strings.ToLower(text)
	checks := []struct {
		needles []string
		slug    string
	}{
		{[]string{"казан"}, "kzn"},
		{[]string{"москв"}, "msk"},
		{[]string{"питер", "петербург", "спб"}, "spb"},
		{[]string{"екатеринбург", "екб"}, "ekb"},
		{[]string{"новосибирск", "нск"}, "nsk"},
		{[]string{"нижн", "новгород"}, "nn"},
		{[]string{"уф"}, "ufa"},
		{[]string{"самар"}, "smr"},
		{[]string{"сочи"}, "sochi"},
		{[]string{"краснодар"}, "krd"},
	}
	for _, ck := range checks {
		for _, n := range ck.needles {
			if strings.Contains(low, n) {
				return findCityBySlug(ck.slug), true
			}
		}
	}
	return cityPreset{}, false
}

func looksLikeTicketOrEventQuery(text string) bool {
	low := strings.ToLower(text)
	for _, kw := range []string{"театр", "спектакл", "билет", "афиш", "концерт", "выставк", "постановк", "балет", "опера", "стендап", "цирк"} {
		if strings.Contains(low, kw) {
			return true
		}
	}
	return false
}

// validatePublicMonitorURL ensures user-supplied URLs cannot hit localhost, Tailnet, or LAN IPs.
func validatePublicMonitorURL(rawURL string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return nil, fmt.Errorf("укажите корректный http/https адрес")
	}
	if u.User != nil {
		return nil, fmt.Errorf("ссылки с логином или паролем запрещены")
	}
	if allowPrivateMonitorURLs {
		return u, nil
	}
	host := strings.ToLower(u.Hostname())
	if host == "localhost" || strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".internal") || strings.HasSuffix(host, ".ts.net") {
		return nil, fmt.Errorf("внутренние адреса запрещены")
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		if !isPublicIP(ip) {
			return nil, fmt.Errorf("приватные IP-адреса запрещены")
		}
		return u, nil
	}
	ips, err := net.LookupIP(host)
	if err != nil || len(ips) == 0 {
		return nil, fmt.Errorf("не удалось определить IP домена %s", host)
	}
	for _, nip := range ips {
		addr, ok := netip.AddrFromSlice(nip)
		if !ok || !isPublicIP(addr.Unmap()) {
			return nil, fmt.Errorf("домен указывает на внутренний IP")
		}
	}
	return u, nil
}

func isPublicIP(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsGlobalUnicast() || ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
		return false
	}
	// Block CGNAT / Tailscale range 100.64.0.0/10
	cgnat := netip.MustParsePrefix("100.64.0.0/10")
	if cgnat.Contains(ip) {
		return false
	}
	return true
}

func safePublicHTTPClient() *http.Client {
	// Enforce the network boundary on the actual IP selected by the dialer,
	// including on redirects and after a DNS record changes.
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.DisableKeepAlives = true
	dialer := net.Dialer{Timeout: 10 * time.Second}
	dialer.ControlContext = func(ctx context.Context, network, address string, _ syscall.RawConn) error {
		if allowPrivateMonitorURLs {
			return nil
		}
		addr, err := netip.ParseAddrPort(address)
		if err != nil || !isPublicIP(addr.Addr()) {
			return fmt.Errorf("запрещён внутренний адрес")
		}
		return nil
	}
	transport.DialContext = dialer.DialContext
	return &http.Client{
		Transport: transport, Timeout: 15 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return fmt.Errorf("слишком много редиректов")
			}
			if _, err := validatePublicMonitorURL(req.URL.String()); err != nil {
				return err
			}
			return nil
		},
	}
}

func fetchHTMLText(ctx context.Context, targetURL string, enforcePublic bool) (string, int, error) {
	if enforcePublic {
		if _, err := validatePublicMonitorURL(targetURL); err != nil {
			return "", 0, err
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return "", 0, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 Chrome/124.0 Safari/537.36")
	req.Header.Set("Accept-Language", "ru-RU,ru;q=0.9,en;q=0.8")

	client := safePublicHTTPClient()
	resp, err := client.Do(req)
	if err != nil {
		return "", 0, err
	}
	defer resp.Body.Close()

	b, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return "", resp.StatusCode, err
	}
	return string(b), resp.StatusCode, nil
}

// fetchRenderedHTMLWithBloodBrowser renders a JS-heavy public URL via blood-browser CLI when plain HTTP is insufficient.
func fetchRenderedHTMLWithBloodBrowser(ctx context.Context, targetURL string, enforcePublic bool) (string, error) {
	if enforcePublic {
		// A browser can fetch subresources independently of the HTTP client's IP
		// policy. Require a separately isolated renderer before using this path.
		if os.Getenv("KARITA_ISOLATED_BROWSER") != "1" {
			return "", fmt.Errorf("изолированный браузер не настроен")
		}
		if _, err := validatePublicMonitorURL(targetURL); err != nil {
			return "", err
		}
	}
	binPath, err := exec.LookPath("blood-browser")
	if err != nil {
		return "", fmt.Errorf("blood-browser не установлен")
	}
	runCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	cmd := exec.CommandContext(runCtx, "/usr/bin/systemd-run", "--quiet", "--wait", "--collect", "--pipe", "--expand-environment=no",
		"-p", "DynamicUser=yes", "-p", "PrivateTmp=yes", "-p", "ProtectHome=yes", "-p", "ProtectSystem=strict", "-p", "NoNewPrivileges=yes",
		"-p", "PrivateDevices=yes", "-p", "ProtectProc=invisible", "-p", "InaccessiblePaths=/opt", "-p", "RestrictAddressFamilies=AF_INET AF_INET6",
		"-p", "MemoryMax=384M", "-p", "TasksMax=64", "-p", "RuntimeMaxSec=25",
		"-p", "IPAddressDeny=0.0.0.0/8 127.0.0.0/8 10.0.0.0/8 172.16.0.0/12 192.168.0.0/16 100.64.0.0/10 169.254.0.0/16 224.0.0.0/4 240.0.0.0/4 ::/0",
		"-p", "IPAddressAllow=127.0.0.53", "-E", "HOME=/tmp", binPath, "html", "--concurrency", "1", targetURL)
	cmd.Env = []string{"PATH=/usr/local/bin:/usr/bin:/bin"}
	buf := &boundedOutput{remaining: 2 << 20}
	cmd.Stdout = struct{ io.Writer }{buf}
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("blood-browser: %w", err)
	}
	return buf.String(), nil
}

func looksLikeEmptyJSApp(rawHTML string) bool {
	plain := stripTagsAndNorm(rawHTML)
	if len(plain) < 400 {
		return true
	}
	low := strings.ToLower(plain)
	return strings.Contains(low, "enable javascript") || strings.Contains(low, "включите javascript")
}

// parseKassirHTML extracts structured events and minimum prices from a Kassir listing page.
func parseKassirHTML(rawHTML, hostRoot string) []kassirEvent {
	blocks := strings.Split(rawHTML, `recommendation-item_text-block`)
	if len(blocks) <= 1 {
		return nil
	}
	seen := make(map[string]bool)
	var out []kassirEvent

	for _, blk := range blocks[1:] {
		if len(blk) > 6000 {
			blk = blk[:6000]
		}
		mHref := reHrefMain.FindStringSubmatch(blk)
		mTitle := reH2Title.FindStringSubmatch(blk)
		if len(mHref) < 2 || len(mTitle) < 2 {
			continue
		}
		href := strings.TrimSpace(mHref[1])
		title := stripTagsAndNorm(mTitle[1])
		if href == "" || title == "" {
			continue
		}
		fullURL := href
		if strings.HasPrefix(href, "//") {
			fullURL = "https:" + href
		} else if strings.HasPrefix(href, "/") {
			fullURL = strings.TrimRight(hostRoot, "/") + href
		}
		if seen[fullURL] {
			continue
		}
		seen[fullURL] = true

		// Price appears before <h2 ...> inside the badge
		headPart := blk
		if idx := strings.Index(blk, "<h2"); idx > 0 {
			headPart = blk[:idx]
		}
		headText := stripTagsAndNorm(headPart)
		minPrice := 0
		if pm := rePriceVal.FindStringSubmatch(headText); len(pm) > 1 {
			minPrice = parsePriceInt(pm[1])
		}

		dateISO, dateTxt := "", ""
		if tm := reTimeTag.FindStringSubmatch(blk); len(tm) > 2 {
			dateISO = strings.TrimSpace(tm[1])
			dateTxt = stripTagsAndNorm(tm[2])
		}
		venue := ""
		if vm := reVenueTag.FindStringSubmatch(blk); len(vm) > 1 {
			venue = stripTagsAndNorm(vm[1])
		}

		out = append(out, kassirEvent{
			Title:    title,
			Venue:    venue,
			DateText: dateTxt,
			DateISO:  dateISO,
			PriceMin: minPrice,
			URL:      fullURL,
		})
	}
	return out
}

func filterKassirEvents(events []kassirEvent, maxPrice int, keyword string) []kassirEvent {
	kw := strings.ToLower(strings.TrimSpace(keyword))
	var out []kassirEvent
	for _, ev := range events {
		if maxPrice > 0 {
			if ev.PriceMin == 0 || ev.PriceMin > maxPrice {
				continue
			}
		}
		if kw != "" {
			hay := strings.ToLower(ev.Title + " " + ev.Venue + " " + ev.DateText)
			if !strings.Contains(hay, kw) {
				continue
			}
		}
		out = append(out, ev)
	}
	sort.Slice(out, func(i, j int) bool {
		pi, pj := out[i].PriceMin, out[j].PriceMin
		if pi == 0 {
			pi = 1 << 30
		}
		if pj == 0 {
			pj = 1 << 30
		}
		if pi != pj {
			return pi < pj
		}
		return out[i].Title < out[j].Title
	})
	return out
}

func (b *Bot) fetchKassirCityEvents(ctx context.Context, citySlug, catKey string, maxPrice int, keyword string) ([]kassirEvent, string, error) {
	city := findCityBySlug(citySlug)
	cat := findCategoryByKey(catKey)
	hostRoot := fmt.Sprintf("https://%s.kassir.ru", city.Slug)
	targetURL := fmt.Sprintf(kassirBaseFmt, city.Slug, cat.Path)

	raw, code, err := fetchHTMLText(ctx, targetURL, false)
	if err != nil {
		return nil, targetURL, err
	}
	if code != http.StatusOK {
		return nil, targetURL, fmt.Errorf("Kassir HTTP %d", code)
	}
	all := b.events(ctx, raw, hostRoot)
	return filterKassirEvents(all, maxPrice, keyword), targetURL, nil
}

var reSessionLine = regexp.MustCompile(`\d{1,2}\s+(?:января|февраля|марта|апреля|мая|июня|июля|августа|сентября|октября|ноября|декабря)[^₽\n]{0,70}\d[\d\s\x{00a0}]{0,6}\s*₽`)

// inspectPageSnapshot extracts availability, minimum price, and sessions from any public URL.
func inspectPageSnapshot(rawHTML string, statusCode int) pageSnapshot {
	snap := pageSnapshot{}
	low := strings.ToLower(rawHTML)
	if statusCode == 403 || statusCode == 429 || strings.Contains(low, "captcha") || strings.Contains(low, "verify you are human") || strings.Contains(low, "ddos-guard") {
		snap.Blocked = true
		snap.Status = fmt.Sprintf("Защита сайта / CAPTCHA (HTTP %d)", statusCode)
		return snap
	}
	if statusCode < 200 || statusCode >= 300 {
		snap.Blocked = true
		snap.Status = fmt.Sprintf("Сайт вернул HTTP %d. Наличие не подтверждено.", statusCode)
		return snap
	}
	if tm := reTitleTag.FindStringSubmatch(rawHTML); len(tm) > 1 {
		snap.Title = stripTagsAndNorm(tm[1])
	}
	plain := stripTagsAndNorm(rawHTML)
	lowPlain := strings.ToLower(plain)

	var prices []int
	for _, m := range rePriceVal.FindAllStringSubmatch(plain, 80) {
		v := parsePriceInt(m[1])
		if v >= 50 && v <= 500000 {
			prices = append(prices, v)
		}
	}
	structured, stock := structuredOffers(rawHTML)
	if len(structured) > 0 || (stock != nil && !*stock) {
		prices = structured
	}
	sort.Ints(prices)
	if len(prices) > 0 {
		snap.MinPrice = prices[0]
		snap.Prices = prices
	}

	soldOut := strings.Contains(lowPlain, "билетов нет") || strings.Contains(lowPlain, "билеты распроданы") || strings.Contains(lowPlain, "нет в наличии")
	snap.Available = (len(prices) > 0 && !soldOut) || strings.Contains(lowPlain, "купить билет")
	if soldOut {
		snap.Available = false
	}
	if stock != nil {
		snap.Available = *stock
	}

	seenSess := make(map[string]bool)
	for _, sm := range reSessionLine.FindAllString(plain, 10) {
		clean := strings.TrimSpace(reSpaceRun.ReplaceAllString(sm, " "))
		if !seenSess[clean] {
			seenSess[clean] = true
			snap.Sessions = append(snap.Sessions, clean)
		}
	}

	sum := sha256.Sum256([]byte(fmt.Sprintf("%v|%d|%s", snap.Available, snap.MinPrice, strings.Join(snap.Sessions, ";"))))
	snap.Digest = hex.EncodeToString(sum[:8])
	if snap.Available {
		if snap.MinPrice > 0 {
			snap.Status = fmt.Sprintf("В наличии, от %d ₽", snap.MinPrice)
		} else {
			snap.Status = "В наличии"
		}
	} else {
		snap.Status = "Билетов нет / цены не найдены"
	}
	return snap
}

func formatKassirEventsMessage(city cityPreset, cat categoryPreset, maxPrice int, sourceURL string, events []kassirEvent) string {
	var sb strings.Builder
	priceHdr := "любая цена"
	if maxPrice > 0 {
		priceHdr = fmt.Sprintf("до %d ₽", maxPrice)
	}
	sb.WriteString(fmt.Sprintf("🎟 <b>%s • %s (%s)</b>\n", html.EscapeString(city.Name), html.EscapeString(cat.Label), html.EscapeString(priceHdr)))
	if len(events) == 0 {
		sb.WriteString("\n<i>На Kassir.ru подходящих событий под этот фильтр сейчас не найдено.</i>\n")
		sb.WriteString(fmt.Sprintf("🔗 %s", html.EscapeString(sourceURL)))
		return sb.String()
	}

	limit := len(events)
	if limit > 12 {
		limit = 12
	}
	sb.WriteString(fmt.Sprintf("<i>Найдено: %d (показаны самые доступные)</i>\n\n", len(events)))
	for i := 0; i < limit; i++ {
		ev := events[i]
		priceStr := "цена не указана"
		if ev.PriceMin > 0 {
			priceStr = fmt.Sprintf("от <b>%d ₽</b>", ev.PriceMin)
		}
		meta := ev.DateText
		if ev.Venue != "" {
			if meta != "" {
				meta += " • " + ev.Venue
			} else {
				meta = ev.Venue
			}
		}
		sb.WriteString(fmt.Sprintf("• <b>%s</b> — %s\n", html.EscapeString(ev.Title), priceStr))
		if meta != "" {
			sb.WriteString(fmt.Sprintf("  <i>%s</i>\n", html.EscapeString(meta)))
		}
		sb.WriteString(fmt.Sprintf("  🔗 %s\n", html.EscapeString(ev.URL)))
	}
	return sb.String()
}

func (b *Bot) executeMonitorCheck(ctx context.Context, m *webMonitor, forceReport bool) (string, webMonitor) {
	updated := *m
	switch m.Kind {
	case "tickets":
		events, srcURL, err := b.fetchKassirCityEvents(ctx, m.CitySlug, m.Category, m.MaxPrice, m.Keyword)
		if err != nil {
			updated.LastStatus = "Ошибка: " + err.Error()
			if forceReport {
				return fmt.Sprintf("⚠️ Не удалось проверить билеты (%s): <code>%s</code>", html.EscapeString(m.CityName), html.EscapeString(err.Error())), updated
			}
			return "", updated
		}
		seenMap := make(map[string]bool)
		for _, k := range m.SeenKeys {
			seenMap[k] = true
		}
		var newOnes []kassirEvent
		var curKeys []string
		for _, ev := range events {
			key := fmt.Sprintf("%s|%d", ev.URL, ev.PriceMin)
			curKeys = append(curKeys, key)
			if !seenMap[key] {
				newOnes = append(newOnes, ev)
			}
		}
		if len(curKeys) > 100 {
			curKeys = curKeys[:100]
		}
		updated.SeenKeys = curKeys
		updated.LastStatus = fmt.Sprintf("Найдено %d (новых: %d)", len(events), len(newOnes))
		if len(events) > 0 && events[0].PriceMin > 0 {
			updated.LastMinPrice = events[0].PriceMin
		}

		city := findCityBySlug(m.CitySlug)
		cat := findCategoryByKey(m.Category)
		if !forceReport && len(newOnes) == 0 && len(seenMap) > 0 {
			return "", updated
		}
		show := events
		header := "🔔 <b>Ежедневный отчёт по дешёвым билетам</b>\n"
		if !forceReport && len(newOnes) > 0 && len(seenMap) > 0 {
			show = newOnes
			header = "🆕 <b>Появились новые недорогие билеты!</b>\n"
		}
		if len(show) == 0 && !forceReport {
			return "", updated
		}
		return header + formatKassirEventsMessage(city, cat, m.MaxPrice, srcURL, show), updated

	case "url":
		raw, code, err := fetchHTMLText(ctx, m.TargetURL, true)
		if err != nil {
			updated.LastStatus = "Ошибка: " + err.Error()
			if forceReport {
				return fmt.Sprintf("⚠️ Ошибка проверки ссылки: <code>%s</code>", html.EscapeString(err.Error())), updated
			}
			return "", updated
		}
		snap := b.page(ctx, m.UserID, raw, code)
		// Fallback to headless blood-browser if plain HTTP returned a JS shell without prices/content
		if !snap.Blocked && len(snap.Prices) == 0 && (!snap.Available || looksLikeEmptyJSApp(raw)) {
			if rendered, rErr := fetchRenderedHTMLWithBloodBrowser(ctx, m.TargetURL, true); rErr == nil && len(rendered) > 0 {
				rSnap := b.page(ctx, m.UserID, rendered, http.StatusOK)
				if !rSnap.Blocked && (rSnap.Available || len(rSnap.Prices) > len(snap.Prices) || len(rSnap.Sessions) > len(snap.Sessions)) {
					snap = rSnap
				}
			}
		}
		updated.LastStatus = snap.Status
		if snap.Blocked {
			if forceReport {
				return fmt.Sprintf("⚠️ %s\n🔗 %s", html.EscapeString(snap.Status), html.EscapeString(m.TargetURL)), updated
			}
			return "", updated
		}

		updated.LastDigest = snap.Digest
		avail := snap.Available
		updated.LastAvailable = &avail
		if snap.MinPrice > 0 {
			updated.LastMinPrice = snap.MinPrice
		}
		appeared := (m.LastAvailable != nil && !*m.LastAvailable && snap.Available)
		priceDropped := (snap.Available && m.LastMinPrice > 0 && snap.MinPrice > 0 && snap.MinPrice < m.LastMinPrice)
		underThreshold := (m.MaxPrice > 0 && snap.Available && snap.MinPrice > 0 && snap.MinPrice <= m.MaxPrice && (m.LastMinPrice == 0 || snap.MinPrice < m.LastMinPrice || (m.LastAvailable != nil && !*m.LastAvailable)))

		if !forceReport && !appeared && !priceDropped && !underThreshold {
			return "", updated
		}
		badge := "🔎 <b>Состояние страницы</b>"
		if appeared {
			badge = "🎉 <b>Появились билеты (возможно отказные)!</b>"
		} else if priceDropped || underThreshold {
			badge = "📉 <b>Цена снизилась / подходит под лимит!</b>"
		}
		var sb strings.Builder
		sb.WriteString(badge + "\n\n")
		if snap.Title != "" {
			sb.WriteString(fmt.Sprintf("• <b>Страница:</b> %s\n", html.EscapeString(snap.Title)))
		}
		sb.WriteString(fmt.Sprintf("• <b>Статус:</b> %s\n", html.EscapeString(snap.Status)))
		if m.MaxPrice > 0 {
			sb.WriteString(fmt.Sprintf("• <b>Ваш порог:</b> до %d ₽\n", m.MaxPrice))
		}
		for i, sess := range snap.Sessions {
			if i >= 4 {
				break
			}
			sb.WriteString(fmt.Sprintf("  — %s\n", html.EscapeString(sess)))
		}
		sb.WriteString(fmt.Sprintf("\n🔗 %s", html.EscapeString(m.TargetURL)))
		return sb.String(), updated

	case "web":
		ans, err := b.runGroqWebSearch(ctx, nil, m.Query, "Пользователь подписан на ежедневный мониторинг по этому запросу. Дай краткую свежую сводку на сегодня с ценами, датами и ссылками.", true)
		if err != nil {
			updated.LastStatus = "Ошибка поиска: " + err.Error()
			if forceReport {
				return "⚠️ Не удалось выполнить веб-мониторинг: " + html.EscapeString(err.Error()), updated
			}
			return "", updated
		}
		updated.LastStatus = "Сводка отправлена"
		formatted := formatter.ConvertMarkdownToTelegramHTML(ans)
		return fmt.Sprintf("📰 <b>Ежедневная сводка по запросу:</b> <i>%s</i>\n\n%s", html.EscapeString(m.Query), formatted.HTMLText), updated
	}
	return "", updated
}

// showParserMonitorHome renders the main Search & Ticket Monitoring hub for users and admin.
func (b *Bot) showParserMonitorHome(chatID, userID int64, editMsgID int) {
	monitors := b.listUserMonitors(userID)
	activeCount := 0
	for _, m := range monitors {
		if m.Enabled {
			activeCount++
		}
	}

	if !b.toolAllowed(chatID, userID, "pm_home") {
		b.sendText(chatID, closedText)
		return
	}
	b.clearUserPending(userID)
	b.setDraft(userID, nil)
	if b.isStudioActive(userID) {
		b.setStudioActive(userID, false)
	}
	txt := "<b>Поиск и билеты</b>\n\nРазово проверьте цены по ссылке или выберите город и бюджет."
	rows := []buttons{row(btn("Проверить сайт", "pm_ask_parse"), btn("Афиша", "pm_find_city")), row(btn("Поиск в интернете", "pm_ask_web"))}
	if b.monitorsInvalid {
		txt += "\n\nПодписки временно недоступны. Сохранённые данные защищены от перезаписи."
	} else if b.monitorAllowed(userID) {
		txt += fmt.Sprintf("\n\n<b>Подписки</b>   ·   %d активны   ·   %d на паузе\nСообщу, когда появятся билеты или снизится цена.", activeCount, len(monitors)-activeCount)
		rows = append(rows, row(btn("＋ По ссылке", "pm_new_url"), btn("＋ По городу", "pm_mon_city")), row(btn("＋ По запросу", "pm_new_web"), btn(fmt.Sprintf("Мои · %d", len(monitors)), "pm_list")))
	}
	if b.auth.IsAdmin(userID) {
		rows = append(rows, row(btn("‹ В меню", "menu_main")))
	}
	b.card(chatID, editMsgID, txt, rows...)
}

func (b *Bot) showCitySelection(chatID, userID int64, flow string, editMsgID int) {
	b.setDraft(userID, &monitorWizardDraft{Flow: flow, TimeMSK: "09:00"})
	title := "🎭 <b>Выберите город для поиска билетов:</b>"
	if flow == "monitor" {
		title = "🔔 <b>Шаг 1/4: Выберите город для ежедневного мониторинга билетов</b>"
	}
	var rows [][]tgbotapi.InlineKeyboardButton
	for i := 0; i < len(kassirCities); i += 2 {
		c1 := kassirCities[i]
		row := []tgbotapi.InlineKeyboardButton{
			tgbotapi.NewInlineKeyboardButtonData(c1.Name, "pm_city:"+c1.Slug),
		}
		if i+1 < len(kassirCities) {
			c2 := kassirCities[i+1]
			row = append(row, tgbotapi.NewInlineKeyboardButtonData(c2.Name, "pm_city:"+c2.Slug))
		}
		rows = append(rows, row)
	}
	rows = append(rows, tgbotapi.NewInlineKeyboardRow(
		tgbotapi.NewInlineKeyboardButtonData("🌍 Другой город (ввести)", "pm_city_other"),
		tgbotapi.NewInlineKeyboardButtonData("🔙 Назад", "pm_home"),
	))
	markup := tgbotapi.NewInlineKeyboardMarkup(rows...)
	b.editOrSendMarkup(chatID, editMsgID, title, markup)
}

func (b *Bot) showCategorySelection(chatID, userID int64, editMsgID int) {
	d := b.getDraft(userID)
	if d == nil {
		b.showParserMonitorHome(chatID, userID, editMsgID)
		return
	}
	title := fmt.Sprintf("🎭 <b>Город: %s — выберите раздел:</b>", html.EscapeString(d.CityName))
	if d.Flow == "monitor" {
		title = fmt.Sprintf("🔔 <b>Шаг 2/4 (%s): Выберите категорию</b>", html.EscapeString(d.CityName))
	}
	var rows [][]tgbotapi.InlineKeyboardButton
	for i := 0; i < len(kassirCategories); i += 2 {
		k1 := kassirCategories[i]
		row := []tgbotapi.InlineKeyboardButton{
			tgbotapi.NewInlineKeyboardButtonData(k1.Label, "pm_cat:"+k1.Key),
		}
		if i+1 < len(kassirCategories) {
			k2 := kassirCategories[i+1]
			row = append(row, tgbotapi.NewInlineKeyboardButtonData(k2.Label, "pm_cat:"+k2.Key))
		}
		rows = append(rows, row)
	}
	rows = append(rows, tgbotapi.NewInlineKeyboardRow(
		tgbotapi.NewInlineKeyboardButtonData("🔙 К городам", "pm_back_city"),
	))
	b.editOrSendMarkup(chatID, editMsgID, title, tgbotapi.NewInlineKeyboardMarkup(rows...))
}

func (b *Bot) showPriceSelection(chatID, userID int64, editMsgID int) {
	d := b.getDraft(userID)
	if d == nil {
		b.showParserMonitorHome(chatID, userID, editMsgID)
		return
	}
	cat := findCategoryByKey(d.Category)
	title := fmt.Sprintf("💰 <b>%s • %s — выберите максимальную цену билета:</b>", html.EscapeString(d.CityName), html.EscapeString(cat.Label))
	if d.Flow == "monitor" {
		title = fmt.Sprintf("🔔 <b>Шаг 3/4 (%s • %s): Лимит цены</b>", html.EscapeString(d.CityName), html.EscapeString(cat.Label))
	}
	markup := tgbotapi.NewInlineKeyboardMarkup(
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("До 1 000 ₽", "pm_price:1000"),
			tgbotapi.NewInlineKeyboardButtonData("До 1 500 ₽", "pm_price:1500"),
		),
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("До 2 000 ₽", "pm_price:2000"),
			tgbotapi.NewInlineKeyboardButtonData("До 3 000 ₽", "pm_price:3000"),
		),
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("Любая цена", "pm_price:0"),
			tgbotapi.NewInlineKeyboardButtonData("✏️ Своя сумма", "pm_price_custom"),
		),
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("🔙 Назад", "pm_back_cat"),
		),
	)
	b.editOrSendMarkup(chatID, editMsgID, title, markup)
}

func (b *Bot) showMonitorScheduleSelection(chatID, userID int64, editMsgID int) {
	d := b.getDraft(userID)
	if d == nil {
		b.showParserMonitorHome(chatID, userID, editMsgID)
		return
	}
	title := fmt.Sprintf("⏰ <b>Шаг 4/4 (%s, до %d ₽): Когда присылать уведомления?</b>", html.EscapeString(d.CityName), d.MaxPrice)
	if d.MaxPrice == 0 {
		title = fmt.Sprintf("⏰ <b>Шаг 4/4 (%s, любая цена): Когда присылать уведомления?</b>", html.EscapeString(d.CityName))
	}
	markup := tgbotapi.NewInlineKeyboardMarkup(
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("🌅 Ежедневно в 09:00 МСК", "pm_sched:daily:09:00"),
			tgbotapi.NewInlineKeyboardButtonData("☀️ Ежедневно в 12:00 МСК", "pm_sched:daily:12:00"),
		),
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("🌆 Ежедневно в 19:00 МСК", "pm_sched:daily:19:00"),
			tgbotapi.NewInlineKeyboardButtonData("⚡ Каждые 2 часа (новинки)", "pm_sched:interval:120"),
		),
	)
	b.editOrSendMarkup(chatID, editMsgID, title, markup)
}

func (b *Bot) editOrSendMarkup(chatID int64, editMsgID int, text string, markup tgbotapi.InlineKeyboardMarkup) {
	if editMsgID > 0 {
		edit := tgbotapi.NewEditMessageText(chatID, editMsgID, text)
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

func (b *Bot) showUserMonitorsList(chatID, userID int64, editMsgID int) {
	monitors := b.listUserMonitors(userID)
	if len(monitors) == 0 {
		markup := tgbotapi.NewInlineKeyboardMarkup(
			tgbotapi.NewInlineKeyboardRow(
				tgbotapi.NewInlineKeyboardButtonData("🔔 Создать монитор билетов", "pm_mon_city"),
				tgbotapi.NewInlineKeyboardButtonData("🎟 По ссылке", "pm_new_url"),
			),
			tgbotapi.NewInlineKeyboardRow(
				tgbotapi.NewInlineKeyboardButtonData("🔙 Назад", "pm_home"),
			),
		)
		b.editOrSendMarkup(chatID, editMsgID, "📋 <b>У вас пока нет активных подписок.</b>\nСоздайте ежедневный поиск дешёвых билетов или ловец отказных билетов по ссылке!", markup)
		return
	}

	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("📋 <b>Ваши мониторы и подписки (%d):</b>\n\n", len(monitors)))
	var rows [][]tgbotapi.InlineKeyboardButton
	for _, m := range monitors {
		stIcon := "🔔"
		if !m.Enabled {
			stIcon = "⏸"
		}
		desc := m.Query
		if m.Kind == "tickets" {
			cat := findCategoryByKey(m.Category)
			price := "любая цена"
			if m.MaxPrice > 0 {
				price = fmt.Sprintf("до %d ₽", m.MaxPrice)
			}
			desc = fmt.Sprintf("%s • %s (%s)", m.CityName, cat.Label, price)
		} else if m.Kind == "url" {
			desc = "URL: " + m.TargetURL
			if len(desc) > 45 {
				desc = desc[:42] + "..."
			}
		}
		sched := "ежедневно в " + m.TimeMSK + " МСК"
		if m.ScheduleMode == "interval" {
			sched = fmt.Sprintf("каждые %d мин", m.IntervalMin)
		}
		sb.WriteString(fmt.Sprintf("%s <b>%s</b>\n   └ <i>%s</i>", stIcon, html.EscapeString(desc), html.EscapeString(sched)))
		if m.LastStatus != "" {
			sb.WriteString(fmt.Sprintf(" • %s", html.EscapeString(m.LastStatus)))
		}
		sb.WriteString("\n\n")

		togLabel := "⏸ Пауза"
		if !m.Enabled {
			togLabel = "▶️ Вкл"
		}
		rows = append(rows, tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("🔎 Проверить", "pm_run:"+m.ID),
			tgbotapi.NewInlineKeyboardButtonData(togLabel, "pm_tog:"+m.ID),
			tgbotapi.NewInlineKeyboardButtonData("🗑 Удалить", "pm_del:"+m.ID),
		))
	}
	rows = append(rows, tgbotapi.NewInlineKeyboardRow(
		tgbotapi.NewInlineKeyboardButtonData("➕ Новый монитор", "pm_mon_city"),
		tgbotapi.NewInlineKeyboardButtonData("🔙 Меню", "pm_home"),
	))
	b.editOrSendMarkup(chatID, editMsgID, sb.String(), tgbotapi.NewInlineKeyboardMarkup(rows...))
}

func (b *Bot) handleParserMonitorCallback(cb *tgbotapi.CallbackQuery, answerCb func(string, bool)) bool {
	data := cb.Data
	if !strings.HasPrefix(data, "pm_") {
		return false
	}
	userID := cb.From.ID
	chatID := cb.Message.Chat.ID
	msgID := cb.Message.MessageID

	if !b.toolAllowed(chatID, userID, data) {
		answerCb(closedText, true)
		return true
	}

	switch {
	case data == "pm_home":
		answerCb("", false)
		b.showParserMonitorHome(chatID, userID, msgID)
		return true

	case strings.HasPrefix(data, "pm_follow:"):
		d := b.getDraft(userID)
		if d == nil || d.Reference == "" || d.Reference != strings.TrimPrefix(data, "pm_follow:") || time.Now().After(d.ValidUntil) {
			answerCb("Ссылка устарела. Проверьте страницу ещё раз.", true)
			return true
		}
		answerCb("", false)
		b.subscribePage(chatID, userID, d.ParsedURL, 0)
		return true
	case data == "pm_ask_web":
		answerCb("", false)
		b.promptUserInput(chatID, userID, "pm_web_search", "🌐 <b>Что найти в интернете?</b>\nНапишите вопрос или запрос (например: <i>постановки театров Казани на завтра до 2000 рублей</i> или <i>расписание Сапсана на завтра</i>).")
		return true

	case data == "pm_ask_parse":
		answerCb("", false)
		b.promptUserInput(chatID, userID, "pm_parse_url", "<b>Проверить сайт</b>\nПришлите общедоступную ссылку. Я проверю стоимость, даты и наличие. После проверки можно включить уведомления одним нажатием.")
		return true

	case data == "pm_find_city":
		answerCb("", false)
		b.showCitySelection(chatID, userID, "search", msgID)
		return true

	case data == "pm_mon_city":
		answerCb("", false)
		b.showCitySelection(chatID, userID, "monitor", msgID)
		return true

	case data == "pm_back_city":
		answerCb("", false)
		flow := "search"
		if d := b.getDraft(userID); d != nil && d.Flow != "" {
			flow = d.Flow
		}
		b.showCitySelection(chatID, userID, flow, msgID)
		return true

	case data == "pm_back_cat":
		answerCb("", false)
		b.showCategorySelection(chatID, userID, msgID)
		return true

	case data == "pm_city_other":
		answerCb("", false)
		b.promptUserInput(chatID, userID, "pm_city_other", "🌍 <b>Напишите название города</b> (и что именно ищете — например: <i>Тюмень театры до 2000 рублей</i>):")
		return true

	case strings.HasPrefix(data, "pm_city:"):
		slug := strings.TrimPrefix(data, "pm_city:")
		city := findCityBySlug(slug)
		d := b.getDraft(userID)
		if d == nil {
			d = &monitorWizardDraft{Flow: "search", TimeMSK: "09:00"}
		}
		d.CitySlug = city.Slug
		d.CityName = city.Name
		b.setDraft(userID, d)
		answerCb(city.Name, false)
		b.showCategorySelection(chatID, userID, msgID)
		return true

	case strings.HasPrefix(data, "pm_cat:"):
		catKey := strings.TrimPrefix(data, "pm_cat:")
		d := b.getDraft(userID)
		if d == nil {
			b.showParserMonitorHome(chatID, userID, msgID)
			return true
		}
		d.Category = catKey
		b.setDraft(userID, d)
		answerCb("", false)
		b.showPriceSelection(chatID, userID, msgID)
		return true

	case data == "pm_price_custom":
		answerCb("", false)
		b.promptUserInput(chatID, userID, "pm_price_custom", "💰 <b>Напишите максимальную цену в рублях числом</b> (например: <code>2500</code>):")
		return true

	case strings.HasPrefix(data, "pm_price:"):
		val, _ := strconv.Atoi(strings.TrimPrefix(data, "pm_price:"))
		d := b.getDraft(userID)
		if d == nil {
			b.showParserMonitorHome(chatID, userID, msgID)
			return true
		}
		d.MaxPrice = val
		b.setDraft(userID, d)
		answerCb("", false)
		if d.Flow == "monitor" {
			b.showMonitorScheduleSelection(chatID, userID, msgID)
		} else {
			b.runInstantTicketSearch(chatID, d.CitySlug, d.Category, d.MaxPrice, "", msgID)
		}
		return true

	case strings.HasPrefix(data, "pm_sched:"):
		parts := strings.SplitN(strings.TrimPrefix(data, "pm_sched:"), ":", 2)
		d := b.getDraft(userID)
		if d == nil || len(parts) < 2 {
			b.showParserMonitorHome(chatID, userID, msgID)
			return true
		}
		mode := parts[0]
		arg := parts[1]
		timeMSK := "09:00"
		ivMin := 0
		if mode == "interval" {
			ivMin, _ = strconv.Atoi(arg)
			if ivMin <= 0 {
				ivMin = 120
			}
		} else {
			timeMSK = arg
		}
		m := b.createTicketMonitor(chatID, userID, d.CitySlug, d.Category, d.MaxPrice, d.Keyword, mode, timeMSK, ivMin)
		answerCb("Монитор создан!", false)
		b.sendText(chatID, fmt.Sprintf("✅ <b>Монитор билетов подключён!</b> (%s)\nЗапускаю первую проверку прямо сейчас...", html.EscapeString(m.CityName)))
		b.runMonitorNowAsync(chatID, m)
		return true

	case data == "pm_new_url":
		answerCb("", false)
		b.promptUserInput(chatID, userID, "pm_new_url", "🎟 <b>Пришлите ссылку на страницу спектакля/события или товара</b> (например, с kassir.ru).\n\nМожно сразу через пробел указать лимит цены в рублях, например:\n<code>https://kzn.kassir.ru/... 2000</code>\n\nБот будет проверять каждый час и сразу пришлёт уведомление, если появятся отказные билеты или снизится цена.")
		return true

	case data == "pm_new_web":
		answerCb("", false)
		b.promptUserInput(chatID, userID, "pm_new_web", "📰 <b>Какой ежедневный поиск в интернете настроить?</b>\nНапишите запрос (будем присылать свежую сводку каждый день в 09:00 МСК).\n\n<i>Например: дешевые спектакли и концерты Казань на выходные до 1500 рублей</i>")
		return true

	case data == "pm_list":
		answerCb("", false)
		b.showUserMonitorsList(chatID, userID, msgID)
		return true

	case strings.HasPrefix(data, "pm_run:"):
		id := strings.TrimPrefix(data, "pm_run:")
		m := b.findUserMonitor(userID, id)
		if m == nil {
			answerCb("Монитор не найден", true)
			return true
		}
		answerCb("Проверяю...", false)
		b.runMonitorNowAsync(chatID, m)
		return true

	case strings.HasPrefix(data, "pm_tog:"):
		id := strings.TrimPrefix(data, "pm_tog:")
		b.loadMonitors()
		b.monitorsMu.Lock()
		if m, ok := b.monitors[id]; ok && m != nil && m.UserID == userID {
			m.Enabled = !m.Enabled
			b.saveMonitorsLocked()
		}
		b.monitorsMu.Unlock()
		answerCb("Статус обновлён", false)
		b.showUserMonitorsList(chatID, userID, msgID)
		return true

	case strings.HasPrefix(data, "pm_del:"):
		id := strings.TrimPrefix(data, "pm_del:")
		b.loadMonitors()
		b.monitorsMu.Lock()
		if m, ok := b.monitors[id]; ok && m != nil && m.UserID == userID {
			delete(b.monitors, id)
			b.saveMonitorsLocked()
		}
		b.monitorsMu.Unlock()
		answerCb("Удалено", false)
		b.showUserMonitorsList(chatID, userID, msgID)
		return true
	}
	return false
}

func (b *Bot) findUserMonitor(userID int64, id string) *webMonitor {
	b.loadMonitors()
	b.monitorsMu.Lock()
	defer b.monitorsMu.Unlock()
	if m, ok := b.monitors[id]; ok && m != nil && m.UserID == userID {
		cp := *m
		return &cp
	}
	return nil
}

func (b *Bot) createTicketMonitor(chatID, userID int64, citySlug, catKey string, maxPrice int, keyword, mode, timeMSK string, intervalMin int) *webMonitor {
	b.loadMonitors()
	city := findCityBySlug(citySlug)
	id := fmt.Sprintf("m%d", time.Now().UnixNano())
	m := &webMonitor{
		ID:           id,
		UserID:       userID,
		ChatID:       chatID,
		Kind:         "tickets",
		Enabled:      true,
		CitySlug:     city.Slug,
		CityName:     city.Name,
		Category:     catKey,
		Keyword:      keyword,
		MaxPrice:     maxPrice,
		ScheduleMode: mode,
		TimeMSK:      timeMSK,
		IntervalMin:  intervalMin,
		CreatedAt:    time.Now(),
	}
	b.monitorsMu.Lock()
	stored := *m
	b.monitors[id] = &stored
	b.saveMonitorsLocked()
	b.monitorsMu.Unlock()
	cp := *m
	return &cp
}

func (b *Bot) runMonitorNowAsync(chatID int64, m *webMonitor) {
	if m == nil || chatID != m.UserID || !b.monitorAllowed(m.UserID) {
		return
	}
	go func() {
		var outMsg string
		b.runWithLiveTimer(chatID, 0, "🔎 Проверяю сайт и цены...", func(updateLabel func(string)) {
			ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
			defer cancel()
			msg, updated := b.executeMonitorCheck(ctx, m, true)
			outMsg = msg
			b.monitorsMu.Lock()
			if cur, ok := b.monitors[m.ID]; ok && cur != nil {
				cur.LastCheckAt = time.Now()
				cur.LastStatus = updated.LastStatus
				cur.LastMinPrice = updated.LastMinPrice
				cur.LastAvailable = updated.LastAvailable
				cur.LastDigest = updated.LastDigest
				if len(updated.SeenKeys) > 0 {
					cur.SeenKeys = updated.SeenKeys
				}
				b.saveMonitorsLocked()
			}
			b.monitorsMu.Unlock()
		})
		if outMsg != "" && b.monitorAllowed(m.UserID) && b.findUserMonitor(m.UserID, m.ID) != nil {
			b.sendHTMLChunked(chatID, outMsg, nil, 0)
		}
	}()
}

func (b *Bot) runInstantTicketSearch(chatID int64, citySlug, catKey string, maxPrice int, keyword string, replyToMsgID int) {
	city := findCityBySlug(citySlug)
	cat := findCategoryByKey(catKey)
	var outHTML string

	b.runWithLiveTimer(chatID, replyToMsgID, fmt.Sprintf("🎭 Ищу билеты (%s • %s)...", city.Name, cat.Label), func(updateLabel func(string)) {
		ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
		defer cancel()
		events, srcURL, err := b.fetchKassirCityEvents(ctx, city.Slug, cat.Key, maxPrice, keyword)
		if err != nil {
			// Fallback gracefully to Groq browser_search if direct parser errors
			q := fmt.Sprintf("Покажи актуальную афишу (%s) в городе %s с ценами", cat.Label, city.Name)
			if maxPrice > 0 {
				q += fmt.Sprintf(" до %d рублей", maxPrice)
			}
			ans, wErr := b.runGroqWebSearch(ctx, nil, q, "", true)
			if wErr != nil {
				outHTML = fmt.Sprintf("⚠️ Не удалось загрузить афишу (%s): <code>%s</code>", html.EscapeString(city.Name), html.EscapeString(err.Error()))
				return
			}
			outHTML = formatter.ConvertMarkdownToTelegramHTML(ans).HTMLText
			return
		}
		outHTML = formatKassirEventsMessage(city, cat, maxPrice, srcURL, events)
	})

	markup := tgbotapi.NewInlineKeyboardMarkup(
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("🔔 Подписаться на дешёвые билеты", "pm_mon_city"),
			tgbotapi.NewInlineKeyboardButtonData("🔄 Другой город/цена", "pm_find_city"),
		),
	)
	b.sendHTMLChunked(chatID, outHTML, &markup, replyToMsgID)
}

func (b *Bot) runInstantURLParse(chatID, userID int64, rawURL string, replyToMsgID int) {
	u, err := validatePublicMonitorURL(rawURL)
	if err != nil {
		b.sendText(chatID, "⚠️ Неподходящая ссылка: "+html.EscapeString(err.Error()))
		return
	}
	targetURL := u.String()
	var outHTML string
	loaded := false
	b.runWithLiveTimer(chatID, replyToMsgID, "Проверяю цены и даты…", func(updateLabel func(string)) {
		ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
		defer cancel()
		raw, code, fErr := fetchHTMLText(ctx, targetURL, true)
		if fErr != nil {
			outHTML = "⚠️ Ошибка загрузки ссылки: <code>" + html.EscapeString(fErr.Error()) + "</code>"
			return
		}
		snap := b.page(ctx, userID, raw, code)
		engine := "HTTP-парсер"
		if !snap.Blocked && len(snap.Prices) == 0 && (!snap.Available || looksLikeEmptyJSApp(raw)) {
			updateLabel("Проверяю данные после загрузки страницы…")
			if rendered, rErr := fetchRenderedHTMLWithBloodBrowser(ctx, targetURL, true); rErr == nil && len(rendered) > 0 {
				rSnap := b.page(ctx, userID, rendered, http.StatusOK)
				if !rSnap.Blocked && (rSnap.Available || len(rSnap.Prices) > len(snap.Prices) || len(rSnap.Sessions) > len(snap.Sessions)) {
					snap = rSnap
					raw = rendered
					engine = "Blood Browser (JS)"
				}
			}
		}
		if snap.Blocked {
			outHTML = fmt.Sprintf("⚠️ %s\n🔗 %s", html.EscapeString(snap.Status), html.EscapeString(targetURL))
			return
		}
		loaded = true
		var sb strings.Builder
		sb.WriteString(fmt.Sprintf("🕸 <b>Результат парсинга</b> (<i>%s</i>)\n\n", engine))
		if snap.Title != "" {
			sb.WriteString(fmt.Sprintf("• <b>Страница:</b> %s\n", html.EscapeString(snap.Title)))
		}
		sb.WriteString(fmt.Sprintf("• <b>Статус:</b> %s\n", html.EscapeString(snap.Status)))
		if len(snap.Sessions) > 0 {
			sb.WriteString("\n<b>Найденные даты и цены:</b>\n")
			for i, sess := range snap.Sessions {
				if i >= 6 {
					break
				}
				sb.WriteString("• " + html.EscapeString(sess) + "\n")
			}
		}
		plain := stripTagsAndNorm(raw)
		if len([]rune(plain)) > 450 {
			plain = string([]rune(plain)[:447]) + "..."
		}
		if plain != "" {
			sb.WriteString("\n<b>Фрагмент текста:</b>\n<i>" + html.EscapeString(plain) + "</i>\n")
		}
		sb.WriteString("\n🔗 " + html.EscapeString(targetURL))
		outHTML = sb.String()
	})
	if !b.toolAllowed(chatID, userID, "pm_home") {
		return
	}
	rows := []buttons{row(btn("Другая ссылка", "pm_ask_parse"), btn("‹ Поиск", "pm_home"))}
	if loaded && b.toolAllowed(chatID, userID, "pm_follow") {
		if nonce := newSecret(); nonce != "" {
			ref := nonce[:16]
			b.setDraft(userID, &monitorWizardDraft{ParsedURL: targetURL, Reference: ref, ValidUntil: time.Now().Add(15 * time.Minute)})
			rows = append([]buttons{row(btn("🔔 Следить за этой страницей", "pm_follow:"+ref))}, rows...)
		}
	}
	markup := tgbotapi.NewInlineKeyboardMarkup(rows...)
	b.sendHTMLChunked(chatID, outHTML, &markup, replyToMsgID)
}

func (b *Bot) processParserMonitorPendingInput(msg *IncomingMessage, kind, text string) bool {
	chatID := msg.Chat.ID
	userID := msg.From.ID

	switch kind {
	case "pm_parse_url":
		fields := strings.Fields(text)
		if len(fields) == 0 {
			return true
		}
		targetURL := fields[0]
		b.runInstantURLParse(chatID, userID, targetURL, msg.MessageID)
		return true

	case "pm_web_search":
		var ans string
		var err error
		b.runWithLiveTimer(chatID, msg.MessageID, "🌐 Ищу информацию в интернете...", func(updateLabel func(string)) {
			ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
			defer cancel()
			ans, err = b.runGroqWebSearch(ctx, nil, text, "", true)
		})
		if err != nil {
			b.sendText(chatID, "⚠️ Поиск временно не ответил: "+html.EscapeString(err.Error()))
			return true
		}
		formatted := formatter.ConvertMarkdownToTelegramHTML(ans)
		b.sendHTMLChunked(chatID, formatted.HTMLText, nil, msg.MessageID)
		return true

	case "pm_city_other":
		if city, ok := detectCityInText(text); ok {
			d := b.getDraft(userID)
			if d == nil {
				d = &monitorWizardDraft{Flow: "search", TimeMSK: "09:00"}
			}
			d.CitySlug = city.Slug
			d.CityName = city.Name
			b.setDraft(userID, d)
			b.showCategorySelection(chatID, userID, 0)
			return true
		}
		// Any other city: answer directly via real-time internet search!
		var ans string
		var err error
		b.runWithLiveTimer(chatID, msg.MessageID, "🌐 Ищу афишу и цены по городу...", func(updateLabel func(string)) {
			ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
			defer cancel()
			ans, err = b.runGroqWebSearch(ctx, nil, "Найди актуальную афишу театров/событий и цены на билеты: "+text, "", true)
		})
		if err != nil {
			b.sendText(chatID, "⚠️ Поиск не удался: "+html.EscapeString(err.Error()))
			return true
		}
		markup := tgbotapi.NewInlineKeyboardMarkup(
			tgbotapi.NewInlineKeyboardRow(
				tgbotapi.NewInlineKeyboardButtonData("📰 Сделать ежедневную подписку", "pm_new_web"),
			),
		)
		b.sendHTMLChunked(chatID, formatter.ConvertMarkdownToTelegramHTML(ans).HTMLText, &markup, msg.MessageID)
		return true

	case "pm_price_custom":
		val := parsePriceInt(text)
		if val <= 0 {
			b.promptUserInput(chatID, userID, "pm_price_custom", "⚠️ Введите положительное число в рублях, например: <code>2000</code>")
			return true
		}
		d := b.getDraft(userID)
		if d == nil {
			b.showParserMonitorHome(chatID, userID, 0)
			return true
		}
		d.MaxPrice = val
		b.setDraft(userID, d)
		if d.Flow == "monitor" {
			b.showMonitorScheduleSelection(chatID, userID, 0)
		} else {
			b.runInstantTicketSearch(chatID, d.CitySlug, d.Category, d.MaxPrice, "", msg.MessageID)
		}
		return true

	case "pm_new_url":
		parts := strings.Fields(strings.TrimSpace(text))
		if len(parts) == 0 {
			b.promptUserInput(chatID, userID, "pm_new_url", "⚠️ Пришлите корректную ссылку `https://...`")
			return true
		}
		targetURL := parts[0]
		if _, err := validatePublicMonitorURL(targetURL); err != nil {
			b.promptUserInput(chatID, userID, "pm_new_url", "⚠️ Неподходящая ссылка: "+html.EscapeString(err.Error())+"\nПришлите публичный `http/https` адрес.")
			return true
		}
		maxPrice := 0
		if len(parts) > 1 {
			maxPrice = parsePriceInt(parts[1])
		}
		b.subscribePage(chatID, userID, targetURL, maxPrice)
		return true
	case "pm_new_web":
		q := strings.TrimSpace(text)
		b.loadMonitors()
		id := fmt.Sprintf("m%d", time.Now().UnixNano())
		m := &webMonitor{
			ID:           id,
			UserID:       userID,
			ChatID:       chatID,
			Kind:         "web",
			Enabled:      true,
			Query:        q,
			ScheduleMode: "daily",
			TimeMSK:      "09:00",
			CreatedAt:    time.Now(),
		}
		b.monitorsMu.Lock()
		stored := *m
		b.monitors[id] = &stored
		b.saveMonitorsLocked()
		b.monitorsMu.Unlock()
		b.sendText(chatID, fmt.Sprintf("📰 <b>Ежедневная подписка создана!</b>\nБуду присылать свежую сводку в <b>09:00 МСК</b> по запросу: <i>%s</i>\n\nЗапускаю первую проверку...", html.EscapeString(q)))
		b.runMonitorNowAsync(chatID, m)
		return true
	}

	return false
}

func (b *Bot) subscribePage(chatID, userID int64, targetURL string, maxPrice int) {
	if !b.toolAllowed(chatID, userID, "pm_new_url") {
		return
	}
	b.loadMonitors()
	id := fmt.Sprintf("m%d", time.Now().UnixNano())
	m := &webMonitor{
		ID:           id,
		UserID:       userID,
		ChatID:       chatID,
		Kind:         "url",
		Enabled:      true,
		TargetURL:    targetURL,
		MaxPrice:     maxPrice,
		ScheduleMode: "interval",
		IntervalMin:  60,
		CreatedAt:    time.Now(),
	}
	b.monitorsMu.Lock()
	for _, current := range b.monitors {
		if current != nil && current.UserID == userID && current.Kind == "url" && current.TargetURL == targetURL && current.MaxPrice == maxPrice {
			b.monitorsMu.Unlock()
			b.sendText(chatID, "Такая подписка уже есть. Управление — /track → Мои.")
			return
		}
	}
	stored := *m
	b.monitors[id] = &stored
	b.saveMonitorsLocked()
	b.monitorsMu.Unlock()
	b.sendText(chatID, "🎟 <b>Ловец билетов по ссылке включён!</b>\nПроверяю каждые 60 мин и сразу сообщу, если появятся отказные билеты или снизится цена. Запускаю первую проверку...")
	b.runMonitorNowAsync(chatID, m)

}
