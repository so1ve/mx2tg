package store

import (
	"errors"
	"testing"
)

func TestStorePersistenceAndBindings(t *testing.T) {
	st, err := Open(":memory:")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	// Session round-trip
	if _, ok, err := st.GetSession(); err != nil || ok {
		t.Fatalf("expected no session initially, got ok=%v err=%v", ok, err)
	}
	wantSess := Session{UserID: "@i:so1ve.dev", DeviceID: "DEV1", AccessToken: "tok_123"}
	if err := st.SaveSession(wantSess); err != nil {
		t.Fatalf("save session: %v", err)
	}
	gotSess, ok, err := st.GetSession()
	if err != nil || !ok || gotSess != wantSess {
		t.Fatalf("session mismatch: got=%+v ok=%v err=%v", gotSess, ok, err)
	}

	// Pickle key is auto-generated once and stable
	pk1, err := st.GetOrCreatePickleKey()
	if err != nil || len(pk1) < 32 {
		t.Fatalf("get pickle key: %q err=%v", pk1, err)
	}
	pk2, err := st.GetOrCreatePickleKey()
	if err != nil || pk2 != pk1 {
		t.Fatalf("expected stable pickle key, got %q vs %q", pk1, pk2)
	}

	// Bindings
	b := RoomBinding{
		MatrixRoomID: "!dm1:so1ve.dev",
		TGTopicID:    42,
		Title:        "Alice (@alice:so1ve.dev)",
		IsDM:         true,
		PeerUserID:   "@alice:so1ve.dev",
	}
	if err := st.SaveBinding(b); err != nil {
		t.Fatalf("save binding: %v", err)
	}
	byRoom, err := st.GetBindingByRoom(b.MatrixRoomID)
	if err != nil || byRoom.TGTopicID != 42 || !byRoom.IsDM {
		t.Fatalf("get by room: %+v err=%v", byRoom, err)
	}
	byTopic, err := st.GetBindingByTopic(42)
	if err != nil || byTopic.MatrixRoomID != b.MatrixRoomID {
		t.Fatalf("get by topic: %+v err=%v", byTopic, err)
	}

	// Message links & reactions
	link := MessageLink{
		MatrixEventID: "$evt1",
		MatrixRoomID:  b.MatrixRoomID,
		TGMessageID:   100,
		TGTopicID:     42,
		SenderIsSelf:  false,
		IsMedia:       true,
	}
	if err := st.SaveMessageLink(link); err != nil {
		t.Fatalf("save link: %v", err)
	}
	gotByTG, err := st.GetMessageLinkByTelegram(42, 100)
	if err != nil || gotByTG.MatrixEventID != "$evt1" || !gotByTG.IsMedia {
		t.Fatalf("get by tg: %+v err=%v", gotByTG, err)
	}

	rl := ReactionLink{
		MatrixEventID:       "$react1",
		TargetMatrixEventID: "$evt1",
		MatrixRoomID:        b.MatrixRoomID,
		TGMessageID:         100,
		Emoji:               "👍",
		SenderUserID:        "@alice:so1ve.dev",
	}
	if err := st.SaveReactionLink(rl); err != nil {
		t.Fatalf("save reaction link: %v", err)
	}
	rlist, err := st.ListReactionLinksForTarget("$evt1")
	if err != nil || len(rlist) != 1 || rlist[0].Emoji != "👍" {
		t.Fatalf("list reactions: %+v err=%v", rlist, err)
	}
	if err := st.DeleteReactionLinkByMatrix("$react1"); err != nil {
		t.Fatalf("delete reaction link: %v", err)
	}
	if _, err := st.GetReactionLinkByMatrix("$react1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound after delete, got %v", err)
	}

	if err := st.DeleteBindingByTopic(42); err != nil {
		t.Fatalf("delete binding: %v", err)
	}
	if _, err := st.GetBindingByTopic(42); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}
}
