package bridge

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/so1ve/mx2tg/internal/config"
	"github.com/so1ve/mx2tg/internal/matrix"
	"github.com/so1ve/mx2tg/internal/store"
	"github.com/so1ve/mx2tg/internal/telegram"
)

type fakeMatrix struct {
	userID   string
	deviceID string
	rooms    map[string]matrix.RoomInfo
	verified bool

	sentTexts []struct{ roomID, body, replyTo string }
	sentEdits []struct{ roomID, target, body string }
	sentMedia []struct {
		roomID  string
		media   matrix.OutgoingMedia
		replyTo string
	}
	sentReactions []struct{ roomID, target, emoji string }
	redacted      []struct{ roomID, target string }
	markedRead    []struct{ roomID, eventID string }
	joined        []string
	nextEvt       int
}

func (f *fakeMatrix) UserID() string   { return f.userID }
func (f *fakeMatrix) DeviceID() string { return f.deviceID }
func (f *fakeMatrix) GetRoomInfo(_ context.Context, roomID string) (matrix.RoomInfo, error) {
	if r, ok := f.rooms[roomID]; ok {
		return r, nil
	}
	return matrix.RoomInfo{}, fmt.Errorf("room not found: %s", roomID)
}
func (f *fakeMatrix) JoinRoom(_ context.Context, roomIDOrAlias string) (string, error) {
	f.joined = append(f.joined, roomIDOrAlias)
	return roomIDOrAlias, nil
}
func (f *fakeMatrix) ListJoinedRooms(_ context.Context) ([]matrix.RoomInfo, error) {
	out := make([]matrix.RoomInfo, 0, len(f.rooms))
	for _, r := range f.rooms {
		out = append(out, r)
	}
	return out, nil
}
func (f *fakeMatrix) FindOrCreateDM(_ context.Context, peer string) (matrix.RoomInfo, bool, error) {
	for _, r := range f.rooms {
		if r.IsDM && r.PeerUserID == peer {
			return r, false, nil
		}
	}
	rid := fmt.Sprintf("!dm_%s:so1ve.dev", strings.TrimPrefix(strings.Split(peer, ":")[0], "@"))
	info := matrix.RoomInfo{RoomID: rid, Name: peer, IsDM: true, PeerUserID: peer, Encrypted: true}
	f.rooms[rid] = info
	return info, true, nil
}
func (f *fakeMatrix) MarkDirect(_ context.Context, peer, roomID string) {
	r := f.rooms[roomID]
	r.RoomID = roomID
	r.IsDM = true
	r.PeerUserID = peer
	if r.Name == "" {
		r.Name = peer
	}
	f.rooms[roomID] = r
}
func (f *fakeMatrix) nextEventID() string {
	f.nextEvt++
	return fmt.Sprintf("$mx_%d", f.nextEvt)
}
func (f *fakeMatrix) SendText(_ context.Context, roomID, body, replyTo string) (string, error) {
	f.sentTexts = append(f.sentTexts, struct{ roomID, body, replyTo string }{roomID, body, replyTo})
	return f.nextEventID(), nil
}
func (f *fakeMatrix) EditText(_ context.Context, roomID, target, body string) (string, error) {
	f.sentEdits = append(f.sentEdits, struct{ roomID, target, body string }{roomID, target, body})
	return f.nextEventID(), nil
}
func (f *fakeMatrix) SendMedia(_ context.Context, roomID string, media matrix.OutgoingMedia, replyTo string) (string, error) {
	f.sentMedia = append(f.sentMedia, struct {
		roomID  string
		media   matrix.OutgoingMedia
		replyTo string
	}{roomID, media, replyTo})
	return f.nextEventID(), nil
}
func (f *fakeMatrix) SendReaction(_ context.Context, roomID, target, emoji string) (string, error) {
	f.sentReactions = append(f.sentReactions, struct{ roomID, target, emoji string }{roomID, target, emoji})
	return f.nextEventID(), nil
}
func (f *fakeMatrix) RedactEvent(_ context.Context, roomID, target string) error {
	f.redacted = append(f.redacted, struct{ roomID, target string }{roomID, target})
	return nil
}
func (f *fakeMatrix) MarkRead(_ context.Context, roomID, eventID string) error {
	f.markedRead = append(f.markedRead, struct{ roomID, eventID string }{roomID, eventID})
	return nil
}
func (f *fakeMatrix) VerifyWithRecoveryKey(_ context.Context, key string) error {
	if key != "GOOD_KEY" {
		return fmt.Errorf("bad key")
	}
	f.verified = true
	return nil
}
func (f *fakeMatrix) VerificationStatus(_ context.Context) (matrix.VerificationStatus, error) {
	return matrix.VerificationStatus{DeviceID: f.deviceID, HasKeys: true, Verified: f.verified}, nil
}

type fakeTelegram struct {
	nextTopic int64
	nextMsg   int64
	topics    []telegram.ForumTopic
	messages  []struct {
		threadID int64
		text     string
		replyTo  int64
		msgID    int64
	}
	mediaSent []struct {
		threadID int64
		upload   telegram.MediaUpload
		replyTo  int64
		msgID    int64
	}
	edits []struct {
		msgID     int64
		text      string
		isCaption bool
	}
	deleted   []int64
	reactions []struct {
		msgID  int64
		emojis []string
	}
	chatActions []struct {
		threadID int64
		action   string
	}
	files map[string][]byte
}

func (f *fakeTelegram) GetMe(_ context.Context) (*telegram.User, error) {
	return &telegram.User{ID: 999, IsBot: true, Username: "mx2tg_bot"}, nil
}
func (f *fakeTelegram) SetMyCommands(_ context.Context, _ []telegram.BotCommand) error {
	return nil
}
func (f *fakeTelegram) GetUpdates(_ context.Context, _ int64, _ int) ([]telegram.Update, error) {
	return nil, nil
}
func (f *fakeTelegram) CreateForumTopic(_ context.Context, _ int64, name string) (*telegram.ForumTopic, error) {
	f.nextTopic += 10
	t := telegram.ForumTopic{MessageThreadID: f.nextTopic, Name: name}
	f.topics = append(f.topics, t)
	return &t, nil
}
func (f *fakeTelegram) EditForumTopic(_ context.Context, _, _ int64, _ string) error { return nil }
func (f *fakeTelegram) SendMessage(_ context.Context, _, threadID int64, htmlText string, replyTo int64) (*telegram.Message, error) {
	f.nextMsg++
	f.messages = append(f.messages, struct {
		threadID int64
		text     string
		replyTo  int64
		msgID    int64
	}{threadID, htmlText, replyTo, f.nextMsg})
	return &telegram.Message{MessageID: f.nextMsg, MessageThreadID: threadID}, nil
}
func (f *fakeTelegram) EditMessageText(_ context.Context, _, msgID int64, htmlText string) error {
	f.edits = append(f.edits, struct {
		msgID     int64
		text      string
		isCaption bool
	}{msgID, htmlText, false})
	return nil
}
func (f *fakeTelegram) EditMessageCaption(_ context.Context, _, msgID int64, htmlCaption string) error {
	f.edits = append(f.edits, struct {
		msgID     int64
		text      string
		isCaption bool
	}{msgID, htmlCaption, true})
	return nil
}
func (f *fakeTelegram) DeleteMessage(_ context.Context, _, msgID int64) error {
	f.deleted = append(f.deleted, msgID)
	return nil
}
func (f *fakeTelegram) SetMessageReaction(_ context.Context, _, msgID int64, emojis []string) error {
	f.reactions = append(f.reactions, struct {
		msgID  int64
		emojis []string
	}{msgID, emojis})
	return nil
}
func (f *fakeTelegram) SendChatAction(_ context.Context, _, threadID int64, action string) error {
	f.chatActions = append(f.chatActions, struct {
		threadID int64
		action   string
	}{threadID, action})
	return nil
}
func (f *fakeTelegram) SendMedia(_ context.Context, _, threadID int64, upload telegram.MediaUpload, replyTo int64) (*telegram.Message, error) {
	f.nextMsg++
	f.mediaSent = append(f.mediaSent, struct {
		threadID int64
		upload   telegram.MediaUpload
		replyTo  int64
		msgID    int64
	}{threadID, upload, replyTo, f.nextMsg})
	return &telegram.Message{MessageID: f.nextMsg, MessageThreadID: threadID}, nil
}
func (f *fakeTelegram) DownloadFile(_ context.Context, fileID string, _ int64) ([]byte, string, error) {
	if b, ok := f.files[fileID]; ok {
		return b, "files/" + fileID, nil
	}
	return nil, "", fmt.Errorf("missing file %s", fileID)
}

func newTestHarness(t *testing.T) (*Bridge, *store.Store, *fakeMatrix, *fakeTelegram) {
	t.Helper()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	boolT := func() *bool { v := true; return &v }
	cfg := &config.Config{
		Matrix: config.MatrixConfig{
			UserID:              "@i:so1ve.dev",
			AutoAcceptDMInvites: boolT(),
			EncryptNewDMs:       boolT(),
		},
		Telegram: config.TelegramConfig{
			SupergroupID:  -100999,
			AllowedUserID: 12345,
		},
		Bridge: config.BridgeConfig{
			AutoBridgeDMs:    boolT(),
			SyncEdits:        boolT(),
			SyncRedactions:   boolT(),
			SyncReactions:    boolT(),
			SyncTyping:       boolT(),
			SyncReadReceipts: boolT(),
			MaxMediaBytes:    10 * 1024 * 1024,
		},
	}

	mx := &fakeMatrix{
		userID:   "@i:so1ve.dev",
		deviceID: "MXDEV",
		rooms: map[string]matrix.RoomInfo{
			"!dm_alice:so1ve.dev": {
				RoomID:     "!dm_alice:so1ve.dev",
				Name:       "Alice",
				IsDM:       true,
				PeerUserID: "@alice:so1ve.dev",
				Encrypted:  true,
			},
			"!grp:so1ve.dev": {
				RoomID:    "!grp:so1ve.dev",
				Name:      "Friends",
				IsDM:      false,
				Encrypted: false,
			},
		},
	}
	tg := &fakeTelegram{files: map[string][]byte{"photo_1": []byte("JPG")}}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	return New(cfg, st, mx, tg, log), st, mx, tg
}

func TestAutoDMTopicCreationReplyAndEchoSuppression(t *testing.T) {
	b, _, mx, tg := newTestHarness(t)
	ctx := context.Background()

	// 1. Incoming Matrix DM message auto-creates a Telegram Forum Topic and forwards text.
	b.HandleMatrixMessage(ctx, matrix.IncomingMessage{
		EventID:    "$alice_1",
		RoomID:     "!dm_alice:so1ve.dev",
		Sender:     "@alice:so1ve.dev",
		SenderName: "Alice",
		MsgType:    "m.text",
		Body:       "hey there",
	})
	if len(tg.topics) != 1 || tg.topics[0].Name != "Alice (@alice:so1ve.dev)" {
		t.Fatalf("expected 1 auto-created DM topic, got %+v", tg.topics)
	}
	topicID := tg.topics[0].MessageThreadID
	// messages[0] is bridge intro, messages[1] is Alice's message.
	if len(tg.messages) != 2 || tg.messages[1].text != "hey there" {
		t.Fatalf("unexpected tg messages: %+v", tg.messages)
	}
	aliceTGMsgID := tg.messages[1].msgID

	// 2. Unauthorized TG user is strictly ignored.
	b.HandleTelegramUpdate(ctx, telegram.Update{
		Message: &telegram.Message{
			MessageID:       200,
			MessageThreadID: topicID,
			IsTopicMessage:  true,
			Chat:            telegram.Chat{ID: -100999},
			From:            &telegram.User{ID: 77777},
			Text:            "intruder",
		},
	})
	if len(mx.sentTexts) != 0 {
		t.Fatalf("unauthorized user should not send to Matrix, got %+v", mx.sentTexts)
	}

	// 3. Allowed TG user replies to Alice -> sent to Matrix with replyTo="$alice_1".
	b.HandleTelegramUpdate(ctx, telegram.Update{
		Message: &telegram.Message{
			MessageID:       201,
			MessageThreadID: topicID,
			IsTopicMessage:  true,
			Chat:            telegram.Chat{ID: -100999},
			From:            &telegram.User{ID: 12345},
			Text:            "hi alice!",
			ReplyToMessage:  &telegram.Message{MessageID: aliceTGMsgID},
		},
	})
	if len(mx.sentTexts) != 1 || mx.sentTexts[0].body != "hi alice!" || mx.sentTexts[0].replyTo != "$alice_1" {
		t.Fatalf("unexpected mx sentTexts: %+v", mx.sentTexts)
	}

	// 4. Echo of our own TG-originated message ($mx_1) is suppressed.
	msgCountBefore := len(tg.messages)
	b.HandleMatrixMessage(ctx, matrix.IncomingMessage{
		EventID: "$mx_1",
		RoomID:  "!dm_alice:so1ve.dev",
		Sender:  "@i:so1ve.dev",
		IsSelf:  true,
		MsgType: "m.text",
		Body:    "hi alice!",
	})
	if len(tg.messages) != msgCountBefore {
		t.Fatalf("expected self-echo suppression, got extra tg messages: %+v", tg.messages)
	}

	// 5. Message sent from another Matrix client (unlinked event ID) IS mirrored with [You].
	b.HandleMatrixMessage(ctx, matrix.IncomingMessage{
		EventID: "$cinny_1",
		RoomID:  "!dm_alice:so1ve.dev",
		Sender:  "@i:so1ve.dev",
		IsSelf:  true,
		MsgType: "m.text",
		Body:    "sent from cinny",
	})
	if len(tg.messages) != msgCountBefore+1 || !strings.Contains(tg.messages[len(tg.messages)-1].text, "[You]") {
		t.Fatalf("expected [You] mirror for external Matrix client message, got %+v", tg.messages)
	}

	// 6. Implicit forum topic root reply (ReplyToMessage.MessageID == topicID) is NOT treated as a reply.
	b.HandleTelegramUpdate(ctx, telegram.Update{
		Message: &telegram.Message{
			MessageID:       202,
			MessageThreadID: topicID,
			IsTopicMessage:  true,
			Chat:            telegram.Chat{ID: -100999},
			From:            &telegram.User{ID: 12345},
			Text:            "no reply",
			ReplyToMessage:  &telegram.Message{MessageID: topicID},
		},
	})
	if mx.sentTexts[1].replyTo != "" {
		t.Fatalf("expected empty replyTo for topic root message, got %q", mx.sentTexts[1].replyTo)
	}
}

func TestEditsRedactionsReactionsMediaAndCommands(t *testing.T) {
	b, _, mx, tg := newTestHarness(t)
	ctx := context.Background()

	// Command /dm creates a new DM with @bob:so1ve.dev and sends initial message.
	b.HandleTelegramUpdate(ctx, telegram.Update{
		Message: &telegram.Message{
			MessageID: 10,
			Chat:      telegram.Chat{ID: -100999},
			From:      &telegram.User{ID: 12345},
			Text:      "/dm @bob:so1ve.dev hello bob",
		},
	})
	if len(mx.sentTexts) != 1 || mx.sentTexts[0].body != "hello bob" {
		t.Fatalf("expected /dm initial text, got %+v", mx.sentTexts)
	}
	bobTopic := tg.topics[0].MessageThreadID
	// Find TG message ID for the initial message (messages[0] is intro, messages[1] is initial text).
	bobInitialTGMsg := tg.messages[1].msgID

	// TG edit -> Matrix EditText.
	b.HandleTelegramUpdate(ctx, telegram.Update{
		EditedMessage: &telegram.Message{
			MessageID:       bobInitialTGMsg,
			MessageThreadID: bobTopic,
			IsTopicMessage:  true,
			Chat:            telegram.Chat{ID: -100999},
			From:            &telegram.User{ID: 12345},
			Text:            "hello bob edited",
		},
	})
	if len(mx.sentEdits) != 1 || mx.sentEdits[0].body != "hello bob edited" {
		t.Fatalf("expected matrix edit, got %+v", mx.sentEdits)
	}

	// TG reaction add & remove -> Matrix SendReaction & RedactEvent.
	b.HandleTelegramUpdate(ctx, telegram.Update{
		MessageReaction: &telegram.MessageReactionUpdated{
			Chat:        telegram.Chat{ID: -100999},
			MessageID:   bobInitialTGMsg,
			User:        &telegram.User{ID: 12345},
			NewReaction: []telegram.ReactionType{{Type: "emoji", Emoji: "🔥"}},
		},
	})
	if len(mx.sentReactions) != 1 || mx.sentReactions[0].emoji != "🔥" {
		t.Fatalf("expected matrix reaction, got %+v", mx.sentReactions)
	}
	b.HandleTelegramUpdate(ctx, telegram.Update{
		MessageReaction: &telegram.MessageReactionUpdated{
			Chat:        telegram.Chat{ID: -100999},
			MessageID:   bobInitialTGMsg,
			User:        &telegram.User{ID: 12345},
			OldReaction: []telegram.ReactionType{{Type: "emoji", Emoji: "🔥"}},
			NewReaction: nil,
		},
	})
	if len(mx.redacted) != 1 {
		t.Fatalf("expected reaction redaction, got %+v", mx.redacted)
	}

	// TG photo -> Matrix SendMedia.
	b.HandleTelegramUpdate(ctx, telegram.Update{
		Message: &telegram.Message{
			MessageID:       30,
			MessageThreadID: bobTopic,
			IsTopicMessage:  true,
			Chat:            telegram.Chat{ID: -100999},
			From:            &telegram.User{ID: 12345},
			Caption:         "look!",
			Photo:           []telegram.PhotoSize{{FileID: "photo_1", Width: 100, Height: 80}},
		},
	})
	if len(mx.sentMedia) != 1 || mx.sentMedia[0].media.MsgType != "m.image" || string(mx.sentMedia[0].media.Data) != "JPG" {
		t.Fatalf("expected matrix image upload, got %+v", mx.sentMedia)
	}

	// /bind group room -> group messages include sender name prefix.
	b.HandleTelegramUpdate(ctx, telegram.Update{
		Message: &telegram.Message{
			MessageID: 40,
			Chat:      telegram.Chat{ID: -100999},
			From:      &telegram.User{ID: 12345},
			Text:      "/bind !grp:so1ve.dev",
		},
	})
	b.HandleMatrixMessage(ctx, matrix.IncomingMessage{
		EventID:    "$grp_1",
		RoomID:     "!grp:so1ve.dev",
		Sender:     "@charlie:so1ve.dev",
		SenderName: "Charlie",
		MsgType:    "m.text",
		Body:       "group hello",
	})
	lastTG := tg.messages[len(tg.messages)-1]
	if !strings.Contains(lastTG.text, "<b>Charlie</b>") {
		t.Fatalf("expected group sender prefix, got %q", lastTG.text)
	}

	// Matrix edit & redaction -> Telegram EditMessageText & DeleteMessage.
	b.HandleMatrixMessage(ctx, matrix.IncomingMessage{
		EventID:        "$grp_1_edit",
		RoomID:         "!grp:so1ve.dev",
		Sender:         "@charlie:so1ve.dev",
		SenderName:     "Charlie",
		MsgType:        "m.text",
		Body:           "group updated",
		ReplaceEventID: "$grp_1",
	})
	if len(tg.edits) != 1 || !strings.Contains(tg.edits[0].text, "group updated") {
		t.Fatalf("expected tg edit, got %+v", tg.edits)
	}
	b.HandleMatrixRedaction(ctx, matrix.IncomingRedaction{
		EventID:        "$red_1",
		RoomID:         "!grp:so1ve.dev",
		RedactsEventID: "$grp_1",
	})
	if len(tg.deleted) == 0 || tg.deleted[len(tg.deleted)-1] != lastTG.msgID {
		t.Fatalf("expected tg message %d deleted, got %+v", lastTG.msgID, tg.deleted)
	}

	// /verify deletes the command message immediately and verifies device.
	b.HandleTelegramUpdate(ctx, telegram.Update{
		Message: &telegram.Message{
			MessageID: 99,
			Chat:      telegram.Chat{ID: -100999},
			From:      &telegram.User{ID: 12345},
			Text:      "/verify GOOD_KEY",
		},
	})
	if !mx.verified {
		t.Fatal("expected matrix device to be verified")
	}
	deletedCmd := false
	for _, id := range tg.deleted {
		if id == 99 {
			deletedCmd = true
		}
	}
	if !deletedCmd {
		t.Fatal("expected /verify command message to be deleted from Telegram")
	}
}

func TestTypingForwardingAndReadReceipts(t *testing.T) {
	b, _, mx, tg := newTestHarness(t)
	ctx := context.Background()

	// Typing in an unbound room is ignored.
	b.HandleMatrixTyping(ctx, matrix.IncomingTyping{RoomID: "!dm_alice:so1ve.dev", Typing: true})
	if len(tg.chatActions) != 0 {
		t.Fatalf("expected no typing for unbound room, got %+v", tg.chatActions)
	}

	// Receive message from Alice to establish DM topic binding.
	b.HandleMatrixMessage(ctx, matrix.IncomingMessage{
		EventID:    "$a1",
		RoomID:     "!dm_alice:so1ve.dev",
		Sender:     "@alice:so1ve.dev",
		SenderName: "Alice",
		MsgType:    "m.text",
		Body:       "ping",
	})
	topicID := tg.topics[0].MessageThreadID

	// Matrix typing -> TG sendChatAction("typing"), rapid duplicate throttled.
	b.HandleMatrixTyping(ctx, matrix.IncomingTyping{RoomID: "!dm_alice:so1ve.dev", Typing: true})
	b.HandleMatrixTyping(ctx, matrix.IncomingTyping{RoomID: "!dm_alice:so1ve.dev", Typing: true})
	if len(tg.chatActions) != 1 || tg.chatActions[0].threadID != topicID || tg.chatActions[0].action != "typing" {
		t.Fatalf("expected 1 throttled typing action on topic %d, got %+v", topicID, tg.chatActions)
	}

	// Replying in TG topic marks $a1 read on Matrix.
	b.HandleTelegramUpdate(ctx, telegram.Update{
		Message: &telegram.Message{
			MessageID:       301,
			MessageThreadID: topicID,
			IsTopicMessage:  true,
			Chat:            telegram.Chat{ID: -100999},
			From:            &telegram.User{ID: 12345},
			Text:            "pong",
		},
	})
	if len(mx.markedRead) != 1 || mx.markedRead[0].eventID != "$a1" {
		t.Fatalf("expected MarkRead($a1), got %+v", mx.markedRead)
	}

	// Sending another message without new peer events does not redundantly call MarkRead.
	b.HandleTelegramUpdate(ctx, telegram.Update{
		Message: &telegram.Message{
			MessageID:       302,
			MessageThreadID: topicID,
			IsTopicMessage:  true,
			Chat:            telegram.Chat{ID: -100999},
			From:            &telegram.User{ID: 12345},
			Text:            "pong2",
		},
	})
	if len(mx.markedRead) != 1 {
		t.Fatalf("expected no duplicate MarkRead, got %+v", mx.markedRead)
	}

	// New peer message + /read command marks $a2 read and deletes /read command.
	b.HandleMatrixMessage(ctx, matrix.IncomingMessage{
		EventID:    "$a2",
		RoomID:     "!dm_alice:so1ve.dev",
		Sender:     "@alice:so1ve.dev",
		SenderName: "Alice",
		MsgType:    "m.text",
		Body:       "seen?",
	})
	b.HandleTelegramUpdate(ctx, telegram.Update{
		Message: &telegram.Message{
			MessageID:       303,
			MessageThreadID: topicID,
			IsTopicMessage:  true,
			Chat:            telegram.Chat{ID: -100999},
			From:            &telegram.User{ID: 12345},
			Text:            "/read",
		},
	})
	if len(mx.markedRead) != 2 || mx.markedRead[1].eventID != "$a2" {
		t.Fatalf("expected MarkRead($a2) from /read, got %+v", mx.markedRead)
	}
	if len(tg.deleted) == 0 || tg.deleted[len(tg.deleted)-1] != 303 {
		t.Fatalf("expected /read command message 303 deleted, got %+v", tg.deleted)
	}
}
