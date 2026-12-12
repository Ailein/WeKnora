package telegram

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/Tencent/WeKnora/internal/im"
)

func TestAllowListEmptyAllowsEveryone(t *testing.T) {
	l := parseAllowFrom("  ")
	if !l.allows(&im.IncomingMessage{UserID: "1"}) {
		t.Fatal("an empty list must keep the bot open to everyone")
	}
}

func TestAllowListFiltersSenders(t *testing.T) {
	l := parseAllowFrom("123, 456，789\n42")
	for _, id := range []string{"123", "456", "789", "42"} {
		if !l.allows(&im.IncomingMessage{UserID: id}) {
			t.Errorf("%s should be allowed", id)
		}
	}
	for _, msg := range []*im.IncomingMessage{{UserID: "999"}, {UserID: ""}, nil} {
		if l.allows(msg) {
			t.Errorf("%+v should be dropped", msg)
		}
	}
}

func TestFilterHandlerDropsOthers(t *testing.T) {
	var got []string
	next := func(_ context.Context, m *im.IncomingMessage) error { got = append(got, m.UserID); return nil }
	h := filterHandler(newGate(map[string]any{"allow_from": "42"}, "ch"), next)
	_ = h(context.Background(), &im.IncomingMessage{UserID: "7"})
	_ = h(context.Background(), &im.IncomingMessage{UserID: "42"})
	if len(got) != 1 || got[0] != "42" {
		t.Fatalf("handled %v, want only 42", got)
	}
}

func TestGateGroups(t *testing.T) {
	ctx := context.Background()
	dm := &im.IncomingMessage{UserID: "7", ChatType: im.ChatTypeDirect}
	inGroup := func(chat string) *im.IncomingMessage {
		return &im.IncomingMessage{UserID: "7", ChatType: im.ChatTypeGroup, ChatID: chat}
	}

	none := newGate(map[string]any{}, "ch")
	if none.admits(ctx, inGroup("-100")) {
		t.Error("an empty allow_groups must keep the bot out of every group")
	}
	if !none.admits(ctx, dm) {
		t.Error("an empty allow_groups must leave DMs alone")
	}

	some := newGate(map[string]any{"allow_groups": "-100, -200"}, "ch")
	if !some.admits(ctx, inGroup("-200")) || some.admits(ctx, inGroup("-300")) {
		t.Error("only the listed groups may pass")
	}

	all := newGate(map[string]any{"allow_groups": "*"}, "ch")
	if !all.admits(ctx, inGroup("-300")) {
		t.Error(`"*" must allow every group`)
	}

	// allow_from still applies inside an allowed group.
	both := newGate(map[string]any{"allow_groups": "*", "allow_from": "42"}, "ch")
	if both.admits(ctx, inGroup("-100")) {
		t.Error("a sender outside allow_from passed in a group")
	}
}

// Webhook mode filters in ParseCallback, before the message is handled.
func TestParseCallbackFiltersGroups(t *testing.T) {
	gin.SetMode(gin.TestMode)
	a := NewWebhookAdapter("tok", "sec")
	a.gate = newGate(map[string]any{"allow_groups": "-100"}, "ch")
	parse := func(chatID int64, chatType string) *im.IncomingMessage {
		t.Helper()
		body := fmt.Sprintf(`{"update_id":1,"message":{"message_id":5,"from":{"id":42,"first_name":"A"},`+
			`"chat":{"id":%d,"type":%q,"title":"Team"},"text":"/help@bot"}}`, chatID, chatType)
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
		msg, err := a.ParseCallback(c)
		if err != nil {
			t.Fatal(err)
		}
		return msg
	}

	if msg := parse(-100, "supergroup"); msg == nil || msg.ChatID != "-100" || msg.Extra[extraChatTitle] != "Team" {
		t.Errorf("listed group: got %+v", msg)
	}
	if msg := parse(-200, "supergroup"); msg != nil {
		t.Errorf("unlisted group passed: %+v", msg)
	}
	if msg := parse(42, "private"); msg == nil {
		t.Error("a DM was dropped")
	}
}
