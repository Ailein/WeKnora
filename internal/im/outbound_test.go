package im

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/models/chat"
	"github.com/Tencent/WeKnora/internal/ratelimit"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
)

const outboundPhone = "60123456789"

// outboundTestAdapter is a WhatsApp channel's adapter as SendOutbound sees
// it. Number lookups answer from registered. Sends are recorded, or fail with
// err. When gate is set, every send waits until it is closed.
type outboundTestAdapter struct {
	manualReplyTestAdapter
	// registered maps a typed number to the number WhatsApp answers with;
	// a number missing here is not on WhatsApp.
	registered map[string]string
	// blocked lists numbers the channel's allow_from refuses.
	blocked map[string]bool
	gate    chan struct{}
	lookups int
}

func (a *outboundTestAdapter) Platform() Platform { return PlatformWhatsApp }

func (a *outboundTestAdapter) ResolveOutboundPeer(_ context.Context, phone string, check bool) (*OutboundPeer, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	user := phone
	if check {
		a.lookups++
		canonical, ok := a.registered[phone]
		if !ok {
			return nil, ErrOutboundNotOnPlatform
		}
		user = canonical
	}
	if a.blocked[user] {
		return nil, ErrOutboundPeerNotAllowed
	}
	return &OutboundPeer{UserID: user, Address: user + "@s.whatsapp.net"}, nil
}

func (a *outboundTestAdapter) SendReply(ctx context.Context, incoming *IncomingMessage, reply *ReplyMessage) error {
	if a.gate != nil {
		<-a.gate
	}
	return a.manualReplyTestAdapter.SendReply(ctx, incoming, reply)
}

func (a *outboundTestAdapter) sentTexts() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	texts := make([]string, 0, len(a.sent))
	for _, s := range a.sent {
		texts = append(texts, s.reply.Content)
	}
	return texts
}

func (a *outboundTestAdapter) failWith(err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.err = err
}

// outboundSessionService creates sessions in the test database and plays the
// QA pipeline. It loads the agent's history from the messages table exactly as
// AgentQA does, records it, and answers.
type outboundSessionService struct {
	resolutionSessionService
	mu      sync.Mutex
	history [][]chat.Message
	answer  string
}

func (s *outboundSessionService) GetSession(_ context.Context, id string) (*types.Session, error) {
	var session types.Session
	if err := s.db.Where("id = ?", id).First(&session).Error; err != nil {
		return nil, err
	}
	return &session, nil
}

func (s *outboundSessionService) GenerateTitleAsync(context.Context, *types.Session, string, string, *event.EventBus) {
}

func (s *outboundSessionService) UpdateSessionLastRequestState(context.Context, string, *types.SessionLastRequestState) error {
	return nil
}

func (s *outboundSessionService) KnowledgeQA(ctx context.Context, req *types.QARequest, bus *event.EventBus) error {
	history, _, err := service.LoadAgentHistory(ctx, repository.NewMessageRepository(s.db), req.Session.ID, 1<<20, false)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.history = append(s.history, history)
	s.mu.Unlock()
	return bus.Emit(ctx, event.Event{
		ID: "answer", Type: event.EventAgentFinalAnswer, SessionID: req.Session.ID,
		Data: event.AgentFinalAnswerData{Content: s.answer, Done: true},
	})
}

// outboundMessageService writes through the real message repository, as the
// application's MessageService does after its session check.
type outboundMessageService struct {
	interfaces.MessageService
	repo interfaces.MessageRepository
}

func (m *outboundMessageService) CreateMessage(ctx context.Context, msg *types.Message) (*types.Message, error) {
	return m.repo.CreateMessage(ctx, msg)
}

func (m *outboundMessageService) UpdateMessage(ctx context.Context, msg *types.Message) error {
	return m.repo.UpdateMessage(ctx, msg)
}

func (m *outboundMessageService) GetRecentMessagesBySession(ctx context.Context, sessionID string, limit int) ([]*types.Message, error) {
	return m.repo.GetRecentMessagesBySession(ctx, sessionID, limit)
}

type outboundTenantService struct{ interfaces.TenantService }

func (outboundTenantService) GetTenantByID(_ context.Context, id uint64) (*types.Tenant, error) {
	return &types.Tenant{ID: id}, nil
}

type outboundAgentService struct{ interfaces.CustomAgentService }

func (outboundAgentService) GetAgentByID(context.Context, string) (*types.CustomAgent, error) {
	return nil, errors.New("no custom agent in this test")
}

// newOutboundFixture builds a service on the shipped migrations with one
// running WhatsApp channel, wired far enough for HandleMessage to take an
// inbound message through to the QA pipeline.
func newOutboundFixture(t *testing.T) (*Service, *outboundTestAdapter, *outboundSessionService, *IMChannel) {
	t.Helper()
	db := newResolutionService(t).db
	sessions := &outboundSessionService{resolutionSessionService: resolutionSessionService{db: db}, answer: "Yes, 15 free credits."}
	svc := newLifecycleTestService(db, nil, "instance-one")
	svc.sessionService = sessions
	svc.messageService = &outboundMessageService{repo: repository.NewMessageRepository(db)}
	svc.tenantService = outboundTenantService{}
	svc.agentService = outboundAgentService{}
	svc.streamManager = &fullOutputStreamManager{}
	svc.cmdRegistry = NewCommandRegistry()
	svc.rateLimiter = ratelimit.New(nil, "test:", time.Minute, "instance-one")
	svc.rateLimitMax = 100
	// Not started. A test takes the enqueued request and runs it itself.
	svc.qaQueue = newQAQueue(1, 10, 10, 0, svc.executeQARequest, nil)

	adapter := &outboundTestAdapter{registered: map[string]string{outboundPhone: outboundPhone}}
	svc.RegisterAdapterFactory("whatsapp", func(context.Context, *IMChannel, func(context.Context, *IncomingMessage) error) (Adapter, context.CancelFunc, error) {
		return adapter, nil, nil
	})
	t.Cleanup(svc.Stop)

	channel := &IMChannel{
		ID: "wa-outreach", TenantID: 1, AgentID: "agent-outreach", Platform: "whatsapp",
		Enabled: true, Mode: "webhook", OutputMode: "full", SessionMode: string(SessionModeUser),
		Credentials: Credentials(`{"device_jid":"60111111111:3@s.whatsapp.net"}`),
	}
	require.NoError(t, db.Create(channel).Error)
	require.NoError(t, svc.StartChannel(channel))
	return svc, adapter, sessions, channel
}

func outboundReq(key, content string) OutboundRequest {
	return OutboundRequest{Phone: outboundPhone, Content: content, Key: key, CheckNumber: true}
}

// liveConversations lists the peer's live conversation rows on the channel's agent.
func liveConversations(t *testing.T, svc *Service, userID string) []ChannelSession {
	t.Helper()
	var rows []ChannelSession
	require.NoError(t, svc.db.Where("user_id = ? AND deleted_at IS NULL", userID).Find(&rows).Error)
	return rows
}

func sessionMessages(t *testing.T, svc *Service, sessionID string) []types.Message {
	t.Helper()
	var rows []types.Message
	require.NoError(t, svc.db.Unscoped().Where("session_id = ?", sessionID).Order("created_at").Find(&rows).Error)
	return rows
}

func agentHistory(t *testing.T, svc *Service, sessionID string) []chat.Message {
	t.Helper()
	history, _, err := service.LoadAgentHistory(context.Background(), repository.NewMessageRepository(svc.db), sessionID, 1<<20, false)
	require.NoError(t, err)
	return history
}

// replyFrom delivers a direct message the way the WhatsApp adapter's
// parseMessage builds it and returns the QA request HandleMessage queued.
func replyFrom(t *testing.T, svc *Service, channel *IMChannel, userID, text string) *qaRequest {
	t.Helper()
	return deliver(t, svc, channel, &IncomingMessage{
		Platform: PlatformWhatsApp, MessageType: MessageTypeText, UserID: userID, UserName: "Ah Seng Catering",
		ChatType: ChatTypeDirect, Content: text, MessageID: "wamid-" + text,
		Extra: map[string]string{"chat_jid": userID + "@s.whatsapp.net", "sender_jid": userID + "@s.whatsapp.net"},
	})
}

// deliver hands HandleMessage a message and returns the QA request it queued.
func deliver(t *testing.T, svc *Service, channel *IMChannel, msg *IncomingMessage) *qaRequest {
	t.Helper()
	require.NoError(t, svc.HandleMessage(context.Background(), msg, channel.ID))
	svc.qaQueue.mu.Lock()
	defer svc.qaQueue.mu.Unlock()
	require.Len(t, svc.qaQueue.queue, 1, "the reply must reach the QA pipeline, not a gate")
	req := svc.qaQueue.queue[0]
	svc.qaQueue.queue = nil
	svc.qaQueue.perUser = map[string]int{}
	return req
}

// The opening creates the conversation and one complete turn; the person's
// reply lands in that same conversation, and the agent answering it sees the
// opening as its own earlier answer, before the person's message.
func TestOutboundOpensTheConversationTheReplyContinues(t *testing.T) {
	svc, adapter, sessions, channel := newOutboundFixture(t)
	ctx := context.Background()
	const opening = "Hi! You posted a hiring ad on GoCrew. We'd like to give you 15 free credits."

	res, err := svc.SendOutbound(ctx, 1, channel.ID, outboundReq("employer-42:first", opening))
	require.NoError(t, err)
	require.False(t, res.Replayed)
	require.Equal(t, outboundPhone+"@s.whatsapp.net", res.JID)
	require.Equal(t, []string{opening}, adapter.sentTexts())

	conv := liveConversations(t, svc, outboundPhone)
	require.Len(t, conv, 1)
	require.Equal(t, res.SessionID, conv[0].SessionID)
	require.Equal(t, channel.ID, conv[0].IMChannelID)
	require.Equal(t, channel.AgentID, conv[0].AgentID)
	require.Equal(t, InboxRoleAssistant, conv[0].LastMessageRole)

	rows := sessionMessages(t, svc, res.SessionID)
	require.Len(t, rows, 2)
	require.Equal(t, "user", rows[0].Role)
	require.Equal(t, OutboundDefaultNote, rows[0].Content)
	require.Equal(t, "assistant", rows[1].Role)
	require.Equal(t, opening, rows[1].Content)
	require.Equal(t, res.MessageID, rows[1].ID)
	for _, r := range rows {
		require.True(t, r.IsCompleted)
		require.Equal(t, rows[0].RequestID, r.RequestID)
		require.True(t, strings.HasPrefix(r.RequestID, "outbound:"))
	}

	// The employer answers. HandleMessage resolves the same conversation row.
	req := replyFrom(t, svc, channel, outboundPhone, "Sure, how do I get them?")
	require.Equal(t, conv[0].ID, req.channelSession.ID)
	require.Equal(t, res.SessionID, req.session.ID)
	require.Len(t, liveConversations(t, svc, outboundPhone), 1)

	// The agent answers it, with the opening in its history.
	svc.executeQARequest(req)
	require.Len(t, sessions.history, 1)
	seen := sessions.history[0]
	require.Len(t, seen, 2, "while answering, the agent's history is the opening turn")
	require.Equal(t, "user", seen[0].Role)
	require.Equal(t, OutboundDefaultNote, seen[0].Content)
	require.Equal(t, "assistant", seen[1].Role)
	require.Equal(t, opening, seen[1].Content)
	require.Equal(t, []string{opening, "Yes, 15 free credits."}, adapter.sentTexts())

	// Afterwards the opening still comes first, then the person's message.
	after := agentHistory(t, svc, res.SessionID)
	require.Len(t, after, 4)
	require.Equal(t, opening, after[1].Content)
	require.Equal(t, "user", after[2].Role)
	require.Equal(t, "Sure, how do I get them?", after[2].Content)
	require.Equal(t, "Yes, 15 free credits.", after[3].Content)
}

// Someone whose number WhatsApp does not give is keyed by an ID that reads like
// one. The conversation keeps the chat's own address, so what an operator writes
// and a follow-up go there, also after a /clear; a number's row is left alone.
func TestHiddenSenderIsAnsweredAtTheAddressTheyWroteFrom(t *testing.T) {
	svc, adapter, _, channel := newOutboundFixture(t)
	ctx := context.Background()
	const hidden, address = "251000000000001", "251000000000001@lid"
	lastSentTo := func() string {
		adapter.mu.Lock()
		defer adapter.mu.Unlock()
		return adapter.sent[len(adapter.sent)-1].incoming.ReplyAddress
	}

	deliver(t, svc, channel, &IncomingMessage{
		Platform: PlatformWhatsApp, MessageType: MessageTypeText, UserID: hidden, ReplyAddress: address,
		ChatType: ChatTypeDirect, Content: "你好", MessageID: "wamid-hidden", Extra: map[string]string{"chat_jid": address},
	})
	conv := liveConversations(t, svc, hidden)
	require.Len(t, conv, 1)
	require.Equal(t, address, conv[0].replyAddress())

	_, err := svc.SendManualReply(ctx, 1, conv[0].SessionID, "我是 GoCrew 的同事", nil)
	require.NoError(t, err)
	require.Equal(t, address, lastSentTo())

	res, err := svc.SendOutbound(ctx, 1, channel.ID, OutboundRequest{Phone: hidden, Content: "还需要帮忙吗？", Key: "follow-up-1"})
	require.NoError(t, err)
	require.Equal(t, conv[0].SessionID, res.SessionID, "the follow-up continues their conversation")
	require.Equal(t, address, lastSentTo())

	// An operator writing in a conversation they have cleared since.
	require.NoError(t, svc.db.Delete(&ChannelSession{}, "id = ?", conv[0].ID).Error)
	_, err = svc.SendManualReply(ctx, 1, conv[0].SessionID, "还在吗？", nil)
	require.NoError(t, err)
	require.Equal(t, address, lastSentTo())

	// The address is added to what the row keeps, and a number brings none.
	cs := &ChannelSession{ID: "cs-other", Platform: "whatsapp", UserID: "60111111112", SessionID: "s-other", TenantID: 1, Metadata: types.JSON(`{"kept":1}`)}
	require.NoError(t, svc.db.Create(cs).Error)
	svc.rememberReplyAddress(ctx, cs, "")
	require.JSONEq(t, `{"kept":1}`, string(cs.Metadata))
	svc.rememberReplyAddress(ctx, cs, address)
	var stored ChannelSession
	require.NoError(t, svc.db.First(&stored, "id = ?", cs.ID).Error)
	require.JSONEq(t, `{"kept":1,"reply_address":"`+address+`"}`, string(stored.Metadata))
	replyFrom(t, svc, channel, outboundPhone, "Hi")
	require.Empty(t, liveConversations(t, svc, outboundPhone)[0].replyAddress())
}

// WhatsApp may answer the lookup with a different form of the number; the
// conversation is keyed by that one, because the person's replies carry it.
func TestOutboundKeysTheConversationByTheNumberWhatsAppReturns(t *testing.T) {
	svc, adapter, _, channel := newOutboundFixture(t)
	adapter.registered["5511987654321"] = "551187654321"

	res, err := svc.SendOutbound(context.Background(), 1, channel.ID, OutboundRequest{
		Phone: "5511987654321", Content: "Olá", Key: "k1", CheckNumber: true,
	})
	require.NoError(t, err)
	require.Equal(t, "551187654321@s.whatsapp.net", res.JID)
	req := replyFrom(t, svc, channel, "551187654321", "Oi")
	require.Equal(t, res.SessionID, req.session.ID)
}

// An operator deleted the conversation's session in the console; the mapping
// stayed. The next opening goes where the person's reply will go, as
// HandleMessage recycles such a mapping.
func TestOutboundRecyclesAConversationWhoseSessionWasDeleted(t *testing.T) {
	svc, _, _, channel := newOutboundFixture(t)
	ctx := context.Background()

	first, err := svc.SendOutbound(ctx, 1, channel.ID, outboundReq("k1", "Hello"))
	require.NoError(t, err)
	require.NoError(t, svc.db.Delete(&types.Session{}, "id = ?", first.SessionID).Error)

	second, err := svc.SendOutbound(ctx, 1, channel.ID, outboundReq("k2", "Hello again"))
	require.NoError(t, err)
	require.NotEqual(t, first.SessionID, second.SessionID)
	req := replyFrom(t, svc, channel, outboundPhone, "Hi")
	require.Equal(t, second.SessionID, req.session.ID)
	require.Len(t, liveConversations(t, svc, outboundPhone), 1)
}

func TestOutboundSameKeySendsOnce(t *testing.T) {
	svc, adapter, _, channel := newOutboundFixture(t)
	ctx := context.Background()

	first, err := svc.SendOutbound(ctx, 1, channel.ID, outboundReq("k1", "Hello"))
	require.NoError(t, err)
	again, err := svc.SendOutbound(ctx, 1, channel.ID, outboundReq("k1", "Hello"))
	require.NoError(t, err)
	require.True(t, again.Replayed)
	require.Equal(t, first.SessionID, again.SessionID)
	require.Equal(t, first.MessageID, again.MessageID)
	require.Equal(t, first.JID, again.JID)
	require.True(t, first.SentAt.Equal(again.SentAt), "sent_at %v, replayed %v", first.SentAt, again.SentAt)
	require.Equal(t, []string{"Hello"}, adapter.sentTexts())
	require.Len(t, sessionMessages(t, svc, first.SessionID), 2)

	// A /clear moves the person to a fresh session; the opening was still sent.
	require.NoError(t, svc.db.Model(&ChannelSession{}).Where("session_id = ?", first.SessionID).
		Update("deleted_at", time.Now()).Error)
	again, err = svc.SendOutbound(ctx, 1, channel.ID, outboundReq("k1", "Hello"))
	require.NoError(t, err)
	require.True(t, again.Replayed)
	require.Equal(t, first.MessageID, again.MessageID)
	require.Len(t, adapter.sentTexts(), 1)

	// A new key is a new message, such as a follow-up.
	follow, err := svc.SendOutbound(ctx, 1, channel.ID, outboundReq("k2", "Still interested?"))
	require.NoError(t, err)
	require.False(t, follow.Replayed)
	require.Equal(t, []string{"Hello", "Still interested?"}, adapter.sentTexts())
}

// Two requests with one key racing each other send once. The second waits for
// the first and replays it.
func TestOutboundConcurrentSameKeySendsOnce(t *testing.T) {
	svc, adapter, _, channel := newOutboundFixture(t)
	adapter.gate = make(chan struct{})

	results := make(chan *OutboundResult, 2)
	errs := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() {
			res, err := svc.SendOutbound(context.Background(), 1, channel.ID, outboundReq("k1", "Hello"))
			results <- res
			errs <- err
		}()
	}
	time.Sleep(50 * time.Millisecond) // both are inside SendOutbound, one holds the lock
	close(adapter.gate)

	replayed := 0
	for i := 0; i < 2; i++ {
		require.NoError(t, <-errs)
		if (<-results).Replayed {
			replayed++
		}
	}
	require.Equal(t, 1, replayed)
	require.Equal(t, []string{"Hello"}, adapter.sentTexts())
}

func TestOutboundRefusesAndSendsNothing(t *testing.T) {
	ctx := context.Background()

	t.Run("human_handling", func(t *testing.T) {
		svc, adapter, _, channel := newOutboundFixture(t)
		first, err := svc.SendOutbound(ctx, 1, channel.ID, outboundReq("k1", "Hello"))
		require.NoError(t, err)
		_, err = svc.SetSessionHandling(ctx, 1, first.SessionID, HandlingModeHuman, 60)
		require.NoError(t, err)

		_, err = svc.SendOutbound(ctx, 1, channel.ID, outboundReq("k2", "Follow-up"))
		require.ErrorIs(t, err, ErrOutboundHumanHandling)
		require.Len(t, adapter.sentTexts(), 1)
		// A retry of what was already sent still replays.
		again, err := svc.SendOutbound(ctx, 1, channel.ID, outboundReq("k1", "Hello"))
		require.NoError(t, err)
		require.True(t, again.Replayed)
	})

	t.Run("peer_replied", func(t *testing.T) {
		svc, adapter, _, channel := newOutboundFixture(t)
		first, err := svc.SendOutbound(ctx, 1, channel.ID, outboundReq("k1", "Hello"))
		require.NoError(t, err)

		// Nothing was written since the opening, so follow-ups go out. The
		// first follow-up's own note does not count as the person writing.
		for _, key := range []string{"k2", "k3"} {
			follow := outboundReq(key, "Still interested? "+key)
			follow.UnlessRepliedAfter = &first.SentAt
			_, err = svc.SendOutbound(ctx, 1, channel.ID, follow)
			require.NoError(t, err, key)
		}

		svc.executeQARequest(replyFrom(t, svc, channel, outboundPhone, "Who is this?"))
		last := outboundReq("k4", "Last reminder")
		last.UnlessRepliedAfter = &first.SentAt
		_, err = svc.SendOutbound(ctx, 1, channel.ID, last)
		require.ErrorIs(t, err, ErrOutboundPeerReplied)
		require.Equal(t, []string{"Hello", "Still interested? k2", "Still interested? k3", "Yes, 15 free credits."},
			adapter.sentTexts())
	})

	t.Run("not_on_whatsapp", func(t *testing.T) {
		svc, adapter, _, channel := newOutboundFixture(t)
		req := outboundReq("k1", "Hello")
		req.Phone = "60199999999"
		_, err := svc.SendOutbound(ctx, 1, channel.ID, req)
		require.ErrorIs(t, err, ErrOutboundNotOnPlatform)
		require.Empty(t, adapter.sentTexts())
		require.Empty(t, liveConversations(t, svc, "60199999999"))
	})

	t.Run("not_allowed", func(t *testing.T) {
		svc, adapter, _, channel := newOutboundFixture(t)
		adapter.blocked = map[string]bool{outboundPhone: true}
		_, err := svc.SendOutbound(ctx, 1, channel.ID, outboundReq("k1", "Hello"))
		require.ErrorIs(t, err, ErrOutboundPeerNotAllowed)
		require.Empty(t, adapter.sentTexts())
	})

	t.Run("in_doubt", func(t *testing.T) {
		svc, adapter, _, channel := newOutboundFixture(t)
		// WhatsApp never acknowledged the send, so it may have gone out.
		adapter.failWith(ErrDeliveryUncertain)
		_, err := svc.SendOutbound(ctx, 1, channel.ID, outboundReq("k1", "Hello"))
		require.ErrorIs(t, err, ErrOutboundInDoubt)

		adapter.failWith(nil)
		_, err = svc.SendOutbound(ctx, 1, channel.ID, outboundReq("k1", "Hello"))
		require.ErrorIs(t, err, ErrOutboundInDoubt)
		require.Empty(t, adapter.sentTexts())

		// The unconfirmed opening is not the agent's turn.
		conv := liveConversations(t, svc, outboundPhone)
		require.Len(t, conv, 1)
		require.Empty(t, agentHistory(t, svc, conv[0].SessionID))
	})
}

func TestOutboundFailedSendLeavesNothingAndRetrySends(t *testing.T) {
	svc, adapter, _, channel := newOutboundFixture(t)
	ctx := context.Background()

	adapter.failWith(errors.New("websocket closed"))
	_, err := svc.SendOutbound(ctx, 1, channel.ID, outboundReq("k1", "Hello"))
	require.ErrorIs(t, err, ErrOutboundSendFailed)
	require.Empty(t, liveConversations(t, svc, outboundPhone))
	var left int64
	require.NoError(t, svc.db.Unscoped().Model(&types.Message{}).Count(&left).Error)
	require.Zero(t, left)
	_, err = svc.GetPeerConversation(ctx, 1, channel.ID, outboundPhone)
	require.ErrorIs(t, err, ErrOutboundNoConversation)

	adapter.failWith(nil)
	res, err := svc.SendOutbound(ctx, 1, channel.ID, outboundReq("k1", "Hello"))
	require.NoError(t, err)
	require.False(t, res.Replayed)
	require.Equal(t, []string{"Hello"}, adapter.sentTexts())

	// A failed follow-up removes its own turn and keeps the conversation.
	adapter.failWith(errors.New("websocket closed"))
	_, err = svc.SendOutbound(ctx, 1, channel.ID, outboundReq("k2", "Follow-up"))
	require.ErrorIs(t, err, ErrOutboundSendFailed)
	require.Len(t, liveConversations(t, svc, outboundPhone), 1)
	require.Len(t, sessionMessages(t, svc, res.SessionID), 2)
}

func TestOutboundChecksTheRequestAndTheChannel(t *testing.T) {
	svc, adapter, _, channel := newOutboundFixture(t)
	ctx := context.Background()

	for name, mutate := range map[string]func(*OutboundRequest){
		"phone with plus":  func(r *OutboundRequest) { r.Phone = "+" + outboundPhone },
		"phone too short":  func(r *OutboundRequest) { r.Phone = "6012345" },
		"empty content":    func(r *OutboundRequest) { r.Content = "  " },
		"content too long": func(r *OutboundRequest) { r.Content = strings.Repeat("字", 4001) },
		"empty key":        func(r *OutboundRequest) { r.Key = "" },
		"key with space":   func(r *OutboundRequest) { r.Key = "a b" },
		"key too long":     func(r *OutboundRequest) { r.Key = strings.Repeat("k", 101) },
		"note too long":    func(r *OutboundRequest) { r.Note = strings.Repeat("n", 301) },
	} {
		req := outboundReq("k1", "Hello")
		mutate(&req)
		_, err := svc.SendOutbound(ctx, 1, channel.ID, req)
		require.ErrorIs(t, err, ErrOutboundBadRequest, name)
	}

	_, err := svc.SendOutbound(ctx, 1, "no-such-channel", outboundReq("k1", "Hello"))
	require.ErrorIs(t, err, ErrOutboundChannelNotFound)
	_, err = svc.SendOutbound(ctx, 2, channel.ID, outboundReq("k1", "Hello"))
	require.ErrorIs(t, err, ErrOutboundChannelNotFound, "another tenant's channel")

	telegram := &IMChannel{ID: "tg", TenantID: 1, AgentID: "agent-outreach", Platform: "telegram",
		Enabled: true, Mode: "webhook", SessionMode: "user", Credentials: Credentials(`{"bot_token":"t"}`)}
	require.NoError(t, svc.db.Create(telegram).Error)
	_, err = svc.SendOutbound(ctx, 1, telegram.ID, outboundReq("k1", "Hello"))
	require.ErrorIs(t, err, ErrOutboundUnsupported)

	idle := &IMChannel{ID: "wa-idle", TenantID: 1, AgentID: "agent-outreach", Platform: "whatsapp",
		Enabled: true, Mode: "webhook", SessionMode: "user", Credentials: Credentials(`{"device_jid":"60122222222:1@s.whatsapp.net"}`)}
	require.NoError(t, svc.db.Create(idle).Error)
	_, err = svc.SendOutbound(ctx, 1, idle.ID, outboundReq("k1", "Hello"))
	require.ErrorIs(t, err, ErrOutboundNotRunning)

	require.Empty(t, adapter.sentTexts())

	// check_number=false skips the lookup and keys by the number as typed.
	req := outboundReq("k1", "Hello")
	req.CheckNumber = false
	_, err = svc.SendOutbound(ctx, 1, channel.ID, req)
	require.NoError(t, err)
	require.Zero(t, adapter.lookups)
}

// messages.request_id is VARCHAR(36) in PostgreSQL; SQLite would accept a
// longer one, so the length is checked here.
func TestOutboundRequestIDFitsTheColumn(t *testing.T) {
	long := strings.Repeat("k", 100)
	id := outboundRequestID(long)
	require.Len(t, id, 36)
	require.True(t, strings.HasPrefix(id, "outbound:"))
	require.Equal(t, id, outboundRequestID(long))
	require.NotEqual(t, id, outboundRequestID(long[:99]))
}

func TestGetPeerConversation(t *testing.T) {
	svc, _, _, channel := newOutboundFixture(t)
	ctx := context.Background()

	_, err := svc.GetPeerConversation(ctx, 1, channel.ID, outboundPhone)
	require.ErrorIs(t, err, ErrOutboundNoConversation)
	_, err = svc.GetPeerConversation(ctx, 2, channel.ID, outboundPhone)
	require.ErrorIs(t, err, ErrOutboundChannelNotFound)

	res, err := svc.SendOutbound(ctx, 1, channel.ID, outboundReq("k1", "Hello"))
	require.NoError(t, err)
	conv, err := svc.GetPeerConversation(ctx, 1, channel.ID, outboundPhone)
	require.NoError(t, err)
	require.Equal(t, res.SessionID, conv.SessionID)
	require.Equal(t, HandlingModeBot, conv.HandlingMode)
	require.Equal(t, InboxRoleAssistant, conv.LastMessageRole)
	require.NotNil(t, conv.LastMessageAt)
	require.Zero(t, conv.UnreadCount)

	svc.executeQARequest(replyFrom(t, svc, channel, outboundPhone, "Hello?"))
	_, err = svc.SetSessionHandling(ctx, 1, res.SessionID, HandlingModeHuman, 60)
	require.NoError(t, err)
	conv, err = svc.GetPeerConversation(ctx, 1, channel.ID, outboundPhone)
	require.NoError(t, err)
	require.Equal(t, HandlingModeHuman, conv.HandlingMode)
	require.NotNil(t, conv.HandlingExpiresAt)
	require.Equal(t, 1, conv.UnreadCount)

	// An expired takeover reads as bot, as the inbox shows it.
	require.NoError(t, svc.db.Model(&ChannelSession{}).Where("session_id = ?", res.SessionID).
		Update("handling_expires_at", time.Now().Add(-time.Minute)).Error)
	conv, err = svc.GetPeerConversation(ctx, 1, channel.ID, outboundPhone)
	require.NoError(t, err)
	require.Equal(t, HandlingModeBot, conv.HandlingMode)
	require.Nil(t, conv.HandlingExpiresAt)

	// After /clear the person has no live conversation until they write again.
	require.NoError(t, svc.db.Model(&ChannelSession{}).Where("session_id = ?", res.SessionID).
		Update("deleted_at", time.Now()).Error)
	_, err = svc.GetPeerConversation(ctx, 1, channel.ID, outboundPhone)
	require.ErrorIs(t, err, ErrOutboundNoConversation)
}
