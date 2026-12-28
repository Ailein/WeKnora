package im

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
)

func TestIMReplyLanguage(t *testing.T) {
	t.Setenv("WEKNORA_LANGUAGE", "")
	en := context.WithValue(context.Background(), types.LanguageContextKey, "en-US")
	tw := context.WithValue(context.Background(), types.LanguageContextKey, "zh-TW")
	inChat := func(ctx context.Context, language string) context.Context {
		return context.WithValue(ctx, imChatLanguageKey{}, language)
	}
	for _, tc := range []struct {
		name string
		ctx  context.Context
		text string
		want string
	}{
		{"english on a chinese channel", tw, "Where is the nearest outlet?", "en-US"},
		{"malay on an english channel", en, "Kedai anda yang paling dekat di mana?", "ms-MY"},
		{"latin text of neither follows the channel locale", tw, "Pavilion KL?", "zh-TW"},
		{"chinese on an english channel", en, "最近的分店在哪里", "zh-CN"},
		{"two chinese characters are enough", en, "菜单", "zh-CN"},
		{"chinese on a traditional chinese channel", tw, "菜單", "zh-TW"},
		{"kana outrank kanji", en, "最寄りの店舗はどこですか", "ja-JP"},
		{"hangul", en, "가장 가까운 매장", "ko-KR"},
		{"cyrillic", en, "Где ближайший ресторан?", "ru-RU"},
		{"emoji only follows the channel locale", en, "👍", "en-US"},
		{"emoji in a malay chat", inChat(en, "ms"), "👍", "ms-MY"},
		{"nothing written in an english chat on a chinese channel", inChat(tw, "en"), "", "en-US"},
		{"their message outranks the chat", inChat(en, "ms"), "最近的分店在哪里", "zh-CN"},
		{"a chat that shows no language", inChat(en, ""), "👍", "en-US"},
		{"no locale anywhere uses the default", context.Background(), "hello", "zh-CN"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := imReplyLanguage(tc.ctx, tc.text); got != tc.want {
				t.Fatalf("imReplyLanguage(%q) = %q, want %q", tc.text, got, tc.want)
			}
		})
	}
}

func TestIMLocalizedFailureReply(t *testing.T) {
	en := context.WithValue(context.Background(), types.LanguageContextKey, "en-US")
	agent := &types.CustomAgent{Config: types.CustomAgentConfig{IMErrorReply: "  Sorry! Please call 017-0000000.  "}}
	boom := errors.New("QA pipeline error: upstream failed")
	for _, tc := range []struct {
		name  string
		err   error
		text  string
		agent *types.CustomAgent
		want  string
	}{
		{"english guest", boom, "hello", nil, imReplyTexts["en-US"].Failed},
		{"chinese guest on an english channel", boom, "你好", nil, imErrorFallback},
		{"agent reply replaces the built-in failure text", boom, "你好", agent, "Sorry! Please call 017-0000000."},
		{"a stop is not a failure", context.Canceled, "hello", agent, imReplyTexts["en-US"].Cancelled},
		{"no answer is not a failure", nil, "你好", agent, imNoAnswerFallback},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := imLocalizedFailureReply(en, tc.err, tc.text, tc.agent); got != tc.want {
				t.Fatalf("reply = %q, want %q", got, tc.want)
			}
		})
	}
}

// Every supported locale needs its own texts, each complete; a missing entry
// would silently answer that channel's guests in Chinese.
func TestIMReplyTextsCoverSupportedLocales(t *testing.T) {
	for _, locale := range []string{"zh-CN", "zh-TW", "en-US", "ms-MY", "ko-KR", "ja-JP", "ru-RU"} {
		texts, ok := imReplyTexts[locale]
		if !ok {
			t.Fatalf("no built-in IM texts for %s", locale)
		}
		for field, value := range map[string]string{
			"NoAnswer": texts.NoAnswer, "Failed": texts.Failed, "Cancelled": texts.Cancelled,
			"FileQuery": texts.FileQuery, "UnnamedFile": texts.UnnamedFile,
		} {
			if strings.TrimSpace(value) == "" {
				t.Errorf("%s.%s is empty", locale, field)
			}
		}
		if strings.Count(texts.FileQuery, "%s") != 1 || strings.Count(texts.FileQuery, "%") != 1 {
			t.Errorf("%s.FileQuery must contain exactly one %%s: %q", locale, texts.FileQuery)
		}
		notices, ok := imNoticeTexts[locale]
		if !ok {
			t.Fatalf("no IM notices for %s", locale)
		}
		fields := reflect.ValueOf(notices)
		for i := range fields.NumField() {
			name, value := fields.Type().Field(i).Name, fields.Field(i).String()
			if strings.TrimSpace(value) == "" {
				t.Errorf("%s.%s is empty", locale, name)
			}
			number := 0
			if name == "QueuedBehind" || name == "VoiceTooLarge" {
				number = 1
			}
			if strings.Count(value, "%d") != number || strings.Count(value, "%") != number {
				t.Errorf("%s.%s must contain %%d %d time(s) and no other verb: %q", locale, name, number, value)
			}
		}
	}
}
