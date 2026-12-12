package bridge

import (
	"context"
	"errors"
	"fmt"
	"html"
	"log/slog"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/so1ve/mx2tg/internal/config"
	"github.com/so1ve/mx2tg/internal/matrix"
	"github.com/so1ve/mx2tg/internal/store"
	"github.com/so1ve/mx2tg/internal/telegram"
)

type MatrixBackend interface {
	UserID() string
	DeviceID() string
	GetRoomInfo(ctx context.Context, roomID string) (matrix.RoomInfo, error)
	JoinRoom(ctx context.Context, roomIDOrAlias string) (string, error)
	ListJoinedRooms(ctx context.Context) ([]matrix.RoomInfo, error)
	FindOrCreateDM(ctx context.Context, peerUserID string) (matrix.RoomInfo, bool, error)
	MarkDirect(ctx context.Context, peerUserID, roomID string)
	SendText(ctx context.Context, roomID, body, replyToEventID string) (string, error)
	EditText(ctx context.Context, roomID, targetEventID, newBody string) (string, error)
	SendMedia(ctx context.Context, roomID string, media matrix.OutgoingMedia, replyToEventID string) (string, error)
	SendReaction(ctx context.Context, roomID, targetEventID, emoji string) (string, error)
	RedactEvent(ctx context.Context, roomID, targetEventID string) error
	MarkRead(ctx context.Context, roomID, eventID string) error
	VerifyWithRecoveryKey(ctx context.Context, recoveryKey string) error
	VerificationStatus(ctx context.Context) (matrix.VerificationStatus, error)
}

type TelegramBackend interface {
	GetMe(ctx context.Context) (*telegram.User, error)
	SetMyCommands(ctx context.Context, commands []telegram.BotCommand) error
	GetUpdates(ctx context.Context, offset int64, timeoutSec int) ([]telegram.Update, error)
	CreateForumTopic(ctx context.Context, chatID int64, name string) (*telegram.ForumTopic, error)
	EditForumTopic(ctx context.Context, chatID, threadID int64, name string) error
	SendMessage(ctx context.Context, chatID, threadID int64, htmlText string, replyTo int64) (*telegram.Message, error)
	EditMessageText(ctx context.Context, chatID, messageID int64, htmlText string) error
	EditMessageCaption(ctx context.Context, chatID, messageID int64, htmlCaption string) error
	DeleteMessage(ctx context.Context, chatID, messageID int64) error
	SetMessageReaction(ctx context.Context, chatID, messageID int64, emojis []string) error
	SendChatAction(ctx context.Context, chatID, threadID int64, action string) error
	SendMedia(ctx context.Context, chatID, threadID int64, upload telegram.MediaUpload, replyTo int64) (*telegram.Message, error)
	DownloadFile(ctx context.Context, fileID string, maxBytes int64) ([]byte, string, error)
}

type Bridge struct {
	cfg   *config.Config
	store *store.Store
	mx    MatrixBackend
	tg    TelegramBackend
	log   *slog.Logger

	roomLocksMu sync.Mutex
	roomLocks   map[string]*sync.Mutex

	stateMu       sync.Mutex
	lastTyping    map[string]time.Time
	lastReadEvent map[string]string
}

func New(cfg *config.Config, st *store.Store, mx MatrixBackend, tg TelegramBackend, log *slog.Logger) *Bridge {
	return &Bridge{
		cfg:           cfg,
		store:         st,
		mx:            mx,
		tg:            tg,
		log:           log,
		roomLocks:     make(map[string]*sync.Mutex),
		lastTyping:    make(map[string]time.Time),
		lastReadEvent: make(map[string]string),
	}
}

func (b *Bridge) roomLock(roomID string) *sync.Mutex {
	b.roomLocksMu.Lock()
	defer b.roomLocksMu.Unlock()
	m, ok := b.roomLocks[roomID]
	if !ok {
		m = &sync.Mutex{}
		b.roomLocks[roomID] = m
	}
	return m
}

func DefaultBotCommands() []telegram.BotCommand {
	return []telegram.BotCommand{
		{Command: "dm", Description: "发起或打开 Matrix 私聊: /dm @user:domain [消息]"},
		{Command: "rooms", Description: "列出已加入的 Matrix 房间"},
		{Command: "bind", Description: "绑定 Matrix 房间到 Topic: /bind !roomid:domain"},
		{Command: "unbind", Description: "解绑当前 Topic"},
		{Command: "read", Description: "将当前房间最新消息标记为已读"},
		{Command: "del", Description: "回复消息以撤回对应的 Matrix 消息"},
		{Command: "verify", Description: "用 Recovery Key 或恢复密码验证 E2EE 设备"},
		{Command: "status", Description: "查看登录与 E2EE 验证状态"},
		{Command: "help", Description: "显示帮助信息"},
	}
}

func (b *Bridge) RegisterCommands(ctx context.Context) error {
	return b.tg.SetMyCommands(ctx, DefaultBotCommands())
}

func (b *Bridge) RunTelegramPoller(ctx context.Context) error {
	var offset int64
	if raw, ok, err := b.store.GetMeta("tg.update_offset"); err == nil && ok {
		if parsed, err := strconv.ParseInt(raw, 10, 64); err == nil {
			offset = parsed
		}
	}

	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		updates, err := b.tg.GetUpdates(ctx, offset, 50)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			wait := 3 * time.Second
			var apiErr *telegram.APIError
			if errors.As(err, &apiErr) && apiErr.RetryAfter > 0 {
				wait = time.Duration(apiErr.RetryAfter) * time.Second
			}
			b.log.Warn("telegram getUpdates failed", "err", err, "retry_in", wait)
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(wait):
			}
			continue
		}
		for _, upd := range updates {
			if upd.UpdateID >= offset {
				offset = upd.UpdateID + 1
				_ = b.store.SetMeta("tg.update_offset", strconv.FormatInt(offset, 10))
			}
			b.HandleTelegramUpdate(ctx, upd)
		}
	}
}

// --- Matrix -> Telegram ---

func (b *Bridge) HandleMatrixInvite(ctx context.Context, inv matrix.IncomingInvite) {
	if !inv.IsDirect {
		return
	}
	if !*b.cfg.Matrix.AutoAcceptDMInvites {
		msg := fmt.Sprintf("📩 Matrix DM invite from <b>%s</b> (<code>%s</code>)\nRoom: <code>%s</code>\nUse <code>/bind %s</code> to join and bridge.",
			html.EscapeString(inv.InviterName), html.EscapeString(inv.Inviter), html.EscapeString(inv.RoomID), html.EscapeString(inv.RoomID))
		_, _ = b.tg.SendMessage(ctx, b.cfg.Telegram.SupergroupID, 0, msg, 0)
		return
	}

	if _, err := b.mx.JoinRoom(ctx, inv.RoomID); err != nil {
		b.log.Error("auto-join DM invite failed", "room_id", inv.RoomID, "inviter", inv.Inviter, "err", err)
		return
	}
	b.mx.MarkDirect(ctx, inv.Inviter, inv.RoomID)

	if *b.cfg.Bridge.AutoBridgeDMs {
		lock := b.roomLock(inv.RoomID)
		lock.Lock()
		defer lock.Unlock()
		if _, err := b.ensureBinding(ctx, inv.RoomID, true); err != nil {
			b.log.Error("create topic for invited DM failed", "room_id", inv.RoomID, "err", err)
		}
	}
}

func (b *Bridge) HandleMatrixMessage(ctx context.Context, msg matrix.IncomingMessage) {
	lock := b.roomLock(msg.RoomID)
	lock.Lock()
	defer lock.Unlock()

	// Suppress echo of messages we sent from Telegram.
	if _, err := b.store.GetMessageLinkByMatrix(msg.EventID); err == nil {
		return
	}

	// Handle edits (m.replace).
	if msg.ReplaceEventID != "" {
		if !*b.cfg.Bridge.SyncEdits {
			return
		}
		b.handleMatrixEditLocked(ctx, msg)
		return
	}

	binding, err := b.ensureBinding(ctx, msg.RoomID, *b.cfg.Bridge.AutoBridgeDMs)
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			b.log.Error("resolve binding for matrix message failed", "room_id", msg.RoomID, "err", err)
		}
		return
	}

	var replyToTG int64
	if msg.ReplyToEventID != "" {
		if link, err := b.store.GetMessageLinkByMatrix(msg.ReplyToEventID); err == nil && link.TGTopicID == binding.TGTopicID {
			replyToTG = link.TGMessageID
		}
	}

	cleanBody := msg.Body
	if msg.ReplyToEventID != "" {
		cleanBody = stripMatrixReplyFallback(cleanBody)
	}

	var sent *telegram.Message
	isMedia := false
	if msg.Media != nil {
		isMedia = true
		caption := ""
		if cleanBody != "" && cleanBody != msg.Media.FileName {
			caption = formatTelegramHTML(cleanBody, msg.SenderName, binding.IsDM, msg.IsSelf, false)
		} else if !binding.IsDM && !msg.IsSelf && msg.SenderName != "" {
			caption = fmt.Sprintf("<b>%s</b>", html.EscapeString(msg.SenderName))
		} else if msg.IsSelf {
			caption = "<b>[You]</b>"
		}
		sent, err = b.tg.SendMedia(ctx, b.cfg.Telegram.SupergroupID, binding.TGTopicID, telegram.MediaUpload{
			Kind:     matrixMediaKindToTG(msg.Media.MsgType, msg.Media.MimeType),
			FileName: msg.Media.FileName,
			Data:     msg.Media.Data,
			Caption:  caption,
		}, replyToTG)
	} else {
		isEmote := msg.MsgType == "m.emote"
		text := formatTelegramHTML(cleanBody, msg.SenderName, binding.IsDM, msg.IsSelf, isEmote)
		sent, err = b.tg.SendMessage(ctx, b.cfg.Telegram.SupergroupID, binding.TGTopicID, text, replyToTG)
	}

	if err != nil {
		b.log.Error("forward matrix message to telegram failed", "room_id", msg.RoomID, "event_id", msg.EventID, "err", err)
		return
	}

	if err := b.store.SaveMessageLink(store.MessageLink{
		MatrixEventID: msg.EventID,
		MatrixRoomID:  msg.RoomID,
		TGMessageID:   sent.MessageID,
		TGTopicID:     binding.TGTopicID,
		SenderIsSelf:  msg.IsSelf,
		IsMedia:       isMedia,
	}); err != nil {
		b.log.Warn("save message link failed", "event_id", msg.EventID, "err", err)
	}
}

func (b *Bridge) handleMatrixEditLocked(ctx context.Context, msg matrix.IncomingMessage) {
	link, err := b.store.GetMessageLinkByMatrix(msg.ReplaceEventID)
	if err != nil {
		return
	}
	binding, err := b.store.GetBindingByRoom(msg.RoomID)
	if err != nil {
		return
	}
	formatted := formatTelegramHTML(msg.Body, msg.SenderName, binding.IsDM, msg.IsSelf, msg.MsgType == "m.emote")
	if link.IsMedia {
		err = b.tg.EditMessageCaption(ctx, b.cfg.Telegram.SupergroupID, link.TGMessageID, formatted)
	} else {
		err = b.tg.EditMessageText(ctx, b.cfg.Telegram.SupergroupID, link.TGMessageID, formatted)
	}
	if err != nil {
		b.log.Warn("sync matrix edit to telegram failed", "event_id", msg.EventID, "tg_msg_id", link.TGMessageID, "err", err)
	}
}

func (b *Bridge) HandleMatrixReaction(ctx context.Context, react matrix.IncomingReaction) {
	if !*b.cfg.Bridge.SyncReactions {
		return
	}
	lock := b.roomLock(react.RoomID)
	lock.Lock()
	defer lock.Unlock()

	if _, err := b.store.GetReactionLinkByMatrix(react.EventID); err == nil {
		return
	}
	link, err := b.store.GetMessageLinkByMatrix(react.TargetEventID)
	if err != nil {
		return
	}

	if err := b.store.SaveReactionLink(store.ReactionLink{
		MatrixEventID:       react.EventID,
		TargetMatrixEventID: react.TargetEventID,
		MatrixRoomID:        react.RoomID,
		TGMessageID:         link.TGMessageID,
		Emoji:               react.Emoji,
		SenderUserID:        react.Sender,
	}); err != nil {
		b.log.Warn("save reaction link failed", "err", err)
		return
	}

	// Telegram bots may set at most one reaction per message.
	if err := b.tg.SetMessageReaction(ctx, b.cfg.Telegram.SupergroupID, link.TGMessageID, []string{react.Emoji}); err != nil {
		b.log.Debug("set telegram reaction failed (emoji may not be supported by telegram)", "emoji", react.Emoji, "err", err)
	}
}

func (b *Bridge) HandleMatrixRedaction(ctx context.Context, red matrix.IncomingRedaction) {
	if !*b.cfg.Bridge.SyncRedactions {
		return
	}
	lock := b.roomLock(red.RoomID)
	lock.Lock()
	defer lock.Unlock()

	// Check if redacting a reaction first.
	if rlink, err := b.store.GetReactionLinkByMatrix(red.RedactsEventID); err == nil {
		_ = b.store.DeleteReactionLinkByMatrix(red.RedactsEventID)
		remaining, _ := b.store.ListReactionLinksForTarget(rlink.TargetMatrixEventID)
		var emojis []string
		if len(remaining) > 0 {
			emojis = []string{remaining[len(remaining)-1].Emoji}
		}
		if err := b.tg.SetMessageReaction(ctx, b.cfg.Telegram.SupergroupID, rlink.TGMessageID, emojis); err != nil {
			b.log.Debug("update telegram reaction after redaction failed", "err", err)
		}
		return
	}

	link, err := b.store.GetMessageLinkByMatrix(red.RedactsEventID)
	if err != nil {
		return
	}
	if err := b.tg.DeleteMessage(ctx, b.cfg.Telegram.SupergroupID, link.TGMessageID); err != nil {
		b.log.Warn("delete telegram message on matrix redaction failed", "tg_msg_id", link.TGMessageID, "err", err)
	}
}

func (b *Bridge) HandleMatrixTyping(ctx context.Context, typing matrix.IncomingTyping) {
	if !typing.Typing || b.cfg.Bridge.SyncTyping == nil || !*b.cfg.Bridge.SyncTyping {
		return
	}
	binding, err := b.store.GetBindingByRoom(typing.RoomID)
	if err != nil {
		return
	}

	// Telegram typing indicators expire after ~5s; throttle refreshes per room.
	now := time.Now()
	b.stateMu.Lock()
	if prev, ok := b.lastTyping[typing.RoomID]; ok && now.Sub(prev) < 4*time.Second {
		b.stateMu.Unlock()
		return
	}
	b.lastTyping[typing.RoomID] = now
	b.stateMu.Unlock()

	if err := b.tg.SendChatAction(ctx, b.cfg.Telegram.SupergroupID, binding.TGTopicID, "typing"); err != nil {
		b.log.Debug("send telegram typing action failed", "room_id", typing.RoomID, "err", err)
	}
}

func (b *Bridge) markRoomRead(ctx context.Context, roomID string) (string, error) {
	if b.cfg.Bridge.SyncReadReceipts == nil || !*b.cfg.Bridge.SyncReadReceipts {
		return "", nil
	}
	latestEventID, err := b.store.GetLatestPeerMatrixEventID(roomID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return "", nil
		}
		return "", err
	}

	b.stateMu.Lock()
	if b.lastReadEvent[roomID] == latestEventID {
		b.stateMu.Unlock()
		return "", nil
	}
	b.stateMu.Unlock()

	if err := b.mx.MarkRead(ctx, roomID, latestEventID); err != nil {
		return "", err
	}

	b.stateMu.Lock()
	b.lastReadEvent[roomID] = latestEventID
	b.stateMu.Unlock()
	return latestEventID, nil
}

func (b *Bridge) ensureBinding(ctx context.Context, roomID string, autoCreateDM bool) (*store.RoomBinding, error) {
	if existing, err := b.store.GetBindingByRoom(roomID); err == nil {
		return existing, nil
	} else if !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}
	if !autoCreateDM {
		return nil, store.ErrNotFound
	}
	info, err := b.mx.GetRoomInfo(ctx, roomID)
	if err != nil {
		return nil, err
	}
	if !info.IsDM {
		return nil, store.ErrNotFound
	}
	return b.createTopicBinding(ctx, info)
}

func (b *Bridge) createTopicBinding(ctx context.Context, info matrix.RoomInfo) (*store.RoomBinding, error) {
	fallback := info.PeerUserID
	if fallback == "" {
		fallback = info.RoomID
	}
	title := formatTopicTitle(info.Name, fallback, info.IsDM)
	topic, err := b.tg.CreateForumTopic(ctx, b.cfg.Telegram.SupergroupID, title)
	if err != nil {
		return nil, fmt.Errorf("create telegram topic %q: %w", title, err)
	}
	binding := store.RoomBinding{
		MatrixRoomID: info.RoomID,
		TGTopicID:    topic.MessageThreadID,
		Title:        title,
		IsDM:         info.IsDM,
		PeerUserID:   info.PeerUserID,
	}
	if err := b.store.SaveBinding(binding); err != nil {
		return nil, err
	}
	kind := "Group"
	if info.IsDM {
		kind = "DM"
	}
	encLabel := "unencrypted"
	if info.Encrypted {
		encLabel = "E2EE"
	}
	intro := fmt.Sprintf("🔗 Bridged Matrix %s (%s)\nRoom: <code>%s</code>", kind, encLabel, html.EscapeString(info.RoomID))
	if info.PeerUserID != "" {
		intro += fmt.Sprintf("\nPeer: <code>%s</code>", html.EscapeString(info.PeerUserID))
	}
	_, _ = b.tg.SendMessage(ctx, b.cfg.Telegram.SupergroupID, topic.MessageThreadID, intro, 0)
	return &binding, nil
}

// --- Telegram -> Matrix ---

func (b *Bridge) HandleTelegramUpdate(ctx context.Context, upd telegram.Update) {
	if upd.Message != nil {
		b.handleTelegramMessage(ctx, upd.Message, false)
	}
	if upd.EditedMessage != nil {
		b.handleTelegramMessage(ctx, upd.EditedMessage, true)
	}
	if upd.MessageReaction != nil {
		b.handleTelegramReaction(ctx, upd.MessageReaction)
	}
}

func (b *Bridge) isAuthorized(chatID int64, user *telegram.User) bool {
	if chatID != b.cfg.Telegram.SupergroupID {
		return false
	}
	if user == nil || user.IsBot || user.ID != b.cfg.Telegram.AllowedUserID {
		return false
	}
	return true
}

func topicIDFromMessage(msg *telegram.Message) int64 {
	if !msg.IsTopicMessage || msg.MessageThreadID <= 1 {
		return 0
	}
	return msg.MessageThreadID
}

func (b *Bridge) handleTelegramMessage(ctx context.Context, msg *telegram.Message, isEdit bool) {
	if !b.isAuthorized(msg.Chat.ID, msg.From) {
		return
	}
	if msg.ForumTopicCreated != nil || msg.ForumTopicClosed != nil {
		return
	}

	topicID := topicIDFromMessage(msg)

	// Commands (only on non-edit messages starting with '/').
	if !isEdit && strings.HasPrefix(strings.TrimSpace(msg.Text), "/") {
		b.handleTelegramCommand(ctx, msg, topicID)
		return
	}

	if topicID == 0 {
		// Ignore ordinary messages in General topic.
		return
	}

	binding, err := b.store.GetBindingByTopic(topicID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return
		}
		b.log.Error("lookup binding by topic failed", "topic_id", topicID, "err", err)
		return
	}

	lock := b.roomLock(binding.MatrixRoomID)
	lock.Lock()
	defer lock.Unlock()

	if isEdit {
		if !*b.cfg.Bridge.SyncEdits {
			return
		}
		link, err := b.store.GetMessageLinkByTelegram(topicID, msg.MessageID)
		if err != nil {
			return
		}
		newText := msg.Text
		if newText == "" {
			newText = msg.Caption
		}
		if newText == "" {
			return
		}
		if _, err := b.mx.EditText(ctx, binding.MatrixRoomID, link.MatrixEventID, newText); err != nil {
			b.log.Error("send matrix edit failed", "room_id", binding.MatrixRoomID, "err", err)
		}
		return
	}

	// Resolve reply target (ignoring Telegram's implicit forum topic root reply).
	var replyToEventID string
	if msg.ReplyToMessage != nil && msg.ReplyToMessage.ForumTopicCreated == nil && msg.ReplyToMessage.MessageID != topicID {
		if link, err := b.store.GetMessageLinkByTelegram(topicID, msg.ReplyToMessage.MessageID); err == nil {
			replyToEventID = link.MatrixEventID
		}
	}

	mediaSpec := extractTelegramMedia(msg)
	var eventID string
	isMedia := false
	if mediaSpec != nil {
		isMedia = true
		data, filePath, err := b.tg.DownloadFile(ctx, mediaSpec.fileID, b.cfg.Bridge.MaxMediaBytes)
		if err != nil {
			b.log.Error("download telegram media failed", "file_id", mediaSpec.fileID, "err", err)
			_, _ = b.tg.SendMessage(ctx, b.cfg.Telegram.SupergroupID, topicID, fmt.Sprintf("⚠️ Failed to download media: %s", html.EscapeString(err.Error())), msg.MessageID)
			return
		}
		fileName := mediaSpec.fileName
		if fileName == "" {
			fileName = path.Base(filePath)
		}
		caption := msg.Caption
		if caption == "" && mediaSpec.stickerEmoji != "" {
			caption = mediaSpec.stickerEmoji
		}
		msgType := mediaSpec.msgType
		mimeType := mediaSpec.mimeType
		width := mediaSpec.width
		height := mediaSpec.height

		if mediaSpec.convertWebMToGIF {
			if conv, cerr := convertWebMStickerToGIF(ctx, data); cerr != nil {
				b.log.Warn("convert webm sticker to gif failed, falling back to video", "err", cerr)
			} else {
				data = conv.data
				msgType = "m.sticker"
				mimeType = "image/gif"
				fileName = "sticker.gif"
				width = conv.width
				height = conv.height
			}
		} else if mediaSpec.convertTGSToGIF {
			if conv, cerr := convertTGSStickerToGIF(ctx, data); cerr != nil {
				b.log.Warn("convert tgs sticker to gif failed, falling back to file", "err", cerr)
			} else {
				data = conv.data
				msgType = "m.sticker"
				mimeType = "image/gif"
				fileName = "sticker.gif"
				width = conv.width
				height = conv.height
			}
		}

		eventID, err = b.mx.SendMedia(ctx, binding.MatrixRoomID, matrix.OutgoingMedia{
			MsgType:  msgType,
			FileName: fileName,
			MimeType: mimeType,
			Caption:  caption,
			Data:     data,
			Width:    width,
			Height:   height,
			Duration: mediaSpec.durationSec * 1000,
			IsVoice:  mediaSpec.isVoice,
		}, replyToEventID)
		if err != nil {
			b.log.Error("send matrix media failed", "room_id", binding.MatrixRoomID, "err", err)
			_, _ = b.tg.SendMessage(ctx, b.cfg.Telegram.SupergroupID, topicID, fmt.Sprintf("⚠️ Failed to send to Matrix: %s", html.EscapeString(err.Error())), msg.MessageID)
			return
		}
	} else if msg.Text != "" {
		eventID, err = b.mx.SendText(ctx, binding.MatrixRoomID, msg.Text, replyToEventID)
		if err != nil {
			b.log.Error("send matrix text failed", "room_id", binding.MatrixRoomID, "err", err)
			_, _ = b.tg.SendMessage(ctx, b.cfg.Telegram.SupergroupID, topicID, fmt.Sprintf("⚠️ Failed to send to Matrix: %s", html.EscapeString(err.Error())), msg.MessageID)
			return
		}
	} else {
		return
	}

	if err := b.store.SaveMessageLink(store.MessageLink{
		MatrixEventID: eventID,
		MatrixRoomID:  binding.MatrixRoomID,
		TGMessageID:   msg.MessageID,
		TGTopicID:     topicID,
		SenderIsSelf:  true,
		IsMedia:       isMedia,
	}); err != nil {
		b.log.Warn("save outbound message link failed", "event_id", eventID, "err", err)
	}

	// Replying in the Telegram topic implies the user has read the latest peer message.
	if _, err := b.markRoomRead(ctx, binding.MatrixRoomID); err != nil {
		b.log.Debug("mark matrix room read failed", "room_id", binding.MatrixRoomID, "err", err)
	}
}

func (b *Bridge) handleTelegramReaction(ctx context.Context, upd *telegram.MessageReactionUpdated) {
	if !*b.cfg.Bridge.SyncReactions {
		return
	}
	if !b.isAuthorized(upd.Chat.ID, upd.User) {
		return
	}

	// Find message link across all bound topics (Telegram reaction updates omit message_thread_id).
	bindings, err := b.store.ListBindings()
	if err != nil {
		return
	}
	var link *store.MessageLink
	for _, bind := range bindings {
		if l, err := b.store.GetMessageLinkByTelegram(bind.TGTopicID, upd.MessageID); err == nil {
			link = l
			break
		}
	}
	if link == nil {
		return
	}

	lock := b.roomLock(link.MatrixRoomID)
	lock.Lock()
	defer lock.Unlock()

	oldSet := make(map[string]struct{})
	for _, r := range upd.OldReaction {
		if r.Type == "emoji" && r.Emoji != "" {
			oldSet[r.Emoji] = struct{}{}
		}
	}
	newSet := make(map[string]struct{})
	for _, r := range upd.NewReaction {
		if r.Type == "emoji" && r.Emoji != "" {
			newSet[r.Emoji] = struct{}{}
		}
	}

	// Send added reactions to Matrix.
	for emoji := range newSet {
		if _, existed := oldSet[emoji]; existed {
			continue
		}
		evtID, err := b.mx.SendReaction(ctx, link.MatrixRoomID, link.MatrixEventID, emoji)
		if err != nil {
			b.log.Warn("send matrix reaction failed", "emoji", emoji, "err", err)
			continue
		}
		_ = b.store.SaveReactionLink(store.ReactionLink{
			MatrixEventID:       evtID,
			TargetMatrixEventID: link.MatrixEventID,
			MatrixRoomID:        link.MatrixRoomID,
			TGMessageID:         upd.MessageID,
			Emoji:               emoji,
			SenderUserID:        b.mx.UserID(),
		})
	}

	// Redact removed reactions on Matrix.
	existingLinks, _ := b.store.ListReactionLinksForTarget(link.MatrixEventID)
	for emoji := range oldSet {
		if _, stillThere := newSet[emoji]; stillThere {
			continue
		}
		for _, rl := range existingLinks {
			if rl.SenderUserID == b.mx.UserID() && rl.Emoji == emoji {
				if err := b.mx.RedactEvent(ctx, link.MatrixRoomID, rl.MatrixEventID); err != nil {
					b.log.Warn("redact matrix reaction failed", "event_id", rl.MatrixEventID, "err", err)
				}
				_ = b.store.DeleteReactionLinkByMatrix(rl.MatrixEventID)
			}
		}
	}
	// Reacting to a message in the Telegram topic also implies reading it.
	if _, err := b.markRoomRead(ctx, link.MatrixRoomID); err != nil {
		b.log.Debug("mark matrix room read after reaction failed", "room_id", link.MatrixRoomID, "err", err)
	}
}

func (b *Bridge) handleTelegramCommand(ctx context.Context, msg *telegram.Message, topicID int64) {
	fields := strings.Fields(msg.Text)
	if len(fields) == 0 {
		return
	}
	cmd := strings.ToLower(fields[0])
	if at := strings.IndexByte(cmd, '@'); at >= 0 {
		cmd = cmd[:at]
	}
	args := fields[1:]

	reply := func(text string) {
		_, _ = b.tg.SendMessage(ctx, b.cfg.Telegram.SupergroupID, topicID, text, msg.MessageID)
	}

	switch cmd {
	case "/help", "/start":
		reply(strings.Join([]string{
			"<b>mx2tg commands</b>",
			"• <code>/dm @user:domain [message]</code> — Open/create a Matrix DM topic",
			"• <code>/rooms</code> — List joined Matrix rooms",
			"• <code>/bind !roomid:domain</code> — Bridge a Matrix room (creates topic in General, or binds current topic)",
			"• <code>/unbind</code> — Unbind current topic",
			"• <code>/read</code> — Mark latest peer message as read on Matrix",
			"• <code>/del</code> — Reply to a message to redact it on Matrix",
			"• <code>/verify &lt;recovery_key&gt;</code> — Cross-sign &amp; verify this E2EE device (command auto-deleted)",
			"• <code>/status</code> — Show bridge &amp; E2EE verification status",
		}, "\n"))

	case "/status":
		st, err := b.mx.VerificationStatus(ctx)
		ver := "unknown"
		if err != nil {
			ver = fmt.Sprintf("error: %s", html.EscapeString(err.Error()))
		} else if st.Verified {
			ver = "✅ verified (cross-signed)"
		} else {
			ver = "⚠️ unverified (run /verify &lt;recovery_key&gt;)"
		}
		bindings, _ := b.store.ListBindings()
		reply(fmt.Sprintf(
			"<b>mx2tg status</b>\nMatrix: <code>%s</code>\nDevice: <code>%s</code>\nE2EE: %s\nBound topics: %d",
			html.EscapeString(b.mx.UserID()),
			html.EscapeString(b.mx.DeviceID()),
			ver,
			len(bindings),
		))

	case "/verify":
		// Immediately delete the command message to keep the recovery key/passphrase out of chat history.
		_ = b.tg.DeleteMessage(ctx, b.cfg.Telegram.SupergroupID, msg.MessageID)
		recKey := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(msg.Text), fields[0]))
		if recKey == "" {
			_, _ = b.tg.SendMessage(ctx, b.cfg.Telegram.SupergroupID, topicID, "Usage: <code>/verify &lt;recovery_key_or_passphrase&gt;</code>", 0)
			return
		}
		if err := b.mx.VerifyWithRecoveryKey(ctx, recKey); err != nil {
			_, _ = b.tg.SendMessage(ctx, b.cfg.Telegram.SupergroupID, topicID, fmt.Sprintf("❌ Verification failed: %s", html.EscapeString(err.Error())), 0)
			return
		}
		_, _ = b.tg.SendMessage(ctx, b.cfg.Telegram.SupergroupID, topicID, "✅ Matrix device verified and cross-signed.", 0)

	case "/dm":
		if len(args) == 0 {
			reply("Usage: <code>/dm @user:domain [optional initial message]</code>")
			return
		}
		peer := args[0]
		info, created, err := b.mx.FindOrCreateDM(ctx, peer)
		if err != nil {
			reply(fmt.Sprintf("❌ %s", html.EscapeString(err.Error())))
			return
		}
		lock := b.roomLock(info.RoomID)
		lock.Lock()
		binding, err := b.ensureBinding(ctx, info.RoomID, true)
		if err != nil {
			// Force-create topic even if auto_bridge_dms is false since user explicitly ran /dm.
			binding, err = b.createTopicBinding(ctx, info)
		}
		if err != nil {
			lock.Unlock()
			reply(fmt.Sprintf("❌ Failed to create topic: %s", html.EscapeString(err.Error())))
			return
		}
		if len(args) > 1 {
			initialText := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(msg.Text), fields[0]))
			initialText = strings.TrimSpace(strings.TrimPrefix(initialText, peer))
			if initialText != "" {
				if evtID, err := b.mx.SendText(ctx, info.RoomID, initialText, ""); err == nil {
					if sent, err := b.tg.SendMessage(ctx, b.cfg.Telegram.SupergroupID, binding.TGTopicID, formatTelegramHTML(initialText, "", true, true, false), 0); err == nil {
						_ = b.store.SaveMessageLink(store.MessageLink{
							MatrixEventID: evtID,
							MatrixRoomID:  info.RoomID,
							TGMessageID:   sent.MessageID,
							TGTopicID:     binding.TGTopicID,
							SenderIsSelf:  true,
						})
					}
				}
			}
		}
		lock.Unlock()

		status := "Opened existing DM"
		if created {
			status = "Created new DM"
		}
		reply(fmt.Sprintf("✅ %s with <code>%s</code> → topic <b>%s</b> (id %d)",
			status, html.EscapeString(peer), html.EscapeString(binding.Title), binding.TGTopicID))

	case "/rooms":
		rooms, err := b.mx.ListJoinedRooms(ctx)
		if err != nil {
			reply(fmt.Sprintf("❌ Failed to list rooms: %s", html.EscapeString(err.Error())))
			return
		}
		bindings, _ := b.store.ListBindings()
		boundMap := make(map[string]int64, len(bindings))
		for _, bind := range bindings {
			boundMap[bind.MatrixRoomID] = bind.TGTopicID
		}
		var sb strings.Builder
		sb.WriteString(fmt.Sprintf("<b>Joined Matrix rooms (%d)</b>\n", len(rooms)))
		for i, r := range rooms {
			if i >= 40 {
				sb.WriteString(fmt.Sprintf("...and %d more", len(rooms)-i))
				break
			}
			tag := "Group"
			if r.IsDM {
				tag = "DM"
			}
			extra := ""
			if tid, ok := boundMap[r.RoomID]; ok {
				extra = fmt.Sprintf(" [topic %d]", tid)
			}
			sb.WriteString(fmt.Sprintf("• [%s] <b>%s</b> <code>%s</code>%s\n",
				tag, html.EscapeString(r.Name), html.EscapeString(r.RoomID), extra))
		}
		reply(sb.String())

	case "/bind":
		if len(args) == 0 {
			reply("Usage: <code>/bind !roomid:domain</code> (or <code>#alias:domain</code>)")
			return
		}
		roomID := args[0]
		if strings.HasPrefix(roomID, "#") {
			joined, err := b.mx.JoinRoom(ctx, roomID)
			if err != nil {
				reply(fmt.Sprintf("❌ %s", html.EscapeString(err.Error())))
				return
			}
			roomID = joined
		} else if !strings.HasPrefix(roomID, "!") {
			reply("Room ID must start with <code>!</code> or alias with <code>#</code>.")
			return
		}

		// Ensure we are joined if invited or not yet joined.
		info, err := b.mx.GetRoomInfo(ctx, roomID)
		if err != nil {
			if joined, jerr := b.mx.JoinRoom(ctx, roomID); jerr == nil {
				roomID = joined
				info, err = b.mx.GetRoomInfo(ctx, roomID)
			}
		}
		if err != nil {
			reply(fmt.Sprintf("❌ Could not access room: %s", html.EscapeString(err.Error())))
			return
		}

		lock := b.roomLock(roomID)
		lock.Lock()
		defer lock.Unlock()

		if existing, err := b.store.GetBindingByRoom(roomID); err == nil {
			reply(fmt.Sprintf("Already bound to topic <b>%s</b> (id %d).", html.EscapeString(existing.Title), existing.TGTopicID))
			return
		}

		if topicID > 0 {
			if other, err := b.store.GetBindingByTopic(topicID); err == nil {
				reply(fmt.Sprintf("This topic is already bound to <code>%s</code>. Run <code>/unbind</code> first.", html.EscapeString(other.MatrixRoomID)))
				return
			}
			title := formatTopicTitle(info.Name, info.RoomID, info.IsDM)
			if err := b.store.SaveBinding(store.RoomBinding{
				MatrixRoomID: info.RoomID,
				TGTopicID:    topicID,
				Title:        title,
				IsDM:         info.IsDM,
				PeerUserID:   info.PeerUserID,
			}); err != nil {
				reply(fmt.Sprintf("❌ Save binding failed: %s", html.EscapeString(err.Error())))
				return
			}
			_ = b.tg.EditForumTopic(ctx, b.cfg.Telegram.SupergroupID, topicID, title)
			reply(fmt.Sprintf("✅ Bound this topic to <b>%s</b> (<code>%s</code>).", html.EscapeString(title), html.EscapeString(info.RoomID)))
			return
		}

		binding, err := b.createTopicBinding(ctx, info)
		if err != nil {
			reply(fmt.Sprintf("❌ %s", html.EscapeString(err.Error())))
			return
		}
		reply(fmt.Sprintf("✅ Created topic <b>%s</b> (id %d) for <code>%s</code>.", html.EscapeString(binding.Title), binding.TGTopicID, html.EscapeString(info.RoomID)))

	case "/unbind":
		if topicID == 0 {
			reply("Run <code>/unbind</code> inside a bridged topic.")
			return
		}
		binding, err := b.store.GetBindingByTopic(topicID)
		if err != nil {
			reply("This topic is not bound to any Matrix room.")
			return
		}
		if err := b.store.DeleteBindingByTopic(topicID); err != nil {
			reply(fmt.Sprintf("❌ Unbind failed: %s", html.EscapeString(err.Error())))
			return
		}
		reply(fmt.Sprintf("✅ Unbound from <code>%s</code>.", html.EscapeString(binding.MatrixRoomID)))

	case "/read":
		if topicID == 0 {
			reply("Run <code>/read</code> inside a bridged topic.")
			return
		}
		binding, err := b.store.GetBindingByTopic(topicID)
		if err != nil {
			reply("This topic is not bound to any Matrix room.")
			return
		}
		evtID, err := b.markRoomRead(ctx, binding.MatrixRoomID)
		if err != nil {
			reply(fmt.Sprintf("❌ Mark read failed: %s", html.EscapeString(err.Error())))
			return
		}
		_ = b.tg.DeleteMessage(ctx, b.cfg.Telegram.SupergroupID, msg.MessageID)
		if evtID == "" {
			b.log.Debug("room already marked read or no peer messages", "room_id", binding.MatrixRoomID)
		}

	case "/del":
		if topicID == 0 || msg.ReplyToMessage == nil || msg.ReplyToMessage.MessageID == topicID {
			reply("Reply to a bridged message with <code>/del</code> to redact it on Matrix.")
			return
		}
		link, err := b.store.GetMessageLinkByTelegram(topicID, msg.ReplyToMessage.MessageID)
		if err != nil {
			reply("That message is not linked to a Matrix event.")
			return
		}
		if err := b.mx.RedactEvent(ctx, link.MatrixRoomID, link.MatrixEventID); err != nil {
			reply(fmt.Sprintf("❌ Redact failed: %s", html.EscapeString(err.Error())))
			return
		}
		_ = b.tg.DeleteMessage(ctx, b.cfg.Telegram.SupergroupID, msg.MessageID)
		_ = b.tg.DeleteMessage(ctx, b.cfg.Telegram.SupergroupID, msg.ReplyToMessage.MessageID)

	default:
		reply("Unknown command. Send <code>/help</code> to see available commands.")
	}
}

type tgMediaSpec struct {
	fileID           string
	fileName         string
	mimeType         string
	msgType          string
	stickerEmoji     string
	width            int
	height           int
	durationSec      int
	isVoice          bool
	convertWebMToGIF bool
	convertTGSToGIF  bool
}

func extractTelegramMedia(msg *telegram.Message) *tgMediaSpec {
	if len(msg.Photo) > 0 {
		best := msg.Photo[len(msg.Photo)-1]
		return &tgMediaSpec{
			fileID:   best.FileID,
			fileName: "photo.jpg",
			mimeType: "image/jpeg",
			msgType:  "m.image",
			width:    best.Width,
			height:   best.Height,
		}
	}
	if msg.Sticker != nil {
		spec := &tgMediaSpec{
			fileID:       msg.Sticker.FileID,
			fileName:     "sticker.webp",
			mimeType:     "image/webp",
			msgType:      "m.sticker",
			stickerEmoji: msg.Sticker.Emoji,
			width:        msg.Sticker.Width,
			height:       msg.Sticker.Height,
		}
		if msg.Sticker.IsVideo {
			spec.mimeType = "video/webm"
			spec.fileName = "sticker.webm"
			spec.msgType = "m.video"
			spec.convertWebMToGIF = true
		} else if msg.Sticker.IsAnimated {
			spec.mimeType = "application/x-tgsticker"
			spec.fileName = "sticker.tgs"
			spec.msgType = "m.file"
			spec.convertTGSToGIF = true
		}
		return spec
	}
	if msg.Video != nil {
		mime := msg.Video.MimeType
		if mime == "" {
			mime = "video/mp4"
		}
		return &tgMediaSpec{
			fileID:      msg.Video.FileID,
			fileName:    msg.Video.FileName,
			mimeType:    mime,
			msgType:     "m.video",
			width:       msg.Video.Width,
			height:      msg.Video.Height,
			durationSec: msg.Video.Duration,
		}
	}
	if msg.Animation != nil {
		mime := msg.Animation.MimeType
		if mime == "" {
			mime = "video/mp4"
		}
		return &tgMediaSpec{
			fileID:      msg.Animation.FileID,
			fileName:    msg.Animation.FileName,
			mimeType:    mime,
			msgType:     "m.video",
			width:       msg.Animation.Width,
			height:      msg.Animation.Height,
			durationSec: msg.Animation.Duration,
		}
	}
	if msg.VideoNote != nil {
		return &tgMediaSpec{
			fileID:      msg.VideoNote.FileID,
			fileName:    "video_note.mp4",
			mimeType:    "video/mp4",
			msgType:     "m.video",
			width:       msg.VideoNote.Length,
			height:      msg.VideoNote.Length,
			durationSec: msg.VideoNote.Duration,
		}
	}
	if msg.Voice != nil {
		mime := msg.Voice.MimeType
		if mime == "" {
			mime = "audio/ogg"
		}
		return &tgMediaSpec{
			fileID:      msg.Voice.FileID,
			fileName:    "voice.ogg",
			mimeType:    mime,
			msgType:     "m.audio",
			durationSec: msg.Voice.Duration,
			isVoice:     true,
		}
	}
	if msg.Audio != nil {
		mime := msg.Audio.MimeType
		if mime == "" {
			mime = "audio/mpeg"
		}
		return &tgMediaSpec{
			fileID:      msg.Audio.FileID,
			fileName:    msg.Audio.FileName,
			mimeType:    mime,
			msgType:     "m.audio",
			durationSec: msg.Audio.Duration,
		}
	}
	if msg.Document != nil {
		mime := msg.Document.MimeType
		if mime == "" {
			mime = "application/octet-stream"
		}
		return &tgMediaSpec{
			fileID:   msg.Document.FileID,
			fileName: msg.Document.FileName,
			mimeType: mime,
			msgType:  "m.file",
		}
	}
	return nil
}

func matrixMediaKindToTG(msgType, mimeType string) telegram.MediaKind {
	switch msgType {
	case "m.image":
		if strings.EqualFold(mimeType, "image/webp") || strings.EqualFold(mimeType, "image/svg+xml") {
			return telegram.MediaDocument
		}
		return telegram.MediaPhoto
	case "m.video":
		return telegram.MediaVideo
	case "m.audio":
		if strings.Contains(strings.ToLower(mimeType), "ogg") || strings.Contains(strings.ToLower(mimeType), "opus") {
			return telegram.MediaVoice
		}
		return telegram.MediaAudio
	case "m.sticker":
		if strings.EqualFold(mimeType, "image/webp") || mimeType == "" {
			return telegram.MediaSticker
		}
		return telegram.MediaPhoto
	default:
		return telegram.MediaDocument
	}
}
