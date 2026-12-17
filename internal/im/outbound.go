package im

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
	"gorm.io/gorm"
)

// In outreach the bot writes first. A tenant's back office sends one opening
// message to a number that has never written to the channel. The person's
// reply must then reach the channel's agent in the same conversation, with the
// opening in the agent's history as its own earlier answer.
//
// The opening is stored as one complete turn, a synthetic user row (the note)
// and the assistant row (the text sent) under one request ID. History assembly
// pairs rows into turns by request ID and drops a lone assistant message older
// than every turn (see LoadAgentHistory), so stored as a manual reply the
// opening would never reach the agent.

// OutboundChannel marks both rows of an opening turn. It is not "im", so IM
// analytics never count the synthetic user row as something the person said,
// and it is not a side-note channel (types.IsIMSideNote), so history pairs the
// two rows into an ordinary turn.
const OutboundChannel = types.ChannelIMOutbound

const (
	// outboundMaxContentRunes keeps an opening to one WhatsApp message. The
	// adapter splits longer texts at 4000 runes.
	outboundMaxContentRunes = 4000
	outboundMaxNoteRunes    = 300
	// OutboundDefaultNote is the opening turn's user row when the caller sends
	// no note. The agent reads it as the question its opening answered.
	OutboundDefaultNote = "[GoCrew wrote first. The person has not written yet.]"

	// outboundRequestIDPrefix tags an opening turn's request ID. The caller's
	// key is hashed into the rest because messages.request_id is VARCHAR(36)
	// in PostgreSQL (SQLite does not enforce the length), which a 100-character
	// key would overflow. 27 hex characters keep 108 bits of the hash.
	outboundRequestIDPrefix = "outbound:"
	requestIDMaxLen         = 36
)

var (
	outboundPhonePattern = regexp.MustCompile(`^[0-9]{8,15}$`)
	outboundKeyPattern   = regexp.MustCompile(`^[A-Za-z0-9:_-]{1,100}$`)
)

// Sentinel errors let the HTTP handler map outreach failures to a status and a
// stable code.
var (
	ErrOutboundBadRequest      = errors.New("invalid outbound message")
	ErrOutboundChannelNotFound = errors.New("IM channel not found")
	ErrOutboundUnsupported     = errors.New("only WhatsApp channels can write first")
	ErrOutboundNotRunning      = errors.New("the channel's connection is not on this instance")
	ErrOutboundNotOnPlatform   = errors.New("the number is not on WhatsApp")
	ErrOutboundPeerNotAllowed  = errors.New("the channel's allow_from would drop this number's replies; add it or use *")
	ErrOutboundHumanHandling   = errors.New("an operator holds this conversation")
	ErrOutboundPeerReplied     = errors.New("the person has written since unless_replied_after")
	ErrOutboundInDoubt         = errors.New("a send with this key may already have reached WhatsApp; it is not sent again")
	ErrOutboundSendFailed      = errors.New("WhatsApp did not take the message; nothing was sent")
	ErrOutboundNoConversation  = errors.New("no conversation with this person on this channel")

	// ErrDeliveryUncertain is wrapped by an adapter's SendReply when the
	// platform may hold the message although the call failed. Either earlier
	// parts went out, or the request was sent and its acknowledgement never
	// came.
	ErrDeliveryUncertain = errors.New("the platform did not confirm delivery")
)

// OutboundPeer is the person an opening goes to, named the way the adapter's
// inbound messages will name them.
type OutboundPeer struct {
	// UserID is what IncomingMessage.UserID carries when this person writes,
	// so the opening and the reply resolve to the same conversation.
	UserID string
	// Address is where the message is sent (a WhatsApp JID).
	Address string
}

// OutboundResolver is implemented by adapters whose platform lets the bot
// write first to someone who never wrote to it. WhatsApp does; a Telegram bot,
// for one, cannot. Optional, so other adapters need nothing.
type OutboundResolver interface {
	// ResolveOutboundPeer maps a phone number (digits with the country code)
	// to the person on the platform. With check set it first asks the platform
	// whether the number is registered, failing with ErrOutboundNotOnPlatform
	// when it is not. It fails with ErrOutboundPeerNotAllowed when the adapter
	// would drop the person's replies, since an opening nobody can answer is
	// worse than none.
	ResolveOutboundPeer(ctx context.Context, phone string, check bool) (*OutboundPeer, error)
}

// OutboundRequest asks for one opening message.
type OutboundRequest struct {
	Phone   string
	Content string
	// Key is the caller's idempotency key. A second request with the same key
	// for the same person sends nothing and returns the first result.
	Key string
	// CheckNumber asks the platform whether Phone is registered first.
	CheckNumber bool
	// UnlessRepliedAfter refuses the send when the person has written into the
	// conversation after it, so a follow-up never talks over a reply. The
	// check and the send run under one lock.
	UnlessRepliedAfter *time.Time
	// Note is the opening turn's user row; empty selects OutboundDefaultNote.
	Note string
}

// OutboundResult is the opening as sent (or as first sent, when Replayed).
type OutboundResult struct {
	SessionID string    `json:"session_id"`
	MessageID string    `json:"message_id"`
	JID       string    `json:"jid"`
	SentAt    time.Time `json:"sent_at"`
	Replayed  bool      `json:"replayed"`
}

// normalize trims the request and checks it against the API's limits.
func (r *OutboundRequest) normalize() error {
	r.Content = strings.TrimSpace(r.Content)
	r.Note = strings.TrimSpace(r.Note)
	switch {
	case !outboundPhonePattern.MatchString(r.Phone):
		return fmt.Errorf("%w: phone must be 8-15 digits with the country code and no +", ErrOutboundBadRequest)
	case r.Content == "":
		return fmt.Errorf("%w: content is empty", ErrOutboundBadRequest)
	case utf8.RuneCountInString(r.Content) > outboundMaxContentRunes:
		return fmt.Errorf("%w: content exceeds %d characters", ErrOutboundBadRequest, outboundMaxContentRunes)
	case !outboundKeyPattern.MatchString(r.Key):
		return fmt.Errorf("%w: key must be 1-100 characters of A-Z a-z 0-9 : _ -", ErrOutboundBadRequest)
	case utf8.RuneCountInString(r.Note) > outboundMaxNoteRunes:
		return fmt.Errorf("%w: note exceeds %d characters", ErrOutboundBadRequest, outboundMaxNoteRunes)
	}
	if r.Note == "" {
		r.Note = OutboundDefaultNote
	}
	return nil
}

// outboundRequestID is the request ID both rows of the opening sent under key
// carry. The same key always yields the same ID, which is what replay finds.
func outboundRequestID(key string) string {
	sum := sha256.Sum256([]byte(key))
	return outboundRequestIDPrefix + hex.EncodeToString(sum[:])[:requestIDMaxLen-len(outboundRequestIDPrefix)]
}

// SendOutbound sends one opening message to a person who may never have
// written to the channel and records it as the channel agent's own turn, in
// the conversation the person's reply will land in.
//
// It converges under retries. With the person's conversation locked, a
// completed opening under the same key is returned as is (Replayed) and an
// incomplete one, left by a crash or a send WhatsApp never acknowledged, is
// refused as ErrOutboundInDoubt, so nothing is ever sent twice. Otherwise the
// turn is written incomplete before the send, so a crash mid-send leaves that
// in-doubt marker, and completed after it. A send that definitely failed
// removes the turn, so a retry with the key sends again.
//
// Replay is checked before the takeover and peer_replied refusals, because a
// retry of an opening that went out must report it, whatever happened since. The
// number check runs first because the conversation is keyed by the number
// WhatsApp returns.
func (s *Service) SendOutbound(
	ctx context.Context, tenantID uint64, channelID string, req OutboundRequest,
) (*OutboundResult, error) {
	if err := req.normalize(); err != nil {
		return nil, err
	}
	channel, err := s.GetChannelByIDAndTenant(channelID, tenantID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrOutboundChannelNotFound
		}
		return nil, fmt.Errorf("load channel: %w", err)
	}
	if channel.Platform != string(PlatformWhatsApp) {
		return nil, ErrOutboundUnsupported
	}
	// Only the replica holding the channel's socket can send, as with manual
	// replies; the caller retries against the one that does.
	adapter, running, ok := s.GetChannelAdapter(channelID)
	if !ok || running.TenantID != tenantID {
		return nil, ErrOutboundNotRunning
	}
	resolver, ok := adapter.(OutboundResolver)
	if !ok {
		return nil, ErrOutboundUnsupported
	}
	peer, err := resolver.ResolveOutboundPeer(ctx, req.Phone, req.CheckNumber)
	if err != nil {
		if errors.Is(err, ErrOutboundNotOnPlatform) || errors.Is(err, ErrOutboundPeerNotAllowed) {
			return nil, err
		}
		return nil, fmt.Errorf("%w: %v", ErrOutboundSendFailed, err)
	}

	// The conversation key resolveUserSession uses, so a reply arriving while
	// this runs finds the same row.
	incoming := &IncomingMessage{
		Platform: adapter.Platform(),
		UserID:   peer.UserID,
		ChatType: ChatTypeDirect,
		Content:  req.Content,
	}
	key := peerKey{tenantID: tenantID, platform: string(incoming.Platform), agentID: channel.AgentID, userID: peer.UserID}
	unlock := s.outboundLocks.lock(key.String())
	defer unlock()

	requestID := outboundRequestID(req.Key)
	prior, err := s.findOutboundTurn(ctx, key, requestID)
	if err != nil {
		return nil, err
	}
	if prior != nil {
		if !prior.IsCompleted {
			return nil, ErrOutboundInDoubt
		}
		return &OutboundResult{
			SessionID: prior.SessionID, MessageID: prior.ID, JID: peer.Address,
			SentAt: prior.CreatedAt, Replayed: true,
		}, nil
	}
	if req.UnlessRepliedAfter != nil {
		replied, err := s.peerWroteAfter(ctx, key, *req.UnlessRepliedAfter)
		if err != nil {
			return nil, err
		}
		if replied {
			return nil, ErrOutboundPeerReplied
		}
	}

	// Resolve (or create) the conversation exactly as the person's first
	// message would, identity context included.
	sessionCtx := withIMIdentity(ctx, channel, incoming)
	cs, err := s.resolveSession(sessionCtx, incoming, tenantID, channel.AgentID, channel.ID, channel.SessionMode)
	if err == nil && !s.sessionExists(ctx, cs.SessionID) {
		// A session deleted from the console leaves its mapping behind (soft
		// deletes do not cascade). HandleMessage recycles such a mapping on
		// the next message; do the same, or the opening would sit in the dead
		// session while the reply starts a new one.
		if delErr := s.db.WithContext(ctx).Delete(&ChannelSession{}, "id = ?", cs.ID).Error; delErr != nil {
			return nil, fmt.Errorf("recycle stale conversation: %w", delErr)
		}
		cs, err = s.resolveSession(sessionCtx, incoming, tenantID, channel.AgentID, channel.ID, channel.SessionMode)
	}
	if err != nil {
		return nil, fmt.Errorf("resolve conversation: %w", err)
	}
	if s.humanHoldsSession(ctx, cs.SessionID) {
		return nil, ErrOutboundHumanHandling
	}

	// From here the work finishes whatever the caller does. A send cut short
	// by a dropped HTTP request could not be told from one that WhatsApp took.
	work := context.WithoutCancel(ctx)
	// Microseconds, as PostgreSQL stores them, so a replay reports the same
	// sent_at as the first response.
	now := time.Now().UTC().Truncate(time.Microsecond)
	note := &types.Message{
		SessionID: cs.SessionID, RequestID: requestID, Role: "user", Content: req.Note,
		IsCompleted: true, Channel: OutboundChannel, CreatedAt: now, UpdatedAt: now,
	}
	// A millisecond later so every reader orders the note before the opening.
	opening := &types.Message{
		SessionID: cs.SessionID, RequestID: requestID, Role: "assistant", Content: req.Content,
		IsCompleted: false, Channel: OutboundChannel,
		CreatedAt: now.Add(time.Millisecond), UpdatedAt: now.Add(time.Millisecond),
	}
	if err := s.db.WithContext(work).Transaction(func(tx *gorm.DB) error {
		return tx.Create([]*types.Message{note, opening}).Error
	}); err != nil {
		return nil, fmt.Errorf("record opening turn: %w", err)
	}

	reply := &ReplyMessage{Content: req.Content, IsFinal: true}
	if err := adapter.SendReply(work, manualReplyIncoming(cs), reply); err != nil {
		if errors.Is(err, ErrDeliveryUncertain) {
			// Keep the incomplete turn. It is what makes a retry refuse.
			logger.Errorf(ctx, "[IM] Outbound delivery unconfirmed: channel=%s session=%s: %v", channel.ID, cs.SessionID, err)
			return nil, fmt.Errorf("%w: %v", ErrOutboundInDoubt, err)
		}
		if delErr := s.dropUnsentTurn(work, cs, note.ID, opening.ID); delErr != nil {
			// The turn stays incomplete, so a retry is refused as in doubt
			// rather than sent twice; a person has to look.
			logger.Errorf(ctx, "[IM] Failed to remove unsent opening turn %s: %v", requestID, delErr)
		}
		return nil, fmt.Errorf("%w: %v", ErrOutboundSendFailed, err)
	}

	if err := s.db.WithContext(work).Model(&types.Message{}).Where("id = ?", opening.ID).
		Updates(map[string]interface{}{"is_completed": true, "updated_at": time.Now().UTC()}).Error; err != nil {
		// The message went out, so report it sent. The turn stays incomplete:
		// the agent will not see the opening, and a retry is refused as in
		// doubt instead of sending twice.
		logger.Errorf(ctx, "[IM] Opening sent but not marked complete: session=%s message=%s: %v",
			cs.SessionID, opening.ID, err)
	}
	// Surface the conversation in the inbox and the session list; the send
	// already succeeded, so these are best-effort.
	s.noteInboxActivity(work, cs.SessionID, inboxNote{Role: InboxRoleAssistant, Preview: req.Content})
	if err := s.db.WithContext(work).Model(&types.Session{}).Where("id = ?", cs.SessionID).
		Update("updated_at", time.Now()).Error; err != nil {
		logger.Warnf(ctx, "[IM] Failed to bump session %s after outbound message: %v", cs.SessionID, err)
	}

	logger.Infof(ctx, "[IM] Outbound message sent: channel=%s session=%s chars=%d",
		channel.ID, cs.SessionID, utf8.RuneCountInString(req.Content))
	return &OutboundResult{
		SessionID: cs.SessionID, MessageID: opening.ID, JID: peer.Address, SentAt: opening.CreatedAt,
	}, nil
}

func (s *Service) sessionExists(ctx context.Context, sessionID string) bool {
	var n int64
	if err := s.db.WithContext(ctx).Model(&types.Session{}).Where("id = ?", sessionID).Count(&n).Error; err != nil {
		// Recycling on a database hiccup would split the conversation.
		return true
	}
	return n > 0
}

// dropUnsentTurn removes an opening turn WhatsApp definitely did not take, and
// with it the conversation when nothing was ever written into it (the opening
// created it), so a failed first send leaves no empty conversation in the
// inbox. A retry with the same key starts over.
func (s *Service) dropUnsentTurn(ctx context.Context, cs *ChannelSession, messageIDs ...string) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Unscoped().Where("id IN ?", messageIDs).Delete(&types.Message{}).Error; err != nil {
			return err
		}
		var left int64
		if err := tx.Unscoped().Model(&types.Message{}).
			Where("session_id = ?", cs.SessionID).Count(&left).Error; err != nil {
			return err
		}
		if left > 0 {
			return nil
		}
		if err := tx.Unscoped().Where("id = ?", cs.ID).Delete(&ChannelSession{}).Error; err != nil {
			return err
		}
		return tx.Unscoped().Where("id = ?", cs.SessionID).Delete(&types.Session{}).Error
	})
}

// peerKey names one person's direct conversation with an agent, the way
// resolveUserSession keys it (chat_id and thread_id empty).
type peerKey struct {
	tenantID                  uint64
	platform, agentID, userID string
}

func (k peerKey) String() string {
	return fmt.Sprintf("%d|%s|%s|%s", k.tenantID, k.platform, k.agentID, k.userID)
}

// sessions selects every session the conversation has had, the live one and
// those a /clear left behind. An opening sent before a /clear was still sent,
// and a reply written before it was still written. Built fresh for each
// query, since a gorm chain is not safe to reuse.
func (k peerKey) sessions(db *gorm.DB) *gorm.DB {
	return db.Unscoped().Model(&ChannelSession{}).Select("session_id").
		Where("tenant_id = ? AND platform = ? AND user_id = ? AND chat_id = '' AND thread_id = '' AND agent_id = ?",
			k.tenantID, k.platform, k.userID, k.agentID)
}

// findOutboundTurn returns the assistant row of the opening sent under
// requestID in the conversation, or nil.
func (s *Service) findOutboundTurn(ctx context.Context, key peerKey, requestID string) (*types.Message, error) {
	var rows []*types.Message
	err := s.db.WithContext(ctx).
		Where("session_id IN (?) AND request_id = ? AND role = ?", key.sessions(s.db), requestID, "assistant").
		Limit(1).Find(&rows).Error
	if err != nil {
		return nil, fmt.Errorf("look up opening turn: %w", err)
	}
	if len(rows) == 0 {
		return nil, nil
	}
	return rows[0], nil
}

// peerWroteAfter reports whether the person wrote anything into the
// conversation after t. Every user row is theirs except an opening turn's note.
func (s *Service) peerWroteAfter(ctx context.Context, key peerKey, t time.Time) (bool, error) {
	var n int64
	err := s.db.WithContext(ctx).Model(&types.Message{}).
		Where("session_id IN (?) AND role = ? AND channel <> ? AND created_at > ?",
			key.sessions(s.db), "user", OutboundChannel, t.UTC()).
		Count(&n).Error
	if err != nil {
		return false, fmt.Errorf("check for replies: %w", err)
	}
	return n > 0, nil
}

// PeerConversation is the state of one person's live conversation with a
// channel's agent, read from the columns the inbox keeps.
type PeerConversation struct {
	SessionID string `json:"session_id"`
	// HandlingMode is the effective mode. An expired takeover reads as bot.
	HandlingMode      string     `json:"handling_mode"`
	HandlingExpiresAt *time.Time `json:"handling_expires_at"`
	LastMessageAt     *time.Time `json:"last_message_at"`
	LastMessageRole   string     `json:"last_message_role"`
	UnreadCount       int        `json:"unread_count"`
}

// GetPeerConversation finds the live direct conversation of userID with the
// channel's agent, so a caller never has to keep a session ID that a /clear
// can make stale.
func (s *Service) GetPeerConversation(
	ctx context.Context, tenantID uint64, channelID, userID string,
) (*PeerConversation, error) {
	channel, err := s.GetChannelByIDAndTenant(channelID, tenantID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrOutboundChannelNotFound
		}
		return nil, fmt.Errorf("load channel: %w", err)
	}
	var cs ChannelSession
	err = s.db.WithContext(ctx).
		Where("platform = ? AND user_id = ? AND chat_id = '' AND thread_id = '' AND tenant_id = ? "+
			"AND agent_id = ? AND deleted_at IS NULL",
			channel.Platform, userID, tenantID, channel.AgentID).
		First(&cs).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrOutboundNoConversation
		}
		return nil, fmt.Errorf("load conversation: %w", err)
	}
	row := inboxRow{
		SessionID: cs.SessionID, Platform: cs.Platform,
		HandlingMode: cs.HandlingMode, HandlingExpiresAt: cs.HandlingExpiresAt,
		OperatorUnread: cs.OperatorUnreadCount, LastMessageRole: cs.LastMessageRole, LastMessageAt: cs.LastMessageAt,
	}
	item := row.toItem(time.Now())
	return &PeerConversation{
		SessionID:         item.SessionID,
		HandlingMode:      item.HandlingMode,
		HandlingExpiresAt: item.HandlingExpiresAt,
		LastMessageAt:     item.LastMessageAt,
		LastMessageRole:   item.LastMessageRole,
		UnreadCount:       item.UnreadCount,
	}, nil
}

// conversationLocks serializes work on one conversation within this process.
// Outbound sends need nothing wider, because only the replica holding a
// channel's socket can send, so every send for that channel runs in one
// process.
type conversationLocks struct {
	mu   sync.Mutex
	held map[string]*conversationLock
}

type conversationLock struct {
	mu   sync.Mutex
	refs int
}

// lock blocks until key is free and returns its release. Entries live only
// while someone holds or waits for them.
func (l *conversationLocks) lock(key string) func() {
	l.mu.Lock()
	if l.held == nil {
		l.held = make(map[string]*conversationLock)
	}
	c := l.held[key]
	if c == nil {
		c = &conversationLock{}
		l.held[key] = c
	}
	c.refs++
	l.mu.Unlock()

	c.mu.Lock()
	return func() {
		c.mu.Unlock()
		l.mu.Lock()
		c.refs--
		if c.refs == 0 {
			delete(l.held, key)
		}
		l.mu.Unlock()
	}
}
