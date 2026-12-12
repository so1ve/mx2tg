package matrix

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/so1ve/mx2tg/internal/config"
	"github.com/so1ve/mx2tg/internal/store"
)

func TestBuildSSORedirectURLAndTokenExchange(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/_matrix/client/v3/login":
			if r.Method == http.MethodGet {
				_, _ = w.Write([]byte(`{"flows":[{"type":"m.login.token"},{"type":"m.login.sso","identity_providers":[{"id":"tuwunel","name":"Pocket ID"}]}]}`))
				return
			}
			var req map[string]any
			_ = json.NewDecoder(r.Body).Decode(&req)
			switch req["type"] {
			case "m.login.token":
				if req["token"] != "tok_sso_123" {
					http.Error(w, "bad token login req", http.StatusBadRequest)
					return
				}
				_, _ = w.Write([]byte(`{"user_id":"@i:so1ve.dev","device_id":"SSO_DEV","access_token":"syt_abc"}`))
			case "m.login.password":
				if req["password"] != "secret_pw" {
					http.Error(w, "bad password login req", http.StatusUnauthorized)
					return
				}
				_, _ = w.Write([]byte(`{"user_id":"@i:so1ve.dev","device_id":"PW_DEV","access_token":"syt_pw"}`))
			default:
				http.Error(w, "unknown login type", http.StatusBadRequest)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	ctx := context.Background()
	u, name, err := BuildSSORedirectURL(ctx, srv.URL, "http://127.0.0.1:9999/callback", "")
	if err != nil {
		t.Fatalf("BuildSSORedirectURL: %v", err)
	}
	if name != "Pocket ID" {
		t.Fatalf("expected Pocket ID, got %q", name)
	}
	if !strings.Contains(u, "/_matrix/client/v3/login/sso/redirect/tuwunel?redirectUrl=") {
		t.Fatalf("unexpected sso url: %s", u)
	}

	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	cfg := &config.Config{
		Matrix: config.MatrixConfig{
			Homeserver: srv.URL,
			UserID:     "@i:so1ve.dev",
			DeviceName: "mx2tg",
		},
	}
	sess, err := LoginWithToken(ctx, cfg, st, "tok_sso_123")
	if err != nil {
		t.Fatalf("LoginWithToken: %v", err)
	}
	if sess.DeviceID != "SSO_DEV" || sess.AccessToken != "syt_abc" {
		t.Fatalf("unexpected session: %+v", sess)
	}
	saved, ok, err := st.GetSession()
	if err != nil || !ok || saved != sess {
		t.Fatalf("persisted session mismatch: got=%+v ok=%v err=%v", saved, ok, err)
	}

	pwSess, err := LoginWithPassword(ctx, cfg, st, "secret_pw")
	if err != nil {
		t.Fatalf("LoginWithPassword: %v", err)
	}
	if pwSess.DeviceID != "PW_DEV" || pwSess.AccessToken != "syt_pw" {
		t.Fatalf("unexpected password session: %+v", pwSess)
	}
}
