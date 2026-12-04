package learninghub

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestAdminClientRefreshesSecureSession(t *testing.T) {
	var logins int
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/login":
			logins++
			token := "expired"
			if logins == 2 {
				token = "fresh"
			}
			http.SetCookie(w, &http.Cookie{Name: "learning_hub_session", Value: token, Secure: true, HttpOnly: true, Path: "/"})
			w.Write([]byte("{}"))
		case "/api/dashboard":
			c, err := r.Cookie("learning_hub_session")
			if err != nil {
				t.Error("HTTPS request did not send session cookie")
			}
			if err != nil || c.Value != "fresh" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.Write([]byte("{}"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	a := NewAdminClient(srv.URL, "test-fixture")
	a.http.Transport = srv.Client().Transport
	if _, err := a.Dashboard(context.Background()); err != nil {
		t.Fatal(err)
	}
	if logins != 2 {
		t.Fatalf("login calls: %d", logins)
	}
	if NewAdminClient("http://127.0.0.1:8787", "test-fixture").Enabled() {
		t.Fatal("accepted plaintext admin origin")
	}
}
