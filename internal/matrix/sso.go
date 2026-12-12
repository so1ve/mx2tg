package matrix

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/id"

	"github.com/so1ve/mx2tg/internal/config"
	"github.com/so1ve/mx2tg/internal/store"
)

type loginFlowsResponse struct {
	Flows []struct {
		Type              string `json:"type"`
		IdentityProviders []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"identity_providers,omitempty"`
	} `json:"flows"`
}

// BuildSSORedirectURL queries /_matrix/client/v3/login and builds the SSO redirect URL.
func BuildSSORedirectURL(ctx context.Context, homeserver, callbackURL, preferredIDP string) (string, string, error) {
	hs := strings.TrimRight(homeserver, "/")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, hs+"/_matrix/client/v3/login", nil)
	if err != nil {
		return "", "", err
	}
	client := &http.Client{Timeout: 15 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return "", "", fmt.Errorf("fetch login flows: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", "", fmt.Errorf("fetch login flows: HTTP %d", resp.StatusCode)
	}

	var flows loginFlowsResponse
	if err := json.NewDecoder(resp.Body).Decode(&flows); err != nil {
		return "", "", fmt.Errorf("decode login flows: %w", err)
	}

	ssoSupported := false
	idpID := strings.TrimSpace(preferredIDP)
	idpName := idpID
	for _, f := range flows.Flows {
		if f.Type != "m.login.sso" {
			continue
		}
		ssoSupported = true
		if idpID == "" && len(f.IdentityProviders) > 0 {
			idpID = f.IdentityProviders[0].ID
			idpName = f.IdentityProviders[0].Name
		} else if idpID != "" {
			for _, p := range f.IdentityProviders {
				if p.ID == idpID {
					idpName = p.Name
					break
				}
			}
		}
		break
	}
	if !ssoSupported {
		return "", "", errors.New("homeserver does not advertise m.login.sso flow")
	}

	path := "/_matrix/client/v3/login/sso/redirect"
	if idpID != "" {
		path += "/" + url.PathEscape(idpID)
	}
	redirectURL := fmt.Sprintf("%s%s?redirectUrl=%s", hs, path, url.QueryEscape(callbackURL))
	return redirectURL, idpName, nil
}

// LoginWithPassword authenticates via m.login.password and persists the resulting device session.
func LoginWithPassword(ctx context.Context, cfg *config.Config, st *store.Store, password string) (store.Session, error) {
	if password == "" {
		return store.Session{}, errors.New("empty password")
	}
	raw, err := mautrix.NewClient(cfg.Matrix.Homeserver, "", "")
	if err != nil {
		return store.Session{}, fmt.Errorf("create mautrix client: %w", err)
	}
	resp, err := raw.Login(ctx, &mautrix.ReqLogin{
		Type: mautrix.AuthTypePassword,
		Identifier: mautrix.UserIdentifier{
			Type: mautrix.IdentifierTypeUser,
			User: cfg.Matrix.UserID,
		},
		Password:                 password,
		DeviceID:                 id.DeviceID(cfg.Matrix.DeviceID),
		InitialDeviceDisplayName: cfg.Matrix.DeviceName,
		StoreCredentials:         true,
	})
	if err != nil {
		return store.Session{}, fmt.Errorf("matrix password login: %w", err)
	}
	if cfg.Matrix.UserID != "" && resp.UserID.String() != cfg.Matrix.UserID {
		_, _ = raw.Logout(ctx)
		return store.Session{}, fmt.Errorf("logged in as %s, expected %s", resp.UserID, cfg.Matrix.UserID)
	}
	sess := store.Session{
		UserID:      resp.UserID.String(),
		DeviceID:    resp.DeviceID.String(),
		AccessToken: resp.AccessToken,
	}
	if err := st.SaveSession(sess); err != nil {
		return store.Session{}, fmt.Errorf("save session: %w", err)
	}
	return sess, nil
}

// LoginWithToken exchanges a Matrix m.login.token loginToken for a persistent device session.
func LoginWithToken(ctx context.Context, cfg *config.Config, st *store.Store, loginToken string) (store.Session, error) {
	loginToken = strings.TrimSpace(loginToken)
	if loginToken == "" {
		return store.Session{}, errors.New("empty login token")
	}
	raw, err := mautrix.NewClient(cfg.Matrix.Homeserver, "", "")
	if err != nil {
		return store.Session{}, fmt.Errorf("create mautrix client: %w", err)
	}
	resp, err := raw.Login(ctx, &mautrix.ReqLogin{
		Type:                     mautrix.AuthTypeToken,
		Token:                    loginToken,
		DeviceID:                 id.DeviceID(cfg.Matrix.DeviceID),
		InitialDeviceDisplayName: cfg.Matrix.DeviceName,
		StoreCredentials:         true,
	})
	if err != nil {
		return store.Session{}, fmt.Errorf("exchange login token: %w", err)
	}
	if cfg.Matrix.UserID != "" && resp.UserID.String() != cfg.Matrix.UserID {
		// Best-effort logout of the unintended session before failing.
		_, _ = raw.Logout(ctx)
		return store.Session{}, fmt.Errorf("logged in as %s, expected %s", resp.UserID, cfg.Matrix.UserID)
	}
	sess := store.Session{
		UserID:      resp.UserID.String(),
		DeviceID:    resp.DeviceID.String(),
		AccessToken: resp.AccessToken,
	}
	if err := st.SaveSession(sess); err != nil {
		return store.Session{}, fmt.Errorf("save session: %w", err)
	}
	return sess, nil
}

// LoginSSO runs a temporary local callback server, prints the SSO URL via onURL,
// waits for the browser redirect containing loginToken, and persists the resulting session.
func LoginSSO(ctx context.Context, cfg *config.Config, st *store.Store, listenAddr, preferredIDP string, onURL func(loginURL, idpName string)) (store.Session, error) {
	if listenAddr == "" {
		listenAddr = "127.0.0.1:0"
	}
	ln, err := net.Listen("tcp", listenAddr)
	if err != nil {
		return store.Session{}, fmt.Errorf("listen on %s: %w", listenAddr, err)
	}
	defer ln.Close()

	callbackURL := fmt.Sprintf("http://%s/callback", ln.Addr().String())
	loginURL, idpName, err := BuildSSORedirectURL(ctx, cfg.Matrix.Homeserver, callbackURL, preferredIDP)
	if err != nil {
		return store.Session{}, err
	}

	tokenCh := make(chan string, 1)
	mux := http.NewServeMux()
	mux.HandleFunc("/callback", func(w http.ResponseWriter, r *http.Request) {
		tok := strings.TrimSpace(r.URL.Query().Get("loginToken"))
		if tok == "" {
			http.Error(w, "missing loginToken query parameter", http.StatusBadRequest)
			return
		}
		select {
		case tokenCh <- tok:
		default:
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, "<!doctype html><html><body><h2>mx2tg login complete</h2><p>You can close this tab and return to your terminal.</p></body></html>")
	})

	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	defer func() {
		shutCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutCtx)
	}()

	if onURL != nil {
		onURL(loginURL, idpName)
	}

	select {
	case <-ctx.Done():
		return store.Session{}, ctx.Err()
	case tok := <-tokenCh:
		return LoginWithToken(ctx, cfg, st, tok)
	}
}
