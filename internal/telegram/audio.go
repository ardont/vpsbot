package telegram

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"log"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

const (
	defaultAudioSegmentSec = 480              // 8 minutes per chunk (~2.8 MB @ 48 kbps mono MP3)
	fastPathMaxBytes       = 4 * 1024 * 1024  // skip ffmpeg re-encode only for small files <= 4 MB
	defaultSplitChunkBytes = 18 * 1024 * 1024 // safely below Telegram Bot API 20 MB download / 50 MB upload limits
	maxRemoteAudioBytes    = 1024 * 1024 * 1024
)

var (
	groqAudioEndpoint   = "https://api.groq.com/openai/v1/audio/transcriptions"
	openaiAudioEndpoint = "https://api.openai.com/v1/audio/transcriptions"
)

type audioChunk struct {
	Path      string
	Index     int
	StartSec  float64
	EndSec    float64
	SourceRef string
}

type transcriptSegment struct {
	Index    int
	StartSec float64
	EndSec   float64
	Text     string
	Source   string
}

type transcriptResult struct {
	FullText      string
	TotalDuration float64
	Segments      []transcriptSegment
}

type audioBatchItem struct {
	MessageID int
	FileName  string
	LocalPath string
}

type audioBatchState struct {
	ChatID    int64
	UserID    int64
	WorkDir   string
	Items     []audioBatchItem
	SendParts bool
	Caption   string
	UpdatedAt time.Time
}

type mediaGroupBuffer struct {
	ChatID    int64
	UserID    int64
	ReplyToID int
	Caption   string
	WorkDir   string
	Items     []audioBatchItem
	Timer     *time.Timer
}

var splitPartSuffixRe = regexp.MustCompile(`(?i)(\.part\d+|\.\d{3})$`)

func isPureAudioExt(ext string) bool {
	switch strings.ToLower(strings.TrimSpace(ext)) {
	case ".wav", ".mp3", ".ogg", ".oga", ".m4a", ".opus", ".flac", ".aac", ".wma", ".amr":
		return true
	default:
		return false
	}
}

func isMediaTranscriptExt(ext string) bool {
	if isPureAudioExt(ext) {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(ext)) {
	case ".webm", ".mp4", ".mov", ".mkv":
		return true
	default:
		return false
	}
}

func wantsDirectTranscriptMarkdown(caption string) bool {
	low := strings.ToLower(strings.TrimSpace(caption))
	if low == "" {
		return true
	}
	hasTranscriptWord := strings.Contains(low, "расшифр") ||
		strings.Contains(low, "транскриб") ||
		strings.Contains(low, "transcrib") ||
		strings.Contains(low, ".md") ||
		strings.Contains(low, " мд") ||
		strings.HasPrefix(low, "md")
	if !hasTranscriptWord {
		return false
	}
	// If user asks only for transcription / md / splitting without a separate analysis prompt, skip slow AI roundtrip.
	extraAskKeywords := []string{"задач", "итог", "саммар", "вывод", "проанализ", "анализ", "объясн", "перевед", "план", "вопрос", "сравни", "критик"}
	for _, kw := range extraAskKeywords {
		if strings.Contains(low, kw) {
			return false
		}
	}
	return true
}

func wantsSplitAudioParts(text string) bool {
	low := strings.ToLower(strings.TrimSpace(text))
	for _, kw := range []string{"нареж", "раздел", "частям", "отправь част", "куск", "по частям", "--parts"} {
		if strings.Contains(low, kw) {
			return true
		}
	}
	return false
}

func sanitizeSlug(name string) string {
	base := strings.TrimSuffix(filepath.Base(name), filepath.Ext(name))
	var b strings.Builder
	for _, r := range base {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			b.WriteRune(r)
		case r == '-' || r == '_':
			b.WriteRune(r)
		case r == ' ' || r == '.':
			b.WriteRune('_')
		}
	}
	out := strings.Trim(b.String(), "_-")
	if out == "" {
		return "audio"
	}
	runes := []rune(out)
	if len(runes) > 48 {
		return string(runes[:48])
	}
	return out
}

func formatMMSS(sec float64) string {
	if sec < 0 {
		sec = 0
	}
	total := int(sec + 0.5)
	h := total / 3600
	m := (total % 3600) / 60
	s := total % 60
	if h > 0 {
		return fmt.Sprintf("%02d:%02d:%02d", h, m, s)
	}
	return fmt.Sprintf("%02d:%02d", m, s)
}

func tailRunes(s string, maxRunes int) string {
	s = strings.TrimSpace(s)
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return string(r[len(r)-maxRunes:])
}

func probeMediaDuration(path string) (float64, error) {
	if _, err := exec.LookPath("ffprobe"); err != nil {
		return 0, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "ffprobe",
		"-v", "error",
		"-show_entries", "format=duration",
		"-of", "default=noprint_wrappers=1:nokey=1",
		path,
	)
	out, err := cmd.Output()
	if err != nil {
		return 0, err
	}
	val, err := strconv.ParseFloat(strings.TrimSpace(string(out)), 64)
	if err != nil {
		return 0, err
	}
	return val, nil
}

// splitAudioIntoChunks converts an audio/video file into <= segmentSec speech-optimized MP3 chunks.
func splitAudioIntoChunks(inputPath, outDir string, segmentSec int) ([]audioChunk, float64, error) {
	if segmentSec <= 0 {
		segmentSec = defaultAudioSegmentSec
	}
	info, err := os.Stat(inputPath)
	if err != nil {
		return nil, 0, err
	}
	dur, durErr := probeMediaDuration(inputPath)
	ext := strings.ToLower(filepath.Ext(inputPath))
	whisperNative := ext == ".mp3" || ext == ".ogg" || ext == ".wav" || ext == ".m4a" || ext == ".flac" || ext == ".webm"

	if info.Size() <= fastPathMaxBytes && whisperNative && (durErr != nil || dur <= float64(segmentSec)) {
		return []audioChunk{{
			Path:      inputPath,
			Index:     0,
			StartSec:  0,
			EndSec:    dur,
			SourceRef: filepath.Base(inputPath),
		}}, dur, nil
	}

	if _, err := exec.LookPath("ffmpeg"); err != nil {
		if info.Size() <= 24*1024*1024 && whisperNative {
			return []audioChunk{{
				Path:      inputPath,
				Index:     0,
				StartSec:  0,
				EndSec:    dur,
				SourceRef: filepath.Base(inputPath),
			}}, dur, nil
		}
		return nil, 0, fmt.Errorf("ffmpeg не установлен на сервере, а файл слишком большой для прямой отправки в Whisper (%d МБ)", info.Size()/(1024*1024))
	}

	if err := os.MkdirAll(outDir, 0700); err != nil {
		return nil, 0, err
	}

	prefix := sanitizeSlug(filepath.Base(inputPath))
	pattern := filepath.Join(outDir, fmt.Sprintf("%s_part_%%04d.mp3", prefix))
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()

	cmd := exec.CommandContext(ctx, "ffmpeg",
		"-hide_banner", "-loglevel", "error", "-y",
		"-i", inputPath,
		"-vn",
		"-ac", "1",
		"-ar", "16000",
		"-c:a", "libmp3lame",
		"-b:a", "48k",
		"-f", "segment",
		"-segment_time", strconv.Itoa(segmentSec),
		"-reset_timestamps", "1",
		pattern,
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		return nil, 0, fmt.Errorf("ошибка ffmpeg при нарезке %s: %v (%s)", filepath.Base(inputPath), err, strings.TrimSpace(string(out)))
	}

	matches, err := filepath.Glob(filepath.Join(outDir, fmt.Sprintf("%s_part_*.mp3", prefix)))
	if err != nil {
		return nil, 0, err
	}
	sort.Strings(matches)
	if len(matches) == 0 {
		return nil, 0, fmt.Errorf("ffmpeg не создал ни одного аудио-фрагмента")
	}

	chunks := make([]audioChunk, 0, len(matches))
	cursor := 0.0
	for idx, p := range matches {
		cDur, cErr := probeMediaDuration(p)
		if cErr != nil || cDur <= 0 {
			cDur = float64(segmentSec)
		}
		chunks = append(chunks, audioChunk{
			Path:      p,
			Index:     idx,
			StartSec:  cursor,
			EndSec:    cursor + cDur,
			SourceRef: filepath.Base(inputPath),
		})
		cursor += cDur
	}
	if dur <= 0 {
		dur = cursor
	}
	return chunks, dur, nil
}

// splitBinaryFileIntoParts splits any large file into fixed-size parts <= maxBytes.
func splitBinaryFileIntoParts(inputPath, outDir string, maxBytes int64) ([]string, error) {
	if maxBytes <= 0 {
		maxBytes = defaultSplitChunkBytes
	}
	if err := os.MkdirAll(outDir, 0700); err != nil {
		return nil, err
	}
	src, err := os.Open(inputPath)
	if err != nil {
		return nil, err
	}
	defer src.Close()

	base := filepath.Base(inputPath)
	var parts []string
	buf := make([]byte, 256*1024)

	for idx := 1; ; idx++ {
		partPath := filepath.Join(outDir, fmt.Sprintf("%s.part%03d", base, idx))
		dst, err := os.OpenFile(partPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
		if err != nil {
			return nil, err
		}

		var written int64
		eof := false
		for written < maxBytes {
			toRead := int64(len(buf))
			if remaining := maxBytes - written; remaining < toRead {
				toRead = remaining
			}
			n, rErr := src.Read(buf[:toRead])
			if n > 0 {
				if _, wErr := dst.Write(buf[:n]); wErr != nil {
					dst.Close()
					return nil, wErr
				}
				written += int64(n)
			}
			if rErr == io.EOF {
				eof = true
				break
			}
			if rErr != nil {
				dst.Close()
				return nil, rErr
			}
		}
		dst.Close()

		if written == 0 {
			_ = os.Remove(partPath)
			break
		}
		parts = append(parts, partPath)
		if eof {
			break
		}
	}
	return parts, nil
}

func mergeTranscriptSegments(segments []transcriptSegment, totalDur float64) *transcriptResult {
	var fullParts []string
	for _, seg := range segments {
		txt := strings.TrimSpace(seg.Text)
		if txt != "" {
			fullParts = append(fullParts, txt)
		}
	}
	return &transcriptResult{
		FullText:      strings.Join(fullParts, "\n\n"),
		TotalDuration: totalDur,
		Segments:      segments,
	}
}

func buildTranscriptMarkdown(title string, res *transcriptResult) string {
	var sb strings.Builder
	if strings.TrimSpace(title) == "" {
		title = "Расшифровка аудиозаписи"
	}
	sb.WriteString(fmt.Sprintf("# %s\n\n", title))
	sb.WriteString(fmt.Sprintf("- **Дата расшифровки:** %s\n", time.Now().Format("2006-01-02 15:04:05")))
	if res.TotalDuration > 0 {
		sb.WriteString(fmt.Sprintf("- **Длительность:** %s\n", formatMMSS(res.TotalDuration)))
	}
	sb.WriteString(fmt.Sprintf("- **Обработано фрагментов:** %d\n\n", len(res.Segments)))

	sb.WriteString("## Полная расшифровка\n\n")
	sb.WriteString(strings.TrimSpace(res.FullText))
	sb.WriteString("\n\n")

	if len(res.Segments) > 1 {
		sb.WriteString("## Разбивка по фрагментам (таймкоды)\n\n")
		for _, seg := range res.Segments {
			label := fmt.Sprintf("[%s – %s]", formatMMSS(seg.StartSec), formatMMSS(seg.EndSec))
			if seg.Source != "" {
				sb.WriteString(fmt.Sprintf("### Часть %d %s — %s\n\n", seg.Index+1, label, seg.Source))
			} else {
				sb.WriteString(fmt.Sprintf("### Часть %d %s\n\n", seg.Index+1, label))
			}
			sb.WriteString(strings.TrimSpace(seg.Text))
			sb.WriteString("\n\n")
		}
	}
	return sb.String()
}

func (b *Bot) resolveSTTKeys() (groqKey, openaiKey string) {
	groqKey = strings.TrimSpace(os.Getenv("GROQ_API_KEY"))
	if groqKey == "" && b.cfg != nil {
		groqKey = b.cfg.GroqAPIKey
	}
	openaiKey = strings.TrimSpace(os.Getenv("OPENAI_API_KEY"))
	if openaiKey == "" && b.cfg != nil {
		openaiKey = b.cfg.OpenAIAPIKey
	}
	return groqKey, openaiKey
}

func (b *Bot) transcribeAudioCloudWithPrompt(audioPath, groqKey, openaiKey, promptHint string) (string, error) {
	var apiURL, apiKey, model string
	if groqKey != "" {
		apiURL = groqAudioEndpoint
		apiKey = groqKey
		model = "whisper-large-v3-turbo"
	} else {
		apiURL = openaiAudioEndpoint
		apiKey = openaiKey
		model = "whisper-1"
	}

	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		if attempt > 0 {
			time.Sleep(3 * time.Second)
		}

		pr, pw := io.Pipe()
		writer := multipart.NewWriter(pw)
		contentType := writer.FormDataContentType()

		go func() {
			defer pw.Close()
			f, err := os.Open(audioPath)
			if err != nil {
				_ = pw.CloseWithError(err)
				return
			}
			defer f.Close()

			part, err := writer.CreateFormFile("file", filepath.Base(audioPath))
			if err != nil {
				_ = pw.CloseWithError(err)
				return
			}
			if _, err := io.Copy(part, f); err != nil {
				_ = pw.CloseWithError(err)
				return
			}
			_ = writer.WriteField("model", model)
			_ = writer.WriteField("response_format", "json")
			if strings.TrimSpace(promptHint) != "" {
				_ = writer.WriteField("prompt", promptHint)
			}
			if err := writer.Close(); err != nil {
				_ = pw.CloseWithError(err)
			}
		}()

		req, err := http.NewRequest("POST", apiURL, pr)
		if err != nil {
			_ = pr.Close()
			return "", err
		}
		req.Header.Set("Authorization", "Bearer "+apiKey)
		req.Header.Set("Content-Type", contentType)

		client := &http.Client{Timeout: 120 * time.Second}
		resp, err := client.Do(req)
		if err != nil {
			lastErr = err
			continue
		}

		respBytes, readErr := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
		resp.Body.Close()
		if readErr != nil {
			lastErr = readErr
			continue
		}

		if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
			lastErr = fmt.Errorf("API вернул статус %d: %s", resp.StatusCode, strings.TrimSpace(string(respBytes)))
			continue
		}
		if resp.StatusCode != http.StatusOK {
			return "", fmt.Errorf("API вернул статус %d: %s", resp.StatusCode, strings.TrimSpace(string(respBytes)))
		}

		var res struct {
			Text  string `json:"text"`
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal(respBytes, &res); err != nil {
			return "", fmt.Errorf("ошибка парсинга ответа: %w", err)
		}
		if res.Error.Message != "" {
			return "", fmt.Errorf("%s", res.Error.Message)
		}
		return strings.TrimSpace(res.Text), nil
	}
	return "", lastErr
}

// areRawSplitParts reports whether all input files look like binary-split parts (.part001 or .001).
func areRawSplitParts(paths []string) bool {
	if len(paths) < 2 {
		return false
	}
	for _, p := range paths {
		if !splitPartSuffixRe.MatchString(p) {
			return false
		}
	}
	return true
}

func joinRawSplitParts(paths []string, destPath string) error {
	out, err := os.OpenFile(destPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
	if err != nil {
		return err
	}
	defer out.Close()
	for _, p := range paths {
		in, err := os.Open(p)
		if err != nil {
			return err
		}
		_, cpErr := io.Copy(out, in)
		in.Close()
		if cpErr != nil {
			return cpErr
		}
	}
	return nil
}

func (b *Bot) transcribeAudioFilesMerged(
	inputPaths []string,
	workDir string,
	groqKey, openaiKey string,
	progressFn func(done, total int),
) (*transcriptResult, []audioChunk, error) {
	if len(inputPaths) == 0 {
		return nil, nil, fmt.Errorf("не переданы аудиофайлы")
	}

	effectiveInputs := inputPaths
	if areRawSplitParts(inputPaths) {
		baseName := splitPartSuffixRe.ReplaceAllString(filepath.Base(inputPaths[0]), "")
		if baseName == "" {
			baseName = "merged_audio.wav"
		}
		joined := filepath.Join(workDir, baseName)
		if err := joinRawSplitParts(inputPaths, joined); err != nil {
			return nil, nil, fmt.Errorf("ошибка склейки raw-частей: %w", err)
		}
		effectiveInputs = []string{joined}
	}

	var allChunks []audioChunk
	var offsetSec float64
	for fileIdx, inPath := range effectiveInputs {
		subDir := filepath.Join(workDir, fmt.Sprintf("chunks_%02d", fileIdx))
		chunks, dur, err := splitAudioIntoChunks(inPath, subDir, defaultAudioSegmentSec)
		if err != nil {
			return nil, nil, err
		}
		for _, ch := range chunks {
			ch.Index = len(allChunks)
			ch.StartSec += offsetSec
			ch.EndSec += offsetSec
			allChunks = append(allChunks, ch)
		}
		if dur > 0 {
			offsetSec += dur
		} else if len(chunks) > 0 {
			offsetSec += chunks[len(chunks)-1].EndSec
		}
	}

	var segments []transcriptSegment
	prevPrompt := ""
	total := len(allChunks)
	for i, ch := range allChunks {
		if progressFn != nil {
			progressFn(i+1, total)
		}
		txt, err := b.transcribeAudioCloudWithPrompt(ch.Path, groqKey, openaiKey, prevPrompt)
		if err != nil {
			return nil, allChunks, fmt.Errorf("часть %d/%d (%s): %w", i+1, total, filepath.Base(ch.Path), err)
		}
		segments = append(segments, transcriptSegment{
			Index:    i,
			StartSec: ch.StartSec,
			EndSec:   ch.EndSec,
			Text:     txt,
			Source:   ch.SourceRef,
		})
		prevPrompt = tailRunes(txt, 180)
	}

	return mergeTranscriptSegments(segments, offsetSec), allChunks, nil
}

func (b *Bot) runMergedAudioPipeline(
	chatID, userID int64,
	replyToMsgID int,
	title string,
	inputPaths []string,
	workDir string,
	caption string,
	forceSendParts bool,
) {
	groqKey, openaiKey := b.resolveSTTKeys()
	if groqKey == "" && openaiKey == "" {
		b.sendText(chatID, "⚠️ Не настроен ключ Groq/OpenAI API для расшифровки (`/setkey groq gsk_...`).")
		return
	}

	_ = b.sendTyping(chatID)
	statusMsg, _ := b.api.Send(tgbotapi.NewMessage(chatID, "🎙️ <i>Подготавливаю и нарезаю аудио на фрагменты...</i>"))
	updateStatus := func(txt string) {
		if statusMsg.MessageID > 0 {
			edit := tgbotapi.NewEditMessageText(chatID, statusMsg.MessageID, txt)
			edit.ParseMode = "HTML"
			_, _ = b.api.Send(edit)
		}
	}
	clearStatus := func() {
		if statusMsg.MessageID > 0 {
			_, _ = b.api.Request(tgbotapi.NewDeleteMessage(chatID, statusMsg.MessageID))
		}
	}

	var lastReported time.Time
	res, chunks, err := b.transcribeAudioFilesMerged(inputPaths, workDir, groqKey, openaiKey, func(done, total int) {
		if total <= 1 {
			updateStatus("🎙️ <i>Расшифровываю аудио в облаке...</i>")
			return
		}
		if done == 1 || done == total || time.Since(lastReported) >= 2*time.Second {
			lastReported = time.Now()
			updateStatus(fmt.Sprintf("🎙️ <i>Расшифровываю длинную запись: часть %d из %d...</i>", done, total))
		}
	})
	if err != nil {
		clearStatus()
		b.sendText(chatID, fmt.Sprintf("❌ Ошибка расшифровки: %s", html.EscapeString(err.Error())))
		return
	}

	clearStatus()

	if strings.TrimSpace(res.FullText) == "" {
		b.sendText(chatID, "⚠️ Не удалось разобрать слова в аудиозаписи.")
		return
	}

	// Send split MP3 chunks back if the user explicitly asked for parts/splitting.
	if (forceSendParts || wantsSplitAudioParts(caption)) && len(chunks) > 0 {
		b.sendText(chatID, fmt.Sprintf("✂️ <b>Отправляю нарезанные части (%d шт.):</b>", len(chunks)))
		for i, ch := range chunks {
			doc := tgbotapi.NewDocument(chatID, tgbotapi.FilePath(ch.Path))
			doc.Caption = fmt.Sprintf("Часть %d/%d [%s–%s]", i+1, len(chunks), formatMMSS(ch.StartSec), formatMMSS(ch.EndSec))
			_, _ = b.api.Send(doc)
		}
	}

	// Build and send unified Markdown file whenever multiple chunks, document/batch upload, long text, or user asked for .md.
	mdContent := buildTranscriptMarkdown(title, res)
	mdPath := filepath.Join(workDir, fmt.Sprintf("transcript_%s_%d.md", sanitizeSlug(title), time.Now().Unix()))
	if writeErr := os.WriteFile(mdPath, []byte(mdContent), 0644); writeErr == nil {
		doc := tgbotapi.NewDocument(chatID, tgbotapi.FilePath(mdPath))
		doc.Caption = fmt.Sprintf("📄 Готовая объединённая расшифровка (%s, частей: %d)", formatMMSS(res.TotalDuration), len(res.Segments))
		if replyToMsgID > 0 {
			doc.ReplyToMessageID = replyToMsgID
			doc.AllowSendingWithoutReply = true
		}
		_, _ = b.api.Send(doc)
	}

	if wantsDirectTranscriptMarkdown(caption) {
		runes := []rune(res.FullText)
		snippet := res.FullText
		if len(runes) > 1200 {
			snippet = string(runes[:1200]) + "..."
		}
		summaryMsg := fmt.Sprintf("✅ <b>Расшифровка готова и объединена в .md!</b>\n\n⏱ <b>Длительность:</b> %s\n🧩 <b>Фрагментов:</b> %d\n\n📝 <i>Начало текста:</i>\n%s",
			formatMMSS(res.TotalDuration), len(res.Segments), html.EscapeString(snippet))
		b.sendText(chatID, summaryMsg)
		return
	}

	// User also asked an analytical question -> pass merged transcript (saved on disk if long) to Antigravity.
	savedPath := fmt.Sprintf("/tmp/transcript_%s_%d.md", sanitizeSlug(title), time.Now().Unix())
	_ = os.WriteFile(savedPath, []byte(mdContent), 0644)

	var prompt strings.Builder
	if len([]rune(res.FullText)) <= 6000 {
		prompt.WriteString(fmt.Sprintf("Пользователь прислал аудио «%s» (длительность %s, фрагментов: %d).\nПолная объединённая расшифровка (также сохранена в '%s'):\n\"\"\"\n%s\n\"\"\"\n\nЗадание пользователя: %s",
			title, formatMMSS(res.TotalDuration), len(res.Segments), savedPath, res.FullText, caption))
	} else {
		prompt.WriteString(fmt.Sprintf("Пользователь прислал длинную аудиозапись «%s» (длительность %s, фрагментов: %d).\nПолная объединённая расшифровка сохранена на сервере в файле '%s'. Прочитай этот файл и выполни задание пользователя: %s",
			title, formatMMSS(res.TotalDuration), len(res.Segments), savedPath, caption))
	}
	b.handleAIQuery(chatID, userID, prompt.String(), replyToMsgID)
}

func (b *Bot) handleIncomingMediaGroupAudio(msg *IncomingMessage, fileID, fileName string) bool {
	if msg.MediaGroupID == "" {
		return false
	}
	b.audioMu.Lock()
	if b.mediaGroups == nil {
		b.mediaGroups = make(map[string]*mediaGroupBuffer)
	}
	grp, exists := b.mediaGroups[msg.MediaGroupID]
	if !exists {
		workDir, err := os.MkdirTemp("", fmt.Sprintf("mg_%d_", time.Now().UnixNano()))
		if err != nil {
			b.audioMu.Unlock()
			return false
		}
		grp = &mediaGroupBuffer{
			ChatID:    msg.Chat.ID,
			UserID:    msg.From.ID,
			ReplyToID: msg.MessageID,
			Caption:   strings.TrimSpace(msg.Caption),
			WorkDir:   workDir,
		}
		b.mediaGroups[msg.MediaGroupID] = grp
	}
	if grp.Caption == "" && strings.TrimSpace(msg.Caption) != "" {
		grp.Caption = strings.TrimSpace(msg.Caption)
	}
	mgID := msg.MediaGroupID
	workDir := grp.WorkDir
	b.audioMu.Unlock()

	localPath := filepath.Join(workDir, fmt.Sprintf("%06d_%s", msg.MessageID, filepath.Base(fileName)))
	if err := b.downloadTelegramFile(fileID, localPath); err != nil {
		b.sendText(msg.Chat.ID, fmt.Sprintf("❌ Ошибка загрузки части альбома (%s): %s", html.EscapeString(fileName), html.EscapeString(err.Error())))
		return true
	}

	b.audioMu.Lock()
	defer b.audioMu.Unlock()
	grp, exists = b.mediaGroups[mgID]
	if !exists {
		return true
	}
	grp.Items = append(grp.Items, audioBatchItem{
		MessageID: msg.MessageID,
		FileName:  fileName,
		LocalPath: localPath,
	})
	if grp.Timer != nil {
		grp.Timer.Stop()
	}
	grp.Timer = time.AfterFunc(2*time.Second, func() {
		b.flushMediaGroupAudio(mgID)
	})
	return true
}

func (b *Bot) flushMediaGroupAudio(mgID string) {
	b.audioMu.Lock()
	grp, ok := b.mediaGroups[mgID]
	if !ok {
		b.audioMu.Unlock()
		return
	}
	delete(b.mediaGroups, mgID)
	b.audioMu.Unlock()

	defer os.RemoveAll(grp.WorkDir)
	sort.Slice(grp.Items, func(i, j int) bool {
		return grp.Items[i].MessageID < grp.Items[j].MessageID
	})
	paths := make([]string, 0, len(grp.Items))
	for _, it := range grp.Items {
		paths = append(paths, it.LocalPath)
	}
	title := fmt.Sprintf("Объединённая запись (%d файлов)", len(paths))
	if len(grp.Items) > 0 {
		title = grp.Items[0].FileName
	}
	b.runMergedAudioPipeline(grp.ChatID, grp.UserID, grp.ReplyToID, title, paths, grp.WorkDir, grp.Caption, false)
}

func (b *Bot) startAudioBatch(chatID, userID int64, caption string) {
	b.audioMu.Lock()
	defer b.audioMu.Unlock()
	if b.audioBatches == nil {
		b.audioBatches = make(map[int64]*audioBatchState)
	}
	if old, exists := b.audioBatches[chatID]; exists && old.WorkDir != "" {
		_ = os.RemoveAll(old.WorkDir)
	}
	workDir, err := os.MkdirTemp("", fmt.Sprintf("batch_%d_", chatID))
	if err != nil {
		b.sendText(chatID, fmt.Sprintf("❌ Ошибка создания буфера: %s", html.EscapeString(err.Error())))
		return
	}
	b.audioBatches[chatID] = &audioBatchState{
		ChatID:    chatID,
		UserID:    userID,
		WorkDir:   workDir,
		Caption:   strings.TrimSpace(caption),
		SendParts: wantsSplitAudioParts(caption),
		UpdatedAt: time.Now(),
	}
	kb := tgbotapi.NewInlineKeyboardMarkup(
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("❌ Отменить сбор", "audio_batch_cancel"),
		),
	)
	msg := tgbotapi.NewMessage(chatID, "📥 <b>Режим склейки частей аудио включён!</b>\n\nОтправляй сюда части записи по одной или пачкой (каждая до 20 МБ: <code>.wav</code>, <code>.mp3</code>, <code>.ogg</code>, <code>.m4a</code> или <code>.part001</code>).\n\nКогда отправишь все — нажми кнопку <b>«✅ Расшифровать и склеить»</b> или команду <code>/merge</code>.")
	msg.ParseMode = "HTML"
	msg.ReplyMarkup = kb
	_, _ = b.api.Send(msg)
}

func (b *Bot) hasActiveAudioBatch(chatID int64) bool {
	b.audioMu.Lock()
	defer b.audioMu.Unlock()
	_, ok := b.audioBatches[chatID]
	return ok
}

func (b *Bot) appendToAudioBatch(msg *IncomingMessage, fileID, fileName string) bool {
	b.audioMu.Lock()
	st, ok := b.audioBatches[msg.Chat.ID]
	if !ok {
		b.audioMu.Unlock()
		return false
	}
	workDir := st.WorkDir
	idx := len(st.Items) + 1
	b.audioMu.Unlock()

	localPath := filepath.Join(workDir, fmt.Sprintf("%04d_%s", idx, filepath.Base(fileName)))
	if err := b.downloadTelegramFile(fileID, localPath); err != nil {
		b.sendText(msg.Chat.ID, fmt.Sprintf("❌ Не удалось скачать часть %d (%s): %s", idx, html.EscapeString(fileName), html.EscapeString(err.Error())))
		return true
	}
	info, _ := os.Stat(localPath)
	sizeMB := 0.0
	if info != nil {
		sizeMB = float64(info.Size()) / (1024 * 1024)
	}

	b.audioMu.Lock()
	st, ok = b.audioBatches[msg.Chat.ID]
	if !ok {
		b.audioMu.Unlock()
		return true
	}
	st.Items = append(st.Items, audioBatchItem{
		MessageID: msg.MessageID,
		FileName:  fileName,
		LocalPath: localPath,
	})
	if st.Caption == "" && strings.TrimSpace(msg.Caption) != "" {
		st.Caption = strings.TrimSpace(msg.Caption)
	}
	st.UpdatedAt = time.Now()
	count := len(st.Items)
	b.audioMu.Unlock()

	kb := tgbotapi.NewInlineKeyboardMarkup(
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData(fmt.Sprintf("✅ Расшифровать и склеить (%d)", count), "audio_batch_run"),
			tgbotapi.NewInlineKeyboardButtonData("❌ Отмена", "audio_batch_cancel"),
		),
	)
	note := tgbotapi.NewMessage(msg.Chat.ID, fmt.Sprintf("📥 Часть <b>%d</b> добавлена: <code>%s</code> (%.1f МБ)\nПрисылай следующую или жми кнопку 👇", count, html.EscapeString(fileName), sizeMB))
	note.ParseMode = "HTML"
	note.ReplyMarkup = kb
	_, _ = b.api.Send(note)
	return true
}

func (b *Bot) runAudioBatch(chatID, userID int64) {
	b.audioMu.Lock()
	st, ok := b.audioBatches[chatID]
	if !ok {
		b.audioMu.Unlock()
		b.sendText(chatID, "ℹ️ Активный сбор частей не запущен. Начни через <code>/batch</code>.")
		return
	}
	if len(st.Items) == 0 {
		b.audioMu.Unlock()
		b.sendText(chatID, "⚠️ Пока не добавлено ни одной части. Пришли аудиофайлы или отмени <code>/batch</code>.")
		return
	}
	delete(b.audioBatches, chatID)
	b.audioMu.Unlock()

	defer os.RemoveAll(st.WorkDir)
	sort.Slice(st.Items, func(i, j int) bool {
		return st.Items[i].MessageID < st.Items[j].MessageID
	})
	paths := make([]string, 0, len(st.Items))
	for _, it := range st.Items {
		paths = append(paths, it.LocalPath)
	}
	title := fmt.Sprintf("Объединённая запись (%d частей)", len(paths))
	if len(st.Items) > 0 {
		title = st.Items[0].FileName
	}
	b.runMergedAudioPipeline(chatID, userID, 0, title, paths, st.WorkDir, st.Caption, st.SendParts)
}

func (b *Bot) cancelAudioBatch(chatID int64) {
	b.audioMu.Lock()
	st, ok := b.audioBatches[chatID]
	if ok {
		delete(b.audioBatches, chatID)
	}
	b.audioMu.Unlock()
	if ok && st.WorkDir != "" {
		_ = os.RemoveAll(st.WorkDir)
		b.sendText(chatID, "❎ Сбор частей отменён, временные файлы очищены.")
		return
	}
	b.sendText(chatID, "ℹ️ Активного сбора аудио нет.")
}

func (b *Bot) handleAudioCallback(cb *tgbotapi.CallbackQuery, answerCb func(string, bool)) bool {
	if cb == nil || cb.Message == nil {
		return false
	}
	switch cb.Data {
	case "audio_batch_run":
		if !b.checkAdmin(cb.Message.Chat.ID, cb.From.ID) {
			answerCb("🔒 Только для админа.", true)
			return true
		}
		answerCb("Запускаю нарезку и склейку расшифровки...", false)
		go b.runAudioBatch(cb.Message.Chat.ID, cb.From.ID)
		return true
	case "audio_batch_cancel":
		if !b.checkAdmin(cb.Message.Chat.ID, cb.From.ID) {
			answerCb("🔒 Только для админа.", true)
			return true
		}
		answerCb("Отменено", false)
		b.cancelAudioBatch(cb.Message.Chat.ID)
		return true
	default:
		return false
	}
}

// resolveOrDownloadSource accepts a server path (/opt, /root, /tmp) or http(s) URL.
func (b *Bot) resolveOrDownloadSource(target, workDir string) (localPath string, displayName string, isTemp bool, err error) {
	target = strings.TrimSpace(target)
	if strings.HasPrefix(target, "http://") || strings.HasPrefix(target, "https://") {
		u, parseErr := url.Parse(target)
		if parseErr != nil {
			return "", "", false, fmt.Errorf("некорректная ссылка: %w", parseErr)
		}
		base := filepath.Base(u.Path)
		if base == "" || base == "/" || base == "." {
			base = "remote_audio.bin"
		}
		dest := filepath.Join(workDir, base)
		client := &http.Client{Timeout: 5 * time.Minute}
		resp, getErr := client.Get(target)
		if getErr != nil {
			return "", "", false, fmt.Errorf("ошибка скачивания по ссылке: %w", getErr)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return "", "", false, fmt.Errorf("сервер вернул статус %d", resp.StatusCode)
		}
		out, cErr := os.OpenFile(dest, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
		if cErr != nil {
			return "", "", false, cErr
		}
		n, cpErr := io.Copy(out, io.LimitReader(resp.Body, maxRemoteAudioBytes+1))
		out.Close()
		if cpErr != nil {
			return "", "", false, cpErr
		}
		if n > maxRemoteAudioBytes {
			return "", "", false, fmt.Errorf("файл по ссылке больше лимита 1 ГБ")
		}
		return dest, base, true, nil
	}

	clean := filepath.Clean(target)
	if !strings.HasPrefix(clean, "/opt/") && !strings.HasPrefix(clean, "/root/") && !strings.HasPrefix(clean, "/tmp/") {
		return "", "", false, fmt.Errorf("разрешены только пути в /opt, /root, /tmp или http(s) ссылки")
	}
	info, statErr := os.Stat(clean)
	if statErr != nil || info.IsDir() {
		return "", "", false, fmt.Errorf("файл не найден: %s", clean)
	}
	return clean, filepath.Base(clean), false, nil
}

func (b *Bot) handleSplitCommand(chatID int64, args []string) {
	if len(args) == 0 {
		b.sendText(chatID, "✂️ <b>Разделить большой файл на части и отправить в Telegram:</b>\n<code>/split &lt;путь_или_URL&gt; [макс_МБ]</code>\n\nПримеры:\n• <code>/split /opt/filebrowser/backups/rec.wav</code>\n• <code>/split https://example.com/lecture.mp3 15</code>\n\nДля полной расшифровки в .md: <code>/transcribe &lt;путь_или_URL&gt;</code>")
		return
	}
	target := args[0]
	maxMB := 18
	if len(args) > 1 {
		if v, err := strconv.Atoi(args[1]); err == nil && v >= 1 && v <= 45 {
			maxMB = v
		}
	}

	workDir, err := os.MkdirTemp("", "split_")
	if err != nil {
		b.sendText(chatID, fmt.Sprintf("❌ Ошибка temp-папки: %s", html.EscapeString(err.Error())))
		return
	}
	defer os.RemoveAll(workDir)

	b.sendText(chatID, "⏳ <i>Подготавливаю и делю файл на части...</i>")
	localPath, displayName, _, err := b.resolveOrDownloadSource(target, workDir)
	if err != nil {
		b.sendText(chatID, fmt.Sprintf("❌ %s", html.EscapeString(err.Error())))
		return
	}

	ext := filepath.Ext(displayName)
	var parts []string
	if isMediaTranscriptExt(ext) {
		chunks, _, chErr := splitAudioIntoChunks(localPath, workDir, defaultAudioSegmentSec)
		if chErr != nil {
			b.sendText(chatID, fmt.Sprintf("❌ %s", html.EscapeString(chErr.Error())))
			return
		}
		for _, ch := range chunks {
			parts = append(parts, ch.Path)
		}
	} else {
		binParts, bErr := splitBinaryFileIntoParts(localPath, workDir, int64(maxMB)*1024*1024)
		if bErr != nil {
			b.sendText(chatID, fmt.Sprintf("❌ %s", html.EscapeString(bErr.Error())))
			return
		}
		parts = binParts
	}

	if len(parts) == 0 {
		b.sendText(chatID, "⚠️ Не получилось создать части файла.")
		return
	}

	b.sendText(chatID, fmt.Sprintf("📦 <b>Файл «%s» разделён на %d ч.</b> Отправляю...", html.EscapeString(displayName), len(parts)))
	for i, p := range parts {
		doc := tgbotapi.NewDocument(chatID, tgbotapi.FilePath(p))
		doc.Caption = fmt.Sprintf("%s — часть %d/%d", displayName, i+1, len(parts))
		if _, err := b.api.Send(doc); err != nil {
			b.sendText(chatID, fmt.Sprintf("❌ Ошибка отправки части %d/%d: %s", i+1, len(parts), html.EscapeString(err.Error())))
			return
		}
	}
	b.sendText(chatID, "✅ Все части отправлены!")
}

func (b *Bot) handleTranscribeCommand(chatID, userID int64, args []string) {
	if len(args) == 0 {
		b.sendText(chatID, "🎙️ <b>Расшифровать большой аудиофайл с сервера или по ссылке и прислать .md:</b>\n<code>/transcribe &lt;путь_или_URL&gt;</code>\n\nПримеры:\n• <code>/transcribe /opt/filebrowser/Запись.wav</code>\n• <code>/transcribe https://example.com/meeting.wav --parts</code>\n\nЧтобы отправить части прямо из Telegram по ≤20 МБ и склеить: <code>/batch</code>")
		return
	}
	target := args[0]
	extraCaption := strings.Join(args[1:], " ")
	if extraCaption == "" {
		extraCaption = "расшифруй в md"
	}

	workDir, err := os.MkdirTemp("", "transcribe_")
	if err != nil {
		b.sendText(chatID, fmt.Sprintf("❌ Ошибка temp-папки: %s", html.EscapeString(err.Error())))
		return
	}
	defer os.RemoveAll(workDir)

	b.sendText(chatID, "⏳ <i>Загружаю файл для расшифровки...</i>")
	localPath, displayName, _, err := b.resolveOrDownloadSource(target, workDir)
	if err != nil {
		b.sendText(chatID, fmt.Sprintf("❌ %s", html.EscapeString(err.Error())))
		return
	}
	b.runMergedAudioPipeline(chatID, userID, 0, displayName, []string{localPath}, workDir, extraCaption, wantsSplitAudioParts(extraCaption))
}

func (b *Bot) handleIncomingVideo(msg *IncomingMessage) {
	var fileID, fileName string
	if msg.Video != nil {
		fileID = msg.Video.FileID
		fileName = msg.Video.FileName
		if fileName == "" {
			fileName = fmt.Sprintf("video_%d.mp4", time.Now().Unix())
		}
	} else if msg.VideoNote != nil {
		fileID = msg.VideoNote.FileID
		fileName = fmt.Sprintf("videonote_%d.mp4", time.Now().Unix())
	} else {
		return
	}

	if !b.auth.IsAdmin(msg.From.ID) {
		b.sendText(msg.Chat.ID, "🎥 Видео получено. Для расшифровки записей отправьте голосовое или аудиосообщение.")
		return
	}
	if b.hasActiveAudioBatch(msg.Chat.ID) {
		b.appendToAudioBatch(msg, fileID, fileName)
		return
	}
	if msg.MediaGroupID != "" && b.handleIncomingMediaGroupAudio(msg, fileID, fileName) {
		return
	}

	workDir, err := os.MkdirTemp("", "videoaudio_")
	if err != nil {
		b.sendText(msg.Chat.ID, fmt.Sprintf("❌ Ошибка temp-папки: %s", html.EscapeString(err.Error())))
		return
	}
	defer os.RemoveAll(workDir)

	localPath := filepath.Join(workDir, filepath.Base(fileName))
	if err := b.downloadTelegramFile(fileID, localPath); err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "too big") {
			b.sendText(msg.Chat.ID, "⚠️ <b>Видео больше 20 МБ (лимит Telegram Bot API).</b>\nЗагрузи его через FileBrowser в <code>/opt/filebrowser/</code> или скинь ссылку и запусти <code>/transcribe &lt;путь_или_URL&gt;</code>.")
			return
		}
		b.sendText(msg.Chat.ID, fmt.Sprintf("❌ Ошибка скачивания видео: %s", html.EscapeString(err.Error())))
		return
	}
	b.runMergedAudioPipeline(msg.Chat.ID, msg.From.ID, msg.MessageID, fileName, []string{localPath}, workDir, msg.Caption, wantsSplitAudioParts(msg.Caption))
}

func (b *Bot) logDebugAudio(format string, args ...any) {
	log.Printf("[Audio] "+format, args...)
}
