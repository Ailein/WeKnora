package telegram

import (
	"context"
	"strings"

	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/logger"
)

// allowList is the optional "allow_from" credential: comma- or
// newline-separated numeric Telegram user IDs that may talk to the bot.
// Empty means everyone may, as before the setting existed.
type allowList map[string]bool

func parseAllowFrom(raw string) allowList {
	out := allowList{}
	for _, part := range strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == '，' || r == '\n' || r == ';' || r == '；' || r == ' '
	}) {
		if part = strings.TrimSpace(part); part != "" {
			out[part] = true
		}
	}
	return out
}

// allows reports whether msg's sender may talk to the bot. Messages with no
// sender (channel posts) are dropped once a list is set.
func (l allowList) allows(msg *im.IncomingMessage) bool {
	if len(l) == 0 {
		return true
	}
	return msg != nil && msg.UserID != "" && l[msg.UserID]
}

// filterHandler drops messages from senders outside the list before they
// reach the QA pipeline: no reply, no stored conversation.
func filterHandler(l allowList, channelID string, next func(context.Context, *im.IncomingMessage) error) func(context.Context, *im.IncomingMessage) error {
	if len(l) == 0 {
		return next
	}
	return func(ctx context.Context, msg *im.IncomingMessage) error {
		if !l.allows(msg) {
			logger.Infof(ctx, "[Telegram] Message from %s dropped (not in allow_from) channel=%s", senderOf(msg), channelID)
			return nil
		}
		return next(ctx, msg)
	}
}

func senderOf(msg *im.IncomingMessage) string {
	if msg == nil {
		return ""
	}
	return msg.UserID
}
