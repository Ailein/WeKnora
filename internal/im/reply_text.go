package im

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode"

	"github.com/Tencent/WeKnora/internal/types"
)

// imReplyText is the text an IM channel sends on its own rather than from the
// model — apologies when a turn produced nothing, failed or was stopped — plus
// the stand-in query for a file sent without a caption. A guest reads these in
// the middle of a conversation, so they follow the guest's language rather
// than always being Chinese (see imReplyLanguage).
type imReplyText struct {
	NoAnswer  string
	Failed    string
	Cancelled string
	// FileQuery stands in for the guest's words when a file or image arrives
	// without a caption; %s is the file name. It must not claim the file was
	// read: the model sees the attachment itself.
	FileQuery   string
	UnnamedFile string
}

const imReplyFallbackLocale = "zh-CN"

var imReplyTexts = map[string]imReplyText{
	"zh-CN": {
		NoAnswer:    imNoAnswerFallback,
		Failed:      imErrorFallback,
		Cancelled:   imCancelledFallback,
		FileQuery:   "我上传了文件「%s」。请确认已收到，并告知我接下来可以如何协助。",
		UnnamedFile: "未命名文件",
	},
	"zh-TW": {
		NoAnswer:    "抱歉，我暫時無法回答這個問題。",
		Failed:      "抱歉，處理您的問題時出現了異常，請稍後再試。",
		Cancelled:   "抱歉，回答已被取消。",
		FileQuery:   "我上傳了檔案「%s」。請確認已收到，並告訴我接下來可以如何協助。",
		UnnamedFile: "未命名檔案",
	},
	"en-US": {
		NoAnswer:    "Sorry, I can't answer that right now.",
		Failed:      "Sorry, something went wrong while handling your message. Please try again in a moment.",
		Cancelled:   "Sorry, the reply was cancelled.",
		FileQuery:   "I sent you a file: \"%s\". Please confirm you received it and let me know how you can help.",
		UnnamedFile: "unnamed file",
	},
	"ja-JP": {
		NoAnswer:    "申し訳ありません。現在このご質問にはお答えできません。",
		Failed:      "申し訳ありません。メッセージの処理中にエラーが発生しました。しばらくしてからもう一度お試しください。",
		Cancelled:   "申し訳ありません。回答はキャンセルされました。",
		FileQuery:   "ファイル「%s」を送りました。受け取ったことを確認して、どのようにサポートできるか教えてください。",
		UnnamedFile: "名前のないファイル",
	},
	"ko-KR": {
		NoAnswer:    "죄송합니다. 지금은 이 질문에 답변드릴 수 없습니다.",
		Failed:      "죄송합니다. 메시지를 처리하는 중 오류가 발생했습니다. 잠시 후 다시 시도해 주세요.",
		Cancelled:   "죄송합니다. 답변이 취소되었습니다.",
		FileQuery:   "파일 「%s」을(를) 보냈습니다. 받았는지 확인하고 어떻게 도와줄 수 있는지 알려 주세요.",
		UnnamedFile: "이름 없는 파일",
	},
	"ms-MY": {
		NoAnswer:    "Maaf, saya tidak dapat menjawab soalan ini sekarang.",
		Failed:      "Maaf, ada masalah semasa memproses mesej anda. Sila cuba lagi sebentar nanti.",
		Cancelled:   "Maaf, jawapan telah dibatalkan.",
		FileQuery:   "Saya hantar fail \"%s\". Sila sahkan anda sudah menerimanya dan beritahu saya bagaimana anda boleh membantu.",
		UnnamedFile: "fail tanpa nama",
	},
	"ru-RU": {
		NoAnswer:    "Извините, сейчас я не могу ответить на этот вопрос.",
		Failed:      "Извините, при обработке вашего сообщения произошла ошибка. Попробуйте ещё раз чуть позже.",
		Cancelled:   "Извините, ответ был отменён.",
		FileQuery:   "Я отправил вам файл «%s». Подтвердите, пожалуйста, что получили его, и подскажите, чем можете помочь.",
		UnnamedFile: "файл без названия",
	},
}

// imReplyTextsIn returns the built-in texts for locale, or the Chinese ones
// for a locale they are not written in.
func imReplyTextsIn(locale string) imReplyText {
	if texts, ok := imReplyTexts[strings.TrimSpace(locale)]; ok {
		return texts
	}
	return imReplyTexts[imReplyFallbackLocale]
}

// imReplyTextsFor returns the built-in texts in the language of a reply to
// guestText (see imReplyLanguage).
func imReplyTextsFor(ctx context.Context, guestText string) imReplyText {
	return imReplyTextsIn(imReplyLanguage(ctx, guestText))
}

// imReplyLanguage picks the language of a built-in reply to guestText, as the
// locale of its texts: the one the guest wrote in or, when that does not show
// (digits, an emoji, a photo without a caption), the one the chat is held in
// (see withIMChatLanguage). Failing both it is the channel locale that
// withIMIdentity put on ctx, or the deployment default.
func imReplyLanguage(ctx context.Context, guestText string) string {
	locale := types.NormalizeSupportedLocale(types.LanguageFromContextOrDefault(ctx))
	language := imTextLanguage(guestText)
	if language == "" {
		language, _ = ctx.Value(imChatLanguageKey{}).(string)
	}
	switch language {
	case "en":
		return "en-US"
	case "ms":
		return "ms-MY"
	case "ja":
		return "ja-JP"
	case "ko":
		return "ko-KR"
	case "ru":
		return "ru-RU"
	case "zh":
		if locale == "zh-TW" {
			return "zh-TW"
		}
		return "zh-CN"
	}
	if locale == "" {
		return imReplyFallbackLocale
	}
	return locale
}

// imGuestScript reports which supported language the letters of text belong
// to, or "" when they name none. Kana outrank Han, since Japanese mixes both.
func imGuestScript(text string) string {
	var han, kana, hangul, cyrillic bool
	for _, r := range text {
		switch {
		case unicode.In(r, unicode.Hiragana, unicode.Katakana):
			kana = true
		case unicode.Is(unicode.Hangul, r):
			hangul = true
		case unicode.Is(unicode.Han, r):
			han = true
		case unicode.Is(unicode.Cyrillic, r):
			cyrillic = true
		}
	}
	switch {
	case kana:
		return "ja"
	case hangul:
		return "ko"
	case han:
		return "zh"
	case cyrillic:
		return "ru"
	}
	return ""
}

// imLocalizedFailureReply maps a QA error onto the text sent in place of an
// answer, in the language of the guest's message. A failure (as opposed to an
// empty answer or a stop) sends the agent's own IMErrorReply when it has one:
// that is where an operator puts a phone number or a second language.
func imLocalizedFailureReply(ctx context.Context, err error, guestText string, agent *types.CustomAgent) string {
	texts := imReplyTextsFor(ctx, guestText)
	if err == nil {
		return texts.NoAnswer
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return texts.Cancelled
	}
	if agent != nil {
		if custom := strings.TrimSpace(agent.Config.IMErrorReply); custom != "" {
			return custom
		}
	}
	return texts.Failed
}

// imFileQuery is the stand-in query for a file sent without a caption, in the
// channel's locale.
func imFileQuery(locale, fileName string) string {
	texts := imReplyTextsIn(locale)
	if fileName = strings.TrimSpace(fileName); fileName == "" {
		fileName = texts.UnnamedFile
	}
	return fmt.Sprintf(texts.FileQuery, fileName)
}
