package telegram

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"path"
	"strings"
	"testing"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/Tencent/WeKnora/internal/im"
)

func TestParseTelegramMessage_ForumTopicThread(t *testing.T) {
	msg := &telegramMsg{
		MessageID:       100,
		MessageThreadID: 42, // Forum topic ID
		IsTopicMessage:  true,
		From:            &telegramUser{ID: 1001, FirstName: "Alice"},
		Chat:            telegramChat{ID: -9999, Type: "supergroup"},
		Text:            "hello",
	}

	incoming := parseTelegramMessage(msg)
	if incoming == nil {
		t.Fatal("expected non-nil message")
	}

	if incoming.ThreadID != "42" {
		t.Errorf("ThreadID = %q, want %q", incoming.ThreadID, "42")
	}
}

func TestParseTelegramMessage_NonForumGroup(t *testing.T) {
	msg := &telegramMsg{
		MessageID:       200,
		MessageThreadID: 0, // not a Forum group
		From:            &telegramUser{ID: 1002, FirstName: "Bob"},
		Chat:            telegramChat{ID: -8888, Type: "group"},
		Text:            "hello",
	}

	incoming := parseTelegramMessage(msg)
	if incoming == nil {
		t.Fatal("expected non-nil message")
	}

	// Non-Forum groups: ThreadID should be empty
	if incoming.ThreadID != "" {
		t.Errorf("ThreadID = %q, want empty for non-Forum group", incoming.ThreadID)
	}
}

// A reply in a supergroup without topics carries message_thread_id too: the
// id of the reply chain. It is not a topic, and Telegram answers a send to it
// with "Bad Request: message thread not found".
func TestParseUpdate_ReplyChainIsNotATopic(t *testing.T) {
	parse := func(payload string) *im.IncomingMessage {
		t.Helper()
		var update telegramUpdate
		if err := json.Unmarshal([]byte(payload), &update); err != nil {
			t.Fatalf("unmarshal update: %v", err)
		}
		return parseUpdate(&update)
	}

	reply := parse(`{"update_id":1,"message":{"message_id":210,"message_thread_id":205,
		"from":{"id":1002,"first_name":"Bob"},"chat":{"id":-1008888,"type":"supergroup"},
		"reply_to_message":{"message_id":205},"text":"@weknora_bot and this one?"}}`)
	if reply.ThreadID != "" {
		t.Errorf("ThreadID = %q, want empty for a reply outside a forum topic", reply.ThreadID)
	}

	topic := parse(`{"update_id":2,"message":{"message_id":310,"message_thread_id":42,
		"is_topic_message":true,"from":{"id":1002,"first_name":"Bob"},
		"chat":{"id":-1009999,"type":"supergroup","is_forum":true},"text":"hello"}}`)
	if topic.ThreadID != "42" {
		t.Errorf("ThreadID = %q, want %q for a forum topic", topic.ThreadID, "42")
	}
}

func TestParseTelegramMessage_DirectMessage(t *testing.T) {
	msg := &telegramMsg{
		MessageID: 300,
		From:      &telegramUser{ID: 1003, FirstName: "Carol"},
		Chat:      telegramChat{ID: 1003, Type: "private"},
		Text:      "hi bot",
	}

	incoming := parseTelegramMessage(msg)
	if incoming == nil {
		t.Fatal("expected non-nil message")
	}

	if incoming.ThreadID != "" {
		t.Errorf("ThreadID = %q, want empty for DM", incoming.ThreadID)
	}
	if incoming.ChatType != im.ChatTypeDirect {
		t.Errorf("ChatType = %q, want %q", incoming.ChatType, im.ChatTypeDirect)
	}
}

// In a group, Telegram clients send a command picked from the bot's menu as
// "/command@botname". The command has to survive; only the address goes.
func TestParseTelegramMessage_GroupCommandAddressedToBot(t *testing.T) {
	tests := []struct {
		text string
		want string
	}{
		{"/help@weknora_bot", "/help"},
		{"/search@weknora_bot 报销流程", "/search 报销流程"},
		{"/search@weknora_bot\n报销流程", "/search 报销流程"},
		{"  /stop@weknora_bot  ", "/stop"},
		{"/stop", "/stop"},
		{"/search 报销流程", "/search 报销流程"},
		{"@weknora_bot 报销流程是什么", "报销流程是什么"},
		{"@weknora_bot\n报销流程是什么", "报销流程是什么"},
		{"报销流程是什么", "报销流程是什么"},
		{"报销找 @alice 还是 @bob", "报销找 @alice 还是 @bob"},
	}
	for _, tt := range tests {
		incoming := parseTelegramMessage(&telegramMsg{
			MessageID: 500,
			From:      &telegramUser{ID: 1005, FirstName: "Erin"},
			Chat:      telegramChat{ID: -6666, Type: "supergroup"},
			Text:      tt.text,
		})
		if incoming.Content != tt.want {
			t.Errorf("Content for %q = %q, want %q", tt.text, incoming.Content, tt.want)
		}
	}
}

// Telegram's Start button sends /start, with the start parameter of the link
// that opened the chat after it. Neither is a command WeKnora answers: the
// parameter reaches the agent as what the person said, and a bare /start as a
// greeting in their Telegram's language.
func TestParseTelegramMessage_StartSaysWhatThePersonMeant(t *testing.T) {
	tests := []struct {
		chat     string
		text     string
		language string
		want     string
	}{
		{"private", "/start GC-7K2M-9Q4P", "zh-hans", "GC-7K2M-9Q4P"},
		{"private", "/start GC-7K2M-9Q4P", "", "GC-7K2M-9Q4P"},
		{"private", "/start", "zh-hans", "你好"},
		{"private", "/start", "ms", "Hai"},
		{"private", "/start", "en", "Hi"},
		{"private", "/start", "", "Hi"},
		{"private", "  /START  ", "zh-hant", "你好"},
		{"supergroup", "/start@weknora_bot GC-7K2M-9Q4P", "en", "GC-7K2M-9Q4P"},
		{"supergroup", "/start@weknora_bot", "ms", "Hai"},
		// anything else stays as it was: other commands, and /start inside a sentence
		{"private", "/help", "zh-hans", "/help"},
		{"private", "/started", "en", "/started"},
		{"private", "how do I /start", "en", "how do I /start"},
	}
	for _, tt := range tests {
		incoming := parseTelegramMessage(&telegramMsg{
			MessageID: 510,
			From:      &telegramUser{ID: 1006, FirstName: "Siti", LanguageCode: tt.language},
			Chat:      telegramChat{ID: -7777, Type: tt.chat},
			Text:      tt.text,
		})
		if incoming.Content != tt.want {
			t.Errorf("Content for %q (%s, %q) = %q, want %q", tt.text, tt.chat, tt.language, incoming.Content, tt.want)
		}
	}
}

// The language arrives in the update's from.language_code.
func TestParseUpdate_StartGreetingInTheAppsLanguage(t *testing.T) {
	var update telegramUpdate
	body := `{"update_id":1,"message":{"message_id":7,"from":{"id":42,"first_name":"Siti","language_code":"ms"},"chat":{"id":42,"type":"private"},"text":"/start"}}`
	if err := json.Unmarshal([]byte(body), &update); err != nil {
		t.Fatal(err)
	}
	if got := parseUpdate(&update).Content; got != "Hai" {
		t.Errorf("Content = %q, want %q", got, "Hai")
	}
}

// The question sent along with a photo or a document arrives as "caption",
// not "text".
func TestParseUpdate_CaptionIsTheQuestion(t *testing.T) {
	parse := func(payload string) *im.IncomingMessage {
		t.Helper()
		var update telegramUpdate
		if err := json.Unmarshal([]byte(payload), &update); err != nil {
			t.Fatalf("unmarshal update: %v", err)
		}
		return parseUpdate(&update)
	}

	photo := parse(`{"update_id":1,"message":{"message_id":600,
		"from":{"id":1006,"first_name":"Frank"},"chat":{"id":1006,"type":"private"},
		"photo":[{"file_id":"small","file_size":900,"width":90,"height":60},
			{"file_id":"large","file_size":90000,"width":1280,"height":853}],
		"caption":"这张发票能报销吗？"}}`)
	if photo.MessageType != im.MessageTypeImage || photo.FileKey != "large" {
		t.Errorf("photo parsed as %q with file %q", photo.MessageType, photo.FileKey)
	}
	if photo.Content != "这张发票能报销吗？" {
		t.Errorf("photo Content = %q, want the caption", photo.Content)
	}

	document := parse(`{"update_id":2,"message":{"message_id":601,
		"from":{"id":1006,"first_name":"Frank"},"chat":{"id":-1005555,"type":"supergroup"},
		"document":{"file_id":"doc-9","file_name":"合同.pdf","file_size":4096},
		"caption":"@weknora_bot 总结一下这份合同"}}`)
	if document.MessageType != im.MessageTypeFile {
		t.Errorf("document MessageType = %q, want %q", document.MessageType, im.MessageTypeFile)
	}
	if document.Content != "总结一下这份合同" {
		t.Errorf("document Content = %q, want the caption without the mention", document.Content)
	}

	bare := parse(`{"update_id":3,"message":{"message_id":602,
		"from":{"id":1006,"first_name":"Frank"},"chat":{"id":1006,"type":"private"},
		"document":{"file_id":"doc-10","file_name":"a.pdf","file_size":1}}}`)
	if bare.Content != "" {
		t.Errorf("Content = %q, want empty without a caption", bare.Content)
	}
}

func TestParseTelegramMessage_NilMessage(t *testing.T) {
	incoming := parseTelegramMessage(nil)
	if incoming != nil {
		t.Error("expected nil for nil message")
	}
}

func TestParseTelegramMessage_Document(t *testing.T) {
	msg := &telegramMsg{
		MessageID:       400,
		MessageThreadID: 7, // in a Forum topic
		IsTopicMessage:  true,
		From:            &telegramUser{ID: 1004, FirstName: "Dave"},
		Chat:            telegramChat{ID: -7777, Type: "supergroup"},
		Document: &telegramDoc{
			FileID:   "doc-123",
			FileName: "report.pdf",
			FileSize: 2048,
		},
	}

	incoming := parseTelegramMessage(msg)
	if incoming == nil {
		t.Fatal("expected non-nil message")
	}

	if incoming.ThreadID != "7" {
		t.Errorf("ThreadID = %q, want %q", incoming.ThreadID, "7")
	}
	if incoming.MessageType != im.MessageTypeFile {
		t.Errorf("MessageType = %q, want %q", incoming.MessageType, im.MessageTypeFile)
	}
}

func TestParseUpdate_NilMessage(t *testing.T) {
	update := &telegramUpdate{UpdateID: 1, Message: nil}
	incoming := parseUpdate(update)
	if incoming != nil {
		t.Error("expected nil for nil update.Message")
	}
}

func TestParseTelegramMessage_VoiceNote(t *testing.T) {
	msg := &telegramMsg{
		MessageID: 500,
		From:      &telegramUser{ID: 1005, FirstName: "Erin"},
		Chat:      telegramChat{ID: 1005, Type: "private"},
		Voice:     &telegramAudio{FileID: "voice-1", MimeType: "audio/ogg", FileSize: 12345},
	}

	incoming := parseTelegramMessage(msg)
	if incoming == nil {
		t.Fatal("expected non-nil message")
	}
	if incoming.MessageType != im.MessageTypeVoice {
		t.Errorf("MessageType = %q, want %q", incoming.MessageType, im.MessageTypeVoice)
	}
	if incoming.FileKey != "voice-1" || incoming.FileName != "voice.ogg" || incoming.FileSize != 12345 {
		t.Errorf("file = (%q, %q, %d), want (voice-1, voice.ogg, 12345)",
			incoming.FileKey, incoming.FileName, incoming.FileSize)
	}
	if incoming.Content != "" {
		t.Errorf("Content = %q, want empty (the transcript fills it)", incoming.Content)
	}
}

func TestParseTelegramMessage_AudioFileWithCaption(t *testing.T) {
	msg := &telegramMsg{
		MessageID: 600,
		From:      &telegramUser{ID: 1006, FirstName: "Finn"},
		Chat:      telegramChat{ID: 1006, Type: "private"},
		Caption:   "two people on Saturday",
		Audio:     &telegramAudio{FileID: "audio-1", MimeType: "audio/mpeg", FileSize: 900},
	}

	incoming := parseTelegramMessage(msg)
	if incoming.MessageType != im.MessageTypeVoice {
		t.Errorf("MessageType = %q, want %q", incoming.MessageType, im.MessageTypeVoice)
	}
	if incoming.FileKey != "audio-1" || incoming.FileName != "voice.mp3" {
		t.Errorf("file = (%q, %q), want (audio-1, voice.mp3)", incoming.FileKey, incoming.FileName)
	}
	if incoming.Content != "two people on Saturday" {
		t.Errorf("Content = %q, want the caption", incoming.Content)
	}
}

func TestParseTelegramMessage_PhotoCaption(t *testing.T) {
	msg := &telegramMsg{
		MessageID: 700,
		From:      &telegramUser{ID: 1007, FirstName: "Gina"},
		Chat:      telegramChat{ID: 1007, Type: "private"},
		Caption:   "pay is RM120 a day",
		Photo:     []telegramPhoto{{FileID: "small"}, {FileID: "large", FileSize: 5000}},
	}

	incoming := parseTelegramMessage(msg)
	if incoming.MessageType != im.MessageTypeImage || incoming.FileKey != "large" {
		t.Errorf("got (%q, %q), want (%q, large)", incoming.MessageType, incoming.FileKey, im.MessageTypeImage)
	}
	if incoming.Content != "pay is RM120 a day" {
		t.Errorf("Content = %q, want the caption", incoming.Content)
	}
}

func TestParseTelegramMessage_GroupCaptionMention(t *testing.T) {
	msg := &telegramMsg{
		MessageID: 800,
		From:      &telegramUser{ID: 1008, FirstName: "Hal"},
		Chat:      telegramChat{ID: -6666, Type: "group"},
		Caption:   "@SomeBot read this poster",
		Photo:     []telegramPhoto{{FileID: "p1"}},
	}

	if got := parseTelegramMessage(msg).Content; got != "read this poster" {
		t.Errorf("Content = %q, want the caption without the mention", got)
	}
}

// The update as getUpdates returns it: the JSON field names must match.
func TestParseUpdate_VoiceJSON(t *testing.T) {
	raw := `{"update_id": 9, "message": {"message_id": 10, "from": {"id": 42, "first_name": "Joe"},
		"chat": {"id": 42, "type": "private"}, "date": 1765440000,
		"voice": {"duration": 4, "mime_type": "audio/ogg", "file_id": "AwACAgUAAxkBAAI",
			"file_unique_id": "AgAD", "file_size": 7316}}}`
	var update telegramUpdate
	if err := json.Unmarshal([]byte(raw), &update); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	incoming := parseUpdate(&update)
	if incoming == nil {
		t.Fatal("expected non-nil message")
	}
	if incoming.MessageType != im.MessageTypeVoice || incoming.FileKey != "AwACAgUAAxkBAAI" ||
		incoming.FileName != "voice.ogg" || incoming.FileSize != 7316 || incoming.UserID != "42" {
		t.Errorf("got %+v", incoming)
	}
}

func TestVoiceFileName(t *testing.T) {
	cases := map[string]string{
		"audio/ogg":              "voice.ogg",
		"audio/ogg; codecs=opus": "voice.ogg",
		"":                       "voice.ogg",
		"audio/mpeg":             "voice.mp3",
		"audio/x-m4a":            "voice.m4a",
		"AUDIO/WAV":              "voice.wav",
	}
	for mime, want := range cases {
		if got := voiceFileName(mime); got != want {
			t.Errorf("voiceFileName(%q) = %q, want %q", mime, got, want)
		}
	}
}

type apiCall struct {
	method string
	body   map[string]any
}

type apiTransport func(*http.Request) (*http.Response, error)

func (f apiTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// stubBotAPI answers Bot API calls in place of api.telegram.org and records
// them. Like Telegram, it rejects a text over the message limit and a text
// that is blank; accept can reject further calls.
func stubBotAPI(t *testing.T, accept func(apiCall) bool) *[]apiCall {
	t.Helper()
	previous := httpClient
	t.Cleanup(func() { httpClient = previous })

	var calls []apiCall
	httpClient = &http.Client{Transport: apiTransport(func(r *http.Request) (*http.Response, error) {
		call := apiCall{method: path.Base(r.URL.Path)}
		if err := json.NewDecoder(r.Body).Decode(&call.body); err != nil {
			t.Errorf("decode %s body: %v", call.method, err)
		}
		calls = append(calls, call)

		text, _ := call.body["text"].(string)
		response := `{"ok":true,"result":{}}`
		tooLong := len(utf16.Encode([]rune(text))) > maxMessageUnits
		if tooLong || strings.TrimSpace(text) == "" || (accept != nil && !accept(call)) {
			response = `{"ok":false,"description":"Bad Request"}`
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(response)),
		}, nil
	})}
	return &calls
}

func joinTexts(calls []apiCall) string {
	var text strings.Builder
	for _, call := range calls {
		part, _ := call.body["text"].(string)
		text.WriteString(part)
	}
	return text.String()
}

func TestSplitMessageTextKeepsEveryPartWithinTheLimit(t *testing.T) {
	for name, text := range map[string]string{
		"empty":           "",
		"short":           "short",
		"at the limit":    strings.Repeat("x", maxMessageUnits),
		"one over":        strings.Repeat("x", maxMessageUnits+1),
		"chinese":         strings.Repeat("图", 3*maxMessageUnits),
		"surrogate pairs": "x" + strings.Repeat("😀", maxMessageUnits),
		"lines":           strings.Repeat("中文答案 ✅\n", 1500),
	} {
		t.Run(name, func(t *testing.T) {
			parts := splitMessageText(text)
			if strings.Join(parts, "") != text {
				t.Fatal("text changed when splitting")
			}
			for _, part := range parts {
				if units := len(utf16.Encode([]rune(part))); units > maxMessageUnits || !utf8.ValidString(part) {
					t.Fatalf("part has %d UTF-16 units or is not valid UTF-8", units)
				}
			}
		})
	}
}

func TestSplitMessageTextSplitsOnlyWhenNeededAndPrefersLineBreaks(t *testing.T) {
	if parts := splitMessageText(strings.Repeat("x", maxMessageUnits)); len(parts) != 1 {
		t.Errorf("text at the limit split into %d parts", len(parts))
	}
	parts := splitMessageText(strings.Repeat("中文答案 ✅\n", 1500))
	if len(parts) < 2 {
		t.Fatalf("long text split into %d parts", len(parts))
	}
	for _, part := range parts[:len(parts)-1] {
		if !strings.HasSuffix(part, "\n") {
			t.Fatalf("part ends inside a line: %q", part[len(part)-16:])
		}
	}
}

func TestSendReplySplitsALongAnswer(t *testing.T) {
	calls := stubBotAPI(t, nil)
	answer := strings.Repeat("中文答案 ✅\n", 1500)

	err := NewWebhookAdapter("token", "").SendReply(context.Background(),
		&im.IncomingMessage{ChatID: "-100", ThreadID: "42"}, &im.ReplyMessage{Content: answer, IsFinal: true})
	if err != nil {
		t.Fatalf("SendReply: %v", err)
	}

	if len(*calls) < 2 || joinTexts(*calls) != im.FormatIMDisplayContent(answer, im.StreamDisplayFinal) {
		t.Fatalf("answer lost or duplicated across %d messages", len(*calls))
	}
	for _, call := range *calls {
		body := call.body
		if call.method != "sendMessage" || body["chat_id"] != "-100" || body["message_thread_id"] != float64(42) {
			t.Fatalf("part sent outside the chat or topic: %s %v", call.method, body)
		}
	}
}

func TestFinalizeStreamDoesNotSendABlankLastPart(t *testing.T) {
	calls := stubBotAPI(t, nil)
	streamID := startTestStream(t)

	err := NewWebhookAdapter("token", "").FinalizeStream(context.Background(),
		&im.IncomingMessage{ChatID: "-100"}, streamID, strings.Repeat("x", maxMessageUnits)+"\n\n")
	if err != nil {
		t.Fatalf("FinalizeStream: %v", err)
	}

	if len(*calls) != 1 || (*calls)[0].method != "editMessageText" {
		t.Fatalf("calls = %+v, want one edit of the placeholder", *calls)
	}
}

func TestSendMessageRetriesAPartTelegramCannotParseAsPlainText(t *testing.T) {
	calls := stubBotAPI(t, func(call apiCall) bool { return call.body["parse_mode"] == nil })

	err := NewWebhookAdapter("token", "").SendReply(context.Background(),
		&im.IncomingMessage{ChatID: "-100"}, &im.ReplyMessage{Content: "an *unclosed entity", IsFinal: true})
	if err != nil {
		t.Fatalf("SendReply: %v", err)
	}

	if len(*calls) != 2 || (*calls)[1].body["parse_mode"] != nil || (*calls)[1].body["text"] != "an *unclosed entity" {
		t.Fatalf("calls = %+v, want a Markdown attempt and a plain retry", *calls)
	}
}

func startTestStream(t *testing.T) string {
	t.Helper()
	const streamID = "-100:7"
	streamsMu.Lock()
	streams[streamID] = &streamState{msgID: "7", chatID: "-100", createdAt: time.Now()}
	streamsMu.Unlock()
	t.Cleanup(func() {
		streamsMu.Lock()
		delete(streams, streamID)
		streamsMu.Unlock()
	})
	return streamID
}

func TestFinalizeStreamSendsTheRestOfALongAnswer(t *testing.T) {
	calls := stubBotAPI(t, nil)
	streamID := startTestStream(t)
	answer := strings.Repeat("中文答案 ✅\n", 1500)

	err := NewWebhookAdapter("token", "").FinalizeStream(context.Background(),
		&im.IncomingMessage{ChatID: "-100", ThreadID: "42"}, streamID, answer)
	if err != nil {
		t.Fatalf("FinalizeStream: %v", err)
	}

	if len(*calls) < 2 || joinTexts(*calls) != answer {
		t.Fatalf("answer lost or duplicated across %d calls", len(*calls))
	}
	if first := (*calls)[0]; first.method != "editMessageText" || first.body["message_id"] != float64(7) {
		t.Fatalf("first part did not replace the placeholder: %s %v", first.method, first.body)
	}
	for _, call := range (*calls)[1:] {
		if call.method != "sendMessage" || call.body["message_thread_id"] != float64(42) {
			t.Fatalf("later part not sent to the topic: %s %v", call.method, call.body)
		}
	}
}

func TestFinalizeStreamReportsAPartItCouldNotSend(t *testing.T) {
	// The IM service resends the answer as a plain reply when FinalizeStream
	// fails, so a lost part must not be reported as success
	stubBotAPI(t, func(call apiCall) bool { return call.method != "sendMessage" })
	streamID := startTestStream(t)

	err := NewWebhookAdapter("token", "").FinalizeStream(context.Background(),
		&im.IncomingMessage{ChatID: "-100"}, streamID, strings.Repeat("x", maxMessageUnits+1))
	if err == nil {
		t.Fatal("FinalizeStream reported success with a part unsent")
	}
}
