package telegram

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

//go:embed photos.py
var photoHelper string

type jobRequest struct {
	Kind   string
	HTML   string   `json:",omitempty"`
	Code   int      `json:",omitempty"`
	Host   string   `json:",omitempty"`
	Photos [][]byte `json:",omitempty"`
}

const albumLimit = 20 << 20
const cloudCommand = "umask 077; exec /usr/bin/timeout -k 3 65 /workspace/.karita-jobs/worker-v1"
const bridge = "/usr/local/bin/karita-cloud"

// Worker is the entry point of cmd/karita-worker. The operation is selected by
// the bot, never by a Telegram argument. No user-supplied URL is opened here.
func Worker(in io.Reader, out io.Writer) error {
	var q jobRequest
	if err := json.NewDecoder(io.LimitReader(in, 30<<20)).Decode(&q); err != nil {
		return err
	}
	switch q.Kind {
	case "ping":
		_, err := io.WriteString(out, "karita-worker/1")
		return err
	case "events":
		return json.NewEncoder(out).Encode(parseKassirHTML(q.HTML, q.Host))
	case "page":
		return json.NewEncoder(out).Encode(inspectPageSnapshot(q.HTML, q.Code))
	case "ocr", "pdf":
		if len(q.Photos) < 1 || len(q.Photos) > 12 {
			return errors.New("invalid album")
		}
		data, err := json.Marshal(q)
		if err != nil {
			return err
		}
		return runPhotos(data, out, false)
	}
	return errors.New("invalid operation")
}

func runPhotos(data []byte, out io.Writer, isolate bool) error {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/usr/bin/python3", "-I", "-c", photoHelper)
	if isolate {
		// Private photo jobs must not inherit the bot's credentials, network or
		// memory budget. Only the image payload crosses the process boundary.
		cmd = exec.CommandContext(ctx, "/usr/bin/systemd-run", "--quiet", "--pipe", "--wait", "--collect", "--expand-environment=no",
			"-p", "DynamicUser=yes", "-p", "PrivateTmp=yes", "-p", "PrivateNetwork=yes", "-p", "PrivateDevices=yes", "-p", "ProtectHome=yes",
			"-p", "InaccessiblePaths=/opt", "-p", "ProtectSystem=strict", "-p", "NoNewPrivileges=yes", "-p", "ProtectProc=invisible",
			"-p", "MemoryMax=380M", "-p", "TasksMax=12", "-p", "RuntimeMaxSec=60", "/usr/bin/python3", "-I", "-c", photoHelper)
	}
	cmd.Env = []string{"PATH=/usr/bin:/bin", "LANG=C.UTF-8"}
	cmd.Stdin = bytes.NewReader(data)
	cmd.Stdout = out
	return cmd.Run()
}

type boundedOutput struct {
	bytes.Buffer
	remaining int
}

func (o *boundedOutput) Write(p []byte) (int, error) {
	if len(p) > o.remaining {
		return 0, errors.New("output limit")
	}
	o.remaining -= len(p)
	return o.Buffer.Write(p)
}

type workload struct {
	mu              sync.Mutex
	running         int
	success, failed int
	last            string
}

func (w *workload) summary() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return fmt.Sprintf("В работе  <b>%d / 2</b>     Готово  <b>%d</b>     Сбоев  <b>%d</b>\n%s", w.running, w.success, w.failed, w.last)
}

var errCloudHostKey = errors.New("требуется проверка SSH-ключа облачной машины")

func (w *workload) run(ctx context.Context, kind, command string, data []byte, limit int) (result []byte, err error) {
	w.mu.Lock()
	if w.running >= 2 {
		w.mu.Unlock()
		return nil, errors.New("машина занята, повторите чуть позже")
	}
	w.running++
	w.mu.Unlock()
	defer func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		w.running--
		status := "готово"
		if err != nil {
			w.failed++
			status = "сбой"
		} else {
			w.success++
		}
		w.last = fmt.Sprintf("Последняя задача  ·  %s  ·  %s  ·  %s МСК", kind, status, time.Now().UTC().Add(3*time.Hour).Format("15:04"))
	}()
	cmd := exec.CommandContext(ctx, bridge, command)
	cmd.Stdin = bytes.NewReader(data)
	output := &boundedOutput{remaining: limit}
	cmd.Stdout = struct{ io.Writer }{output}
	var diagnostic bytes.Buffer
	if kind == "ping" {
		cmd.Stderr = &diagnostic
	}
	cmd.WaitDelay = 2 * time.Second
	if err = cmd.Run(); err != nil {
		if strings.Contains(diagnostic.String(), "Host key verification failed") || strings.Contains(diagnostic.String(), "HOST IDENTIFICATION HAS CHANGED") {
			return nil, errCloudHostKey
		}
		return output.Bytes(), errors.New("облачная задача не выполнена")
	}
	return output.Bytes(), nil
}
func cloudEnabled() bool { return os.Getenv("KARITA_CLOUD_JOBS") == "1" }
func (b *Bot) cloudJob(ctx context.Context, q jobRequest) ([]byte, error) {
	if !cloudEnabled() {
		return nil, errors.New("облачная машина отключена")
	}
	data, err := json.Marshal(q)
	if err != nil {
		return nil, err
	}
	limit := 2 << 20
	if q.Kind == "pdf" {
		limit = 30 << 20
	}
	return b.jobs.run(ctx, q.Kind, cloudCommand, data, limit)
}

func (b *Bot) page(ctx context.Context, uid int64, raw string, code int) pageSnapshot {
	if cloudEnabled() && b.auth.Allows(uid, "cloud") && len(raw) <= 2<<20 {
		c, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		out, err := b.cloudJob(c, jobRequest{Kind: "page", HTML: raw, Code: code})
		var snap pageSnapshot
		if err == nil && json.Unmarshal(out, &snap) == nil && snap.Status != "" {
			return snap
		}
	}
	return inspectPageSnapshot(raw, code)
}
func (b *Bot) events(ctx context.Context, raw, host string) []kassirEvent {
	if cloudEnabled() {
		c, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		out, err := b.cloudJob(c, jobRequest{Kind: "events", HTML: raw, Host: host})
		var events []kassirEvent
		if err == nil && json.Unmarshal(out, &events) == nil {
			for _, e := range events {
				if !strings.HasPrefix(e.URL, host+"/") {
					return parseKassirHTML(raw, host)
				}
			}
			return events
		}
	}
	return parseKassirHTML(raw, host)
}

func readAlbum(paths []string) ([][]byte, error) {
	if len(paths) == 0 || len(paths) > 12 {
		return nil, errors.New("выберите от 1 до 12 фото")
	}
	var images [][]byte
	remaining := int64(albumLimit)
	for _, path := range paths {
		f, err := os.Open(path)
		if err != nil {
			return nil, errors.New("фото недоступно, добавьте его заново")
		}
		data, err := io.ReadAll(io.LimitReader(f, remaining+1))
		f.Close()
		remaining -= int64(len(data))
		if err != nil || len(data) == 0 || remaining < 0 {
			return nil, errors.New("проверьте фото, общий лимит 20 МБ")
		}
		images = append(images, data)
	}
	return images, nil
}

var localPhotoSlot = make(chan struct{}, 1)
var allPhotoSlots = make(chan struct{}, 2)

func (b *Bot) photoJob(uid int64, kind string, paths []string) ([]byte, error) {
	if !b.auth.Allows(uid, "photos") || (kind == "ocr" && !b.auth.Allows(uid, "ocr")) || (kind == "pdf" && !b.auth.Allows(uid, "pdf")) {
		return nil, errors.New("доступ закрыт")
	}
	select {
	case allPhotoSlots <- struct{}{}:
		defer func() { <-allPhotoSlots }()
	default:
		return nil, errors.New("обработка фото занята, повторите чуть позже")
	}
	images, err := readAlbum(paths)
	if err != nil {
		return nil, err
	}
	req := jobRequest{Kind: kind, Photos: images}
	ctx, cancel := context.WithTimeout(context.Background(), 70*time.Second)
	defer cancel()
	if cloudEnabled() && b.auth.Allows(uid, "cloud") {
		return b.cloudJob(ctx, req)
	}
	select {
	case localPhotoSlot <- struct{}{}:
		defer func() { <-localPhotoSlot }()
	default:
		return nil, errors.New("обработка фото занята, повторите чуть позже")
	}
	data, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	out := &boundedOutput{remaining: 30 << 20}
	if runPhotos(data, struct{ io.Writer }{out}, os.Getenv("KARITA_PRIVATE_PHOTOS") == "1") != nil {
		return nil, errors.New("проверьте формат фотографий или уменьшите подборку")
	}
	return out.Bytes(), nil
}

func (b *Bot) ocr(uid int64, items []photoBatchItem) []string {
	paths := make([]string, len(items))
	for i, it := range items {
		paths[i] = it.LocalPath
	}
	data, err := b.photoJob(uid, "ocr", paths)
	var texts []string
	if err != nil || json.Unmarshal(data, &texts) != nil || len(texts) != len(paths) {
		return nil
	}
	return texts
}

func (b *Bot) selectedPaths(uid int64) []string {
	s := b.loadStudioSession(uid)
	b.studioLock()
	defer b.studioUnlock()
	var paths []string
	for _, a := range s.Assets {
		if a.SelectedForPDF && filepath.IsLocal(a.RelPath) && strings.HasPrefix(a.RelPath, "assets/") {
			paths = append(paths, filepath.Join(b.studioUserDir(uid), a.RelPath))
		}
	}
	return paths
}
