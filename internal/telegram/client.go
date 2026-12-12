package telegram

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"strconv"
	"time"
)

type APIError struct {
	Method      string
	Code        int
	Description string
	RetryAfter  int64
}

func (e *APIError) Error() string {
	return fmt.Sprintf("telegram %s failed (%d): %s", e.Method, e.Code, e.Description)
}

type Client struct {
	baseURL    string
	token      string
	httpClient *http.Client
	pollClient *http.Client
}

func NewClient(baseURL, token string) *Client {
	return &Client{
		baseURL:    baseURL,
		token:      token,
		httpClient: &http.Client{Timeout: 60 * time.Second},
		pollClient: &http.Client{Timeout: 70 * time.Second},
	}
}

func (c *Client) endpoint(method string) string {
	return fmt.Sprintf("%s/bot%s/%s", c.baseURL, c.token, method)
}

func (c *Client) GetMe(ctx context.Context) (*User, error) {
	return callJSON[User](ctx, c, c.httpClient, "getMe", nil)
}

func (c *Client) SetMyCommands(ctx context.Context, commands []BotCommand) error {
	payload := map[string]any{
		"commands": commands,
	}
	_, err := callJSON[bool](ctx, c, c.httpClient, "setMyCommands", payload)
	return err
}

func (c *Client) GetUpdates(ctx context.Context, offset int64, timeoutSec int) ([]Update, error) {
	payload := map[string]any{
		"offset":          offset,
		"timeout":         timeoutSec,
		"allowed_updates": []string{"message", "edited_message", "message_reaction"},
	}
	res, err := callJSON[[]Update](ctx, c, c.pollClient, "getUpdates", payload)
	if err != nil {
		return nil, err
	}
	if res == nil {
		return nil, nil
	}
	return *res, nil
}

func (c *Client) CreateForumTopic(ctx context.Context, chatID int64, name string) (*ForumTopic, error) {
	name = truncateRunes(name, 128)
	if name == "" {
		name = "Matrix Chat"
	}
	payload := map[string]any{
		"chat_id": chatID,
		"name":    name,
	}
	return callJSON[ForumTopic](ctx, c, c.httpClient, "createForumTopic", payload)
}

func (c *Client) EditForumTopic(ctx context.Context, chatID, threadID int64, name string) error {
	name = truncateRunes(name, 128)
	if name == "" {
		return nil
	}
	payload := map[string]any{
		"chat_id":           chatID,
		"message_thread_id": threadID,
		"name":              name,
	}
	_, err := callJSON[bool](ctx, c, c.httpClient, "editForumTopic", payload)
	return err
}

func (c *Client) SendMessage(ctx context.Context, chatID, threadID int64, htmlText string, replyTo int64) (*Message, error) {
	payload := map[string]any{
		"chat_id":    chatID,
		"text":       htmlText,
		"parse_mode": "HTML",
	}
	if threadID > 0 {
		payload["message_thread_id"] = threadID
	}
	if replyTo > 0 {
		payload["reply_parameters"] = ReplyParameters{
			MessageID:                replyTo,
			AllowSendingWithoutReply: true,
		}
	}
	return callJSON[Message](ctx, c, c.httpClient, "sendMessage", payload)
}

func (c *Client) EditMessageText(ctx context.Context, chatID, messageID int64, htmlText string) error {
	payload := map[string]any{
		"chat_id":    chatID,
		"message_id": messageID,
		"text":       htmlText,
		"parse_mode": "HTML",
	}
	_, err := callJSON[json.RawMessage](ctx, c, c.httpClient, "editMessageText", payload)
	return err
}

func (c *Client) EditMessageCaption(ctx context.Context, chatID, messageID int64, htmlCaption string) error {
	payload := map[string]any{
		"chat_id":    chatID,
		"message_id": messageID,
		"caption":    htmlCaption,
		"parse_mode": "HTML",
	}
	_, err := callJSON[json.RawMessage](ctx, c, c.httpClient, "editMessageCaption", payload)
	return err
}

func (c *Client) DeleteMessage(ctx context.Context, chatID, messageID int64) error {
	payload := map[string]any{
		"chat_id":    chatID,
		"message_id": messageID,
	}
	_, err := callJSON[bool](ctx, c, c.httpClient, "deleteMessage", payload)
	return err
}

func (c *Client) SetMessageReaction(ctx context.Context, chatID, messageID int64, emojis []string) error {
	reactions := make([]ReactionType, 0, len(emojis))
	for _, e := range emojis {
		if e == "" {
			continue
		}
		reactions = append(reactions, ReactionType{Type: "emoji", Emoji: e})
	}
	payload := map[string]any{
		"chat_id":    chatID,
		"message_id": messageID,
		"reaction":   reactions,
	}
	_, err := callJSON[bool](ctx, c, c.httpClient, "setMessageReaction", payload)
	return err
}

func (c *Client) SendChatAction(ctx context.Context, chatID, threadID int64, action string) error {
	payload := map[string]any{
		"chat_id": chatID,
		"action":  action,
	}
	if threadID > 0 {
		payload["message_thread_id"] = threadID
	}
	_, err := callJSON[bool](ctx, c, c.httpClient, "sendChatAction", payload)
	return err
}

func (c *Client) SendMedia(ctx context.Context, chatID, threadID int64, upload MediaUpload, replyTo int64) (*Message, error) {
	method, field := mediaMethodAndField(upload.Kind)

	var body bytes.Buffer
	w := multipart.NewWriter(&body)

	_ = w.WriteField("chat_id", strconv.FormatInt(chatID, 10))
	if threadID > 0 {
		_ = w.WriteField("message_thread_id", strconv.FormatInt(threadID, 10))
	}
	if upload.Caption != "" && upload.Kind != MediaSticker {
		_ = w.WriteField("caption", upload.Caption)
		_ = w.WriteField("parse_mode", "HTML")
	}
	if replyTo > 0 {
		rp, _ := json.Marshal(ReplyParameters{
			MessageID:                replyTo,
			AllowSendingWithoutReply: true,
		})
		_ = w.WriteField("reply_parameters", string(rp))
	}

	fileName := upload.FileName
	if fileName == "" {
		fileName = "file"
	}
	part, err := w.CreateFormFile(field, fileName)
	if err != nil {
		return nil, fmt.Errorf("create multipart field %s: %w", field, err)
	}
	if _, err := part.Write(upload.Data); err != nil {
		return nil, fmt.Errorf("write multipart payload: %w", err)
	}
	if err := w.Close(); err != nil {
		return nil, fmt.Errorf("finalize multipart payload: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint(method), &body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", w.FormDataContentType())

	return decodeResponse[Message](c.httpClient, method, req)
}

func (c *Client) GetFile(ctx context.Context, fileID string) (*File, error) {
	payload := map[string]any{"file_id": fileID}
	return callJSON[File](ctx, c, c.httpClient, "getFile", payload)
}

func (c *Client) DownloadFile(ctx context.Context, fileID string, maxBytes int64) ([]byte, string, error) {
	f, err := c.GetFile(ctx, fileID)
	if err != nil {
		return nil, "", err
	}
	if f.FilePath == "" {
		return nil, "", errors.New("telegram getFile returned empty file_path")
	}
	if maxBytes > 0 && f.FileSize > maxBytes {
		return nil, "", fmt.Errorf("telegram file size %d exceeds limit %d", f.FileSize, maxBytes)
	}
	url := fmt.Sprintf("%s/file/bot%s/%s", c.baseURL, c.token, f.FilePath)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, "", err
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, "", fmt.Errorf("download telegram file: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("download telegram file: HTTP %d", resp.StatusCode)
	}
	var reader io.Reader = resp.Body
	if maxBytes > 0 {
		reader = io.LimitReader(resp.Body, maxBytes+1)
	}
	data, err := io.ReadAll(reader)
	if err != nil {
		return nil, "", fmt.Errorf("read telegram file: %w", err)
	}
	if maxBytes > 0 && int64(len(data)) > maxBytes {
		return nil, "", fmt.Errorf("telegram file exceeds limit %d", maxBytes)
	}
	return data, f.FilePath, nil
}

func mediaMethodAndField(kind MediaKind) (string, string) {
	switch kind {
	case MediaPhoto:
		return "sendPhoto", "photo"
	case MediaVideo:
		return "sendVideo", "video"
	case MediaAudio:
		return "sendAudio", "audio"
	case MediaVoice:
		return "sendVoice", "voice"
	case MediaSticker:
		return "sendSticker", "sticker"
	default:
		return "sendDocument", "document"
	}
}

func callJSON[T any](ctx context.Context, c *Client, httpClient *http.Client, method string, payload any) (*T, error) {
	var body io.Reader
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			return nil, fmt.Errorf("marshal %s payload: %w", method, err)
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint(method), body)
	if err != nil {
		return nil, err
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return decodeResponse[T](httpClient, method, req)
}

func decodeResponse[T any](httpClient *http.Client, method string, req *http.Request) (*T, error) {
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("telegram %s request: %w", method, err)
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("telegram %s read response: %w", method, err)
	}
	var parsed APIResponse[T]
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, fmt.Errorf("telegram %s decode response (HTTP %d): %w", method, resp.StatusCode, err)
	}
	if !parsed.OK {
		apiErr := &APIError{
			Method:      method,
			Code:        parsed.ErrorCode,
			Description: parsed.Description,
		}
		if parsed.Parameters != nil {
			apiErr.RetryAfter = parsed.Parameters.RetryAfter
		}
		return nil, apiErr
	}
	return &parsed.Result, nil
}

func truncateRunes(s string, max int) string {
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	return string(runes[:max])
}
