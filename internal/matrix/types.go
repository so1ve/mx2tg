package matrix

type RoomInfo struct {
	RoomID     string
	Name       string
	IsDM       bool
	PeerUserID string
	Encrypted  bool
}

type IncomingMedia struct {
	MsgType  string // m.image, m.video, m.audio, m.file, m.sticker
	FileName string
	MimeType string
	Data     []byte
}

type IncomingMessage struct {
	EventID        string
	RoomID         string
	Sender         string
	SenderName     string
	IsSelf         bool
	MsgType        string
	Body           string
	ReplyToEventID string
	ReplaceEventID string
	Media          *IncomingMedia
}

type IncomingReaction struct {
	EventID       string
	RoomID        string
	TargetEventID string
	Sender        string
	IsSelf        bool
	Emoji         string
}

type IncomingRedaction struct {
	EventID        string
	RoomID         string
	RedactsEventID string
	Sender         string
	IsSelf         bool
}

type IncomingInvite struct {
	RoomID      string
	Inviter     string
	InviterName string
	IsDirect    bool
}

type IncomingTyping struct {
	RoomID string
	Typing bool
}

type OutgoingMedia struct {
	MsgType  string // m.image, m.video, m.audio, m.file, m.sticker
	FileName string
	MimeType string
	Caption  string
	Data     []byte
	Width    int
	Height   int
	Duration int // milliseconds
	IsVoice  bool
}

type VerificationStatus struct {
	DeviceID string
	HasKeys  bool
	Verified bool
}

type EventHandlers struct {
	OnMessage   func(IncomingMessage)
	OnReaction  func(IncomingReaction)
	OnRedaction func(IncomingRedaction)
	OnInvite    func(IncomingInvite)
	OnTyping    func(IncomingTyping)
}
