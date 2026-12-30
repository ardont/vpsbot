package telegram

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestOwnerImagesPrivate(t *testing.T) {
	b := panelFixture(t)
	t.Setenv("KARITA_OWNER_IMAGES", "1")
	if p, _, err := b.pickStudioProvider(1, "openai"); p != ownerImageProvider || err != nil {
		t.Fatal("owner provider not active")
	}
	if err := b.auth.SetImageAccess(1, 2, "openai"); err != nil {
		t.Fatal(err)
	}
	if p, _, err := b.pickStudioProvider(2, "openai"); p != "openai" || err != nil {
		t.Fatal("user received owner session")
	}
	for _, pair := range [][2]int64{{1, -1}, {1, 2}, {2, 2}, {3, 3}} {
		if _, err := b.ownerImage(pair[0], pair[1], "hello", ""); err == nil {
			t.Fatal("non-owner or group generation")
		}
	}
	if _, err := imageThread([]byte(`{"type":"thread.started","thread_id":"../../etc"}`)); err == nil {
		t.Fatal("invalid thread id")
	}
	if _, err := imageThread([]byte(`{"type":"turn.completed","text":"/tmp/ok.png"}`)); err == nil {
		t.Fatal("trusted a model path")
	}
	root := t.TempDir()
	const id = "00000000-0000-0000-0000-000000000001"
	if err := os.Mkdir(filepath.Join(root, id), 0700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(root, "other.png")
	os.WriteFile(target, makeTestPNG(t), 0600)
	os.Symlink(target, filepath.Join(root, id, "fake.png"))
	if _, err := readGeneratedImage(root, id); err == nil {
		t.Fatal("trusted a symlink")
	}
}

func TestOwnerImagesLive(t *testing.T) {
	path := os.Getenv("KARITA_IMAGE_FIXTURE")
	if path == "" {
		t.Skip("requires explicit test image and a configured CLI")
	}
	b := panelFixture(t)
	t.Setenv("KARITA_OWNER_IMAGES", "1")
	ref, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(b.studioUserDir(1), "assets", "sample.png")
	if err = os.MkdirAll(filepath.Dir(src), 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(src, ref, 0600); err != nil {
		t.Fatal(err)
	}
	out, err := b.ownerImage(1, 1, "Keep the bird and dark background, change the bird color from mint to warm orange. No text.", src)
	if err != nil || len(out) < 1024 || bytes.Equal(out, ref) {
		t.Fatal("live edit failed", err)
	}
	if err = os.WriteFile(path+".result.png", out, 0600); err != nil {
		t.Fatal(err)
	}
}
