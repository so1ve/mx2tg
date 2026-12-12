package bridge

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/gif"
	"os"
	"path/filepath"
	"testing"

	"github.com/so1ve/mx2tg/internal/matrix"
	"github.com/so1ve/mx2tg/internal/telegram"
)

func makeTinyGIF(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewPaletted(image.Rect(0, 0, w, h), color.Palette{color.Transparent, color.Black})
	var buf bytes.Buffer
	if err := gif.Encode(&buf, img, nil); err != nil {
		t.Fatalf("encode gif: %v", err)
	}
	return buf.Bytes()
}

func TestStickerConversionAndFallback(t *testing.T) {
	b, _, mx, tg := newTestHarness(t)
	ctx := context.Background()

	// Create DM binding first.
	b.HandleMatrixMessage(ctx, matrix.IncomingMessage{
		EventID:    "$s0",
		RoomID:     "!dm_alice:so1ve.dev",
		Sender:     "@alice:so1ve.dev",
		SenderName: "Alice",
		MsgType:    "m.text",
		Body:       "hi",
	})
	topicID := tg.topics[0].MessageThreadID

	tg.files["stk_webm"] = []byte("FAKE_WEBM")
	tg.files["stk_tgs"] = []byte("FAKE_TGS")
	tg.files["stk_webp"] = []byte("FAKE_WEBP")

	// Install fake ffmpeg and lottieconverter in a temp bin dir that write a valid 64x48 GIF.
	binDir := t.TempDir()
	tinyGIF := makeTinyGIF(t, 64, 48)
	gifPath := filepath.Join(binDir, "sample.gif")
	if err := os.WriteFile(gifPath, tinyGIF, 0o600); err != nil {
		t.Fatalf("write sample gif: %v", err)
	}

	fakeFFmpeg := filepath.Join(binDir, "ffmpeg")
	scriptFFmpeg := "#!/bin/sh\nout=\"\"\nfor arg in \"$@\"; do out=\"$arg\"; done\ncp '" + gifPath + "' \"$out\"\n"
	if err := os.WriteFile(fakeFFmpeg, []byte(scriptFFmpeg), 0o755); err != nil {
		t.Fatalf("write fake ffmpeg: %v", err)
	}

	fakeLottie := filepath.Join(binDir, "lottieconverter")
	scriptLottie := "#!/bin/sh\ncp '" + gifPath + "' \"$2\"\n"
	if err := os.WriteFile(fakeLottie, []byte(scriptLottie), 0o755); err != nil {
		t.Fatalf("write fake lottieconverter: %v", err)
	}

	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	// 1. Video (.webm) sticker -> converted to GIF m.sticker with emoji body.
	b.HandleTelegramUpdate(ctx, telegram.Update{
		Message: &telegram.Message{
			MessageID:       401,
			MessageThreadID: topicID,
			IsTopicMessage:  true,
			Chat:            telegram.Chat{ID: -100999},
			From:            &telegram.User{ID: 12345},
			Sticker: &telegram.Sticker{
				FileID:  "stk_webm",
				IsVideo: true,
				Emoji:   "🐷",
				Width:   512,
				Height:  512,
			},
		},
	})
	if len(mx.sentMedia) != 1 {
		t.Fatalf("expected 1 media sent, got %d", len(mx.sentMedia))
	}
	got := mx.sentMedia[0].media
	if got.MsgType != "m.sticker" || got.MimeType != "image/gif" || got.Caption != "🐷" || got.Width != 64 || got.Height != 48 {
		t.Fatalf("unexpected webm sticker result: %+v", got)
	}

	// 2. Animated (.tgs) sticker -> converted to GIF m.sticker.
	b.HandleTelegramUpdate(ctx, telegram.Update{
		Message: &telegram.Message{
			MessageID:       402,
			MessageThreadID: topicID,
			IsTopicMessage:  true,
			Chat:            telegram.Chat{ID: -100999},
			From:            &telegram.User{ID: 12345},
			Sticker: &telegram.Sticker{
				FileID:     "stk_tgs",
				IsAnimated: true,
				Emoji:      "✨",
				Width:      512,
				Height:     512,
			},
		},
	})
	if len(mx.sentMedia) != 2 {
		t.Fatalf("expected 2 media sent, got %d", len(mx.sentMedia))
	}
	got2 := mx.sentMedia[1].media
	if got2.MsgType != "m.sticker" || got2.MimeType != "image/gif" || got2.Caption != "✨" {
		t.Fatalf("unexpected tgs sticker result: %+v", got2)
	}

	// 3. Static (.webp) sticker -> stays m.sticker image/webp with emoji body.
	b.HandleTelegramUpdate(ctx, telegram.Update{
		Message: &telegram.Message{
			MessageID:       403,
			MessageThreadID: topicID,
			IsTopicMessage:  true,
			Chat:            telegram.Chat{ID: -100999},
			From:            &telegram.User{ID: 12345},
			Sticker: &telegram.Sticker{
				FileID: "stk_webp",
				Emoji:  "😄",
				Width:  512,
				Height: 512,
			},
		},
	})
	got3 := mx.sentMedia[2].media
	if got3.MsgType != "m.sticker" || got3.MimeType != "image/webp" || got3.Caption != "😄" {
		t.Fatalf("unexpected static sticker result: %+v", got3)
	}

	// 4. Without ffmpeg in PATH, webm sticker falls back gracefully to m.video.
	t.Setenv("PATH", t.TempDir())
	b.HandleTelegramUpdate(ctx, telegram.Update{
		Message: &telegram.Message{
			MessageID:       404,
			MessageThreadID: topicID,
			IsTopicMessage:  true,
			Chat:            telegram.Chat{ID: -100999},
			From:            &telegram.User{ID: 12345},
			Sticker: &telegram.Sticker{
				FileID:  "stk_webm",
				IsVideo: true,
				Emoji:   "🐷",
			},
		},
	})
	got4 := mx.sentMedia[3].media
	if got4.MsgType != "m.video" || got4.MimeType != "video/webm" {
		t.Fatalf("expected fallback to m.video video/webm, got %+v", got4)
	}
}
