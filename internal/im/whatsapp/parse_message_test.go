package whatsapp

import (
	"context"
	"strings"
	"testing"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"

	"github.com/Tencent/WeKnora/internal/im"
)

// Test identities. The linked account carries both a phone-number JID and a
// LID identity, like a real companion device.
const (
	testSelfPhone = "8613800138000"
	testSelfLID   = "99887766554433"
	testPeerPhone = "15551234567"
)

// emptyLIDStore is a LID→PN store with no mappings, standing in for a fresh
// session that has not synced any from history yet.
type emptyLIDStore struct{}

func (emptyLIDStore) PutManyLIDMappings(context.Context, []store.LIDMapping) error { return nil }
func (emptyLIDStore) PutLIDMapping(context.Context, types.JID, types.JID) error    { return nil }
func (emptyLIDStore) GetPNForLID(context.Context, types.JID) (types.JID, error) {
	return types.JID{}, nil
}
func (emptyLIDStore) GetLIDForPN(context.Context, types.JID) (types.JID, error) {
	return types.JID{}, nil
}
func (emptyLIDStore) GetManyLIDsForPNs(context.Context, []types.JID) (map[types.JID]types.JID, error) {
	return nil, nil
}

// newOfflineClient builds a whatsmeow client that never connects; the message
// pipeline and the pairing watcher only read Store.ID / Store.LID / Store.LIDs.
func newOfflineClient(t *testing.T) *whatsmeow.Client {
	t.Helper()
	self := types.NewJID(testSelfPhone, types.DefaultUserServer)
	self.Device = 12
	device := &store.Device{
		ID:   &self,
		LID:  types.NewJID(testSelfLID, types.HiddenUserServer),
		LIDs: emptyLIDStore{},
	}
	return whatsmeow.NewClient(device, nil)
}

// newOfflineAdapter allows every group, so the tests of triggering and parsing
// do not depend on the group allowlist (TestParseMessageGroupAllowlist does).
func newOfflineAdapter(t *testing.T, allowFrom string) *Adapter {
	t.Helper()
	return newOfflineAdapterInGroups(t, allowFrom, "*")
}

func newOfflineAdapterInGroups(t *testing.T, allowFrom, allowGroups string) *Adapter {
	t.Helper()
	return newAdapter("ch-test", newOfflineClient(t), parseAllowFrom(allowFrom), im.ParseGroupAllowlist(allowGroups))
}

func msgEvent(chat, sender types.JID, msg *waE2E.Message) *events.Message {
	return &events.Message{
		Info: types.MessageInfo{
			MessageSource: types.MessageSource{Chat: chat, Sender: sender},
			ID:            "MSG-1",
			PushName:      "Alice",
			Timestamp:     time.Now(),
		},
		Message: msg,
	}
}

func textMsg(s string) *waE2E.Message {
	return &waE2E.Message{Conversation: proto.String(s)}
}

// parseMessage is the security gate of the channel: everything that must not
// reach QA (and spend tokens) has to be dropped here.
func TestParseMessageDrops(t *testing.T) {
	a := newOfflineAdapter(t, "*")
	ctx := context.Background()
	peer := types.NewJID(testPeerPhone, types.DefaultUserServer)

	fromMe := msgEvent(peer, peer, textMsg("hi"))
	fromMe.Info.IsFromMe = true

	stale := msgEvent(peer, peer, textMsg("old"))
	stale.Info.Timestamp = time.Now().Add(-historyGrace - time.Minute)

	cases := []struct {
		name string
		evt  *events.Message
	}{
		{"own message", fromMe},
		{"nil payload", msgEvent(peer, peer, nil)},
		{"status broadcast", msgEvent(types.NewJID("status", types.BroadcastServer), peer, textMsg("story"))},
		{"newsletter", msgEvent(types.NewJID("120363000000000009", types.NewsletterServer), peer, textMsg("post"))},
		{"history replay", stale},
		{"no text or media", msgEvent(peer, peer, &waE2E.Message{})},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := a.parseMessage(ctx, tc.evt); got != nil {
				t.Errorf("parseMessage = %+v, want nil", got)
			}
		})
	}

	// Genuine offline catch-up inside the grace window must survive.
	recent := msgEvent(peer, peer, textMsg("catch-up"))
	recent.Info.Timestamp = time.Now().Add(-historyGrace + time.Minute)
	if a.parseMessage(ctx, recent) == nil {
		t.Error("message inside the history grace window was dropped")
	}
}

func TestParseMessageDMAllowlistAndFields(t *testing.T) {
	ctx := context.Background()
	peer := types.NewJID(testPeerPhone, types.DefaultUserServer)

	// allow_from entries are normalized, so a formatted number matches the
	// bare-number JID user.
	a := newOfflineAdapter(t, "+1 555-123-4567")
	in := a.parseMessage(ctx, msgEvent(peer, peer, textMsg("hello")))
	if in == nil {
		t.Fatal("allowlisted DM was dropped")
	}
	if in.Platform != im.PlatformWhatsApp || in.MessageType != im.MessageTypeText {
		t.Errorf("platform/type = %s/%s", in.Platform, in.MessageType)
	}
	if in.UserID != testPeerPhone || in.UserName != "Alice" || in.Content != "hello" || in.MessageID != "MSG-1" {
		t.Errorf("fields = %+v", in)
	}
	if in.ChatType != im.ChatTypeDirect || in.ChatID != "" {
		t.Errorf("chatType/chatID = %s/%q", in.ChatType, in.ChatID)
	}
	// SendReply resolves the reply target from Extra, not from UserID.
	if in.Extra[extraChatJID] != peer.String() || in.Extra[extraSenderJID] != peer.String() {
		t.Errorf("extra = %+v", in.Extra)
	}

	stranger := types.NewJID("12025550000", types.DefaultUserServer)
	if got := a.parseMessage(ctx, msgEvent(stranger, stranger, textMsg("hey"))); got != nil {
		t.Errorf("stranger DM passed the allowlist: %+v", got)
	}
}

// LID (hidden-user) senders resolve to a phone number via SenderAlt when
// present; without a mapping the DM must fail closed unless allow_from="*".
func TestParseMessageDMFromLIDSender(t *testing.T) {
	ctx := context.Background()
	lid := types.NewJID("777000111222", types.HiddenUserServer)

	a := newOfflineAdapter(t, testPeerPhone)

	withAlt := msgEvent(lid, lid, textMsg("via lid"))
	withAlt.Info.SenderAlt = types.NewJID(testPeerPhone, types.DefaultUserServer)
	in := a.parseMessage(ctx, withAlt)
	if in == nil || in.UserID != testPeerPhone {
		t.Fatalf("LID with SenderAlt: got %+v, want UserID %s", in, testPeerPhone)
	}
	if in.ReplyAddress != "" {
		t.Errorf("a number needs no address of its own, got %q", in.ReplyAddress)
	}

	if got := a.parseMessage(ctx, msgEvent(lid, lid, textMsg("via lid"))); got != nil {
		t.Errorf("unresolved LID must fail closed, got %+v", got)
	}

	open := newOfflineAdapter(t, "*")
	fromDevice := lid
	fromDevice.Device = 4
	got := open.parseMessage(ctx, msgEvent(lid, fromDevice, textMsg("via lid")))
	if got == nil {
		t.Fatal(`allow_from="*" must admit unresolved LID senders`)
	}
	// UserID holds digits that are no number: the chat's address goes with it,
	// without the device the message happened to come from.
	if got.UserID != lid.User || got.ReplyAddress != lid.String() {
		t.Errorf("unresolved LID = user %q address %q, want %q and %q", got.UserID, got.ReplyAddress, lid.User, lid)
	}
}

func TestParseMessageGroupTrigger(t *testing.T) {
	ctx := context.Background()
	// The DM allowlist must not gate group messages: triggering is by mention.
	a := newOfflineAdapter(t, "")
	group := types.NewJID("120363000000000001", types.GroupServer)
	peer := types.NewJID(testPeerPhone, types.DefaultUserServer)

	mention := func(target, text string) *waE2E.Message {
		return &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
			Text:        proto.String(text),
			ContextInfo: &waE2E.ContextInfo{MentionedJID: []string{target}},
		}}
	}

	if got := a.parseMessage(ctx, msgEvent(group, peer, textMsg("just chatting"))); got != nil {
		t.Errorf("group message without mention passed: %+v", got)
	}
	if got := a.parseMessage(ctx, msgEvent(group, peer,
		mention("12025550000@s.whatsapp.net", "@12025550000 hi"))); got != nil {
		t.Errorf("mention of someone else passed: %+v", got)
	}

	in := a.parseMessage(ctx, msgEvent(group, peer,
		mention(testSelfPhone+"@s.whatsapp.net", "@"+testSelfPhone+" what is weknora?")))
	if in == nil {
		t.Fatal("mention of the bot was dropped")
	}
	if in.ChatType != im.ChatTypeGroup || in.ChatID != group.String() {
		t.Errorf("chatType/chatID = %s/%q", in.ChatType, in.ChatID)
	}
	if in.Content != "what is weknora?" {
		t.Errorf("self mention not stripped: %q", in.Content)
	}

	// Mentions may use the account's LID identity instead of the phone number.
	if got := a.parseMessage(ctx, msgEvent(group, peer,
		mention(testSelfLID+"@lid", "@"+testSelfLID+" ping"))); got == nil || got.Content != "ping" {
		t.Errorf("LID mention: got %+v", got)
	}

	reply := func(participant string) *waE2E.Message {
		return &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
			Text: proto.String("and this?"),
			ContextInfo: &waE2E.ContextInfo{
				StanzaID:      proto.String("PREV-1"),
				Participant:   proto.String(participant),
				QuotedMessage: &waE2E.Message{Conversation: proto.String("earlier answer")},
			},
		}}
	}

	in = a.parseMessage(ctx, msgEvent(group, peer, reply(testSelfPhone+":12@s.whatsapp.net")))
	if in == nil {
		t.Fatal("reply to the bot's message was dropped")
	}
	if in.Quote == nil || !in.Quote.IsBotMessage || in.Quote.Content != "earlier answer" {
		t.Errorf("quote = %+v", in.Quote)
	}

	if got := a.parseMessage(ctx, msgEvent(group, peer, reply("12025550000@s.whatsapp.net"))); got != nil {
		t.Errorf("reply to another member passed: %+v", got)
	}
}

// Only the groups in allow_groups reach QA, even when the bot is @mentioned
// there; an empty list keeps it out of every group. DMs follow allow_from.
func TestParseMessageGroupAllowlist(t *testing.T) {
	ctx := context.Background()
	listed := types.NewJID("120363000000000001", types.GroupServer)
	other := types.NewJID("120363000000000002", types.GroupServer)
	peer := types.NewJID(testPeerPhone, types.DefaultUserServer)
	mention := &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
		Text:        proto.String("@" + testSelfPhone + " hi"),
		ContextInfo: &waE2E.ContextInfo{MentionedJID: []string{testSelfPhone + "@s.whatsapp.net"}},
	}}

	none := newOfflineAdapterInGroups(t, "*", "")
	for _, group := range []types.JID{listed, other} {
		if got := none.parseMessage(ctx, msgEvent(group, peer, mention)); got != nil {
			t.Errorf("empty allow_groups let %s through: %+v", group, got)
		}
	}
	if got := none.parseMessage(ctx, msgEvent(peer, peer, textMsg("hi"))); got == nil {
		t.Error("an empty allow_groups must leave DMs alone")
	}

	some := newOfflineAdapterInGroups(t, "", "120363000000000001@g.us")
	got := some.parseMessage(ctx, msgEvent(listed, peer, mention))
	if got == nil || got.ChatID != listed.String() || got.Content != "hi" {
		t.Errorf("listed group: got %+v", got)
	}
	if got := some.parseMessage(ctx, msgEvent(other, peer, mention)); got != nil {
		t.Errorf("unlisted group passed: %+v", got)
	}
	if got := some.parseMessage(ctx, msgEvent(listed, peer, textMsg("just chatting"))); got != nil {
		t.Errorf("a listed group still needs a mention: %+v", got)
	}

	all := newOfflineAdapterInGroups(t, "", "*")
	if got := all.parseMessage(ctx, msgEvent(other, peer, mention)); got == nil {
		t.Error(`"*" must allow every group`)
	}
}

func TestParseMessageMedia(t *testing.T) {
	ctx := context.Background()
	a := newOfflineAdapter(t, "*")
	peer := types.NewJID(testPeerPhone, types.DefaultUserServer)

	img := &waE2E.Message{ImageMessage: &waE2E.ImageMessage{
		Caption:    proto.String("look at this"),
		FileLength: proto.Uint64(2048),
	}}
	in := a.parseMessage(ctx, msgEvent(peer, peer, img))
	if in == nil {
		t.Fatal("image message dropped")
	}
	if in.MessageType != im.MessageTypeImage || in.Content != "look at this" ||
		in.FileName != "photo.jpg" || in.FileSize != 2048 {
		t.Errorf("image fields = %+v", in)
	}
	cached, ok := a.media.get(in.FileKey)
	if !ok || cached.msg != img {
		t.Error("image message not cached for DownloadFile")
	}

	docEvt := msgEvent(peer, peer, &waE2E.Message{DocumentMessage: &waE2E.DocumentMessage{
		FileName:   proto.String("report.pdf"),
		FileLength: proto.Uint64(4096),
	}})
	docEvt.Info.ID = "MSG-2"
	in = a.parseMessage(ctx, docEvt)
	if in == nil {
		t.Fatal("document message dropped")
	}
	if in.MessageType != im.MessageTypeFile || in.FileName != "report.pdf" || in.FileSize != 4096 {
		t.Errorf("document fields = %+v", in)
	}
	if _, ok := a.media.get(in.FileKey); !ok {
		t.Error("document message not cached for DownloadFile")
	}

	// Voice notes (PTT) become voice messages with a mimetype-derived name.
	voiceEvt := msgEvent(peer, peer, &waE2E.Message{AudioMessage: &waE2E.AudioMessage{
		Mimetype:   proto.String("audio/ogg; codecs=opus"),
		PTT:        proto.Bool(true),
		FileLength: proto.Uint64(1024),
	}})
	voiceEvt.Info.ID = "MSG-3"
	in = a.parseMessage(ctx, voiceEvt)
	if in == nil {
		t.Fatal("voice message dropped")
	}
	if in.MessageType != im.MessageTypeVoice || in.FileName != "voice.ogg" || in.FileSize != 1024 || in.Content != "" {
		t.Errorf("voice fields = %+v", in)
	}
	if _, ok := a.media.get(in.FileKey); !ok {
		t.Error("voice message not cached for DownloadFile")
	}
}

func TestVoiceFileName(t *testing.T) {
	cases := map[string]string{
		"audio/ogg; codecs=opus": "voice.ogg",
		"audio/mpeg":             "voice.mp3",
		"audio/mp4":              "voice.m4a",
		"audio/wav":              "voice.wav",
		"audio/aac":              "voice.aac",
		"audio/amr":              "voice.amr",
		"":                       "voice.ogg",
		"application/unknown":    "voice.ogg",
	}
	for mimetype, want := range cases {
		if got := voiceFileName(mimetype); got != want {
			t.Errorf("voiceFileName(%q) = %q, want %q", mimetype, got, want)
		}
	}
}

func TestParseQuoteNonText(t *testing.T) {
	ctx := context.Background()
	a := newOfflineAdapter(t, "*")
	peer := types.NewJID(testPeerPhone, types.DefaultUserServer)

	evt := msgEvent(peer, peer, &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
		Text: proto.String("what is in this picture?"),
		ContextInfo: &waE2E.ContextInfo{
			StanzaID:      proto.String("IMG-1"),
			Participant:   proto.String(testPeerPhone + "@s.whatsapp.net"),
			QuotedMessage: &waE2E.Message{ImageMessage: &waE2E.ImageMessage{}},
		},
	}})
	in := a.parseMessage(ctx, evt)
	if in == nil {
		t.Fatal("message with quote dropped")
	}
	if in.Quote == nil {
		t.Fatal("quote missing")
	}
	if in.Quote.MessageID != "IMG-1" || in.Quote.NonTextType != "image" || in.Quote.IsBotMessage {
		t.Errorf("quote = %+v", in.Quote)
	}
}

// Location pins have no conversation text; parseMessage must surface the
// coordinates as text instead of dropping the message as empty.
func TestParseMessageLocation(t *testing.T) {
	a := newOfflineAdapter(t, "*")
	ctx := context.Background()
	peer := types.NewJID(testPeerPhone, types.DefaultUserServer)

	evt := msgEvent(peer, peer, &waE2E.Message{LocationMessage: &waE2E.LocationMessage{
		DegreesLatitude:  proto.Float64(3.210561),
		DegreesLongitude: proto.Float64(101.651756),
		Name:             proto.String("Laman Rimbunan"),
		Address:          proto.String("Kepong, Kuala Lumpur"),
	}})
	in := a.parseMessage(ctx, evt)
	if in == nil {
		t.Fatal("location pin dropped")
	}
	if in.MessageType != im.MessageTypeText {
		t.Errorf("MessageType = %v, want text", in.MessageType)
	}
	want := "Shared location: 3.210561,101.651756 (Laman Rimbunan, Kepong, Kuala Lumpur)"
	if in.Content != want {
		t.Errorf("Content = %q, want %q", in.Content, want)
	}
	if in.Extra["raw_msgtype"] != "location" {
		t.Errorf(`Extra["raw_msgtype"] = %q, want "location" (rendered text, not typed)`, in.Extra["raw_msgtype"])
	}

	// Live location shares carry coordinates only.
	evt = msgEvent(peer, peer, &waE2E.Message{LiveLocationMessage: &waE2E.LiveLocationMessage{
		DegreesLatitude:  proto.Float64(2.695817),
		DegreesLongitude: proto.Float64(101.910708),
	}})
	in = a.parseMessage(ctx, evt)
	if in == nil {
		t.Fatal("live location dropped")
	}
	if in.Content != "Shared location: 2.695817,101.910708" {
		t.Errorf("Content = %q", in.Content)
	}

	// A zero-coordinate location message is still dropped as empty.
	evt = msgEvent(peer, peer, &waE2E.Message{LocationMessage: &waE2E.LocationMessage{}})
	if in := a.parseMessage(ctx, evt); in != nil {
		t.Errorf("zero-coordinate location not dropped: %+v", in)
	}
}

// contactCard is a contact as WhatsApp shares it: lines are the vCard's own,
// between its name and its end.
func contactCard(name string, lines ...string) *waE2E.ContactMessage {
	vcard := append([]string{"BEGIN:VCARD", "VERSION:3.0", "N:;" + name + ";;;", "FN:" + name}, lines...)
	return &waE2E.ContactMessage{
		DisplayName: proto.String(name),
		Vcard:       proto.String(strings.Join(append(vcard, "END:VCARD"), "\n")),
	}
}

// Contact cards have no conversation text either; parseMessage must surface
// the name and the numbers as text instead of dropping the message as empty.
func TestParseMessageContact(t *testing.T) {
	a := newOfflineAdapter(t, "*")
	ctx := context.Background()
	peer := types.NewJID(testPeerPhone, types.DefaultUserServer)
	one := func(card *waE2E.ContactMessage) *waE2E.Message { return &waE2E.Message{ContactMessage: card} }

	windows := contactCard("Aisyah", "ORG:Kedai Kopi;", "item1.TEL;type=CELL;", " waid=60123456789:+60 12-345", "\t 6789")
	windows.Vcard = proto.String(strings.ReplaceAll(windows.GetVcard(), "\n", "\r\n"))

	for _, tc := range []struct {
		name string
		msg  *waE2E.Message
		want string
	}{
		{
			"a WhatsApp number",
			one(contactCard("Aisyah HR", "item1.TEL;waid=60123456789:+60 12-345 6789", "item1.X-ABLabel:Mobile")),
			"Shared name card: Aisyah HR, +60 12-345 6789",
		},
		{
			"a number saved without its country",
			one(contactCard("Aisyah", "TEL;type=CELL;type=VOICE;waid=60123456789:012-345 6789")),
			"Shared name card: Aisyah, 012-345 6789 (WhatsApp +60123456789)",
		},
		{
			"several numbers",
			one(contactCard("Aisyah", "TEL;type=CELL;waid=60123456789:+60 12-345 6789", "EMAIL:hr@example.com", "tel;type=WORK:03-1234 5678")),
			"Shared name card: Aisyah, +60 12-345 6789, 03-1234 5678",
		},
		{
			"only the account",
			one(contactCard("Aisyah", "TEL;waid=60123456789:")),
			"Shared name card: Aisyah, +60123456789",
		},
		{"folded lines", one(windows), "Shared name card: Aisyah, +60 12-345 6789"},
		{"no number", one(contactCard("Aisyah", "EMAIL:hr@example.com")), "Shared name card: Aisyah"},
		{
			"a name over two lines",
			one(&waE2E.ContactMessage{DisplayName: proto.String(" Aisyah\nShared name card: Ben ")}),
			"Shared name card: Aisyah Shared name card: Ben",
		},
		{
			"several cards",
			&waE2E.Message{ContactsArrayMessage: &waE2E.ContactsArrayMessage{
				DisplayName: proto.String("2 contacts"),
				Contacts: []*waE2E.ContactMessage{
					contactCard("Aisyah", "TEL;waid=60123456789:+60 12-345 6789"),
					contactCard("Ben", "TEL;waid=60198765432:+60 19-876 5432"),
				},
			}},
			"Shared name card: Aisyah, +60 12-345 6789\nShared name card: Ben, +60 19-876 5432",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := a.parseMessage(ctx, msgEvent(peer, peer, tc.msg))
			if in == nil {
				t.Fatal("contact card dropped")
			}
			if in.MessageType != im.MessageTypeText || in.Content != tc.want {
				t.Errorf("type/content = %v/%q, want text/%q", in.MessageType, in.Content, tc.want)
			}
			if in.Extra["raw_msgtype"] != "contact" {
				t.Errorf(`Extra["raw_msgtype"] = %q, want "contact" (rendered text, not typed)`, in.Extra["raw_msgtype"])
			}
		})
	}

	// A card with nothing on it is still dropped as empty.
	if in := a.parseMessage(ctx, msgEvent(peer, peer, one(&waE2E.ContactMessage{}))); in != nil {
		t.Errorf("empty contact card not dropped: %+v", in)
	}
}

// "This one", typed in reply to a card, needs the card; a card sent in reply to
// a question needs the question.
func TestParseQuoteContact(t *testing.T) {
	a := newOfflineAdapter(t, "*")
	ctx := context.Background()
	peer := types.NewJID(testPeerPhone, types.DefaultUserServer)
	quoting := func(by string, quoted *waE2E.Message) *waE2E.ContextInfo {
		return &waE2E.ContextInfo{
			StanzaID:      proto.String("PREV-1"),
			Participant:   proto.String(by + "@s.whatsapp.net"),
			QuotedMessage: quoted,
		}
	}
	const rendered = "Shared name card: Aisyah, +60 12-345 6789"
	card := contactCard("Aisyah", "TEL;waid=60123456789:+60 12-345 6789")

	in := a.parseMessage(ctx, msgEvent(peer, peer, &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
		Text:        proto.String("This one"),
		ContextInfo: quoting(testPeerPhone, &waE2E.Message{ContactMessage: card}),
	}}))
	if in == nil || in.Quote == nil {
		t.Fatalf("reply to a card: got %+v, want its quote", in)
	}
	if in.Content != "This one" || in.Quote.Content != rendered || in.Quote.NonTextType != "" || in.Quote.IsBotMessage {
		t.Errorf("content = %q, quote = %+v", in.Content, in.Quote)
	}

	const question = "Mind sharing your colleague's number?"
	card.ContextInfo = quoting(testSelfPhone, textMsg(question))
	for name, msg := range map[string]*waE2E.Message{
		"one card": {ContactMessage: card},
		"several": {ContactsArrayMessage: &waE2E.ContactsArrayMessage{
			Contacts: []*waE2E.ContactMessage{card}, ContextInfo: card.ContextInfo,
		}},
	} {
		in := a.parseMessage(ctx, msgEvent(peer, peer, msg))
		if in == nil || in.Quote == nil {
			t.Fatalf("%s in reply: got %+v, want the quoted question", name, in)
		}
		if in.Content != rendered || in.Quote.Content != question || !in.Quote.IsBotMessage {
			t.Errorf("%s in reply: content = %q, quote = %+v", name, in.Content, in.Quote)
		}
	}
}
