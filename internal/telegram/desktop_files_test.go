package telegram

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestTransferLimitsAndIdentity(t *testing.T) {
	b := panelFixture(t)
	b.auth.TouchUsername(2, "alice_5")
	if b.transferFolder(2, "desk2") != "alice_5-2" || b.transferFolder(-1, "control") == "" {
		t.Fatal("missing user folder")
	}
	for _, id := range []int64{1, 2, -2} {
		if b.transferFolder(id, "control") != "" || b.transferFolder(id, "view") != "" {
			t.Fatal("file access on shared display")
		}
	}
	for _, raw := range []string{
		`clip:{"f":"pick","name":"passwd"}`, `clip:{"f":"open","path":"/etc"}`,
		`clip:{"f":"profile","name":"other"}`, `clip:{"f":"get","name":"abc"}`, `clip:{"f":"start","name":"../../file","size":1}`,
		`clip:{"f":"start","name":".env","size":12}`, `clip:{"f":"start","name":"ok","size":33554433}`, `clip:{"f":"start","name":"ok","size":-1}`,
		`clip:{"f":"chunk","data":"` + strings.Repeat("x", 65537) + `"}`,
	} {
		if uploadLine([]byte(raw)) != nil || clipLine([]byte(raw)) != nil {
			t.Fatal("invalid transfer accepted")
		}
	}
	for _, raw := range []string{`clip:{"f":"start","name":"Отчёт.jpg","size":100}`, `clip:{"f":"chunk","data":"cQ=="}`, `clip:{"f":"end"}`, `clip:{"f":"abort"}`, `clip:{"f":"pick"}`, `clip:{"f":"open"}`} {
		if !json.Valid(uploadLine([]byte(raw))) || clipLine([]byte(raw)) != nil {
			t.Fatal("rejected valid frame")
		}
	}
}
