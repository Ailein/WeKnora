package im

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestIMTextLanguage(t *testing.T) {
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
		"How much does it cost?":          "en",
		"Berapa harga, boss?":             "ms",
		"boleh explain more?":             "ms",
		"STOP":                            "",
		"Hello boss":                      "",
		"unsubscribe":                     "",
		"Shared name card: Aisyah":        "",
		"👍":                               "",
		"":                                "",
	} {
		if got := imTextLanguage(text); got != want {
			t.Errorf("imTextLanguage(%q) = %q, want %q", text, got, want)
		}
	}
}

// A business GoCrew wrote to in its language, on a channel left at the Chinese
// default, answers with things that hold no words: whatever the channel says by
// itself is in the language of the chat.
func TestHandleMessageAnswersInTheChatsLanguage(t *testing.T) {
	const (
		malay   = "Hi boss, nampak iklan cari kru anda. Berminat letak kerja di GoCrew juga?"
		english = "Hi boss, saw your ad. Want to post your jobs on GoCrew too?"
	)
	for _, tc := range []struct{ name, opening, locale, stop string }{
		{"malay", malay, "ms-MY", "Baik, kami tidak akan menghubungi anda lagi."},
		{"english", english, "en-US", "OK, we won't message you again."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, adapter, _, channel := newOutboundFixture(t)
			setHandoffConfig(t, svc, channel, `{"enabled":true,"keywords":["stop"],"auto_reply":"zh: 好的，我们不会再联系您。\nms: Baik, kami tidak akan menghubungi anda lagi.\nen: OK, we won't message you again."}`)
			ctx := context.Background()
			_, err := svc.SendOutbound(ctx, 1, channel.ID, outboundReq("k1", tc.opening))
			require.NoError(t, err)

			receive := func(id string, change func(*IncomingMessage)) {
				t.Helper()
				msg := &IncomingMessage{
					Platform: PlatformWhatsApp, MessageType: MessageTypeText, UserID: outboundPhone,
					ChatType: ChatTypeDirect, MessageID: id, Extra: map[string]string{},
				}
				change(msg)
				require.NoError(t, svc.HandleMessage(ctx, msg, channel.ID))
			}
			queued := func() *qaRequest {
				t.Helper()
				svc.qaQueue.mu.Lock()
				defer svc.qaQueue.mu.Unlock()
				require.Len(t, svc.qaQueue.queue, 1)
				req := svc.qaQueue.queue[0]
				svc.qaQueue.queue, svc.qaQueue.perUser = nil, map[string]int{}
				return req
			}
			last := func() string {
				texts := adapter.sentTexts()
				return texts[len(texts)-1]
			}
			notices := imNoticeTexts[tc.locale]

			receive("video", func(m *IncomingMessage) { m.Extra["raw_msgtype"] = "video" })
			require.Equal(t, notices.NoVideo, last())

			receive("voice", func(m *IncomingMessage) { m.MessageType, m.FileKey = MessageTypeVoice, "voice-1" })
			svc.executeQARequest(queued())
			require.Equal(t, notices.VoiceOff, last())

			receive("photo", func(m *IncomingMessage) {
				m.MessageType, m.FileKey, m.FileName = MessageTypeImage, "photo-1", "shop.jpg"
			})
			require.Equal(t, imFileQuery(tc.locale, "shop.jpg"), queued().msg.Content)

			receive("caption", func(m *IncomingMessage) {
				m.MessageType, m.FileKey, m.Content = MessageTypeImage, "photo-2", "Pavilion KL"
			})
			require.Equal(t, "Pavilion KL", queued().msg.Content)

			// A contact card goes to the agent, whatever name is on it.
			const card = "Shared name card: One Stop Centre, +60 12-345 6789"
			receive("card", func(m *IncomingMessage) { m.Content, m.Extra["raw_msgtype"] = card, "contact" })
			require.Equal(t, card, queued().msg.Content)

			receive("stop", func(m *IncomingMessage) { m.Content = "STOP" })
			require.Equal(t, tc.stop, last())
		})
	}
}
