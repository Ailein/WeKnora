package whatsapp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gin-gonic/gin"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"

	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/logger"
)

// Compile-time checks.
var (
	_ im.Adapter          = (*Adapter)(nil)
	_ im.FileDownloader   = (*Adapter)(nil)
	_ im.StatusReporter   = (*Adapter)(nil)
	_ im.OutboundResolver = (*Adapter)(nil)
)

const (
	// historyGrace tolerates offline catch-up: messages older than this
	// relative to adapter start are treated as history and ignored.
	historyGrace = 30 * time.Minute

	// mediaCacheTTL bounds how long incoming media stays downloadable.
	// Decryption needs the original message payload (media key), which only
	// exists in memory, so downloads must happen shortly after receipt.
	mediaCacheTTL = 30 * time.Minute

	// quotePreviewLimit truncates the quoted-message preview attached to
	// group replies.
	quotePreviewLimit = 120

	extraChatJID   = "chat_jid"
	extraSenderJID = "sender_jid"
)

// Adapter implements im.Adapter for WhatsApp via whatsmeow.
//
// It intentionally does NOT implement im.StreamSender: streaming would mean
// editing a WhatsApp message every few hundred milliseconds, which is very
// visible automation on an unofficial client. Channels run in "full" output
// mode and the reply is sent once, split into ≤4000-rune segments.
type Adapter struct {
	channelID string
	client    *whatsmeow.Client
	// allowFrom is the DM allowlist of normalized phone numbers. The special
	// key "*" opens DMs to everyone. An empty map is fail-closed: linking a
	// personal account must not let any stranger drive the bot (and spend
	// tokens) by default.
	allowFrom map[string]bool
	// allowGroups lists the groups the bot answers in ("allow_groups"); an
	// empty list keeps it out of every group, whoever adds the number to one.
	allowGroups *im.GroupAllowlist
	startedAt   time.Time
	media       *mediaCache

	// Connection-state snapshot for the status API. whatsmeow dispatches
	// events sequentially, but ChannelStatus is read from HTTP handlers and
	// the Redis status mirror, hence the mutex.
	stateMu     sync.Mutex
	state       string
	stateDetail string
	stateSince  time.Time

	// connMu serializes socket (re)connection with the final disconnect in
	// run, so a recovery reconnect can never outlive the channel's ctx and
	// leave a second socket after the leader lock is released. runCtx is the
	// ctx run was started with; nil until then. connect/disconnect wrap the
	// client and are replaced in tests.
	connMu     sync.Mutex
	runCtx     context.Context
	connect    func() error
	disconnect func()
	// isOnWhatsApp wraps client.IsOnWhatsApp, replaced in tests.
	isOnWhatsApp func(ctx context.Context, phones []string) ([]types.IsOnWhatsAppResponse, error)
	// isHiddenUser is knownHiddenUser, replaced in tests.
	isHiddenUser func(ctx context.Context, user string) bool
	// recovering guards against overlapping ClientOutdated recoveries.
	recovering atomic.Bool
}

func newAdapter(
	channelID string, client *whatsmeow.Client, allowFrom map[string]bool, allowGroups *im.GroupAllowlist,
) *Adapter {
	a := &Adapter{
		channelID:   channelID,
		client:      client,
		allowFrom:   allowFrom,
		allowGroups: allowGroups,
		startedAt:   time.Now(),
		media:       newMediaCache(),
		state:       im.ChannelStateConnecting,
		stateSince:  time.Now(),
		connect:     client.Connect,
		disconnect:  client.Disconnect,

		isOnWhatsApp: client.IsOnWhatsApp,
	}
	a.isHiddenUser = a.knownHiddenUser
	return a
}

// ChannelStatus implements im.StatusReporter.
func (a *Adapter) ChannelStatus() im.ChannelStatus {
	a.stateMu.Lock()
	defer a.stateMu.Unlock()
	return im.ChannelStatus{State: a.state, Detail: a.stateDetail, Since: a.stateSince}
}

// setState records a connection-state transition for the status API.
func (a *Adapter) setState(state, detail string) {
	a.stateMu.Lock()
	defer a.stateMu.Unlock()
	if a.state == state && a.stateDetail == detail {
		return
	}
	a.state = state
	a.stateDetail = detail
	a.stateSince = time.Now()
}

// trackConnState updates the status snapshot from a whatsmeow event. Kept
// separate from makeEventHandler so the transition table is unit-testable
// without a live client.
func (a *Adapter) trackConnState(evt any) {
	switch v := evt.(type) {
	case *events.Connected:
		a.setState(im.ChannelStateConnected, "")
	case *events.Disconnected:
		a.markReconnecting()
	case *events.LoggedOut:
		a.setState(im.ChannelStateLoggedOut,
			fmt.Sprintf("device was unlinked from the phone (reason=%v); re-scan the QR code", v.Reason))
	case *events.StreamReplaced:
		a.setState(im.ChannelStateStreamReplaced, "another client connected with the same session")
	case *events.TemporaryBan:
		a.setState(im.ChannelStateError,
			fmt.Sprintf("temporarily banned by WhatsApp (code=%d, expires in %s)", int(v.Code), v.Expire))
	case *events.ClientOutdated:
		a.setState(im.ChannelStateError, fmt.Sprintf(
			"WhatsApp rejected client version %s as outdated; checking for a newer version", store.GetWAVersion()))
	}
}

// markReconnecting flags an unexpected disconnect. Terminal states must
// survive the trailing Disconnected event whatsmeow may emit while shutting
// the socket down, so they are never overwritten here.
func (a *Adapter) markReconnecting() {
	a.stateMu.Lock()
	defer a.stateMu.Unlock()
	switch a.state {
	case im.ChannelStateLoggedOut, im.ChannelStateStreamReplaced, im.ChannelStateError:
		return
	}
	if a.state == im.ChannelStateConnecting {
		return
	}
	a.state = im.ChannelStateConnecting
	a.stateDetail = "connection lost; reconnecting"
	a.stateSince = time.Now()
}

func (a *Adapter) Platform() im.Platform {
	return im.PlatformWhatsApp
}

// The WhatsApp channel is connection-based; there is no HTTP callback. Fail
// closed (like the WeChat stub) so unauthenticated probes of the callback
// endpoint get a 403 instead of a friendly ACK.
func (a *Adapter) HandleURLVerification(c *gin.Context) bool { return false }
func (a *Adapter) VerifyCallback(c *gin.Context) error {
	return fmt.Errorf("whatsapp adapter does not accept webhook callbacks")
}
func (a *Adapter) ParseCallback(c *gin.Context) (*im.IncomingMessage, error) {
	return nil, fmt.Errorf("whatsapp adapter does not accept webhook callbacks")
}

// run owns the connection lifecycle: initial connect with backoff, then
// whatsmeow's built-in auto-reconnect takes over until ctx is cancelled.
func (a *Adapter) run(ctx context.Context) {
	go a.media.reap(ctx)
	a.connMu.Lock()
	a.runCtx = ctx
	a.connMu.Unlock()
	refreshWAVersion(ctx, false)

	backoff := 5 * time.Second
	for {
		a.connMu.Lock()
		err := a.connect()
		a.connMu.Unlock()
		if err == nil {
			break
		}
		a.setState(im.ChannelStateConnecting, fmt.Sprintf("connect failed: %v", err))
		logger.Errorf(ctx, "[WhatsApp] Connect failed for channel %s (retry in %s): %v", a.channelID, backoff, err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		if backoff *= 2; backoff > time.Minute {
			backoff = time.Minute
		}
	}

	<-ctx.Done()
	a.connMu.Lock()
	a.disconnect()
	a.connMu.Unlock()
}

// recoverOutdated handles events.ClientOutdated. whatsmeow stops reconnecting
// after this rejection, so adopt the latest published web version and connect
// once more. If no newer version is published the channel stays in the error
// state: retrying with the same version would only be rejected again.
func (a *Adapter) recoverOutdated() {
	if !a.recovering.CompareAndSwap(false, true) {
		return
	}
	defer a.recovering.Store(false)

	a.connMu.Lock()
	ctx := a.runCtx
	a.connMu.Unlock()
	if ctx == nil || ctx.Err() != nil {
		return
	}
	rejected := store.GetWAVersion()
	if !refreshWAVersion(ctx, true) {
		a.setState(im.ChannelStateError, fmt.Sprintf(
			"WhatsApp rejected client version %s as outdated and no newer web version was found; "+
				"upgrade the whatsmeow dependency", rejected))
		return
	}
	a.connMu.Lock()
	defer a.connMu.Unlock()
	if ctx.Err() != nil {
		return // run has disconnected for good; do not reopen the socket
	}
	a.disconnect()
	a.setState(im.ChannelStateConnecting, fmt.Sprintf(
		"client version %s was outdated; reconnecting as %s", rejected, store.GetWAVersion()))
	if err := a.connect(); err != nil {
		a.setState(im.ChannelStateError, fmt.Sprintf("reconnect after version update failed: %v", err))
		logger.Errorf(ctx, "[WhatsApp] Reconnect after version update failed for channel %s: %v", a.channelID, err)
	}
}

// makeEventHandler adapts whatsmeow events into the unified message handler.
func (a *Adapter) makeEventHandler(msgHandler func(context.Context, *im.IncomingMessage) error) func(evt any) {
	return func(evt any) {
		ctx := context.Background()
		a.trackConnState(evt)
		switch v := evt.(type) {
		case *events.ClientOutdated:
			// Off the event loop: recovery disconnects, which waits for it.
			go a.recoverOutdated()
		case *events.Message:
			incoming := a.parseMessage(ctx, v)
			if incoming == nil {
				return
			}
			// whatsmeow dispatches all events from one sequential loop; handle
			// the message in its own goroutine (like the WeChat long-poll path)
			// so a slow QA turn cannot stall receipts, app-state sync or
			// LoggedOut/StreamReplaced handling for this account.
			go func() {
				if err := msgHandler(ctx, incoming); err != nil {
					logger.Errorf(ctx, "[WhatsApp] Handle message failed for channel %s: %v", a.channelID, err)
				}
			}()
		case *events.Connected:
			logger.Infof(ctx, "[WhatsApp] Connected: channel=%s jid=%s", a.channelID, a.selfJIDString())
		case *events.LoggedOut:
			// The account was unlinked from the phone. Reconnecting is
			// pointless until an admin re-pairs the device via QR code.
			logger.Errorf(ctx, "[WhatsApp] Logged out (reason=%v) for channel %s: re-scan the QR code in channel settings", v.Reason, a.channelID)
			go a.client.Disconnect()
		case *events.StreamReplaced:
			// Another socket connected with the same session. Stop instead of
			// fighting over the connection (mirrors the conflict handling of
			// other WhatsApp Web clients).
			logger.Errorf(ctx, "[WhatsApp] Stream replaced by another client for channel %s; disconnecting", a.channelID)
			go a.client.Disconnect()
		}
	}
}

func (a *Adapter) selfJIDString() string {
	if id := a.client.Store.ID; id != nil {
		return id.String()
	}
	return ""
}

// isSelfJID reports whether j refers to the linked account, matching both the
// phone-number JID and the newer LID identity.
func (a *Adapter) isSelfJID(j types.JID) bool {
	if id := a.client.Store.ID; id != nil && j.User == id.User {
		return true
	}
	if lid := a.client.Store.LID; lid.User != "" && j.User == lid.User {
		return true
	}
	return false
}

// senderPhone resolves the sender's phone number, preferring the PN alias
// when the message arrived with a LID (hidden user) address. Some events
// (e.g. unavailable-message retries) carry a LID with no SenderAlt; fall
// back to the LID→PN mapping whatsmeow persists from history sync.
func (a *Adapter) senderPhone(ctx context.Context, info *types.MessageInfo) string {
	sender := info.Sender
	if sender.Server == types.HiddenUserServer {
		if info.SenderAlt.User != "" {
			sender = info.SenderAlt
		} else if pn, err := a.client.Store.LIDs.GetPNForLID(ctx, sender); err == nil && !pn.IsEmpty() {
			sender = pn
		}
	}
	return sender.User
}

func normalizePhone(s string) string {
	return strings.NewReplacer("+", "", " ", "", "-", "").Replace(strings.TrimSpace(s))
}

// parseAllowFrom parses the "allow_from" credential (comma-separated phone
// numbers, or "*" to allow everyone) into a lookup set.
func parseAllowFrom(raw string) map[string]bool {
	out := make(map[string]bool)
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if part == "*" {
			out["*"] = true
			continue
		}
		if n := normalizePhone(part); n != "" {
			out[n] = true
		}
	}
	return out
}

func (a *Adapter) dmAllowed(phone string) bool {
	return a.allowFrom["*"] || a.allowFrom[normalizePhone(phone)]
}

// parseMessage filters and converts a whatsmeow message event into the
// unified IncomingMessage. Returns nil for anything that must not reach QA.
func (a *Adapter) parseMessage(ctx context.Context, v *events.Message) *im.IncomingMessage {
	info := v.Info
	if info.IsFromMe || v.Message == nil {
		return nil
	}
	// Status updates, broadcast lists and channels (newsletters) are not chats.
	switch info.Chat.Server {
	case types.BroadcastServer, types.NewsletterServer:
		return nil
	}
	// Ignore history delivered on (re)connect, beyond a grace window for
	// genuine offline catch-up. Redis-side dedup also guards replays.
	if info.Timestamp.Before(a.startedAt.Add(-historyGrace)) {
		return nil
	}

	msg := v.Message
	text := extractText(msg)
	rawType := ""
	if text == "" {
		// Location pins carry no text; render the coordinates so the agent
		// can feed them straight into distance/nearest-store tools. Nor do
		// contact cards: render the name and the numbers on them.
		if text = locationText(msg); text != "" {
			rawType = "location"
		} else if text = contactText(msg); text != "" {
			rawType = "contact"
		}
	}
	image := msg.GetImageMessage()
	document := msg.GetDocumentMessage()
	audio := msg.GetAudioMessage()
	if text == "" && image == nil && document == nil && audio == nil {
		// Reactions, receipts, polls, calls, protocol messages, …
		return nil
	}

	isGroup := info.Chat.Server == types.GroupServer
	phone := a.senderPhone(ctx, &info)
	if isGroup {
		// Group messages only trigger the bot when it is @mentioned or the
		// quoted message is the bot's own reply, and only in the groups the
		// channel allows. The DM allowlist does not apply here.
		if !a.groupTriggered(msg) {
			return nil
		}
		if group := info.Chat.String(); !a.allowGroups.Allows(group) {
			if a.allowGroups.FirstRefusal(group) {
				logger.Warnf(ctx, "[WhatsApp] Group %s is not in allow_groups: the bot does not answer there "+
					"(add the ID to the channel's group allowlist to let it) channel=%s", group, a.channelID)
			}
			return nil
		}
	} else if !a.dmAllowed(phone) {
		if info.Sender.Server == types.HiddenUserServer && phone == info.Sender.User {
			// senderPhone could not resolve this LID to a phone number, so the
			// allowlist can never match. Fail closed, but loudly: a legitimate
			// sender is being rejected until the LID→PN mapping syncs
			// (allow_from="*" is the escape hatch).
			logger.Warnf(ctx, "[WhatsApp] DM from unresolved LID %s dropped (allow_from cannot match hidden-user addresses) channel=%s", phone, a.channelID)
		} else {
			logger.Debugf(ctx, "[WhatsApp] DM from %s dropped (not in allow_from) channel=%s", phone, a.channelID)
		}
		return nil
	}

	incoming := &im.IncomingMessage{
		Platform:    im.PlatformWhatsApp,
		MessageType: im.MessageTypeText,
		UserID:      phone,
		UserName:    info.PushName,
		ChatType:    im.ChatTypeDirect,
		Content:     text,
		MessageID:   string(info.ID),
		Extra: map[string]string{
			extraChatJID:   info.Chat.String(),
			extraSenderJID: info.Sender.String(),
		},
	}
	if rawType != "" {
		// The text was rendered here, not typed: the loop guard must not read
		// a one-tap share as an instant typed answer, nor the handoff trigger
		// a name in it as a keyword.
		incoming.Extra["raw_msgtype"] = rawType
	}
	if isGroup {
		incoming.ChatType = im.ChatTypeGroup
		incoming.ChatID = info.Chat.String()
		incoming.Content = a.stripSelfMentions(text)
	} else if info.Sender.Server == types.HiddenUserServer && phone == info.Sender.User {
		// No number came with it: UserID is the LID, which reads like a number
		// but is none, so the conversation has to keep the address itself.
		incoming.ReplyAddress = info.Sender.ToNonAD().String()
	}

	switch {
	case image != nil:
		incoming.MessageType = im.MessageTypeImage
		incoming.FileKey = mediaKey(&info)
		incoming.FileName = "photo.jpg"
		incoming.FileSize = int64(image.GetFileLength())
		a.media.put(incoming.FileKey, msg, incoming.FileName)
	case document != nil:
		incoming.MessageType = im.MessageTypeFile
		incoming.FileKey = mediaKey(&info)
		incoming.FileName = document.GetFileName()
		incoming.FileSize = int64(document.GetFileLength())
		a.media.put(incoming.FileKey, msg, incoming.FileName)
	case audio != nil:
		// Voice notes (PTT) and plain audio files both go through ASR.
		incoming.MessageType = im.MessageTypeVoice
		incoming.FileKey = mediaKey(&info)
		incoming.FileName = voiceFileName(audio.GetMimetype())
		incoming.FileSize = int64(audio.GetFileLength())
		a.media.put(incoming.FileKey, msg, incoming.FileName)
	}

	if quote := a.parseQuote(msg); quote != nil {
		incoming.Quote = quote
	}
	return incoming
}

// voiceFileName derives a file name from the audio mimetype. The extension is
// what the ASR endpoint uses to detect the container format, so it must match
// the actual payload; WhatsApp voice notes are "audio/ogg; codecs=opus".
func voiceFileName(mimetype string) string {
	mt := strings.ToLower(mimetype)
	if i := strings.IndexByte(mt, ';'); i >= 0 {
		mt = mt[:i]
	}
	switch strings.TrimSpace(mt) {
	case "audio/mpeg", "audio/mp3":
		return "voice.mp3"
	case "audio/mp4", "audio/m4a", "audio/x-m4a":
		return "voice.m4a"
	case "audio/wav", "audio/x-wav", "audio/wave":
		return "voice.wav"
	case "audio/aac":
		return "voice.aac"
	case "audio/flac", "audio/x-flac":
		return "voice.flac"
	case "audio/amr":
		return "voice.amr"
	default:
		return "voice.ogg"
	}
}

// locationText renders a shared location (pin or live location) as text.
// WhatsApp sends pins as LocationMessage with no conversation text, so
// without this they would be dropped as empty messages.
func locationText(msg *waE2E.Message) string {
	var lat, lng float64
	var name, address string
	switch {
	case msg.GetLocationMessage() != nil:
		loc := msg.GetLocationMessage()
		lat, lng = loc.GetDegreesLatitude(), loc.GetDegreesLongitude()
		name, address = loc.GetName(), loc.GetAddress()
	case msg.GetLiveLocationMessage() != nil:
		live := msg.GetLiveLocationMessage()
		lat, lng = live.GetDegreesLatitude(), live.GetDegreesLongitude()
	default:
		return ""
	}
	if lat == 0 && lng == 0 {
		return ""
	}
	text := fmt.Sprintf("Shared location: %.6f,%.6f", lat, lng)
	if name != "" {
		text += " (" + name
		if address != "" {
			text += ", " + address
		}
		text += ")"
	} else if address != "" {
		text += " (" + address + ")"
	}
	return text
}

// contactCardLabel starts each line of a rendered contact card. It says "name
// card" because "contact" is one of the words im tells English by: a card in a
// Malay chat would get the channel's own notices in English.
const contactCardLabel = "Shared name card: "

// contactText renders shared contact cards as text, a line for each with its
// name and phone numbers. WhatsApp sends them as vCards with no conversation
// text, so without this they would be dropped as empty messages and the agent
// would only see the "this one" typed after them.
func contactText(msg *waE2E.Message) string {
	cards := msg.GetContactsArrayMessage().GetContacts()
	if card := msg.GetContactMessage(); card != nil {
		cards = []*waE2E.ContactMessage{card}
	}
	var lines []string
	for _, card := range cards {
		var parts []string
		// The name is the sender's own wording: keep it on its line.
		if name := strings.Join(strings.Fields(card.GetDisplayName()), " "); name != "" {
			parts = append(parts, name)
		}
		parts = append(parts, vcardPhones(card.GetVcard())...)
		if len(parts) > 0 {
			lines = append(lines, contactCardLabel+strings.Join(parts, ", "))
		}
	}
	return strings.Join(lines, "\n")
}

// vcardUnfold joins the lines of a vCard that were folded: one that starts
// with a blank continues the line before it.
var vcardUnfold = strings.NewReplacer("\r\n ", "", "\r\n\t", "", "\n ", "", "\n\t", "")

// vcardPhones returns the phone numbers of a vCard as they are written on it.
// WhatsApp adds the international number of an account to its line
// ("item1.TEL;waid=60123456789:012-345 6789"): it follows where the written
// number is another, since a local one cannot be messaged as it stands.
func vcardPhones(vcard string) []string {
	var phones []string
	for _, line := range strings.Split(vcardUnfold.Replace(vcard), "\n") {
		property, value, _ := strings.Cut(line, ":")
		params := strings.Split(property, ";")
		if name := params[0][strings.LastIndexByte(params[0], '.')+1:]; !strings.EqualFold(name, "TEL") {
			continue
		}
		phone := strings.TrimPrefix(strings.TrimSpace(value), "tel:")
		for _, param := range params[1:] {
			key, id, _ := strings.Cut(param, "=")
			if !strings.EqualFold(key, "waid") || id == "" || id == phoneDigits(phone) {
				continue
			}
			if phone == "" {
				phone = "+" + id
			} else {
				phone += " (WhatsApp +" + id + ")"
			}
		}
		if phone != "" {
			phones = append(phones, phone)
		}
	}
	return phones
}

// phoneDigits returns the digits of a written phone number.
func phoneDigits(phone string) string {
	return strings.Map(func(r rune) rune {
		if r < '0' || r > '9' {
			return -1
		}
		return r
	}, phone)
}

// extractText pulls the text content (or media caption) out of a message.
func extractText(msg *waE2E.Message) string {
	switch {
	case msg.GetConversation() != "":
		return msg.GetConversation()
	case msg.GetExtendedTextMessage().GetText() != "":
		return msg.GetExtendedTextMessage().GetText()
	case msg.GetImageMessage().GetCaption() != "":
		return msg.GetImageMessage().GetCaption()
	case msg.GetVideoMessage().GetCaption() != "":
		return msg.GetVideoMessage().GetCaption()
	case msg.GetDocumentMessage().GetCaption() != "":
		return msg.GetDocumentMessage().GetCaption()
	}
	return ""
}

// extractContextInfo finds the ContextInfo on whichever sub-message carries it.
func extractContextInfo(msg *waE2E.Message) *waE2E.ContextInfo {
	if ci := msg.GetExtendedTextMessage().GetContextInfo(); ci != nil {
		return ci
	}
	if ci := msg.GetImageMessage().GetContextInfo(); ci != nil {
		return ci
	}
	if ci := msg.GetVideoMessage().GetContextInfo(); ci != nil {
		return ci
	}
	if ci := msg.GetDocumentMessage().GetContextInfo(); ci != nil {
		return ci
	}
	if ci := msg.GetContactMessage().GetContextInfo(); ci != nil {
		return ci
	}
	if ci := msg.GetContactsArrayMessage().GetContextInfo(); ci != nil {
		return ci
	}
	return nil
}

// groupTriggered reports whether a group message addresses the bot: either a
// native @mention of the linked account or a reply to one of its messages.
func (a *Adapter) groupTriggered(msg *waE2E.Message) bool {
	ci := extractContextInfo(msg)
	if ci == nil {
		return false
	}
	for _, mention := range ci.GetMentionedJID() {
		if j, err := types.ParseJID(mention); err == nil && a.isSelfJID(j) {
			return true
		}
	}
	if participant := ci.GetParticipant(); participant != "" && ci.GetStanzaID() != "" {
		if j, err := types.ParseJID(participant); err == nil && a.isSelfJID(j) {
			return true
		}
	}
	return false
}

// stripSelfMentions removes "@<own number>" tokens so the QA input reads like
// a plain question.
func (a *Adapter) stripSelfMentions(text string) string {
	if id := a.client.Store.ID; id != nil {
		text = strings.ReplaceAll(text, "@"+id.User, "")
	}
	if lid := a.client.Store.LID; lid.User != "" {
		text = strings.ReplaceAll(text, "@"+lid.User, "")
	}
	return strings.TrimSpace(text)
}

// parseQuote extracts the quoted/replied message, if any.
func (a *Adapter) parseQuote(msg *waE2E.Message) *im.QuotedMessage {
	ci := extractContextInfo(msg)
	if ci == nil || ci.GetStanzaID() == "" || ci.GetQuotedMessage() == nil {
		return nil
	}
	quoted := ci.GetQuotedMessage()
	quote := &im.QuotedMessage{
		MessageID: ci.GetStanzaID(),
		Content:   extractText(quoted),
		SenderID:  ci.GetParticipant(),
	}
	if j, err := types.ParseJID(ci.GetParticipant()); err == nil {
		quote.IsBotMessage = a.isSelfJID(j)
	}
	if quote.Content == "" {
		quote.Content = contactText(quoted)
	}
	if quote.Content == "" {
		switch {
		case quoted.GetImageMessage() != nil:
			quote.NonTextType = "image"
		case quoted.GetVideoMessage() != nil:
			quote.NonTextType = "video"
		case quoted.GetDocumentMessage() != nil:
			quote.NonTextType = "file"
		case quoted.GetAudioMessage() != nil:
			quote.NonTextType = "audio"
		}
	}
	return quote
}

// ── Send reply ──

func (a *Adapter) SendReply(ctx context.Context, incoming *im.IncomingMessage, reply *im.ReplyMessage) error {
	chatJID, err := a.replyTarget(ctx, incoming)
	if err != nil {
		return err
	}

	text := im.FormatIMDisplayContent(reply.Content, im.StreamDisplayFinal)
	segments := splitMessage(toWhatsAppMarkup(text), maxSegmentRunes)
	if len(segments) == 0 && len(reply.Attachments) == 0 {
		return nil
	}

	// Best-effort typing indicator; failures must not block the reply.
	if err := a.client.SendChatPresence(ctx, chatJID, types.ChatPresenceComposing, types.ChatPresenceMediaText); err != nil {
		logger.Debugf(ctx, "[WhatsApp] typing indicator failed: %v", err)
	}
	defer func() {
		_ = a.client.SendChatPresence(ctx, chatJID, types.ChatPresencePaused, types.ChatPresenceMediaText)
	}()

	for i, segment := range segments {
		var msg *waE2E.Message
		if i == 0 && incoming.ChatType == im.ChatTypeGroup {
			// Quote the triggering message so the reply is legible in a busy group.
			msg = a.buildQuotedReply(segment, incoming)
		} else {
			msg = &waE2E.Message{Conversation: proto.String(segment)}
		}
		if _, err := a.client.SendMessage(ctx, chatJID, msg); err != nil {
			return segmentSendError(i, len(segments), err)
		}
	}

	// Media travels after the text so the conversation reads in the order the
	// operator composed it. A mid-list failure aborts (mirroring segment
	// sends); the caller treats the whole reply as undelivered.
	for i, att := range reply.Attachments {
		if err := a.sendMediaAttachment(ctx, chatJID, att); err != nil {
			return fmt.Errorf("whatsapp send attachment %d/%d: %w", i+1, len(reply.Attachments), err)
		}
	}
	return nil
}

// sendMediaAttachment uploads one media payload to WhatsApp's media servers
// and sends it as an image or document message, copying the upload envelope
// into the message per the whatsmeow contract.
func (a *Adapter) sendMediaAttachment(ctx context.Context, chatJID types.JID, att *im.ReplyAttachment) error {
	if att == nil || len(att.Data) == 0 {
		return fmt.Errorf("empty attachment payload")
	}
	if att.Kind == im.MessageTypeImage {
		resp, err := a.client.Upload(ctx, att.Data, whatsmeow.MediaImage)
		if err != nil {
			return fmt.Errorf("upload image: %w", err)
		}
		_, err = a.client.SendMessage(ctx, chatJID, &waE2E.Message{ImageMessage: &waE2E.ImageMessage{
			Mimetype:      proto.String(att.MimeType),
			URL:           &resp.URL,
			DirectPath:    &resp.DirectPath,
			MediaKey:      resp.MediaKey,
			FileEncSHA256: resp.FileEncSHA256,
			FileSHA256:    resp.FileSHA256,
			FileLength:    &resp.FileLength,
		}})
		return err
	}
	resp, err := a.client.Upload(ctx, att.Data, whatsmeow.MediaDocument)
	if err != nil {
		return fmt.Errorf("upload document: %w", err)
	}
	_, err = a.client.SendMessage(ctx, chatJID, &waE2E.Message{DocumentMessage: &waE2E.DocumentMessage{
		FileName:      proto.String(att.FileName),
		Title:         proto.String(att.FileName),
		Mimetype:      proto.String(att.MimeType),
		URL:           &resp.URL,
		DirectPath:    &resp.DirectPath,
		MediaKey:      resp.MediaKey,
		FileEncSHA256: resp.FileEncSHA256,
		FileSHA256:    resp.FileSHA256,
		FileLength:    &resp.FileLength,
	}})
	return err
}

// replyTarget resolves the chat JID to reply to. The full JID travels in
// Extra because IncomingMessage.UserID only holds the bare phone number. A
// reply without a live message has no Extra: it goes to the address the
// conversation kept (ReplyAddress), or to the one directJID makes of UserID.
func (a *Adapter) replyTarget(ctx context.Context, incoming *im.IncomingMessage) (types.JID, error) {
	if raw := incoming.Extra[extraChatJID]; raw != "" {
		return types.ParseJID(raw)
	}
	if incoming.ChatType == im.ChatTypeGroup && incoming.ChatID != "" {
		return types.ParseJID(incoming.ChatID)
	}
	if incoming.ReplyAddress != "" {
		return types.ParseJID(incoming.ReplyAddress)
	}
	if incoming.UserID != "" {
		return a.directJID(ctx, incoming.UserID), nil
	}
	return types.JID{}, fmt.Errorf("no reply target on incoming message")
}

// directJID is the address of the direct chat with user, the bare digits a
// conversation is keyed by: a phone number, or the LID of someone whose number
// WhatsApp did not give (senderPhone). Conversations from before ReplyAddress
// was kept say nothing of which it is; whatsmeow's own store does.
func (a *Adapter) directJID(ctx context.Context, user string) types.JID {
	if a.isHiddenUser != nil && a.isHiddenUser(ctx, user) {
		return types.NewJID(user, types.HiddenUserServer)
	}
	return types.NewJID(user, types.DefaultUserServer)
}

// knownHiddenUser reports whether user is a LID this account has talked to.
// Digits whatsmeow knows as a phone number are one. Otherwise a message from a
// LID leaves an encryption session and a contact under the LID's own address,
// which a phone number never has. When the store cannot tell, it is a number,
// as every conversation was taken to be before.
func (a *Adapter) knownHiddenUser(ctx context.Context, user string) bool {
	if a.client == nil || a.client.Store == nil {
		return false
	}
	st := a.client.Store
	if st.LIDs != nil {
		if lid, err := st.LIDs.GetLIDForPN(ctx, types.NewJID(user, types.DefaultUserServer)); err == nil && !lid.IsEmpty() {
			return false
		}
	}
	hidden := types.NewJID(user, types.HiddenUserServer)
	if st.Sessions != nil {
		if found, err := st.Sessions.HasSession(ctx, hidden.SignalAddress().String()); err == nil && found {
			return true
		}
	}
	if st.Contacts != nil {
		if contact, err := st.Contacts.GetContact(ctx, hidden); err == nil && contact.Found {
			return true
		}
	}
	return false
}

// segmentSendError wraps a failed segment send, marking the failures after
// which WhatsApp may hold some of the reply anyway. Either earlier segments
// went out, or this one was sent and its acknowledgement never came. A caller that must
// never send twice (an outbound opening) keeps such a send in doubt instead of
// retrying it.
func segmentSendError(i, total int, err error) error {
	err = fmt.Errorf("whatsapp send segment %d/%d: %w", i+1, total, err)
	if i > 0 || errors.Is(err, whatsmeow.ErrMessageTimedOut) {
		return fmt.Errorf("%w: %w", im.ErrDeliveryUncertain, err)
	}
	return err
}

// ── Outbound ──

// ResolveOutboundPeer implements im.OutboundResolver.
//
// Inbound direct messages name the peer by the user part of their phone-number
// JID (senderPhone), so that is the conversation key. The number WhatsApp
// returns wins over the typed one, because the person's replies carry it. The
// lookup asks with LID addressing and whatsmeow stores the LID-to-number
// mapping it gets back, which is what lets senderPhone turn a reply arriving
// from the person's LID into this same number.
//
// phone may also be the LID of someone who wrote without a number: their
// conversation is keyed by it, and a follow-up goes to that chat. There is no
// number to look up then.
func (a *Adapter) ResolveOutboundPeer(ctx context.Context, phone string, check bool) (*im.OutboundPeer, error) {
	user := phone
	address := a.directJID(ctx, phone)
	if check && address.Server == types.DefaultUserServer {
		found, err := a.lookupNumber(ctx, phone)
		if err != nil {
			return nil, err
		}
		user = found
		address = types.NewJID(user, types.DefaultUserServer)
	}
	if !a.dmAllowed(user) {
		// parseMessage would drop the reply.
		return nil, im.ErrOutboundPeerNotAllowed
	}
	return &im.OutboundPeer{UserID: user, Address: address.String()}, nil
}

// lookupNumber asks WhatsApp whether phone is registered and returns the user
// part of its phone-number JID.
func (a *Adapter) lookupNumber(ctx context.Context, phone string) (string, error) {
	results, err := a.isOnWhatsApp(ctx, []string{"+" + phone})
	if err != nil {
		return "", fmt.Errorf("whatsapp number lookup: %w", err)
	}
	for _, r := range results {
		if !r.IsIn {
			continue
		}
		switch {
		case r.PhoneNumber.Server == types.DefaultUserServer && r.PhoneNumber.User != "":
			return r.PhoneNumber.User, nil
		case r.JID.Server == types.DefaultUserServer && r.JID.User != "":
			return r.JID.User, nil
		default:
			// Registered, but answered with a LID only. Keep the typed number.
			return phone, nil
		}
	}
	return "", im.ErrOutboundNotOnPlatform
}

func (a *Adapter) buildQuotedReply(segment string, incoming *im.IncomingMessage) *waE2E.Message {
	senderJID := incoming.Extra[extraSenderJID]
	if incoming.MessageID == "" || senderJID == "" {
		return &waE2E.Message{Conversation: proto.String(segment)}
	}
	preview := incoming.Content
	if runes := []rune(preview); len(runes) > quotePreviewLimit {
		preview = string(runes[:quotePreviewLimit]) + "…"
	}
	return &waE2E.Message{
		ExtendedTextMessage: &waE2E.ExtendedTextMessage{
			Text: proto.String(segment),
			ContextInfo: &waE2E.ContextInfo{
				StanzaID:      proto.String(incoming.MessageID),
				Participant:   proto.String(senderJID),
				QuotedMessage: &waE2E.Message{Conversation: proto.String(preview)},
			},
		},
	}
}

// ── FileDownloader ──

// maxDownloadBytes caps the bytes actually fetched for one attachment. The
// FileLength the caller pre-checks comes from the sender-controlled protobuf,
// so the real payload can be arbitrarily large regardless of that check; the
// cap must be enforced on the stream itself. Slightly above the service-side
// limit to leave room for encryption overhead (padding + MAC).
const maxDownloadBytes = im.MaxIMAttachmentBytes + 1024

var errMediaTooLarge = fmt.Errorf("whatsapp media exceeds the %d MiB attachment limit", im.MaxIMAttachmentBytes>>20)

func (a *Adapter) DownloadFile(ctx context.Context, msg *im.IncomingMessage) (io.ReadCloser, string, error) {
	if msg.FileKey == "" {
		return nil, "", fmt.Errorf("file_key is required")
	}
	cached, ok := a.media.get(msg.FileKey)
	if !ok {
		return nil, "", fmt.Errorf("media for message %s is no longer available (cache expired)", msg.FileKey)
	}
	downloadable := downloadableFrom(cached.msg)
	if downloadable == nil {
		return nil, "", fmt.Errorf("message %s has no downloadable media", msg.FileKey)
	}
	// Stream to a size-capped temp file instead of buffering in memory: the
	// in-memory DownloadAny would allocate the full (untrusted) payload before
	// the caller's LimitReader could see a single byte.
	tmp, err := os.CreateTemp("", "weknora-wa-media-*")
	if err != nil {
		return nil, "", fmt.Errorf("create temp file for whatsapp media: %w", err)
	}
	if err := a.client.DownloadToFile(ctx, downloadable, &limitedFile{File: tmp, limit: maxDownloadBytes}); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		if strings.Contains(err.Error(), errMediaTooLarge.Error()) {
			return nil, "", errMediaTooLarge
		}
		return nil, "", fmt.Errorf("download whatsapp media: %w", err)
	}
	if _, err := tmp.Seek(0, io.SeekStart); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return nil, "", fmt.Errorf("rewind whatsapp media file: %w", err)
	}
	name := msg.FileName
	if name == "" {
		name = cached.fileName
	}
	return &tempFileReadCloser{File: tmp}, name, nil
}

// downloadableFrom picks the downloadable part out of a cached message,
// mirroring the order whatsmeow's DownloadAny uses.
func downloadableFrom(msg *waE2E.Message) whatsmeow.DownloadableMessage {
	if msg == nil {
		return nil
	}
	switch {
	case msg.GetImageMessage() != nil:
		return msg.GetImageMessage()
	case msg.GetDocumentMessage() != nil:
		return msg.GetDocumentMessage()
	case msg.GetVideoMessage() != nil:
		return msg.GetVideoMessage()
	case msg.GetAudioMessage() != nil:
		return msg.GetAudioMessage()
	case msg.GetStickerMessage() != nil:
		return msg.GetStickerMessage()
	}
	return nil
}

// limitedFile hard-caps how many bytes whatsmeow may write while downloading,
// aborting oversized transfers instead of filling the disk.
type limitedFile struct {
	*os.File
	limit int64
}

func (f *limitedFile) Write(p []byte) (int, error) {
	pos, err := f.File.Seek(0, io.SeekCurrent)
	if err != nil {
		return 0, err
	}
	if pos+int64(len(p)) > f.limit {
		return 0, errMediaTooLarge
	}
	return f.File.Write(p)
}

func (f *limitedFile) WriteAt(p []byte, off int64) (int, error) {
	if off+int64(len(p)) > f.limit {
		return 0, errMediaTooLarge
	}
	return f.File.WriteAt(p, off)
}

// ReadFrom shadows the embedded *os.File's ReadFrom. whatsmeow streams the
// ciphertext with io.Copy, which prefers a destination's ReadFrom over its
// Write — through the promoted os.File method every byte would have landed on
// disk without ever touching the cap above.
func (f *limitedFile) ReadFrom(r io.Reader) (int64, error) {
	return io.Copy(writerOnly{f}, r)
}

// writerOnly exposes just Write so io.Copy cannot find a ReadFrom on it.
type writerOnly struct{ io.Writer }

// tempFileReadCloser deletes the backing temp file on Close.
type tempFileReadCloser struct {
	*os.File
}

func (t *tempFileReadCloser) Close() error {
	err := t.File.Close()
	if rmErr := os.Remove(t.File.Name()); rmErr != nil && err == nil {
		err = rmErr
	}
	return err
}

// ── media cache ──

// mediaKey scopes a media-cache entry by chat and sender: the stanza ID alone
// is chosen by the sending client, so another participant could reuse a
// victim's ID and hijack the cache entry between receipt and download.
func mediaKey(info *types.MessageInfo) string {
	return info.Chat.String() + "|" + info.Sender.String() + "|" + string(info.ID)
}

// mediaCache keeps recently received media messages so DownloadFile can
// decrypt them (WhatsApp media requires the message's own media key).
type cachedMedia struct {
	msg      *waE2E.Message
	fileName string
	addedAt  time.Time
}

type mediaCache struct {
	mu      sync.Mutex
	entries map[string]cachedMedia
}

func newMediaCache() *mediaCache {
	return &mediaCache{entries: make(map[string]cachedMedia)}
}

func (c *mediaCache) put(id string, msg *waE2E.Message, fileName string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entries[id] = cachedMedia{msg: msg, fileName: fileName, addedAt: time.Now()}
}

func (c *mediaCache) get(id string) (cachedMedia, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.entries[id]
	return entry, ok
}

// reap evicts expired entries until ctx is cancelled.
func (c *mediaCache) reap(ctx context.Context) {
	ticker := time.NewTicker(5 * time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			cutoff := time.Now().Add(-mediaCacheTTL)
			c.mu.Lock()
			for id, entry := range c.entries {
				if entry.addedAt.Before(cutoff) {
					delete(c.entries, id)
				}
			}
			c.mu.Unlock()
		}
	}
}
