package im

import (
	"context"
	"regexp"
	"strings"
	"unicode"

	"github.com/Tencent/WeKnora/internal/logger"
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

// handoffHistoryLimit bounds how far back the chat is read for its language
// when the message itself does not show one ("STOP").
const handoffHistoryLimit = 20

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

// Words that tell Malay from English, the two Latin-script languages a reply
// can be written in. Only words the other language does not use; the usual
// keywords ("stop", "unsubscribe") are in neither, as people write them in any
// language.
var (
	handoffMalayWords = handoffWordSet(`tak tidak jangan saya kami kita anda awak nak mahu lagi dah sudah boleh
		terima kasih mesej hubungi menghubungi berhenti tolong minat berminat ini itu yang untuk dengan sila maaf
		kerja nombor kosong buat kepada perlu bukan cari iklan syarikat pada ganggu salah baik
		jgn sy tlg xnak`)
	handoffEnglishWords = handoffWordSet(`the and not please don't dont do we we're you your us me my i i'm is are
		thanks thank interested remove message messages this that to from again contact for it already no wrong
		number want with of our have`)
)

func handoffWordSet(words string) map[string]bool {
	set := make(map[string]bool)
	for _, w := range strings.Fields(words) {
		set[w] = true
	}
	return set
}

// handoffTextLanguage reports the language a text is written in, as one of the
// auto-reply's codes, or "" when it does not show: a lone keyword, a number, an
// emoji. A few Chinese characters in a longer Latin-script text (a name, a
// greeting) do not make it Chinese.
func handoffTextLanguage(text string) string {
	script := imGuestScript(text)
	if script != "" && script != "zh" {
		return script
	}
	words := strings.FieldsFunc(strings.ToLower(strings.ReplaceAll(text, "’", "'")), func(r rune) bool {
		return r != '\'' && !unicode.Is(unicode.Latin, r)
	})
	if script == "zh" {
		han := 0
		for _, r := range text {
			if unicode.Is(unicode.Han, r) {
				han++
			}
		}
		if han >= len(words) {
			return "zh"
		}
	}
	malay, english := 0, 0
	for _, w := range words {
		switch {
		case handoffMalayWords[w]:
			malay++
		case handoffEnglishWords[w]:
			english++
		}
	}
	switch {
	case malay > english:
		return "ms"
	case english > malay:
		return "en"
	}
	return ""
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
	language := handoffTextLanguage(guestText)
	if language == "" && len(variants) > 1 {
		language = s.handoffChatLanguage(ctx, sessionID)
	}
	for _, v := range variants {
		if v.Language == language {
			return v.Text
		}
	}
	return variants[0].Text
}

// handoffChatLanguage reports the language of the newest message to the guest
// that shows one, or "".
func (s *Service) handoffChatLanguage(ctx context.Context, sessionID string) string {
	messages, err := s.messageService.GetRecentMessagesBySession(ctx, sessionID, handoffHistoryLimit)
	if err != nil {
		logger.Warnf(ctx, "[IM] Failed to read session %s for the handoff reply's language: %v", sessionID, err)
		return ""
	}
	for i := len(messages) - 1; i >= 0; i-- {
		if m := messages[i]; m != nil && m.Role == InboxRoleAssistant {
			if language := handoffTextLanguage(m.Content); language != "" {
				return language
			}
		}
	}
	return ""
}
