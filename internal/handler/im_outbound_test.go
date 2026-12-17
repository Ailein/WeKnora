package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/database"
	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

const outboundTestPhone = "60123456789"

// outboundHandlerAdapter is a running WhatsApp channel as the outbound
// endpoint reaches it. Numbers in registered are on WhatsApp. Sends are
// recorded or fail with sendErr.
type outboundHandlerAdapter struct {
	mu         sync.Mutex
	registered map[string]bool
	blocked    map[string]bool
	sendErr    error
	sent       []string
}

func (a *outboundHandlerAdapter) Platform() im.Platform                   { return im.PlatformWhatsApp }
func (a *outboundHandlerAdapter) VerifyCallback(*gin.Context) error       { return nil }
func (a *outboundHandlerAdapter) HandleURLVerification(*gin.Context) bool { return false }
func (a *outboundHandlerAdapter) ParseCallback(*gin.Context) (*im.IncomingMessage, error) {
	return nil, nil
}

func (a *outboundHandlerAdapter) SendReply(_ context.Context, _ *im.IncomingMessage, reply *im.ReplyMessage) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.sendErr != nil {
		return a.sendErr
	}
	a.sent = append(a.sent, reply.Content)
	return nil
}

func (a *outboundHandlerAdapter) ResolveOutboundPeer(_ context.Context, phone string, check bool) (*im.OutboundPeer, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if check && !a.registered[phone] {
		return nil, im.ErrOutboundNotOnPlatform
	}
	if a.blocked[phone] {
		return nil, im.ErrOutboundPeerNotAllowed
	}
	return &im.OutboundPeer{UserID: phone, Address: phone + "@s.whatsapp.net"}, nil
}

type outboundHandlerSessions struct {
	interfaces.SessionService
	db *gorm.DB
}

func (s *outboundHandlerSessions) CreateSession(ctx context.Context, session *types.Session) (*types.Session, error) {
	return session, s.db.WithContext(ctx).Create(session).Error
}

type outboundHandlerEnv struct {
	router  *gin.Engine
	svc     *im.Service
	db      *gorm.DB
	adapter *outboundHandlerAdapter
}

// newOutboundHandlerEnv runs the production migrations into a SQLite file and
// serves the two endpoints from a real IM service with one running WhatsApp
// channel ("wa"), a stopped one ("wa-idle") and a Telegram one ("tg").
func newOutboundHandlerEnv(t *testing.T) *outboundHandlerEnv {
	t.Helper()
	path := filepath.Join(t.TempDir(), "outbound.db")
	require.NoError(t, database.RunMigrationsWithOptions("sqlite3://unused", database.MigrationOptions{SQLiteDBPath: path}))
	db, err := gorm.Open(sqlite.Open(path), &gorm.Config{})
	require.NoError(t, err)
	t.Cleanup(func() {
		if sqlDB, err := db.DB(); err == nil {
			_ = sqlDB.Close()
		}
	})

	svc := im.NewService(db, &outboundHandlerSessions{db: db}, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	t.Cleanup(svc.Stop)
	adapter := &outboundHandlerAdapter{registered: map[string]bool{outboundTestPhone: true}}
	svc.RegisterAdapterFactory("whatsapp", func(context.Context, *im.IMChannel, func(context.Context, *im.IncomingMessage) error) (im.Adapter, context.CancelFunc, error) {
		return adapter, nil, nil
	})
	for _, ch := range []*im.IMChannel{
		{ID: "wa", Platform: "whatsapp", Credentials: im.Credentials(`{"device_jid":"60111111111:3@s.whatsapp.net"}`)},
		{ID: "wa-idle", Platform: "whatsapp", Credentials: im.Credentials(`{"device_jid":"60122222222:1@s.whatsapp.net"}`)},
		{ID: "tg", Platform: "telegram", Credentials: im.Credentials(`{"bot_token":"t"}`)},
	} {
		ch.TenantID, ch.AgentID, ch.Enabled, ch.Mode, ch.OutputMode, ch.SessionMode = 1, "agent-1", true, "webhook", "full", "user"
		require.NoError(t, db.Create(ch).Error)
	}
	wa, err := svc.GetChannelByID("wa")
	require.NoError(t, err)
	require.NoError(t, svc.StartChannel(wa))

	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(func(c *gin.Context) {
		if c.GetHeader("X-Test-Tenant") != "" {
			c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), types.TenantIDContextKey, uint64(1)))
		}
	})
	h := NewIMHandler(svc, db, nil)
	router.POST("/im-channels/:id/outbound", h.SendIMOutbound)
	router.GET("/im-channels/:id/peers/:user_id", h.GetIMPeerConversation)
	return &outboundHandlerEnv{router: router, svc: svc, db: db, adapter: adapter}
}

// do sends one request as tenant 1 and decodes the JSON body.
func (e *outboundHandlerEnv) do(t *testing.T, method, path, body string) (int, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Test-Tenant", "1")
	rec := httptest.NewRecorder()
	e.router.ServeHTTP(rec, req)
	var out map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &out), rec.Body.String())
	return rec.Code, out
}

func keysOf(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func outboundBody(key string, extra string) string {
	return fmt.Sprintf(`{"phone":%q,"content":"Hi from GoCrew","key":%q%s}`, outboundTestPhone, key, extra)
}

func TestIMOutboundEndpoints(t *testing.T) {
	e := newOutboundHandlerEnv(t)

	// First send, then the same key again.
	status, body := e.do(t, http.MethodPost, "/im-channels/wa/outbound", outboundBody("k1", ""))
	require.Equal(t, http.StatusOK, status, body)
	first := body["data"].(map[string]any)
	require.Equal(t, []string{"jid", "message_id", "replayed", "sent_at", "session_id"}, keysOf(first))
	require.Equal(t, outboundTestPhone+"@s.whatsapp.net", first["jid"])
	require.Equal(t, false, first["replayed"])
	_, err := time.Parse(time.RFC3339Nano, first["sent_at"].(string))
	require.NoError(t, err)

	status, body = e.do(t, http.MethodPost, "/im-channels/wa/outbound", outboundBody("k1", ""))
	require.Equal(t, http.StatusOK, status, body)
	again := body["data"].(map[string]any)
	require.Equal(t, true, again["replayed"])
	require.Equal(t, first["message_id"], again["message_id"])
	require.Equal(t, first["sent_at"], again["sent_at"])
	require.Equal(t, []string{"Hi from GoCrew"}, e.adapter.sent)

	// The conversation by phone number.
	status, body = e.do(t, http.MethodGet, "/im-channels/wa/peers/"+outboundTestPhone, "")
	require.Equal(t, http.StatusOK, status, body)
	conv := body["data"].(map[string]any)
	require.Equal(t, []string{"handling_expires_at", "handling_mode", "last_message_at", "last_message_role",
		"session_id", "unread_count"}, keysOf(conv))
	require.Equal(t, first["session_id"], conv["session_id"])
	require.Equal(t, "bot", conv["handling_mode"])
	require.Equal(t, "assistant", conv["last_message_role"])
	require.Nil(t, conv["handling_expires_at"])

	sessionID := first["session_id"].(string)
	ctx := context.Background()
	errorCases := []struct {
		name   string
		setup  func()
		method string
		path   string
		body   string
		status int
		code   string
	}{
		{name: "malformed json", path: "/im-channels/wa/outbound", body: `{"phone":`,
			status: http.StatusBadRequest, code: "bad_request"},
		{name: "phone with plus", path: "/im-channels/wa/outbound",
			body: `{"phone":"+60123456789","content":"x","key":"k"}`, status: http.StatusBadRequest, code: "bad_request"},
		{name: "unless_replied_after not RFC3339", path: "/im-channels/wa/outbound",
			body: outboundBody("k2", `,"unless_replied_after":"yesterday"`), status: http.StatusBadRequest, code: "bad_request"},
		{name: "telegram channel", path: "/im-channels/tg/outbound", body: outboundBody("k2", ""),
			status: http.StatusBadRequest, code: "unsupported_platform"},
		{name: "unknown channel", path: "/im-channels/nope/outbound", body: outboundBody("k2", ""),
			status: http.StatusNotFound, code: "channel_not_found"},
		{name: "channel not running here", path: "/im-channels/wa-idle/outbound", body: outboundBody("k2", ""),
			status: http.StatusConflict, code: "not_running"},
		{name: "number not on WhatsApp", path: "/im-channels/wa/outbound",
			body: `{"phone":"60199999999","content":"x","key":"k2"}`, status: http.StatusUnprocessableEntity, code: "not_on_whatsapp"},
		{name: "allow_from drops the reply",
			setup: func() { e.adapter.blocked = map[string]bool{outboundTestPhone: true} },
			path:  "/im-channels/wa/outbound", body: outboundBody("k2", ""),
			status: http.StatusUnprocessableEntity, code: "not_allowed"},
		{name: "operator holds the conversation",
			setup: func() {
				e.adapter.blocked = nil
				_, err := e.svc.SetSessionHandling(ctx, 1, sessionID, im.HandlingModeHuman, 60)
				require.NoError(t, err)
			},
			path: "/im-channels/wa/outbound", body: outboundBody("k2", ""),
			status: http.StatusConflict, code: "human_handling"},
		{name: "the person wrote since",
			setup: func() {
				_, err := e.svc.SetSessionHandling(ctx, 1, sessionID, im.HandlingModeBot, 0)
				require.NoError(t, err)
				now := time.Now().UTC()
				require.NoError(t, e.db.Create(&types.Message{SessionID: sessionID, RequestID: "r-reply", Role: "user",
					Content: "Who is this?", IsCompleted: true, Channel: "im", CreatedAt: now, UpdatedAt: now}).Error)
			},
			path: "/im-channels/wa/outbound", body: outboundBody("k2", fmt.Sprintf(`,"unless_replied_after":%q`, first["sent_at"])),
			status: http.StatusConflict, code: "peer_replied"},
		{name: "send failed",
			setup: func() { e.adapter.sendErr = errors.New("websocket closed") },
			path:  "/im-channels/wa/outbound", body: outboundBody("k3", ""),
			status: http.StatusBadGateway, code: "send_failed"},
		{name: "delivery unconfirmed",
			setup: func() { e.adapter.sendErr = fmt.Errorf("%w: no ack", im.ErrDeliveryUncertain) },
			path:  "/im-channels/wa/outbound", body: outboundBody("k4", ""),
			status: http.StatusConflict, code: "in_doubt"},
		{name: "retry of the unconfirmed send",
			setup: func() { e.adapter.sendErr = nil },
			path:  "/im-channels/wa/outbound", body: outboundBody("k4", ""),
			status: http.StatusConflict, code: "in_doubt"},
		{name: "no conversation with that person", method: http.MethodGet, path: "/im-channels/wa/peers/60177777777",
			status: http.StatusNotFound, code: "no_conversation"},
		{name: "peers of an unknown channel", method: http.MethodGet, path: "/im-channels/nope/peers/" + outboundTestPhone,
			status: http.StatusNotFound, code: "channel_not_found"},
	}
	for _, tc := range errorCases {
		if tc.setup != nil {
			tc.setup()
		}
		method := tc.method
		if method == "" {
			method = http.MethodPost
		}
		status, body := e.do(t, method, tc.path, tc.body)
		require.Equal(t, tc.status, status, "%s: %v", tc.name, body)
		require.Equal(t, tc.code, body["code"], "%s: %v", tc.name, body)
		require.NotEmpty(t, body["error"], tc.name)
	}
	require.Equal(t, []string{"Hi from GoCrew"}, e.adapter.sent, "no refused request may send")

	// The send that failed outright can be retried with its key.
	status, body = e.do(t, http.MethodPost, "/im-channels/wa/outbound", outboundBody("k3", ""))
	require.Equal(t, http.StatusOK, status, body)
	require.Equal(t, false, body["data"].(map[string]any)["replayed"])
}

func TestIMOutboundRequiresTenant(t *testing.T) {
	e := newOutboundHandlerEnv(t)
	for _, req := range []*http.Request{
		httptest.NewRequest(http.MethodPost, "/im-channels/wa/outbound", bytes.NewBufferString(outboundBody("k1", ""))),
		httptest.NewRequest(http.MethodGet, "/im-channels/wa/peers/"+outboundTestPhone, nil),
	} {
		rec := httptest.NewRecorder()
		e.router.ServeHTTP(rec, req)
		require.Equal(t, http.StatusUnauthorized, rec.Code)
	}
	require.Empty(t, e.adapter.sent)
}
