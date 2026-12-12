package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"

	"golang.org/x/term"

	"github.com/so1ve/mx2tg/internal/bridge"
	"github.com/so1ve/mx2tg/internal/config"
	"github.com/so1ve/mx2tg/internal/matrix"
	"github.com/so1ve/mx2tg/internal/store"
	"github.com/so1ve/mx2tg/internal/telegram"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "login" {
		runLogin(os.Args[2:])
		return
	}

	configPath := flag.String("config", envOrDefault("MX2TG_CONFIG", "config.toml"), "Path to TOML configuration file")
	flag.Parse()

	cfg, err := config.Load(*configPath)
	if err != nil {
		slog.Error("load config failed", "err", err)
		os.Exit(1)
	}

	log := newLogger(cfg.LogLevel)
	slog.SetDefault(log)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	st, err := store.Open(filepath.Join(cfg.DataDir, "mx2tg.db"))
	if err != nil {
		log.Error("open store failed", "err", err)
		os.Exit(1)
	}
	defer st.Close()

	tg := telegram.NewClient(cfg.Telegram.APIBaseURL, cfg.Telegram.BotToken)
	me, err := tg.GetMe(ctx)
	if err != nil {
		log.Error("telegram getMe failed", "err", err)
		os.Exit(1)
	}
	log.Info("telegram bot authenticated", "bot_username", me.Username, "bot_id", me.ID)

	mx, err := matrix.New(ctx, cfg, st, log)
	if err != nil {
		log.Error("matrix client init failed", "err", err)
		os.Exit(1)
	}
	defer mx.Close()

	br := bridge.New(cfg, st, mx, tg, log)
	if err := br.RegisterCommands(ctx); err != nil {
		log.Warn("register telegram bot commands failed", "err", err)
	}
	mx.SetHandlers(matrix.EventHandlers{
		OnMessage: func(msg matrix.IncomingMessage) {
			br.HandleMatrixMessage(ctx, msg)
		},
		OnReaction: func(react matrix.IncomingReaction) {
			br.HandleMatrixReaction(ctx, react)
		},
		OnRedaction: func(red matrix.IncomingRedaction) {
			br.HandleMatrixRedaction(ctx, red)
		},
		OnInvite: func(inv matrix.IncomingInvite) {
			br.HandleMatrixInvite(ctx, inv)
		},
		OnTyping: func(typing matrix.IncomingTyping) {
			br.HandleMatrixTyping(ctx, typing)
		},
	})

	log.Info("mx2tg started",
		"matrix_user", mx.UserID(),
		"matrix_device", mx.DeviceID(),
		"supergroup_id", cfg.Telegram.SupergroupID,
	)

	var wg sync.WaitGroup
	errCh := make(chan error, 2)

	wg.Add(1)
	go func() {
		defer wg.Done()
		if err := mx.StartSync(ctx); err != nil && !errors.Is(err, context.Canceled) {
			errCh <- err
		}
	}()

	wg.Add(1)
	go func() {
		defer wg.Done()
		if err := br.RunTelegramPoller(ctx); err != nil && !errors.Is(err, context.Canceled) {
			errCh <- err
		}
	}()

	select {
	case <-ctx.Done():
		log.Info("shutting down mx2tg")
	case err := <-errCh:
		log.Error("fatal loop error", "err", err)
		stop()
	}

	_ = mx.Close()
	wg.Wait()
}

func runLogin(args []string) {
	fs := flag.NewFlagSet("login", flag.ExitOnError)
	configPath := fs.String("config", envOrDefault("MX2TG_CONFIG", "config.toml"), "Path to TOML configuration file")
	useSSO := fs.Bool("sso", true, "Use Matrix SSO (e.g. Pocket ID) browser login")
	usePassword := fs.Bool("password", false, "Prompt interactively for Matrix password (no echo; never stored in config)")
	idp := fs.String("idp", "", "Optional SSO identity provider ID (auto-detected if empty)")
	listenAddr := fs.String("listen", "127.0.0.1:0", "Local callback address for SSO redirect")
	loginToken := fs.String("token", "", "Exchange a Matrix m.login.token directly instead of starting SSO callback")
	_ = fs.Parse(args)

	cfg, err := config.Load(*configPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "load config failed: %v\n", err)
		os.Exit(1)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	st, err := store.Open(filepath.Join(cfg.DataDir, "mx2tg.db"))
	if err != nil {
		fmt.Fprintf(os.Stderr, "open store failed: %v\n", err)
		os.Exit(1)
	}
	defer st.Close()

	var sess store.Session
	switch {
	case *loginToken != "":
		sess, err = matrix.LoginWithToken(ctx, cfg, st, *loginToken)
	case *usePassword:
		pw, readErr := readPasswordPrompt(fmt.Sprintf("Password for %s: ", cfg.Matrix.UserID))
		if readErr != nil {
			fmt.Fprintf(os.Stderr, "read password failed: %v\n", readErr)
			os.Exit(1)
		}
		sess, err = matrix.LoginWithPassword(ctx, cfg, st, pw)
	case *useSSO:
		sess, err = matrix.LoginSSO(ctx, cfg, st, *listenAddr, *idp, func(loginURL, idpName string) {
			if idpName != "" {
				fmt.Printf("Open this URL in your browser to sign in with %s:\n\n  %s\n\nWaiting for callback...\n", idpName, loginURL)
			} else {
				fmt.Printf("Open this URL in your browser to sign in via SSO:\n\n  %s\n\nWaiting for callback...\n", loginURL)
			}
		})
	default:
		fmt.Fprintln(os.Stderr, "specify --sso, --password, or --token <login_token>")
		os.Exit(2)
	}

	if err != nil {
		fmt.Fprintf(os.Stderr, "login failed: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("Logged in as %s (device %s). Session saved to %s.\n", sess.UserID, sess.DeviceID, filepath.Join(cfg.DataDir, "mx2tg.db"))
}

func readPasswordPrompt(prompt string) (string, error) {
	fd := int(os.Stdin.Fd())
	if term.IsTerminal(fd) {
		fmt.Fprint(os.Stderr, prompt)
		raw, err := term.ReadPassword(fd)
		fmt.Fprintln(os.Stderr)
		if err != nil {
			return "", err
		}
		return string(raw), nil
	}
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil && line == "" {
		return "", err
	}
	return strings.TrimRight(line, "\r\n"), nil
}

func envOrDefault(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func newLogger(level string) *slog.Logger {
	var lvl slog.Level
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "debug":
		lvl = slog.LevelDebug
	case "warn", "warning":
		lvl = slog.LevelWarn
	case "error":
		lvl = slog.LevelError
	default:
		lvl = slog.LevelInfo
	}
	return slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: lvl}))
}
