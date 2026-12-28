package im

import (
	"context"
	"errors"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
)

const handoffTestReply = "zh: 好的，我们不会再联系您。\nms: Baik, kami tidak akan menghubungi anda lagi.\nen: OK, we won't message you again."

func TestParseHandoffReply(t *testing.T) {
	for _, plain := range []string{
		"稍等，人工马上来",
		"Hi!\nen: this line is part of the text",
		"Note: we open at 9.",
		"https://example.com/en: help",
		"",
	} {
		if got := parseHandoffReply(plain); len(got) != 0 {
			t.Errorf("parseHandoffReply(%q) = %+v, want a single text", plain, got)
		}
	}

	got := parseHandoffReply("ZH： 好的。\n再见。\n\nen:OK.\nms:   ")
	want := []handoffReplyVariant{{"zh", "好的。\n再见。"}, {"en", "OK."}}
	if len(got) != len(want) {
		t.Fatalf("variants = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("variant %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestHandoffTextLanguage(t *testing.T) {
	for text, want := range map[string]string{
		"Thanks for reaching out. We’re not interested in posting jobs on GoCrew. Please remove this contact from your outreach list and don’t message us again.": "en",
		"Not interested":                  "en",
		"no thanks":                       "en",
		"dont msg la":                     "en",
		"Hi 老板, please stop messaging me": "en",
		"请不要再发了":                          "zh",
		"请stop发信息给我":                      "zh",
		"我们是one stop活动公司":                 "zh",
		"Tolong berhenti":                 "ms",
		"tak berminat":                    "ms",
		"Jangan mesej saya lagi, please":  "ms",
		"jgn contact sy":                  "ms",
		"もう送らないでください":                     "ja",
		"그만 보내세요":                         "ko",
		"Не пишите мне":                   "ru",
		"STOP":                            "",
		"unsubscribe":                     "",
		"👍":                               "",
		"":                                "",
	} {
		if got := handoffTextLanguage(text); got != want {
			t.Errorf("handoffTextLanguage(%q) = %q, want %q", text, got, want)
		}
	}
}

func TestHandoffReplyFor(t *testing.T) {
	const (
		zh = "好的，我们不会再联系您。"
		ms = "Baik, kami tidak akan menghubungi anda lagi."
		en = "OK, we won't message you again."
	)
	malayOpening := []*types.Message{
		{Role: "assistant", Content: "Hi boss, nampak iklan cari kru anda. Berminat letak kerja di sini juga?"},
		{Role: "user", Content: "STOP"},
	}
	for _, tc := range []struct {
		name    string
		reply   string
		text    string
		history []*types.Message
		err     error
		want    string
	}{
		{name: "english", reply: handoffTestReply, text: "Please don't message us again", want: en},
		{name: "chinese", reply: handoffTestReply, text: "别再发了", want: zh},
		{name: "malay", reply: handoffTestReply, text: "Jangan mesej lagi", want: ms},
		{name: "their message outranks the chat", reply: handoffTestReply, text: "not interested", history: malayOpening, want: en},
		{name: "a lone keyword takes the chat's language", reply: handoffTestReply, text: "STOP", history: malayOpening, want: ms},
		{
			name: "the newest message that shows a language", reply: handoffTestReply, text: "STOP",
			history: []*types.Message{
				{Role: "assistant", Content: "Want to post your jobs with us?"},
				{Role: "assistant", Content: "有兴趣把工作也放上来吗？"},
				{Role: "assistant", Content: "👍"},
				{Role: "user", Content: "Saya tak faham"},
			},
			want: zh,
		},
		{name: "nothing shows a language", reply: handoffTestReply, text: "STOP", want: zh},
		{name: "unreadable chat", reply: handoffTestReply, text: "STOP", err: errors.New("down"), want: zh},
		{name: "a language it is not written in", reply: handoffTestReply, text: "Не пишите мне", want: zh},
		{name: "a single text goes to everyone", reply: "稍等，人工马上来", text: "Please don't message us", want: "稍等，人工马上来"},
		{name: "none configured", reply: "", text: "Please don't message us", want: defaultHandoffAutoReply},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := &Service{messageService: &manualReplyMessageService{recent: tc.history, recentErr: tc.err}}
			if got := svc.handoffReplyFor(context.Background(), HandoffConfig{AutoReply: tc.reply}, "s", tc.text); got != tc.want {
				t.Fatalf("reply = %q, want %q", got, tc.want)
			}
		})
	}
}

// The guest and the console both get the one language, not the whole setting.
func TestHandoffGateRepliesInTheirLanguage(t *testing.T) {
	svc, adapter, msgSvc, channel := newManualReplyFixture(t)
	setHandoffConfig(t, svc, channel,
		`{"enabled":true,"keywords":["message us again"],"auto_reply":"zh: 好的，我们不会再联系您。\nen: OK, we won't message you again."}`)
	cs := &ChannelSession{
		Platform: "whatsapp", UserID: "60123456789",
		SessionID: "session-dm", TenantID: 1, AgentID: channel.AgentID, IMChannelID: channel.ID,
	}
	createManualReplySession(t, svc.db, cs)
	msg := &IncomingMessage{Platform: "whatsapp", UserID: cs.UserID, Content: "Please don’t message us again.", ChatType: ChatTypeDirect}

	if !svc.handoffGate(context.Background(), channel, cs, &types.Session{ID: cs.SessionID, TenantID: 1}, msg, adapter) {
		t.Fatal("keyword message must be consumed by the handoff gate")
	}
	const want = "OK, we won't message you again."
	if len(adapter.sent) != 1 || adapter.sent[0].reply.Content != want {
		t.Fatalf("adapter deliveries = %+v, want only %q", adapter.sent, want)
	}
	if len(msgSvc.created) != 2 || msgSvc.created[1].Content != want {
		t.Fatalf("persisted messages = %+v, want the reply as sent", msgSvc.created)
	}
}
