package telegram

import (
	"context"
	"testing"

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
	h := filterHandler(parseAllowFrom("42"), "ch", next)
	_ = h(context.Background(), &im.IncomingMessage{UserID: "7"})
	_ = h(context.Background(), &im.IncomingMessage{UserID: "42"})
	if len(got) != 1 || got[0] != "42" {
		t.Fatalf("handled %v, want only 42", got)
	}
}
