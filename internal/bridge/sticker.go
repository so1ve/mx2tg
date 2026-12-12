package bridge

import (
	"bytes"
	"context"
	"fmt"
	"image/gif"
	"os"
	"os/exec"
	"path/filepath"
	"time"
)

const (
	stickerConvertTimeout = 20 * time.Second
	stickerMaxDimension   = 256
)

type convertedSticker struct {
	data   []byte
	width  int
	height int
}

// convertWebMStickerToGIF converts a Telegram VP9 .webm video sticker into a
// transparent animated GIF suitable for Matrix m.sticker events.
func convertWebMStickerToGIF(ctx context.Context, webmData []byte) (*convertedSticker, error) {
	ffmpegPath, err := exec.LookPath("ffmpeg")
	if err != nil {
		return nil, fmt.Errorf("ffmpeg not found in PATH: %w", err)
	}

	tmpDir, err := os.MkdirTemp("", "mx2tg-webm-*")
	if err != nil {
		return nil, fmt.Errorf("create temp dir: %w", err)
	}
	defer os.RemoveAll(tmpDir)

	inPath := filepath.Join(tmpDir, "in.webm")
	outPath := filepath.Join(tmpDir, "out.gif")
	if err := os.WriteFile(inPath, webmData, 0o600); err != nil {
		return nil, fmt.Errorf("write temp webm: %w", err)
	}

	filter := fmt.Sprintf(
		"fps=20,scale=%d:%d:force_original_aspect_ratio=decrease,split[s0][s1];[s0]palettegen=reserve_transparent=on:transparency_color=ffffff[p];[s1][p]paletteuse=alpha_threshold=128",
		stickerMaxDimension, stickerMaxDimension,
	)

	convCtx, cancel := context.WithTimeout(ctx, stickerConvertTimeout)
	defer cancel()

	// Explicitly select libvpx-vp9 so FFmpeg decodes the VP9 alpha channel.
	argsVP9 := []string{"-v", "error", "-y", "-c:v", "libvpx-vp9", "-i", inPath, "-vf", filter, "-loop", "0", "-f", "gif", outPath}
	if out, err := exec.CommandContext(convCtx, ffmpegPath, argsVP9...).CombinedOutput(); err != nil {
		// Fallback to default decoder in case the input stream is not VP9.
		argsDefault := []string{"-v", "error", "-y", "-i", inPath, "-vf", filter, "-loop", "0", "-f", "gif", outPath}
		if out2, err2 := exec.CommandContext(convCtx, ffmpegPath, argsDefault...).CombinedOutput(); err2 != nil {
			return nil, fmt.Errorf("ffmpeg webm->gif failed (%v: %s; fallback %v: %s)", err, string(out), err2, string(out2))
		}
	}

	return readConvertedGIF(outPath)
}

// convertTGSStickerToGIF converts a Telegram .tgs (gzip-compressed Lottie) sticker
// into an animated GIF via lottieconverter.
func convertTGSStickerToGIF(ctx context.Context, tgsData []byte) (*convertedSticker, error) {
	binPath, err := exec.LookPath("lottieconverter")
	if err != nil {
		return nil, fmt.Errorf("lottieconverter not found in PATH: %w", err)
	}

	tmpDir, err := os.MkdirTemp("", "mx2tg-tgs-*")
	if err != nil {
		return nil, fmt.Errorf("create temp dir: %w", err)
	}
	defer os.RemoveAll(tmpDir)

	inPath := filepath.Join(tmpDir, "in.tgs")
	outPath := filepath.Join(tmpDir, "out.gif")
	if err := os.WriteFile(inPath, tgsData, 0o600); err != nil {
		return nil, fmt.Errorf("write temp tgs: %w", err)
	}

	convCtx, cancel := context.WithTimeout(ctx, stickerConvertTimeout)
	defer cancel()

	res := fmt.Sprintf("%dx%d", stickerMaxDimension, stickerMaxDimension)
	if out, err := exec.CommandContext(convCtx, binPath, inPath, outPath, "gif", res, "25").CombinedOutput(); err != nil {
		return nil, fmt.Errorf("lottieconverter tgs->gif failed: %w (%s)", err, string(out))
	}

	return readConvertedGIF(outPath)
}

func readConvertedGIF(path string) (*convertedSticker, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read converted gif: %w", err)
	}
	if len(data) == 0 {
		return nil, fmt.Errorf("converted gif is empty")
	}
	cfg, err := gif.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("decode converted gif header: %w", err)
	}
	return &convertedSticker{
		data:   data,
		width:  cfg.Width,
		height: cfg.Height,
	}, nil
}
