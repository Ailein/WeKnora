package telegram

import (
	"encoding/json"
	"testing"

	"github.com/Tencent/WeKnora/internal/im"
)

func TestParseTelegramMessage_ForumTopicThread(t *testing.T) {
	msg := &telegramMsg{
		MessageID:       100,
		MessageThreadID: 42, // Forum topic ID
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
