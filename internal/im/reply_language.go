package im

import (
	"context"
	"strings"
	"unicode"

	"github.com/Tencent/WeKnora/internal/logger"
)

// Which language the guest writes in, for the texts a channel sends on its own:
// built-in replies (reply_text.go, reply_notices.go) and the handoff auto-reply
// (handoff_language.go).

// imLanguageHistoryLimit bounds how far back the chat is read for its language
// when the message itself does not show one ("STOP", a photo, a voice note).
const imLanguageHistoryLimit = 20

// Words that tell Malay from English, the two Latin-script languages the
// built-in texts tell apart: only words the other language does not use. The
// usual keywords and greetings ("stop", "unsubscribe", "hello", "ok") are in
// neither, as people write them in any language.
var (
	imMalayWords = imWordSet(`tak tidak jangan saya kami kita anda awak dia nak mahu lagi dah sudah boleh ada
		terima kasih mesej hubungi menghubungi berhenti tolong minat berminat ini itu yang untuk dengan sila maaf
		kerja nombor kosong buat kepada perlu bukan cari iklan syarikat pada ganggu salah baik
		apa mana bila macam berapa siapa kenapa jgn sy tlg xnak`)
	imEnglishWords = imWordSet(`the and not please don't dont do we we're you your us me my i i'm is are
		thanks thank interested remove message messages this that to from again contact for it already no wrong
		number want with of our have what where when how who why can will would`)
)

func imWordSet(words string) map[string]bool {
	set := make(map[string]bool)
	for _, w := range strings.Fields(words) {
		set[w] = true
	}
	return set
}

// imTextLanguage reports the language a text is written in (zh, en, ms, ja,
// ko, ru), or "" when it does not show: a lone keyword, a number, an emoji. A
// few Chinese characters in a longer Latin-script text (a name, a greeting) do
// not make it Chinese.
func imTextLanguage(text string) string {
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
		case imMalayWords[w]:
			malay++
		case imEnglishWords[w]:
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

// imChatLanguage reports the language of the chat: that of the newest message
// to the guest that shows one, or "". It is read once a message: see
// withIMChatLanguage.
func (s *Service) imChatLanguage(ctx context.Context, sessionID string) string {
	if language, read := ctx.Value(imChatLanguageKey{}).(string); read {
		return language
	}
	messages, err := s.messageService.GetRecentMessagesBySession(ctx, sessionID, imLanguageHistoryLimit)
	if err != nil {
		logger.Warnf(ctx, "[IM] Failed to read session %s for its language: %v", sessionID, err)
		return ""
	}
	for i := len(messages) - 1; i >= 0; i-- {
		if m := messages[i]; m != nil && m.Role == InboxRoleAssistant {
			if language := imTextLanguage(m.Content); language != "" {
				return language
			}
		}
	}
	return ""
}

type imChatLanguageKey struct{}

// withIMChatLanguage puts the chat's language on ctx for a message that does
// not show one itself, so imReplyLanguage answers it as the chat has gone.
func (s *Service) withIMChatLanguage(ctx context.Context, sessionID, guestText string) context.Context {
	if imTextLanguage(guestText) != "" {
		return ctx
	}
	return context.WithValue(ctx, imChatLanguageKey{}, s.imChatLanguage(ctx, sessionID))
}
