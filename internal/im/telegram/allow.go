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

// gate decides which messages reach the QA pipeline: group messages only from
// the groups in allow_groups (empty: none), and only senders in allow_from
// when that is set. A dropped message gets no reply and no stored session.
type gate struct {
	users     allowList
	groups    *im.GroupAllowlist
	channelID string
}

func newGate(creds map[string]any, channelID string) gate {
	return gate{
		users:     parseAllowFrom(im.GetString(creds, "allow_from")),
		groups:    im.ParseGroupAllowlist(im.GetString(creds, "allow_groups")),
		channelID: channelID,
	}
}

// admits reports whether msg may reach the QA pipeline, logging why not.
func (g gate) admits(ctx context.Context, msg *im.IncomingMessage) bool {
	if msg == nil {
		return false
	}
	if msg.ChatType == im.ChatTypeGroup && !g.groups.Allows(msg.ChatID) {
		if g.groups.FirstRefusal(msg.ChatID) {
			logger.Warnf(ctx, "[Telegram] Group %s %q is not in allow_groups: the bot does not answer there "+
				"(add the ID to the channel's allowed groups to let it) channel=%s",
				msg.ChatID, msg.Extra[extraChatTitle], g.channelID)
		}
		return false
	}
	if !g.users.allows(msg) {
		logger.Infof(ctx, "[Telegram] Message from %s dropped (not in allow_from) channel=%s", msg.UserID, g.channelID)
		return false
	}
	return true
}

// filterHandler drops what the gate refuses before it reaches the QA pipeline.
func filterHandler(g gate, next MessageHandler) MessageHandler {
	return func(ctx context.Context, msg *im.IncomingMessage) error {
		if !g.admits(ctx, msg) {
			return nil
		}
		return next(ctx, msg)
	}
}
