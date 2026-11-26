package im

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
)

func TestIMReplyLanguage(t *testing.T) {
	t.Setenv("WEKNORA_LANGUAGE", "")
	en := context.WithValue(context.Background(), types.LanguageContextKey, "en-US")
	tw := context.WithValue(context.Background(), types.LanguageContextKey, "zh-TW")
	for _, tc := range []struct {
		name string
		ctx  context.Context
		text string
		want string
	}{
		{"latin text follows the channel locale", en, "Where is the nearest outlet?", "en-US"},
		{"malay follows the channel locale", en, "Kedai paling dekat di mana?", "en-US"},
		{"chinese on an english channel", en, "最近的分店在哪里", "zh-CN"},
		{"two chinese characters are enough", en, "菜单", "zh-CN"},
		{"chinese on a traditional chinese channel", tw, "菜單", "zh-TW"},
		{"kana outrank kanji", en, "最寄りの店舗はどこですか", "ja-JP"},
		{"hangul", en, "가장 가까운 매장", "ko-KR"},
		{"cyrillic", en, "Где ближайший ресторан?", "ru-RU"},
		{"emoji only follows the channel locale", en, "👍", "en-US"},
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
	for _, locale := range []string{"zh-CN", "zh-TW", "en-US", "ko-KR", "ja-JP", "ru-RU"} {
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
	}
}
