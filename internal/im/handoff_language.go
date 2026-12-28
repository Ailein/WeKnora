package im

import (
	"context"
	"regexp"
	"strings"
)

// A channel's handoff auto-reply may be written in several languages, each on
// a line of its own that starts with the language's code:
//
//	zh: 好的，我们不会再联系您。
//	ms: Baik, kami tidak akan menghubungi anda lagi.
//	en: OK, we won't message you again.
//
// The guest is sent only the one they write in. A reply whose first line has no
// code is a single text, sent whole to everyone.

// handoffReplyTag matches a line that starts a language's text.
var handoffReplyTag = regexp.MustCompile(`(?i)^\s*(zh|en|ms|ja|ko|ru)\s*[:：]\s*(.*)$`)

// handoffReplyVariant is the auto-reply in one language.
type handoffReplyVariant struct {
	Language string
	Text     string
}

// parseHandoffReply splits an auto-reply into its languages, in the order they
// are written, or returns nil for a single text. A line without a code belongs
// to the language above it.
func parseHandoffReply(reply string) []handoffReplyVariant {
	var variants []handoffReplyVariant
	for _, line := range strings.Split(strings.TrimSpace(reply), "\n") {
		if m := handoffReplyTag.FindStringSubmatch(line); m != nil {
			variants = append(variants, handoffReplyVariant{Language: strings.ToLower(m[1]), Text: m[2]})
			continue
		}
		if len(variants) == 0 {
			return nil
		}
		variants[len(variants)-1].Text += "\n" + line
	}
	written := variants[:0]
	for _, v := range variants {
		if v.Text = strings.TrimSpace(v.Text); v.Text != "" {
			written = append(written, v)
		}
	}
	return written
}

// handoffReplyFor resolves the auto-reply to guestText. One written in several
// languages gives the guest's: that of their message or, when it does not show
// one, that of the last thing the chat said to them. The first one written
// stands in for a language the reply is not written in.
func (s *Service) handoffReplyFor(ctx context.Context, cfg HandoffConfig, sessionID, guestText string) string {
	reply := handoffAutoReply(cfg)
	variants := parseHandoffReply(reply)
	if len(variants) == 0 {
		return reply
	}
	language := imTextLanguage(guestText)
	if language == "" && len(variants) > 1 {
		language = s.imChatLanguage(ctx, sessionID)
	}
	for _, v := range variants {
		if v.Language == language {
			return v.Text
		}
	}
	return variants[0].Text
}
