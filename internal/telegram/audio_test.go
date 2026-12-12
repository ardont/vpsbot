package telegram

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestAudioExtensionAndIntentHelpers(t *testing.T) {
	if !isPureAudioExt(".WAV") || !isPureAudioExt(".ogg") || !isPureAudioExt(".m4a") {
		t.Fatal("expected wav/ogg/m4a to be pure audio")
	}
	if isPureAudioExt(".mp4") || !isMediaTranscriptExt(".mp4") {
		t.Fatal("expected mp4 to be media-only, not pure audio")
	}
	if !wantsDirectTranscriptMarkdown("Расшифруй мне этот файл и пришли md") {
		t.Fatal("expected direct transcript markdown for 'Расшифруй мне этот файл и пришли md'")
	}
	if wantsDirectTranscriptMarkdown("Расшифруй и выдели главные задачи") {
		t.Fatal("expected extra analysis question not to skip AI step")
	}
	if !wantsSplitAudioParts("Раздели на части и расшифруй") {
		t.Fatal("expected split parts intent detection")
	}
}

func TestBinarySplitAndRejoin(t *testing.T) {
	tmp := t.TempDir()
	src := filepath.Join(tmp, "sample.wav")
	payload := bytes.Repeat([]byte("ABCD1234"), 150) // 1200 bytes
	if err := os.WriteFile(src, payload, 0600); err != nil {
		t.Fatal(err)
	}

	parts, err := splitBinaryFileIntoParts(src, filepath.Join(tmp, "parts"), 500)
	if err != nil {
		t.Fatalf("splitBinaryFileIntoParts: %v", err)
	}
	if len(parts) != 3 {
		t.Fatalf("got %d parts, want 3", len(parts))
	}
	if !areRawSplitParts(parts) {
		t.Fatal("expected areRawSplitParts to return true")
	}

	rejoined := filepath.Join(tmp, "rejoined.wav")
	if err := joinRawSplitParts(parts, rejoined); err != nil {
		t.Fatalf("joinRawSplitParts: %v", err)
	}
	got, err := os.ReadFile(rejoined)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("rejoined bytes len=%d != want len=%d", len(got), len(payload))
	}
}

func TestFFmpegSplitAndMergedTranscription(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}

	tmp := t.TempDir()
	wavPath := filepath.Join(tmp, "long_recording.wav")
	// Generate a 5-second synthetic 16 kHz mono WAV (~160 KB) and test 2s segment splitting.
	cmd := exec.Command("ffmpeg", "-hide_banner", "-loglevel", "error", "-y",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=5",
		"-ar", "16000", "-ac", "1", wavPath)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg generate wav failed: %v (%s)", err, string(out))
	}

	// Verify fast path returns 1 chunk when file is <=4MB and duration <= segmentSec:
	chunksSmall, dur, err := splitAudioIntoChunks(wavPath, filepath.Join(tmp, "small"), 10)
	if err != nil {
		t.Fatalf("splitAudioIntoChunks(small): %v", err)
	}
	if len(chunksSmall) != 1 || dur < 4.5 {
		t.Fatalf("unexpected small path result: len=%d dur=%v", len(chunksSmall), dur)
	}

	// Verify ffmpeg segmentation splits when duration > segmentSec (5s @ 2s = 3 chunks):
	chunks, bigDur, err := splitAudioIntoChunks(wavPath, filepath.Join(tmp, "split_out"), 2)
	if err != nil {
		t.Fatalf("splitAudioIntoChunks(split): %v", err)
	}
	if len(chunks) != 3 {
		t.Fatalf("got %d chunks for 5s @ 2s, want 3", len(chunks))
	}
	if bigDur < 4.5 {
		t.Fatalf("unexpected duration: %v", bigDur)
	}

	// Mock Groq Whisper endpoint and verify multi-chunk transcription + prompt continuity + markdown merging!
	var seenPrompts []string
	var callNum int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseMultipartForm(16 << 20); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		callNum++
		seenPrompts = append(seenPrompts, r.FormValue("prompt"))
		f, hdr, err := r.FormFile("file")
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		_, _ = io.ReadAll(f)
		f.Close()

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{
			"text": fmt.Sprintf("Фрагмент %d из %s.", callNum, hdr.Filename),
		})
	}))
	defer srv.Close()

	origEndpoint := groqAudioEndpoint
	groqAudioEndpoint = srv.URL
	defer func() { groqAudioEndpoint = origEndpoint }()

	bot := &Bot{}
	var segs []transcriptSegment
	prevPrompt := ""
	for i, ch := range chunks {
		txt, err := bot.transcribeAudioCloudWithPrompt(ch.Path, "gsk_test", "", prevPrompt)
		if err != nil {
			t.Fatalf("chunk %d transcribe error: %v", i, err)
		}
		segs = append(segs, transcriptSegment{
			Index:    i,
			StartSec: ch.StartSec,
			EndSec:   ch.EndSec,
			Text:     txt,
			Source:   ch.SourceRef,
		})
		prevPrompt = tailRunes(txt, 180)
	}

	if len(seenPrompts) != 3 || seenPrompts[0] != "" || !strings.Contains(seenPrompts[1], "Фрагмент 1") {
		t.Fatalf("unexpected prompt continuity: %#v", seenPrompts)
	}

	merged := mergeTranscriptSegments(segs, bigDur)
	md := buildTranscriptMarkdown("Тестовая запись", merged)
	if !strings.Contains(md, "Фрагмент 1") || !strings.Contains(md, "Фрагмент 3") || !strings.Contains(md, "## Разбивка по фрагментам") {
		t.Fatalf("markdown missing merged segments:\n%s", md)
	}
}
