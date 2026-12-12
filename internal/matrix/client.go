package matrix

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"mime"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"unicode"

	"github.com/rs/zerolog"
	"go.mau.fi/util/dbutil"
	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/crypto"
	"maunium.net/go/mautrix/crypto/attachment"
	"maunium.net/go/mautrix/crypto/cryptohelper"
	"maunium.net/go/mautrix/crypto/ssss"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"
	_ "modernc.org/sqlite"

	"github.com/so1ve/mx2tg/internal/config"
	"github.com/so1ve/mx2tg/internal/store"
)

type Client struct {
	cfg          *config.Config
	store        *store.Store
	log          *slog.Logger
	raw          *mautrix.Client
	cryptoHelper *cryptohelper.CryptoHelper
	cryptoSQLDB  *sql.DB
	handlers     EventHandlers

	mu          sync.RWMutex
	directRooms map[id.RoomID]id.UserID // roomID -> peer userID from m.direct
	roomNames   map[id.RoomID]string
	initialDone bool
}

// syncStore persists Matrix next_batch and filter_id inside mx2tg's SQLite store.
type syncStore struct {
	s *store.Store
}

func (ss *syncStore) SaveFilterID(_ context.Context, userID id.UserID, filterID string) error {
	return ss.s.SetMeta("sync.filter."+userID.String(), filterID)
}

func (ss *syncStore) LoadFilterID(_ context.Context, userID id.UserID) (string, error) {
	v, _, err := ss.s.GetMeta("sync.filter." + userID.String())
	return v, err
}

func (ss *syncStore) SaveNextBatch(_ context.Context, userID id.UserID, nextBatchToken string) error {
	return ss.s.SetMeta("sync.next_batch."+userID.String(), nextBatchToken)
}

func (ss *syncStore) LoadNextBatch(_ context.Context, userID id.UserID) (string, error) {
	v, _, err := ss.s.GetMeta("sync.next_batch." + userID.String())
	return v, err
}

func New(ctx context.Context, cfg *config.Config, st *store.Store, log *slog.Logger) (*Client, error) {
	raw, err := mautrix.NewClient(cfg.Matrix.Homeserver, "", "")
	if err != nil {
		return nil, fmt.Errorf("create mautrix client: %w", err)
	}
	raw.Log = zerolog.Nop()
	raw.Store = &syncStore{s: st}

	// Restore persisted session or use explicit access_token + device_id.
	if cfg.Matrix.AccessToken != "" {
		raw.UserID = id.UserID(cfg.Matrix.UserID)
		raw.DeviceID = id.DeviceID(cfg.Matrix.DeviceID)
		raw.AccessToken = cfg.Matrix.AccessToken
	} else if sess, ok, err := st.GetSession(); err != nil {
		return nil, fmt.Errorf("load persisted matrix session: %w", err)
	} else if ok && sess.UserID == cfg.Matrix.UserID {
		raw.UserID = id.UserID(sess.UserID)
		raw.DeviceID = id.DeviceID(sess.DeviceID)
		raw.AccessToken = sess.AccessToken
		log.Info("restored matrix session", "user_id", sess.UserID, "device_id", sess.DeviceID)
	} else {
		return nil, errors.New(`no matrix session found; run "mx2tg login" (--sso, --password, or --token) first`)
	}

	pickleKey := cfg.Matrix.PickleKey
	if pickleKey == "" {
		pickleKey, err = st.GetOrCreatePickleKey()
		if err != nil {
			return nil, err
		}
	}

	cryptoDBPath := filepath.Join(cfg.DataDir, "crypto.db")
	if err := os.MkdirAll(filepath.Dir(cryptoDBPath), 0o700); err != nil {
		return nil, fmt.Errorf("create crypto db dir: %w", err)
	}
	cryptoSQLDB, err := sql.Open("sqlite", cryptoDBPath)
	if err != nil {
		return nil, fmt.Errorf("open crypto sqlite: %w", err)
	}
	cryptoSQLDB.SetMaxOpenConns(1)
	for _, pragma := range []string{
		"PRAGMA journal_mode = WAL;",
		"PRAGMA busy_timeout = 5000;",
		"PRAGMA foreign_keys = ON;",
	} {
		if _, err := cryptoSQLDB.Exec(pragma); err != nil {
			_ = cryptoSQLDB.Close()
			return nil, fmt.Errorf("crypto db %s: %w", pragma, err)
		}
	}

	dbutilDB, err := dbutil.NewWithDB(cryptoSQLDB, "sqlite")
	if err != nil {
		_ = cryptoSQLDB.Close()
		return nil, fmt.Errorf("wrap crypto dbutil: %w", err)
	}

	ch, err := cryptohelper.NewCryptoHelper(raw, []byte(pickleKey), dbutilDB)
	if err != nil {
		_ = cryptoSQLDB.Close()
		return nil, fmt.Errorf("create cryptohelper: %w", err)
	}
	ch.DecryptErrorCallback = func(evt *event.Event, err error) {
		log.Warn("failed to decrypt matrix event", "room_id", evt.RoomID, "event_id", evt.ID, "sender", evt.Sender, "err", err)
	}
	if err := ch.Init(ctx); err != nil {
		_ = cryptoSQLDB.Close()
		return nil, fmt.Errorf("init cryptohelper: %w", err)
	}
	raw.Crypto = ch

	c := &Client{
		cfg:          cfg,
		store:        st,
		log:          log,
		raw:          raw,
		cryptoHelper: ch,
		cryptoSQLDB:  cryptoSQLDB,
		directRooms:  make(map[id.RoomID]id.UserID),
		roomNames:    make(map[id.RoomID]string),
	}

	// Preload m.direct account data so DM classification is ready immediately.
	c.refreshDirectChats(ctx)

	return c, nil
}

func (c *Client) SetHandlers(h EventHandlers) {
	c.handlers = h
}

func (c *Client) UserID() string {
	return c.raw.UserID.String()
}

func (c *Client) DeviceID() string {
	return c.raw.DeviceID.String()
}

func (c *Client) Close() error {
	c.raw.StopSync()
	var err error
	if c.cryptoHelper != nil {
		err = c.cryptoHelper.Close()
	}
	if c.cryptoSQLDB != nil {
		_ = c.cryptoSQLDB.Close()
	}
	return err
}

func (c *Client) VerifyWithRecoveryKey(ctx context.Context, input string) error {
	raw := strings.TrimSpace(input)
	if raw == "" {
		return errors.New("empty recovery key or passphrase")
	}

	mach := c.cryptoHelper.Machine()
	keyID, keyData, err := mach.SSSS.GetDefaultKeyData(ctx)
	if err != nil {
		return fmt.Errorf("fetch default SSSS key metadata: %w", err)
	}

	// Normalize whitespace (newlines, tabs, NBSP) for Base58 recovery key decoding.
	compact := strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return -1
		}
		return r
	}, strings.Trim(raw, "`\"'"))

	key, err := keyData.VerifyRecoveryKey(keyID, compact)
	if errors.Is(err, ssss.ErrUnverifiableKey) {
		c.log.Warn("SSSS key has no MAC/IV, proceeding without local verification", "key_id", keyID)
	} else if errors.Is(err, ssss.ErrInvalidRecoveryKey) && keyData.Passphrase != nil {
		// Input wasn't a Base58 recovery key; try verifying it as a Secret Storage passphrase.
		key, err = keyData.VerifyPassphrase(keyID, raw)
		if err != nil {
			return fmt.Errorf("verify passphrase against SSSS key %s: %w", keyID, err)
		}
	} else if err != nil {
		if errors.Is(err, ssss.ErrInvalidRecoveryKey) {
			return fmt.Errorf("not a valid Base58 recovery key (expected Es... format; account SSSS key %s has no passphrase configured)", keyID)
		}
		return fmt.Errorf("verify recovery key against SSSS key %s: %w", keyID, err)
	}

	if err := mach.FetchCrossSigningKeysFromSSSS(ctx, key); err != nil {
		return fmt.Errorf("fetch cross-signing keys from SSSS: %w", err)
	}
	if err := mach.SignOwnDevice(ctx, mach.OwnIdentity()); err != nil {
		return fmt.Errorf("sign own device: %w", err)
	}
	if err := mach.SignOwnMasterKey(ctx); err != nil {
		return fmt.Errorf("sign own master key: %w", err)
	}
	return nil
}

func (c *Client) VerificationStatus(ctx context.Context) (VerificationStatus, error) {
	mach := c.cryptoHelper.Machine()
	hasKeys, verified, err := mach.GetOwnVerificationStatus(ctx)
	if err != nil {
		return VerificationStatus{DeviceID: c.DeviceID()}, err
	}
	return VerificationStatus{
		DeviceID: c.DeviceID(),
		HasKeys:  hasKeys,
		Verified: verified,
	}, nil
}

func (c *Client) StartSync(ctx context.Context) error {
	syncer := c.raw.Syncer.(*mautrix.DefaultSyncer)

	// Mark whether we already have a next_batch token from a prior run.
	existingBatch, _ := c.raw.Store.LoadNextBatch(ctx, c.raw.UserID)
	hadPriorSync := existingBatch != ""

	var verifyOnce sync.Once
	syncer.OnSync(func(syncCtx context.Context, resp *mautrix.RespSync, since string) bool {
		// Track room names and m.direct updates from sync.
		for _, evt := range resp.AccountData.Events {
			if evt.Type == event.AccountDataDirectChats {
				_ = evt.Content.ParseRaw(evt.Type)
				if dc, ok := evt.Content.Parsed.(*event.DirectChatsEventContent); ok {
					c.updateDirectMap(*dc)
				}
			}
		}
		for roomID, joined := range resp.Rooms.Join {
			for _, evt := range joined.State.Events {
				if evt.Type == event.StateRoomName {
					_ = evt.Content.ParseRaw(evt.Type)
					if nameEvt := evt.Content.AsRoomName(); nameEvt != nil && nameEvt.Name != "" {
						c.mu.Lock()
						c.roomNames[roomID] = nameEvt.Name
						c.mu.Unlock()
					}
				}
			}
		}
		// Handle invites on incremental sync (or always if auto_accept is enabled).
		if since != "" || hadPriorSync {
			for roomID, invited := range resp.Rooms.Invite {
				var inviter id.UserID
				var inviterName string
				var isDirect bool
				for _, evt := range invited.State.Events {
					if evt.Type == event.StateMember && evt.GetStateKey() == c.raw.UserID.String() {
						_ = evt.Content.ParseRaw(evt.Type)
						if m := evt.Content.AsMember(); m != nil && m.Membership == event.MembershipInvite {
							inviter = evt.Sender
							isDirect = m.IsDirect
						}
					}
				}
				for _, evt := range invited.State.Events {
					if evt.Type == event.StateMember && evt.GetStateKey() == inviter.String() {
						_ = evt.Content.ParseRaw(evt.Type)
						if m := evt.Content.AsMember(); m != nil && m.Displayname != "" {
							inviterName = m.Displayname
						}
					}
				}
				if inviter != "" && c.handlers.OnInvite != nil {
					go c.handlers.OnInvite(IncomingInvite{
						RoomID:      roomID.String(),
						Inviter:     inviter.String(),
						InviterName: inviterName,
						IsDirect:    isDirect,
					})
				}
			}
		}

		// After the first sync completes, allow event forwarding and run recovery key verification if configured.
		if since == "" {
			c.mu.Lock()
			c.initialDone = true
			c.mu.Unlock()
			verifyOnce.Do(func() {
				if c.cfg.Matrix.RecoveryKey != "" {
					go c.bootstrapVerification(ctx)
				}
			})
		} else {
			c.mu.Lock()
			c.initialDone = true
			c.mu.Unlock()
		}
		return true
	})

	shouldDispatch := func(evt *event.Event) bool {
		c.mu.RLock()
		done := c.initialDone
		c.mu.RUnlock()
		// On a brand-new database without prior next_batch, skip historical timeline events from the initial sync.
		if !hadPriorSync && !done {
			return false
		}
		return true
	}

	syncer.OnEventType(event.EventMessage, func(evtCtx context.Context, evt *event.Event) {
		if !shouldDispatch(evt) || c.handlers.OnMessage == nil {
			return
		}
		c.dispatchMessage(evtCtx, evt)
	})

	syncer.OnEventType(event.EventSticker, func(evtCtx context.Context, evt *event.Event) {
		if !shouldDispatch(evt) || c.handlers.OnMessage == nil {
			return
		}
		c.dispatchMessage(evtCtx, evt)
	})

	syncer.OnEventType(event.EventReaction, func(_ context.Context, evt *event.Event) {
		if !shouldDispatch(evt) || c.handlers.OnReaction == nil {
			return
		}
		rc := evt.Content.AsReaction()
		if rc == nil || rc.RelatesTo.EventID == "" || rc.RelatesTo.Key == "" {
			return
		}
		c.handlers.OnReaction(IncomingReaction{
			EventID:       evt.ID.String(),
			RoomID:        evt.RoomID.String(),
			TargetEventID: rc.RelatesTo.EventID.String(),
			Sender:        evt.Sender.String(),
			IsSelf:        evt.Sender == c.raw.UserID,
			Emoji:         rc.RelatesTo.Key,
		})
	})

	syncer.OnEventType(event.EventRedaction, func(_ context.Context, evt *event.Event) {
		if !shouldDispatch(evt) || c.handlers.OnRedaction == nil {
			return
		}
		target := evt.Redacts
		if target == "" {
			if rc := evt.Content.AsRedaction(); rc != nil {
				target = rc.Redacts
			}
		}
		if target == "" {
			return
		}
		c.handlers.OnRedaction(IncomingRedaction{
			EventID:        evt.ID.String(),
			RoomID:         evt.RoomID.String(),
			RedactsEventID: target.String(),
			Sender:         evt.Sender.String(),
			IsSelf:         evt.Sender == c.raw.UserID,
		})
	})

	syncer.OnEventType(event.StateRoomName, func(_ context.Context, evt *event.Event) {
		if nameEvt := evt.Content.AsRoomName(); nameEvt != nil && nameEvt.Name != "" {
			c.mu.Lock()
			c.roomNames[evt.RoomID] = nameEvt.Name
			c.mu.Unlock()
		}
	})

	syncer.OnEventType(event.EphemeralEventTyping, func(_ context.Context, evt *event.Event) {
		if !shouldDispatch(evt) || c.handlers.OnTyping == nil {
			return
		}
		tc := evt.Content.AsTyping()
		if tc == nil {
			return
		}
		otherTyping := false
		for _, uid := range tc.UserIDs {
			if uid != c.raw.UserID {
				otherTyping = true
				break
			}
		}
		c.handlers.OnTyping(IncomingTyping{
			RoomID: evt.RoomID.String(),
			Typing: otherTyping,
		})
	})

	return c.raw.SyncWithContext(ctx)
}

func (c *Client) bootstrapVerification(ctx context.Context) {
	st, err := c.VerificationStatus(ctx)
	if err == nil && st.Verified {
		c.log.Info("matrix device already verified", "device_id", st.DeviceID)
		return
	}
	if err := c.VerifyWithRecoveryKey(ctx, c.cfg.Matrix.RecoveryKey); err != nil {
		c.log.Error("matrix recovery key verification failed", "err", err)
		return
	}
	c.log.Info("matrix device verified and cross-signed with recovery key", "device_id", c.DeviceID())
}

func (c *Client) dispatchMessage(ctx context.Context, evt *event.Event) {
	mc := evt.Content.AsMessage()
	if mc == nil {
		return
	}

	var replaceID string
	if mc.RelatesTo != nil && mc.RelatesTo.Type == event.RelReplace && mc.RelatesTo.EventID != "" {
		replaceID = mc.RelatesTo.EventID.String()
		if mc.NewContent != nil {
			mc = mc.NewContent
		}
	}

	var replyID string
	if mc.RelatesTo != nil {
		if r := mc.RelatesTo.GetReplyTo(); r != "" {
			replyID = r.String()
		}
	}

	msgType := string(mc.MsgType)
	if evt.Type == event.EventSticker {
		msgType = string(event.EventSticker.Type)
	}

	msg := IncomingMessage{
		EventID:        evt.ID.String(),
		RoomID:         evt.RoomID.String(),
		Sender:         evt.Sender.String(),
		SenderName:     c.MemberDisplayName(ctx, evt.RoomID.String(), evt.Sender.String()),
		IsSelf:         evt.Sender == c.raw.UserID,
		MsgType:        msgType,
		Body:           mc.Body,
		ReplyToEventID: replyID,
		ReplaceEventID: replaceID,
	}

	if replaceID == "" && (mc.URL != "" || mc.File != nil) {
		media, err := c.downloadEventMedia(ctx, msgType, mc)
		if err != nil {
			c.log.Warn("download matrix media failed", "room_id", evt.RoomID, "event_id", evt.ID, "err", err)
		} else {
			msg.Media = media
		}
	}

	c.handlers.OnMessage(msg)
}

func (c *Client) downloadEventMedia(ctx context.Context, msgType string, mc *event.MessageEventContent) (*IncomingMedia, error) {
	var rawURL id.ContentURIString
	if mc.File != nil && mc.File.URL != "" {
		rawURL = mc.File.URL
	} else {
		rawURL = mc.URL
	}
	parsed, err := rawURL.Parse()
	if err != nil {
		return nil, fmt.Errorf("parse mxc url: %w", err)
	}
	data, err := c.raw.DownloadBytes(ctx, parsed)
	if err != nil {
		return nil, fmt.Errorf("download mxc %s: %w", rawURL, err)
	}
	if int64(len(data)) > c.cfg.Bridge.MaxMediaBytes {
		return nil, fmt.Errorf("media size %d exceeds max_media_bytes %d", len(data), c.cfg.Bridge.MaxMediaBytes)
	}
	if mc.File != nil {
		if err := mc.File.DecryptInPlace(data); err != nil {
			return nil, fmt.Errorf("decrypt matrix attachment: %w", err)
		}
	}
	fileName := mc.FileName
	if fileName == "" {
		fileName = mc.Body
	}
	mimeType := ""
	if mc.Info != nil {
		mimeType = mc.Info.MimeType
	}
	if fileName == "" || !strings.Contains(fileName, ".") {
		ext := ""
		if mimeType != "" {
			if exts, _ := mime.ExtensionsByType(mimeType); len(exts) > 0 {
				ext = exts[0]
			}
		}
		if ext == "" {
			switch msgType {
			case string(event.MsgImage):
				ext = ".jpg"
			case string(event.MsgVideo):
				ext = ".mp4"
			case string(event.MsgAudio):
				ext = ".ogg"
			case "m.sticker":
				ext = ".webp"
			default:
				ext = ".bin"
			}
		}
		if fileName == "" {
			fileName = "media" + ext
		} else {
			fileName = fileName + ext
		}
	}
	return &IncomingMedia{
		MsgType:  msgType,
		FileName: fileName,
		MimeType: mimeType,
		Data:     data,
	}, nil
}

func (c *Client) refreshDirectChats(ctx context.Context) {
	var dc event.DirectChatsEventContent
	if err := c.raw.GetAccountData(ctx, event.AccountDataDirectChats.Type, &dc); err != nil {
		return
	}
	c.updateDirectMap(dc)
}

func (c *Client) updateDirectMap(dc event.DirectChatsEventContent) {
	next := make(map[id.RoomID]id.UserID)
	for userID, rooms := range dc {
		for _, rid := range rooms {
			if _, exists := next[rid]; !exists {
				next[rid] = userID
			}
		}
	}
	c.mu.Lock()
	c.directRooms = next
	c.mu.Unlock()
}

func (c *Client) addDirectChatAccountData(ctx context.Context, peer id.UserID, roomID id.RoomID) {
	var dc event.DirectChatsEventContent
	_ = c.raw.GetAccountData(ctx, event.AccountDataDirectChats.Type, &dc)
	if dc == nil {
		dc = make(event.DirectChatsEventContent)
	}
	for _, existing := range dc[peer] {
		if existing == roomID {
			c.updateDirectMap(dc)
			return
		}
	}
	dc[peer] = append(dc[peer], roomID)
	if err := c.raw.SetAccountData(ctx, event.AccountDataDirectChats.Type, dc); err != nil {
		c.log.Warn("failed to update m.direct account data", "peer", peer, "room_id", roomID, "err", err)
	}
	c.updateDirectMap(dc)
}

func (c *Client) GetRoomInfo(ctx context.Context, roomIDStr string) (RoomInfo, error) {
	rid := id.RoomID(roomIDStr)
	info := RoomInfo{RoomID: roomIDStr}

	c.mu.RLock()
	peer, isDM := c.directRooms[rid]
	cachedName := c.roomNames[rid]
	c.mu.RUnlock()

	if isDM {
		info.IsDM = true
		info.PeerUserID = peer.String()
	}

	if enc, err := c.isRoomEncrypted(ctx, rid); err == nil {
		info.Encrypted = enc
	}

	if info.IsDM && info.PeerUserID != "" {
		info.Name = c.MemberDisplayName(ctx, roomIDStr, info.PeerUserID)
		return info, nil
	}

	if cachedName != "" {
		info.Name = cachedName
		return info, nil
	}

	var nameEvt event.RoomNameEventContent
	if err := c.raw.StateEvent(ctx, rid, event.StateRoomName, "", &nameEvt); err == nil && nameEvt.Name != "" {
		c.mu.Lock()
		c.roomNames[rid] = nameEvt.Name
		c.mu.Unlock()
		info.Name = nameEvt.Name
		return info, nil
	}

	// Fallback: check joined members for 2-person unnamed room.
	if resp, err := c.raw.JoinedMembers(ctx, rid); err == nil {
		var others []string
		for uid, m := range resp.Joined {
			if uid == c.raw.UserID {
				continue
			}
			if m.DisplayName != "" {
				others = append(others, m.DisplayName)
			} else {
				others = append(others, uid.String())
			}
			if len(resp.Joined) == 2 && info.PeerUserID == "" {
				info.PeerUserID = uid.String()
			}
		}
		if len(others) > 0 {
			info.Name = strings.Join(others, ", ")
			return info, nil
		}
	}

	info.Name = roomIDStr
	return info, nil
}

func (c *Client) MemberDisplayName(ctx context.Context, roomIDStr, userIDStr string) string {
	rid := id.RoomID(roomIDStr)
	uid := id.UserID(userIDStr)
	if c.raw.StateStore != nil {
		if m, err := c.raw.StateStore.TryGetMember(ctx, rid, uid); err == nil && m != nil && m.Displayname != "" {
			return m.Displayname
		}
	}
	if prof, err := c.raw.GetProfile(ctx, uid); err == nil && prof != nil && prof.DisplayName != "" {
		return prof.DisplayName
	}
	return userIDStr
}

func (c *Client) isRoomEncrypted(ctx context.Context, rid id.RoomID) (bool, error) {
	if cs, ok := c.raw.StateStore.(crypto.StateStore); ok {
		return cs.IsEncrypted(ctx, rid)
	}
	return false, nil
}

func (c *Client) JoinRoom(ctx context.Context, roomIDOrAlias string) (string, error) {
	target := strings.TrimSpace(roomIDOrAlias)
	if strings.HasPrefix(target, "#") {
		resolved, err := c.raw.ResolveAlias(ctx, id.RoomAlias(target))
		if err != nil {
			return "", fmt.Errorf("resolve alias %q: %w", target, err)
		}
		target = resolved.RoomID.String()
	}
	resp, err := c.raw.JoinRoomByID(ctx, id.RoomID(target))
	if err != nil {
		return "", fmt.Errorf("join room %q: %w", target, err)
	}
	return resp.RoomID.String(), nil
}

func (c *Client) ListJoinedRooms(ctx context.Context) ([]RoomInfo, error) {
	c.refreshDirectChats(ctx)
	resp, err := c.raw.JoinedRooms(ctx)
	if err != nil {
		return nil, fmt.Errorf("list joined rooms: %w", err)
	}
	out := make([]RoomInfo, 0, len(resp.JoinedRooms))
	for _, rid := range resp.JoinedRooms {
		info, err := c.GetRoomInfo(ctx, rid.String())
		if err != nil {
			continue
		}
		out = append(out, info)
	}
	return out, nil
}

func (c *Client) FindOrCreateDM(ctx context.Context, peerUserID string) (RoomInfo, bool, error) {
	peer := id.UserID(strings.TrimSpace(peerUserID))
	if !strings.HasPrefix(peer.String(), "@") || !strings.Contains(peer.String(), ":") {
		return RoomInfo{}, false, fmt.Errorf("invalid matrix user ID %q", peerUserID)
	}

	c.refreshDirectChats(ctx)
	joinedResp, err := c.raw.JoinedRooms(ctx)
	joinedSet := make(map[id.RoomID]struct{})
	if err == nil {
		for _, r := range joinedResp.JoinedRooms {
			joinedSet[r] = struct{}{}
		}
	}

	c.mu.RLock()
	for rid, p := range c.directRooms {
		if p == peer {
			if _, ok := joinedSet[rid]; ok {
				c.mu.RUnlock()
				info, err := c.GetRoomInfo(ctx, rid.String())
				return info, false, err
			}
		}
	}
	c.mu.RUnlock()

	req := &mautrix.ReqCreateRoom{
		Preset:   "trusted_private_chat",
		IsDirect: true,
		Invite:   []id.UserID{peer},
	}
	if *c.cfg.Matrix.EncryptNewDMs {
		req.InitialState = []*event.Event{
			{
				Type: event.StateEncryption,
				Content: event.Content{
					Parsed: &event.EncryptionEventContent{
						Algorithm: id.AlgorithmMegolmV1,
					},
				},
			},
		}
	}
	created, err := c.raw.CreateRoom(ctx, req)
	if err != nil {
		return RoomInfo{}, false, fmt.Errorf("create DM with %s: %w", peer, err)
	}
	c.addDirectChatAccountData(ctx, peer, created.RoomID)
	info, err := c.GetRoomInfo(ctx, created.RoomID.String())
	return info, true, err
}

func (c *Client) MarkDirect(ctx context.Context, peerUserID, roomID string) {
	c.addDirectChatAccountData(ctx, id.UserID(peerUserID), id.RoomID(roomID))
}

func (c *Client) SendText(ctx context.Context, roomID, body, replyToEventID string) (string, error) {
	content := &event.MessageEventContent{
		MsgType: event.MsgText,
		Body:    body,
	}
	if replyToEventID != "" {
		content.RelatesTo = (&event.RelatesTo{}).SetReplyTo(id.EventID(replyToEventID))
	}
	resp, err := c.raw.SendMessageEvent(ctx, id.RoomID(roomID), event.EventMessage, content)
	if err != nil {
		return "", fmt.Errorf("send text to %s: %w", roomID, err)
	}
	return resp.EventID.String(), nil
}

func (c *Client) EditText(ctx context.Context, roomID, targetEventID, newBody string) (string, error) {
	content := &event.MessageEventContent{
		MsgType: event.MsgText,
		Body:    "* " + newBody,
		NewContent: &event.MessageEventContent{
			MsgType: event.MsgText,
			Body:    newBody,
		},
		RelatesTo: (&event.RelatesTo{}).SetReplace(id.EventID(targetEventID)),
	}
	resp, err := c.raw.SendMessageEvent(ctx, id.RoomID(roomID), event.EventMessage, content)
	if err != nil {
		return "", fmt.Errorf("edit text in %s: %w", roomID, err)
	}
	return resp.EventID.String(), nil
}

func (c *Client) SendMedia(ctx context.Context, roomID string, media OutgoingMedia, replyToEventID string) (string, error) {
	rid := id.RoomID(roomID)
	encrypted, err := c.isRoomEncrypted(ctx, rid)
	if err != nil {
		c.log.Warn("check encryption state failed, assuming unencrypted", "room_id", roomID, "err", err)
	}

	uploadBytes := media.Data
	uploadMime := media.MimeType
	if uploadMime == "" {
		uploadMime = "application/octet-stream"
	}

	var encFile *attachment.EncryptedFile
	if encrypted {
		// Copy before encrypting in place so caller slice is never mutated.
		buf := append([]byte(nil), media.Data...)
		encFile = attachment.NewEncryptedFile()
		encFile.EncryptInPlace(buf)
		uploadBytes = buf
		uploadMime = "application/octet-stream"
	}

	uploaded, err := c.raw.UploadMedia(ctx, mautrix.ReqUploadMedia{
		ContentBytes:  uploadBytes,
		ContentLength: int64(len(uploadBytes)),
		ContentType:   uploadMime,
		FileName:      media.FileName,
	})
	if err != nil {
		return "", fmt.Errorf("upload media to matrix: %w", err)
	}

	body := media.Caption
	if body == "" {
		body = media.FileName
	}
	if body == "" {
		body = "media"
	}

	evtType := event.EventMessage
	msgType := event.MessageType(media.MsgType)
	if media.MsgType == "m.sticker" {
		evtType = event.EventSticker
		msgType = ""
	}

	content := &event.MessageEventContent{
		MsgType:  msgType,
		Body:     body,
		FileName: media.FileName,
		Info: &event.FileInfo{
			MimeType: media.MimeType,
			Size:     len(media.Data),
			Width:    media.Width,
			Height:   media.Height,
			Duration: media.Duration,
		},
	}
	if encFile != nil {
		content.File = &event.EncryptedFileInfo{
			EncryptedFile: *encFile,
			URL:           uploaded.ContentURI.CUString(),
		}
	} else {
		content.URL = uploaded.ContentURI.CUString()
	}
	if replyToEventID != "" {
		content.RelatesTo = (&event.RelatesTo{}).SetReplyTo(id.EventID(replyToEventID))
	}

	resp, err := c.raw.SendMessageEvent(ctx, rid, evtType, content)
	if err != nil {
		return "", fmt.Errorf("send media to %s: %w", roomID, err)
	}
	return resp.EventID.String(), nil
}

func (c *Client) SendReaction(ctx context.Context, roomID, targetEventID, emoji string) (string, error) {
	resp, err := c.raw.SendReaction(ctx, id.RoomID(roomID), id.EventID(targetEventID), emoji)
	if err != nil {
		return "", fmt.Errorf("send reaction in %s: %w", roomID, err)
	}
	return resp.EventID.String(), nil
}

func (c *Client) RedactEvent(ctx context.Context, roomID, targetEventID string) error {
	_, err := c.raw.RedactEvent(ctx, id.RoomID(roomID), id.EventID(targetEventID))
	if err != nil {
		return fmt.Errorf("redact event %s in %s: %w", targetEventID, roomID, err)
	}
	return nil
}

func (c *Client) MarkRead(ctx context.Context, roomID, eventID string) error {
	if err := c.raw.MarkRead(ctx, id.RoomID(roomID), id.EventID(eventID)); err != nil {
		return fmt.Errorf("mark read %s in %s: %w", eventID, roomID, err)
	}
	return nil
}
