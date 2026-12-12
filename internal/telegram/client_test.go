package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestClientMethodsAndErrors(t *testing.T) {
	var lastPath string
	var lastBody map[string]any
	var lastMultipartFile string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lastPath = r.URL.Path
		switch {
		case strings.HasSuffix(r.URL.Path, "/createForumTopic"):
			_ = json.NewDecoder(r.Body).Decode(&lastBody)
			_, _ = w.Write([]byte(`{"ok":true,"result":{"message_thread_id":77,"name":"Alice"}}`))
		case strings.HasSuffix(r.URL.Path, "/sendMessage"):
			_ = json.NewDecoder(r.Body).Decode(&lastBody)
			_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":501,"chat":{"id":-1001,"type":"supergroup"}}}`))
		case strings.HasSuffix(r.URL.Path, "/sendPhoto"):
			mr, err := r.MultipartReader()
			if err != nil {
				t.Errorf("multipart reader: %v", err)
				return
			}
			for {
				p, err := mr.NextPart()
				if err == io.EOF {
					break
				}
				if p.FormName() == "photo" {
					b, _ := io.ReadAll(p)
					lastMultipartFile = string(b)
				}
			}
			_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":502,"chat":{"id":-1001,"type":"supergroup"}}}`))
		case strings.HasSuffix(r.URL.Path, "/getFile"):
			_, _ = w.Write([]byte(`{"ok":true,"result":{"file_id":"f1","file_size":5,"file_path":"photos/a.jpg"}}`))
		case strings.HasSuffix(r.URL.Path, "/photos/a.jpg"):
			_, _ = w.Write([]byte("hello"))
		case strings.HasSuffix(r.URL.Path, "/deleteMessage"):
			_, _ = w.Write([]byte(`{"ok":false,"error_code":429,"description":"Too Many Requests","parameters":{"retry_after":7}}`))
		default:
			_, _ = w.Write([]byte(`{"ok":true,"result":true}`))
		}
	}))
	defer srv.Close()

	c := NewClient(srv.URL, "TESTTOKEN")
	ctx := context.Background()

	topic, err := c.CreateForumTopic(ctx, -1001, "Alice")
	if err != nil || topic.MessageThreadID != 77 {
		t.Fatalf("create topic: %+v err=%v", topic, err)
	}
	if !strings.Contains(lastPath, "/botTESTTOKEN/createForumTopic") {
		t.Fatalf("unexpected path: %s", lastPath)
	}

	msg, err := c.SendMessage(ctx, -1001, 77, "<b>hi</b>", 400)
	if err != nil || msg.MessageID != 501 {
		t.Fatalf("sendMessage: %+v err=%v", msg, err)
	}
	if lastBody["message_thread_id"].(float64) != 77 {
		t.Fatalf("expected thread id 77, got %v", lastBody["message_thread_id"])
	}

	mmsg, err := c.SendMedia(ctx, -1001, 77, MediaUpload{
		Kind:     MediaPhoto,
		FileName: "pic.jpg",
		Data:     []byte("IMGDATA"),
		Caption:  "cap",
	}, 0)
	if err != nil || mmsg.MessageID != 502 || lastMultipartFile != "IMGDATA" {
		t.Fatalf("sendMedia: msg=%+v file=%q err=%v", mmsg, lastMultipartFile, err)
	}

	data, fpath, err := c.DownloadFile(ctx, "f1", 1024)
	if err != nil || string(data) != "hello" || fpath != "photos/a.jpg" {
		t.Fatalf("downloadFile: %q %q err=%v", string(data), fpath, err)
	}

	if _, _, err := c.DownloadFile(ctx, "f1", 3); err == nil {
		t.Fatal("expected size limit error")
	}

	err = c.DeleteMessage(ctx, -1001, 1)
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Code != 429 || apiErr.RetryAfter != 7 {
		t.Fatalf("expected APIError 429 retry_after=7, got %v", err)
	}
}
