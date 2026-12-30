package telegram

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestDesktopSearchRights(t *testing.T) {
	b := panelFixture(t)
	for _, id := range []int64{0, 1, 2, 3, -2} {
		if b.desktopSearchAllowed(id, "view") || b.desktopSearchAllowed(id, "control") {
			t.Fatal("shared access inherited quota", id)
		}
	}
	if !b.desktopSearchAllowed(-1, "control") || !b.desktopSearchAllowed(2, "desk1") ||
		b.desktopSearchAllowed(1, "desk1") || b.desktopSearchAllowed(3, "desk2") {
		t.Fatal("incorrect account or seat")
	}
	if err := b.auth.SetFeature(1, 2, "search", false); err != nil || b.desktopSearchAllowed(2, "desk2") {
		t.Fatal("search not revoked", err)
	}
}

func TestDesktopSearchLimitAndRevocation(t *testing.T) {
	b := panelFixture(t)
	requested := make(chan struct{}, 1)
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requested <- struct{}{}
		<-release
		fmt.Fprint(w, `{"choices":[{"message":{"content":"private answer"}}]}`)
	}))
	defer srv.Close()
	t.Setenv("GROQ_API_KEY", "fixture")
	old := groqChatURL
	groqChatURL = srv.URL
	defer func() { groqChatURL = old }()
	var search desktopSearch
	replies := make(chan string, 5)
	send := func(_ int, data []byte) error { replies <- string(data); return nil }
	ask := func(q string) { search.start(context.Background(), b, 2, "desk1", q, send) }
	ask(strings.Repeat("я", 501))
	if !strings.HasPrefix(<-replies, "web:error:") {
		t.Fatal("long query accepted")
	}
	ask("проверка")
	select {
	case <-requested:
	case <-time.After(3 * time.Second):
		close(release)
		t.Fatal("no request")
	}
	ask("duplicate")
	err := b.auth.SetFeature(1, 2, "search", false)
	close(release)
	if err != nil || <-replies != "web:denied" {
		t.Fatal("revoked while searching", err)
	}
	if err := b.auth.SetFeature(1, 2, "search", true); err != nil {
		t.Fatal(err)
	}
	for search.busy.Load() {
		time.Sleep(time.Millisecond)
	}
	ask("retry")
	if !strings.HasPrefix(<-replies, "web:error:") || len(requested) != 0 {
		t.Fatal("duplicate request or absent cooldown")
	}
}
