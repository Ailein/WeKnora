package im

import "context"

// imNotices are the things a channel tells a guest when a message never gets as
// far as the model: it cannot be read, comes too fast, or has to wait. Like
// imReplyText they follow the guest's language (see imReplyLanguage).
type imNotices struct {
	RateLimited    string
	UnknownCommand string
	QueueFull      string
	Queued         string
	// QueuedBehind says how many messages come first; %d is their number.
	QueuedBehind  string
	BadAttachment string
	NoText        string
	NoVideo       string
	// NoVoiceText: the platform itself delivered a voice message without text.
	NoVoiceText string
	VoiceOff    string
	// VoiceTooLarge: %d is the limit in MB.
	VoiceTooLarge string
	VoiceUnclear  string
	VoiceFailed   string
}

var imNoticeTexts = map[string]imNotices{
	"zh-CN": {
		RateLimited:    "您的消息发送过于频繁，请稍后再试。",
		UnknownCommand: "未知指令，发送 `/help` 查看所有可用指令。",
		QueueFull:      "当前排队人数较多，请稍后再试。",
		Queued:         "收到，当前排队中，请稍候 ⏳",
		QueuedBehind:   "收到，前面还有 %d 条消息在处理，请稍候 ⏳",
		BadAttachment:  "❌ 无法读取此附件，请重试或改用文字描述。",
		NoText:         "未能识别这条消息中的文字内容。请改用纯文本发送；图片或文件请单独发送。",
		NoVideo:        "暂不支持视频消息。请改用纯文本发送；图片或文件请单独发送。",
		NoVoiceText:    "未能识别这条语音中的文字内容。请改用纯文本发送，或再说一遍。",
		VoiceOff:       "当前渠道暂未开启语音识别，请发送文字消息。",
		VoiceTooLarge:  "这条语音太大了（超过 %d MB），请发送较短的语音或改用文字。",
		VoiceUnclear:   "没有听清这条语音的内容，请重新发送或改用文字描述。",
		VoiceFailed:    "语音识别失败，请稍后重试或改用文字描述。",
	},
	"zh-TW": {
		RateLimited:    "您的訊息傳送過於頻繁，請稍後再試。",
		UnknownCommand: "未知指令，傳送 `/help` 查看所有可用指令。",
		QueueFull:      "目前排隊人數較多，請稍後再試。",
		Queued:         "收到，目前排隊中，請稍候 ⏳",
		QueuedBehind:   "收到，前面還有 %d 則訊息在處理，請稍候 ⏳",
		BadAttachment:  "❌ 無法讀取此附件，請重試或改用文字描述。",
		NoText:         "未能識別這則訊息中的文字內容。請改用純文字傳送；圖片或檔案請單獨傳送。",
		NoVideo:        "暫不支援影片訊息。請改用純文字傳送；圖片或檔案請單獨傳送。",
		NoVoiceText:    "未能識別這則語音中的文字內容。請改用純文字傳送，或再說一遍。",
		VoiceOff:       "目前頻道尚未開啟語音識別，請傳送文字訊息。",
		VoiceTooLarge:  "這則語音太大了（超過 %d MB），請傳送較短的語音或改用文字。",
		VoiceUnclear:   "沒有聽清這則語音的內容，請重新傳送或改用文字描述。",
		VoiceFailed:    "語音識別失敗，請稍後重試或改用文字描述。",
	},
	"en-US": {
		RateLimited:    "You're sending messages too quickly. Please try again in a moment.",
		UnknownCommand: "Unknown command. Send `/help` to see what's available.",
		QueueFull:      "We're busy right now. Please try again in a moment.",
		Queued:         "Got your message. It's in the queue, one moment ⏳",
		QueuedBehind:   "Got your message. Messages ahead of yours: %d. One moment ⏳",
		BadAttachment:  "❌ I couldn't open this attachment. Please send it again or describe it in text.",
		NoText:         "I couldn't find any text in this message. Please send it as plain text, and pictures or files on their own.",
		NoVideo:        "Sorry, I can't watch videos. Please send it as text, or send a picture or file instead.",
		NoVoiceText:    "Sorry, I couldn't make out this voice message. Please type it or say it again.",
		VoiceOff:       "Sorry, I can't listen to voice messages here. Please type your message.",
		VoiceTooLarge:  "This voice message is too large (over %d MB). Please send a shorter one or type it.",
		VoiceUnclear:   "Sorry, I couldn't make out this voice message. Please send it again or type it.",
		VoiceFailed:    "Sorry, I couldn't process this voice message. Please try again in a moment or type it.",
	},
	"ms-MY": {
		RateLimited:    "Mesej anda dihantar terlalu kerap. Sila cuba lagi sebentar nanti.",
		UnknownCommand: "Arahan tidak dikenali. Hantar `/help` untuk melihat senarai arahan.",
		QueueFull:      "Kami sibuk sekarang. Sila cuba lagi sebentar nanti.",
		Queued:         "Mesej anda sudah diterima dan sedang menunggu giliran. Sila tunggu sebentar ⏳",
		QueuedBehind:   "Mesej anda sudah diterima. Bilangan mesej sebelum anda: %d. Sila tunggu sebentar ⏳",
		BadAttachment:  "❌ Lampiran ini tidak dapat dibuka. Sila hantar semula atau terangkan dengan teks.",
		NoText:         "Tiada teks ditemui dalam mesej ini. Sila hantar sebagai teks biasa, dan hantar gambar atau fail secara berasingan.",
		NoVideo:        "Maaf, saya tidak dapat menonton video. Sila hantar teks, gambar atau fail.",
		NoVoiceText:    "Maaf, mesej suara ini tidak dapat difahami. Sila taip mesej anda atau sebut sekali lagi.",
		VoiceOff:       "Maaf, saya tidak dapat mendengar mesej suara di sini. Sila taip mesej anda.",
		VoiceTooLarge:  "Mesej suara ini terlalu besar (melebihi %d MB). Sila hantar yang lebih pendek atau taip mesej anda.",
		VoiceUnclear:   "Maaf, mesej suara ini kurang jelas. Sila hantar semula atau taip mesej anda.",
		VoiceFailed:    "Maaf, mesej suara ini tidak dapat diproses. Sila cuba lagi sebentar nanti atau taip mesej anda.",
	},
	"ja-JP": {
		RateLimited:    "メッセージの送信が多すぎます。しばらくしてからもう一度お試しください。",
		UnknownCommand: "不明なコマンドです。`/help` を送信すると、使用できるコマンドを確認できます。",
		QueueFull:      "ただいま混み合っています。しばらくしてからもう一度お試しください。",
		Queued:         "メッセージを受け取りました。順番にご案内しますので、少々お待ちください ⏳",
		QueuedBehind:   "メッセージを受け取りました。お待ちのメッセージが %d 件あります。少々お待ちください ⏳",
		BadAttachment:  "❌ この添付ファイルを読み取れませんでした。もう一度送信するか、テキストでご説明ください。",
		NoText:         "このメッセージからテキストを読み取れませんでした。テキストで送信し、画像やファイルは別にお送りください。",
		NoVideo:        "動画には対応していません。テキストで送信するか、画像やファイルをお送りください。",
		NoVoiceText:    "この音声メッセージを聞き取れませんでした。テキストで送信するか、もう一度お話しください。",
		VoiceOff:       "こちらでは音声メッセージに対応していません。テキストでお送りください。",
		VoiceTooLarge:  "この音声メッセージは大きすぎます（%d MB 超）。短くするか、テキストでお送りください。",
		VoiceUnclear:   "この音声メッセージを聞き取れませんでした。もう一度送信するか、テキストでお送りください。",
		VoiceFailed:    "音声メッセージを処理できませんでした。しばらくしてからもう一度試すか、テキストでお送りください。",
	},
	"ko-KR": {
		RateLimited:    "메시지를 너무 자주 보내고 있습니다. 잠시 후 다시 시도해 주세요.",
		UnknownCommand: "알 수 없는 명령어입니다. `/help`를 보내면 사용 가능한 명령어를 볼 수 있습니다.",
		QueueFull:      "지금은 문의가 많습니다. 잠시 후 다시 시도해 주세요.",
		Queued:         "메시지를 받았습니다. 순서를 기다리고 있으니 잠시만 기다려 주세요 ⏳",
		QueuedBehind:   "메시지를 받았습니다. 앞에 처리 중인 메시지가 %d건 있습니다. 잠시만 기다려 주세요 ⏳",
		BadAttachment:  "❌ 이 첨부 파일을 읽을 수 없습니다. 다시 보내거나 글로 설명해 주세요.",
		NoText:         "이 메시지에서 텍스트를 찾지 못했습니다. 텍스트로 보내 주시고, 이미지나 파일은 따로 보내 주세요.",
		NoVideo:        "동영상은 지원하지 않습니다. 텍스트로 보내거나 이미지 또는 파일을 보내 주세요.",
		NoVoiceText:    "이 음성 메시지를 알아듣지 못했습니다. 텍스트로 보내거나 다시 말씀해 주세요.",
		VoiceOff:       "여기서는 음성 메시지를 들을 수 없습니다. 텍스트로 보내 주세요.",
		VoiceTooLarge:  "음성 메시지가 너무 큽니다(%d MB 초과). 더 짧게 보내거나 텍스트로 보내 주세요.",
		VoiceUnclear:   "음성 메시지를 알아듣지 못했습니다. 다시 보내거나 텍스트로 보내 주세요.",
		VoiceFailed:    "음성 메시지를 처리하지 못했습니다. 잠시 후 다시 시도하거나 텍스트로 보내 주세요.",
	},
	"ru-RU": {
		RateLimited:    "Вы отправляете сообщения слишком часто. Попробуйте ещё раз чуть позже.",
		UnknownCommand: "Неизвестная команда. Отправьте `/help`, чтобы увидеть список команд.",
		QueueFull:      "Сейчас много обращений. Попробуйте ещё раз чуть позже.",
		Queued:         "Сообщение получено и ждёт своей очереди. Подождите немного ⏳",
		QueuedBehind:   "Сообщение получено. Сообщений перед вашим: %d. Подождите немного ⏳",
		BadAttachment:  "❌ Не удалось открыть вложение. Отправьте его ещё раз или опишите текстом.",
		NoText:         "В этом сообщении не удалось найти текст. Отправьте его обычным текстом, а изображения и файлы — отдельно.",
		NoVideo:        "Видео не поддерживается. Отправьте текст, изображение или файл.",
		NoVoiceText:    "Не удалось разобрать голосовое сообщение. Напишите текстом или повторите ещё раз.",
		VoiceOff:       "Здесь голосовые сообщения не поддерживаются. Напишите, пожалуйста, текстом.",
		VoiceTooLarge:  "Голосовое сообщение слишком большое (больше %d МБ). Отправьте короче или напишите текстом.",
		VoiceUnclear:   "Не удалось разобрать голосовое сообщение. Отправьте ещё раз или напишите текстом.",
		VoiceFailed:    "Не удалось обработать голосовое сообщение. Попробуйте чуть позже или напишите текстом.",
	},
}

// imNoticesFor returns the notices in the language of a reply to guestText.
func imNoticesFor(ctx context.Context, guestText string) imNotices {
	if notices, ok := imNoticeTexts[imReplyLanguage(ctx, guestText)]; ok {
		return notices
	}
	return imNoticeTexts[imReplyFallbackLocale]
}
