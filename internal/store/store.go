package store

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite"
)

var ErrNotFound = errors.New("not found")

type Session struct {
	UserID      string
	DeviceID    string
	AccessToken string
}

type RoomBinding struct {
	MatrixRoomID string
	TGTopicID    int64
	Title        string
	IsDM         bool
	PeerUserID   string
	CreatedAt    int64
}

type MessageLink struct {
	MatrixEventID string
	MatrixRoomID  string
	TGMessageID   int64
	TGTopicID     int64
	SenderIsSelf  bool
	IsMedia       bool
	CreatedAt     int64
}

type ReactionLink struct {
	MatrixEventID       string
	TargetMatrixEventID string
	MatrixRoomID        string
	TGMessageID         int64
	Emoji               string
	SenderUserID        string
}

type Store struct {
	db *sql.DB
}

const schema = `
CREATE TABLE IF NOT EXISTS meta (
	key   TEXT PRIMARY KEY,
	value TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS room_bindings (
	matrix_room_id TEXT PRIMARY KEY,
	tg_topic_id    INTEGER NOT NULL UNIQUE,
	title          TEXT NOT NULL,
	is_dm          INTEGER NOT NULL DEFAULT 1,
	peer_user_id   TEXT NOT NULL DEFAULT '',
	created_at     INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS message_links (
	matrix_event_id TEXT PRIMARY KEY,
	matrix_room_id  TEXT NOT NULL,
	tg_message_id   INTEGER NOT NULL,
	tg_topic_id     INTEGER NOT NULL,
	sender_is_self  INTEGER NOT NULL DEFAULT 0,
	is_media        INTEGER NOT NULL DEFAULT 0,
	created_at      INTEGER NOT NULL
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_message_links_tg
	ON message_links (tg_topic_id, tg_message_id);

CREATE TABLE IF NOT EXISTS reaction_links (
	matrix_event_id        TEXT PRIMARY KEY,
	target_matrix_event_id TEXT NOT NULL,
	matrix_room_id         TEXT NOT NULL,
	tg_message_id          INTEGER NOT NULL,
	emoji                  TEXT NOT NULL,
	sender_user_id         TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_reaction_links_target
	ON reaction_links (target_matrix_event_id);
`

func Open(path string) (*Store, error) {
	if path != ":memory:" {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return nil, fmt.Errorf("create store dir: %w", err)
		}
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, fmt.Errorf("open sqlite %q: %w", path, err)
	}
	// Single open connection avoids SQLITE_BUSY under concurrent sync & polling goroutines.
	db.SetMaxOpenConns(1)

	for _, pragma := range []string{
		"PRAGMA journal_mode = WAL;",
		"PRAGMA busy_timeout = 5000;",
		"PRAGMA foreign_keys = ON;",
	} {
		if _, err := db.Exec(pragma); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("apply %s: %w", pragma, err)
		}
	}
	if _, err := db.Exec(schema); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("init schema: %w", err)
	}
	return &Store{db: db}, nil
}

func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

func (s *Store) GetMeta(key string) (string, bool, error) {
	var val string
	err := s.db.QueryRow(`SELECT value FROM meta WHERE key = ?`, key).Scan(&val)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return val, true, nil
}

func (s *Store) SetMeta(key, value string) error {
	_, err := s.db.Exec(
		`INSERT INTO meta (key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
		key, value,
	)
	return err
}

func (s *Store) GetSession() (Session, bool, error) {
	uid, ok1, err := s.GetMeta("matrix.user_id")
	if err != nil || !ok1 {
		return Session{}, false, err
	}
	did, ok2, err := s.GetMeta("matrix.device_id")
	if err != nil || !ok2 {
		return Session{}, false, err
	}
	tok, ok3, err := s.GetMeta("matrix.access_token")
	if err != nil || !ok3 {
		return Session{}, false, err
	}
	return Session{UserID: uid, DeviceID: did, AccessToken: tok}, true, nil
}

func (s *Store) SaveSession(sess Session) error {
	for k, v := range map[string]string{
		"matrix.user_id":      sess.UserID,
		"matrix.device_id":    sess.DeviceID,
		"matrix.access_token": sess.AccessToken,
	} {
		if err := s.SetMeta(k, v); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) GetOrCreatePickleKey() (string, error) {
	if val, ok, err := s.GetMeta("matrix.pickle_key"); err != nil {
		return "", err
	} else if ok && val != "" {
		return val, nil
	}
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate pickle key: %w", err)
	}
	key := hex.EncodeToString(buf)
	if err := s.SetMeta("matrix.pickle_key", key); err != nil {
		return "", err
	}
	return key, nil
}

func (s *Store) SaveBinding(b RoomBinding) error {
	if b.CreatedAt == 0 {
		b.CreatedAt = time.Now().Unix()
	}
	isDM := 0
	if b.IsDM {
		isDM = 1
	}
	_, err := s.db.Exec(
		`INSERT INTO room_bindings (matrix_room_id, tg_topic_id, title, is_dm, peer_user_id, created_at)
		 VALUES (?, ?, ?, ?, ?, ?)
		 ON CONFLICT(matrix_room_id) DO UPDATE SET
		   tg_topic_id = excluded.tg_topic_id,
		   title = excluded.title,
		   is_dm = excluded.is_dm,
		   peer_user_id = excluded.peer_user_id`,
		b.MatrixRoomID, b.TGTopicID, b.Title, isDM, b.PeerUserID, b.CreatedAt,
	)
	return err
}

func (s *Store) GetBindingByRoom(roomID string) (*RoomBinding, error) {
	return s.scanBinding(s.db.QueryRow(
		`SELECT matrix_room_id, tg_topic_id, title, is_dm, peer_user_id, created_at
		 FROM room_bindings WHERE matrix_room_id = ?`, roomID,
	))
}

func (s *Store) GetBindingByTopic(topicID int64) (*RoomBinding, error) {
	return s.scanBinding(s.db.QueryRow(
		`SELECT matrix_room_id, tg_topic_id, title, is_dm, peer_user_id, created_at
		 FROM room_bindings WHERE tg_topic_id = ?`, topicID,
	))
}

func (s *Store) scanBinding(row *sql.Row) (*RoomBinding, error) {
	var b RoomBinding
	var isDM int
	err := row.Scan(&b.MatrixRoomID, &b.TGTopicID, &b.Title, &isDM, &b.PeerUserID, &b.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	b.IsDM = isDM != 0
	return &b, nil
}

func (s *Store) ListBindings() ([]RoomBinding, error) {
	rows, err := s.db.Query(
		`SELECT matrix_room_id, tg_topic_id, title, is_dm, peer_user_id, created_at
		 FROM room_bindings ORDER BY created_at ASC`,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RoomBinding
	for rows.Next() {
		var b RoomBinding
		var isDM int
		if err := rows.Scan(&b.MatrixRoomID, &b.TGTopicID, &b.Title, &isDM, &b.PeerUserID, &b.CreatedAt); err != nil {
			return nil, err
		}
		b.IsDM = isDM != 0
		out = append(out, b)
	}
	return out, rows.Err()
}

func (s *Store) DeleteBindingByTopic(topicID int64) error {
	_, err := s.db.Exec(`DELETE FROM room_bindings WHERE tg_topic_id = ?`, topicID)
	return err
}

func (s *Store) DeleteBindingByRoom(roomID string) error {
	_, err := s.db.Exec(`DELETE FROM room_bindings WHERE matrix_room_id = ?`, roomID)
	return err
}

func (s *Store) SaveMessageLink(l MessageLink) error {
	if l.CreatedAt == 0 {
		l.CreatedAt = time.Now().Unix()
	}
	selfInt, mediaInt := 0, 0
	if l.SenderIsSelf {
		selfInt = 1
	}
	if l.IsMedia {
		mediaInt = 1
	}
	_, err := s.db.Exec(
		`INSERT INTO message_links (matrix_event_id, matrix_room_id, tg_message_id, tg_topic_id, sender_is_self, is_media, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(matrix_event_id) DO UPDATE SET
		   tg_message_id = excluded.tg_message_id,
		   tg_topic_id = excluded.tg_topic_id,
		   sender_is_self = excluded.sender_is_self,
		   is_media = excluded.is_media`,
		l.MatrixEventID, l.MatrixRoomID, l.TGMessageID, l.TGTopicID, selfInt, mediaInt, l.CreatedAt,
	)
	return err
}

func (s *Store) GetMessageLinkByMatrix(eventID string) (*MessageLink, error) {
	return s.scanMessageLink(s.db.QueryRow(
		`SELECT matrix_event_id, matrix_room_id, tg_message_id, tg_topic_id, sender_is_self, is_media, created_at
		 FROM message_links WHERE matrix_event_id = ?`, eventID,
	))
}

func (s *Store) GetMessageLinkByTelegram(topicID, msgID int64) (*MessageLink, error) {
	return s.scanMessageLink(s.db.QueryRow(
		`SELECT matrix_event_id, matrix_room_id, tg_message_id, tg_topic_id, sender_is_self, is_media, created_at
		 FROM message_links WHERE tg_topic_id = ? AND tg_message_id = ?`, topicID, msgID,
	))
}

func (s *Store) GetLatestPeerMatrixEventID(roomID string) (string, error) {
	var eventID string
	err := s.db.QueryRow(
		`SELECT matrix_event_id FROM message_links
		 WHERE matrix_room_id = ? AND sender_is_self = 0
		 ORDER BY rowid DESC LIMIT 1`, roomID,
	).Scan(&eventID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	return eventID, err
}

func (s *Store) scanMessageLink(row *sql.Row) (*MessageLink, error) {
	var l MessageLink
	var selfInt, mediaInt int
	err := row.Scan(&l.MatrixEventID, &l.MatrixRoomID, &l.TGMessageID, &l.TGTopicID, &selfInt, &mediaInt, &l.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	l.SenderIsSelf = selfInt != 0
	l.IsMedia = mediaInt != 0
	return &l, nil
}

func (s *Store) SaveReactionLink(r ReactionLink) error {
	_, err := s.db.Exec(
		`INSERT INTO reaction_links (matrix_event_id, target_matrix_event_id, matrix_room_id, tg_message_id, emoji, sender_user_id)
		 VALUES (?, ?, ?, ?, ?, ?)
		 ON CONFLICT(matrix_event_id) DO UPDATE SET emoji = excluded.emoji`,
		r.MatrixEventID, r.TargetMatrixEventID, r.MatrixRoomID, r.TGMessageID, r.Emoji, r.SenderUserID,
	)
	return err
}

func (s *Store) GetReactionLinkByMatrix(eventID string) (*ReactionLink, error) {
	var r ReactionLink
	err := s.db.QueryRow(
		`SELECT matrix_event_id, target_matrix_event_id, matrix_room_id, tg_message_id, emoji, sender_user_id
		 FROM reaction_links WHERE matrix_event_id = ?`, eventID,
	).Scan(&r.MatrixEventID, &r.TargetMatrixEventID, &r.MatrixRoomID, &r.TGMessageID, &r.Emoji, &r.SenderUserID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &r, nil
}

func (s *Store) DeleteReactionLinkByMatrix(eventID string) error {
	_, err := s.db.Exec(`DELETE FROM reaction_links WHERE matrix_event_id = ?`, eventID)
	return err
}

func (s *Store) ListReactionLinksForTarget(targetMatrixEventID string) ([]ReactionLink, error) {
	rows, err := s.db.Query(
		`SELECT matrix_event_id, target_matrix_event_id, matrix_room_id, tg_message_id, emoji, sender_user_id
		 FROM reaction_links WHERE target_matrix_event_id = ?`, targetMatrixEventID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ReactionLink
	for rows.Next() {
		var r ReactionLink
		if err := rows.Scan(&r.MatrixEventID, &r.TargetMatrixEventID, &r.MatrixRoomID, &r.TGMessageID, &r.Emoji, &r.SenderUserID); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
