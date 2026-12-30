package im

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/ratelimit"
	"github.com/Tencent/WeKnora/internal/types"
)

type loopClock struct{ t time.Time }

func (c *loopClock) now() time.Time          { return c.t }
func (c *loopClock) advance(d time.Duration) { c.t = c.t.Add(d) }

// newLoopClock starts at the real time: pauses land on conversation rows the
// takeover gate checks against the wall clock.
func newLoopClock() *loopClock {
	return &loopClock{t: time.Now().UTC().Truncate(time.Second)}
}

func loopMsg(text string) *IncomingMessage {
	return &IncomingMessage{Platform: "whatsapp", UserID: "60123456789", MessageType: MessageTypeText, Content: text}
}

func TestIsNoReplyAnswer(t *testing.T) {
	for answer, want := range map[string]bool{
		"[NO_REPLY]":                 true,
		"  [NO_REPLY]\n":             true,
		"`[NO_REPLY]`":               true,
		"[no_reply]":                 true,
		"Noted. [NO_REPLY]":          true,
		"":                           false,
		"No reply needed here":       false,
		"Hi there 👋 How can I help?": false,
	} {
		if got := isNoReplyAnswer(answer); got != want {
			t.Errorf("isNoReplyAnswer(%q) = %v, want %v", answer, got, want)
		}
	}
}

// Another bot answers every reply of ours with a long text a second after it
// lands: the fourth such answer in a row trips the guard.
func TestLoopGuardTripsOnMachineSpeedReplies(t *testing.T) {
	clk := newLoopClock()
	g := newLoopGuard(clk.now)
	const key = "session-bot"
	var signal string
	for i := 0; i < 5; i++ {
		msg := loopMsg(fmt.Sprintf("Thank you for contacting us, case %c. A virtual assistant will reply shortly, please choose an option.", 'A'+i))
		signal = g.observeInbound(key, msg)
		if i < 4 && signal != "" {
			t.Fatalf("tripped at message %d with %q, want 4 machine-speed answers first", i+1, signal)
		}
		clk.advance(6 * time.Second) // our model answers
		g.noteReplySent(key, msg)
		clk.advance(time.Second) // theirs fires back
	}
	if signal != LoopSignalFastReplies {
		t.Fatalf("signal = %q, want %q", signal, LoopSignalFastReplies)
	}
}

// The real 2026-11-27 conversation with a payment provider's staff: short
// texts, messages fired while the bot was still answering, photos. A person,
// however impatient, must never trip the guard.
func TestLoopGuardIgnoresImpatientHuman(t *testing.T) {
	clk := newLoopClock()
	g := newLoopGuard(clk.now)
	const key = "session-human"
	start := clk.t
	at := func(sec float64) { clk.t = start.Add(time.Duration(sec * float64(time.Second))) }
	in := func(sec float64, text string, kind MessageType) *IncomingMessage {
		at(sec)
		m := &IncomingMessage{Platform: "whatsapp", UserID: "60330", MessageType: kind, Content: text}
		if s := g.observeInbound(key, m); s != "" {
			t.Fatalf("human message %q at %.1fs tripped %q", text, sec, s)
		}
		return m
	}
	reply := func(sec float64, m *IncomingMessage) { at(sec); g.noteReplySent(key, m) }

	hi := in(0, "Hi", MessageTypeText)
	reply(5.8, hi)
	req := in(258, "Please provide soundbox serial number, merchant details and my outlet screenshot\n\n"+
		"Merchant Details\nTNG E-WALLET>MY BUSINESS>DASHBOARD>ACCOUNT (screenshot this page)", MessageTypeText)
	reply(265.5, req)
	m := in(2945, "kindly provide this detail", MessageTypeText)
	reply(2953, m)
	m = in(2957, "follow on the step", MessageTypeText)
	reply(2965, m)
	m = in(2995, "soundbox activation page", MessageTypeImage)
	reply(3002, m)
	m = in(3011, "merchant detail", MessageTypeImage)
	reply(3018, m)
	m = in(3026, "we need in screenshot", MessageTypeText)
	reply(3033, m)
	login := in(3038, "kindly login as business owner", MessageTypeText)
	shot := in(3041, "and screenshot", MessageTypeText) // before our reply to the previous one
	reply(3044, login)
	without := in(3044.5, "without the screenshot", MessageTypeText) // a reply is still pending
	reply(3047, shot)
	reply(3050, without)
	m = in(3050.2, "we unable to verify", MessageTypeText)
	reply(3056, m)
	m = in(3077, "please follow on the step given", MessageTypeText)
	reply(3084, m)
	m = in(3432, "Has to be BUSINESS OWNER", MessageTypeImage)
	reply(3438, m)
	m = in(3480, `I sent you a file: "photo.jpg". Please confirm you received it and let me know how you can help.`, MessageTypeImage)
	reply(3486, m)
}

func TestLoopGuardRepeatedText(t *testing.T) {
	clk := newLoopClock()
	g := newLoopGuard(clk.now)
	// Photos without captions all carry the same generated stand-in: never a loop.
	for i := 0; i < 6; i++ {
		clk.advance(2 * time.Minute)
		photo := &IncomingMessage{MessageType: MessageTypeImage, Content: `I sent you a file: "photo.jpg". Please confirm you received it.`}
		if s := g.observeInbound("session-photos", photo); s != "" {
			t.Fatalf("photo %d tripped %q", i+1, s)
		}
	}
	// The same automated text (only the ticket number changes), at a human pace.
	var signal string
	for i := 0; i < 4; i++ {
		clk.advance(2 * time.Minute)
		signal = g.observeInbound("session-repeat", loopMsg(fmt.Sprintf("Your ticket #%d has been received. Our team will contact you soon.", 1000+i)))
		if i < 3 && signal != "" {
			t.Fatalf("tripped at repeat %d with %q", i+1, signal)
		}
	}
	if signal != LoopSignalRepeatedText {
		t.Fatalf("signal = %q, want %q", signal, LoopSignalRepeatedText)
	}
}

func TestLoopGuardVolumeCaps(t *testing.T) {
	clk := newLoopClock()
	g := newLoopGuard(clk.now)
	var signal string
	for i := 1; i <= loopBurstTrip; i++ {
		signal = g.observeInbound("session-burst", loopMsg(fmt.Sprintf("question %c%c about the menu", 'a'+i%26, 'a'+i/26)))
		if i < loopBurstTrip && signal != "" {
			t.Fatalf("burst tripped at message %d with %q", i, signal)
		}
		clk.advance(time.Minute)
	}
	if signal != LoopSignalBurst {
		t.Fatalf("burst signal = %q, want %q", signal, LoopSignalBurst)
	}

	// Two minutes apart never fills the half-hour window, but the day fills up.
	for i := 1; i <= loopDailyTrip; i++ {
		signal = g.observeInbound("session-daily", loopMsg(fmt.Sprintf("question %c%c about the menu", 'a'+i%26, 'a'+i/26)))
		if i < loopDailyTrip && signal != "" {
			t.Fatalf("daily cap tripped at message %d with %q", i, signal)
		}
		clk.advance(2 * time.Minute)
	}
	if signal != LoopSignalDailyVolume {
		t.Fatalf("daily signal = %q, want %q", signal, LoopSignalDailyVolume)
	}
}

// When our bot decides not to reply ([NO_REPLY]), the next message from the
// other side is no longer an answer to us: the streak starts over.
func TestLoopGuardSilenceResetsStreak(t *testing.T) {
	clk := newLoopClock()
	g := newLoopGuard(clk.now)
	const key = "session-quiet"
	for i := 0; i < 4; i++ {
		msg := loopMsg(fmt.Sprintf("Automated notice %c: we have received your message and will respond during business hours.", 'A'+i))
		if s := g.observeInbound(key, msg); s != "" {
			t.Fatalf("message %d tripped %q", i+1, s)
		}
		clk.advance(6 * time.Second)
		if i < 3 {
			g.noteReplySent(key, msg) // the fourth gets no reply
		}
		clk.advance(time.Second)
	}
	if s := g.observeInbound(key, loopMsg("Automated notice E: we have received your message and will respond soon.")); s != "" {
		t.Fatalf("message after a silent turn tripped %q", s)
	}
	if c := g.convs[key]; c.fastStreak != 0 {
		t.Fatalf("fast streak after a silent turn = %d, want 0", c.fastStreak)
	}
}

// A shared location or contact card renders as long text but is one tap: a
// guest sharing them right after our replies is not typing at machine speed,
// and the same one sent again is not a repeated automated text.
func TestLoopGuardOneTapSharesAreNotTyping(t *testing.T) {
	for raw, content := range map[string]string{
		"location": "Shared location: 3.210561,101.651756 (Laman Rimbunan, Kepong, Kuala Lumpur)",
		"contact":  "Shared name card: Aisyah Kedai Kopi Kepong, +60 12-345 6789, 03-1234 5678",
	} {
		t.Run(raw, func(t *testing.T) {
			clk := newLoopClock()
			g := newLoopGuard(clk.now)
			const key = "session-shares"
			for i := 0; i < 6; i++ {
				share := &IncomingMessage{
					Platform: "whatsapp", MessageType: MessageTypeText,
					Content: content,
					Extra:   map[string]string{"raw_msgtype": raw},
				}
				if s := g.observeInbound(key, share); s != "" {
					t.Fatalf("share %d tripped %q", i+1, s)
				}
				clk.advance(6 * time.Second)
				g.noteReplySent(key, share)
				clk.advance(time.Second)
			}
		})
	}
}

func TestLoopGuardSweepsIdleConversationsAndNotices(t *testing.T) {
	clk := newLoopClock()
	g := newLoopGuard(clk.now)
	g.observeInbound("session-old", loopMsg("hello there, any pizza?"))
	g.trip("session-tripped", "ratelimit:b")
	if !g.allowNotice("ratelimit:a", time.Minute) || g.allowNotice("ratelimit:a", time.Minute) {
		t.Fatal("allowNotice must allow once per interval")
	}
	clk.advance(time.Minute + time.Second)
	if !g.allowNotice("ratelimit:a", time.Minute) {
		t.Fatal("allowNotice must allow again after the interval")
	}
	clk.advance(25 * time.Hour)
	g.observeInbound("session-new", loopMsg("hello there, any pizza?"))
	if _, ok := g.convs["session-old"]; ok || len(g.convs) != 1 {
		t.Fatalf("idle conversation not swept: %v", reflect.ValueOf(g.convs).MapKeys())
	}
	if len(g.notices) != 0 {
		t.Fatalf("stale notices not swept: %v", g.notices)
	}
	if len(g.pauses) != 0 || len(g.mutes) != 0 || len(g.strikes) != 0 {
		t.Fatalf("ended pause not swept: pauses=%d mutes=%d strikes=%d", len(g.pauses), len(g.mutes), len(g.strikes))
	}
}

// Each trip within a day pauses for longer, and only the last step never lifts
// early; a day after its last trip the peer starts over.
func TestLoopGuardPauseEscalates(t *testing.T) {
	clk := newLoopClock()
	g := newLoopGuard(clk.now)
	want := []struct {
		pause   time.Duration
		canLift bool
	}{
		{30 * time.Minute, true}, {2 * time.Hour, true}, {12 * time.Hour, false}, {12 * time.Hour, false},
	}
	for i, w := range want {
		tr := g.trip("session-x", "")
		if tr.pause != w.pause || tr.canLift != w.canLift || tr.strike != i+1 || !tr.until.Equal(clk.t.Add(w.pause)) {
			t.Fatalf("trip %d = %+v, want a %v pause (lifts early: %v)", i+1, tr, w.pause, w.canLift)
		}
		clk.advance(tr.pause)
	}
	clk.advance(loopStrikeWindow)
	if tr := g.trip("session-x", ""); tr.strike != 1 || tr.pause != loopPauseSteps[0] || !tr.canLift {
		t.Fatalf("trip a day later = %+v, want a fresh first step", tr)
	}
}

// While paused, the peer writing again after a quiet spell lifts the pause —
// not mid-burst, not with a text it already sent, not with nothing in it, not
// once the row carries another takeover, not after the pause ended, and never
// on the last step.
func TestLoopGuardLiftPause(t *testing.T) {
	clk := newLoopClock()
	g := newLoopGuard(clk.now)
	const intro = "Hello! I am the virtual assistant of Example Sdn Bhd. How may I help you today?"
	person := func() *IncomingMessage { return loopMsg("hi, sorry, I'm the staff here. who is this?") }
	pause := func(key string) time.Time {
		g.observeInbound(key, loopMsg(intro))
		return g.trip(key, "").until
	}

	row := pause("session-a")
	clk.advance(20 * time.Second)
	if g.liftPause("session-a", loopMsg("Hello? Is anyone there? I want to ask about the soundbox."), &row) {
		t.Fatal("lifted mid-burst")
	}
	clk.advance(2 * time.Minute)
	if g.liftPause("session-a", loopMsg(intro), &row) {
		t.Fatal("lifted on a text the peer already sent")
	}
	clk.advance(2 * time.Minute)
	if g.liftPause("session-a", &IncomingMessage{MessageType: MessageTypeFile}, &row) {
		t.Fatal("lifted on a message with nothing in it")
	}
	clk.advance(2 * time.Minute)
	if !g.liftPause("session-a", person(), &row) {
		t.Fatal("a new message after a quiet spell must lift the pause")
	}

	row = pause("session-voice")
	clk.advance(3 * time.Minute)
	if !g.liftPause("session-voice", &IncomingMessage{MessageType: MessageTypeVoice}, &row) {
		t.Fatal("a voice note after a quiet spell must lift the pause")
	}

	row = pause("session-moved")
	clk.advance(3 * time.Minute)
	moved := row.Add(time.Hour)
	if g.liftPause("session-moved", person(), &moved) {
		t.Fatal("lifted a takeover that is no longer the guard's")
	}
	if _, ok := g.pauses["session-moved"]; ok {
		t.Fatal("a pause the row no longer carries must be dropped")
	}

	row = pause("session-operator")
	g.endPause("session-operator", false)
	clk.advance(3 * time.Minute)
	if g.liftPause("session-operator", person(), &row) {
		t.Fatal("lifted after an operator took the conversation")
	}

	var last loopTrip
	for i := 0; i < len(loopPauseSteps); i++ {
		last = g.trip("session-last", "")
	}
	clk.advance(5 * time.Minute)
	if g.liftPause("session-last", person(), &last.until) {
		t.Fatal("the last step must not lift early")
	}

	row = pause("session-over")
	clk.t = row
	if g.liftPause("session-over", person(), &row) {
		t.Fatal("lifted a pause that already ended")
	}
	if _, ok := g.pauses["session-over"]; ok {
		t.Fatal("an ended pause must be dropped")
	}
}

// A pause mutes the peer's canned notices; ending it unmutes them, and an
// operator handing back to the bot clears the peer's strikes.
func TestLoopGuardEndPause(t *testing.T) {
	clk := newLoopClock()
	g := newLoopGuard(clk.now)
	g.trip("session-e", "ratelimit:e")
	if g.allowNotice("ratelimit:e", time.Minute) {
		t.Fatal("a paused peer must not get canned notices")
	}
	g.endPause("session-e", false)
	if !g.allowNotice("ratelimit:e", time.Minute) {
		t.Fatal("ending the pause must unmute the peer's notices")
	}
	if _, ok := g.strikes["session-e"]; !ok {
		t.Fatal("an operator taking over keeps the peer's strikes")
	}
	g.endPause("session-e", true)
	if _, ok := g.strikes["session-e"]; ok {
		t.Fatal("handing back to the bot must clear the peer's strikes")
	}
}

// After a trip the peer is on probation: two machine-speed answers in a row
// trip again instead of four; a day after its last trip, four again.
func TestLoopGuardProbation(t *testing.T) {
	clk := newLoopClock()
	g := newLoopGuard(clk.now)
	const key = "session-probation"
	answeredBeforeTrip := func() int {
		t.Helper()
		for i := 0; i < 10; i++ {
			msg := loopMsg(fmt.Sprintf("Thank you for your message, reference %c! Our virtual assistant is happy to help you.", 'A'+i))
			if s := g.observeInbound(key, msg); s != "" {
				if s != LoopSignalFastReplies {
					t.Fatalf("signal = %q, want %q", s, LoopSignalFastReplies)
				}
				return i
			}
			clk.advance(6 * time.Second)
			g.noteReplySent(key, msg)
			clk.advance(time.Second)
		}
		t.Fatal("machine-speed exchange never tripped")
		return 0
	}
	if n := answeredBeforeTrip(); n != loopFastStreakTrip {
		t.Fatalf("first trip after %d answers, want %d", n, loopFastStreakTrip)
	}
	g.trip(key, "")
	if n := answeredBeforeTrip(); n != loopProbationFastTrip {
		t.Fatalf("on probation: tripped after %d answers, want %d", n, loopProbationFastTrip)
	}
	g.trip(key, "")
	clk.advance(loopStrikeWindow + time.Minute)
	if n := answeredBeforeTrip(); n != loopFastStreakTrip {
		t.Fatalf("a day later: tripped after %d answers, want %d", n, loopFastStreakTrip)
	}
}

func TestFormatLoopPause(t *testing.T) {
	for minutes, want := range map[int]string{30: "30 分钟", 120: "2 小时", 720: "12 小时", 90: "1 小时 30 分钟"} {
		if got := formatLoopPause(minutes); got != want {
			t.Errorf("formatLoopPause(%d) = %q, want %q", minutes, got, want)
		}
	}
}

// The gate pauses the conversation like a takeover — bounded human mode, the
// message recorded for the console — sends nothing to the peer, and notifies
// operators through the channel's handoff webhook.
func TestLoopGuardGatePausesSilently(t *testing.T) {
	svc, adapter, msgSvc, channel := newManualReplyFixture(t)
	rec, srv := newHandoffWebhookRecorder()
	defer srv.Close()
	setHandoffConfig(t, svc, channel, `{"webhook_url":"`+srv.URL+`","webhook_format":"generic"}`)
	clk := newLoopClock()
	svc.loopGuard = newLoopGuard(clk.now)

	cs := &ChannelSession{
		Platform: "whatsapp", UserID: "60330000000",
		SessionID: "session-loop", TenantID: 1, AgentID: channel.AgentID, IMChannelID: channel.ID,
	}
	createManualReplySession(t, svc.db, cs)
	session := &types.Session{ID: cs.SessionID, TenantID: 1}
	ctx := context.Background()

	var last *IncomingMessage
	paused := false
	for i := 0; i < 5 && !paused; i++ {
		last = loopMsg(fmt.Sprintf("Hello! I am the virtual assistant of Example Sdn Bhd, ticket %c. How may I help you today?", 'A'+i))
		last.UserID = cs.UserID
		paused = svc.loopGuardGate(ctx, channel, cs, session, last)
		clk.advance(5 * time.Second)
		svc.loops().noteReplySent(session.ID, last)
		clk.advance(time.Second)
	}
	if !paused {
		t.Fatal("machine-speed exchange did not pause the conversation")
	}

	firstPause := int(loopPauseSteps[0] / time.Minute)
	row := reloadChannelSession(t, svc, cs.ID)
	if row.HandlingMode != HandlingModeHuman || row.HandlingTimeoutMinutes != firstPause || row.HandlingExpiresAt == nil {
		t.Fatalf("row = mode=%s timeout=%d expires=%v, want a %d-minute human pause",
			row.HandlingMode, row.HandlingTimeoutMinutes, row.HandlingExpiresAt, firstPause)
	}
	if len(adapter.sent) != 0 {
		t.Fatalf("pause sent %d messages to the peer, want none: %+v", len(adapter.sent), adapter.sent)
	}
	if len(msgSvc.created) != 1 || msgSvc.created[0].Role != "user" ||
		msgSvc.created[0].Channel != types.ChannelIMTakeover || msgSvc.created[0].Content != last.Content {
		t.Fatalf("recorded = %+v, want the triggering message on im_takeover", msgSvc.created)
	}
	if _, ok := svc.loops().convs[session.ID]; ok {
		t.Fatal("rhythm history must be dropped once the conversation is paused")
	}
	if p := svc.loops().pauses[session.ID]; p == nil || !p.canLift {
		t.Fatalf("pause = %+v, want a first-step pause that may lift early", p)
	}
	if svc.loops().allowNotice(rateLimitNoticeKey(peerRateLimitKey(channel, last)), time.Minute) {
		t.Fatal("a paused peer must not get the rate-limit notice")
	}

	var n HandoffNotification
	if err := json.Unmarshal(rec.waitOne(t), &n); err != nil {
		t.Fatalf("decode webhook payload: %v", err)
	}
	if n.Event != "im.bot_loop_paused" || n.Reason != HandoffReasonBotLoop || n.LoopSignal != LoopSignalFastReplies ||
		n.PauseMinutes != firstPause || n.SessionID != session.ID || n.UserID != cs.UserID {
		t.Fatalf("webhook payload = %+v, want the bot-loop pause details", n)
	}
	if text := handoffNotificationText(n); !strings.Contains(text, "疑似自动程序") || !strings.Contains(text, "30 分钟") {
		t.Fatalf("operator text = %q, want the loop reason and pause length", text)
	}

	// Paused: the next message is recorded by the takeover gate, still silent.
	if !svc.takeoverGate(ctx, row, session, loopMsg("Are you still there? Please reply.")) {
		t.Fatal("takeover gate must hold the paused conversation")
	}
	if len(adapter.sent) != 0 {
		t.Fatalf("paused conversation got %d messages, want none", len(adapter.sent))
	}
}

// A paused peer writing again after a quiet spell gets the bot back: the row
// returns to bot mode, the takeover gate lets the message through, and the
// lift itself sends nothing. A second trip pauses for the next step, and an
// operator who then takes over keeps the conversation however quiet it goes.
func TestLoopPauseLiftGate(t *testing.T) {
	svc, adapter, _, channel := newManualReplyFixture(t)
	clk := newLoopClock()
	svc.loopGuard = newLoopGuard(clk.now)
	cs := &ChannelSession{
		Platform: "whatsapp", UserID: "60330000001",
		SessionID: "session-lift", TenantID: 1, AgentID: channel.AgentID, IMChannelID: channel.ID,
	}
	createManualReplySession(t, svc.db, cs)
	session := &types.Session{ID: cs.SessionID, TenantID: 1}
	ctx := context.Background()
	msg := func(text string) *IncomingMessage {
		m := loopMsg(text)
		m.UserID = cs.UserID
		return m
	}
	pause := func() *ChannelSession {
		t.Helper()
		for i := 0; i < 10; i++ {
			m := msg(fmt.Sprintf("Hello! I am the virtual assistant of Example Sdn Bhd, ticket %c. How may I help you today?", 'A'+i))
			if svc.loopGuardGate(ctx, channel, cs, session, m) {
				return reloadChannelSession(t, svc, cs.ID)
			}
			clk.advance(5 * time.Second)
			svc.loops().noteReplySent(session.ID, m)
			clk.advance(time.Second)
		}
		t.Fatal("machine-speed exchange did not pause the conversation")
		return nil
	}

	row := pause()
	clk.advance(20 * time.Second)
	svc.loopPauseLiftGate(ctx, row, session, msg("Hello? Are you still there? Please reply to continue."))
	if row.HandlingMode != HandlingModeHuman {
		t.Fatal("a message mid-burst must not lift the pause")
	}

	clk.advance(2 * time.Minute)
	person := msg("hi, I'm the shop owner here. who is this? we didn't order anything")
	svc.loopPauseLiftGate(ctx, row, session, person)
	if got := reloadChannelSession(t, svc, cs.ID); row.HandlingMode != HandlingModeBot ||
		got.HandlingMode != HandlingModeBot || got.HandlingExpiresAt != nil || got.HandlingTimeoutMinutes != 0 {
		t.Fatalf("after a quiet spell: row=%s stored=%+v, want the bot back", row.HandlingMode, got)
	}
	if svc.takeoverGate(ctx, row, session, person) {
		t.Fatal("the takeover gate must let the message through once the pause lifted")
	}
	if len(adapter.sent) != 0 {
		t.Fatalf("the lift sent %d messages, want none (the QA pipeline answers)", len(adapter.sent))
	}

	row = pause()
	if want := int(loopPauseSteps[1] / time.Minute); row.HandlingTimeoutMinutes != want {
		t.Fatalf("second pause = %d minutes, want %d", row.HandlingTimeoutMinutes, want)
	}
	if _, err := svc.SetSessionHandling(ctx, 1, session.ID, HandlingModeHuman, 60); err != nil {
		t.Fatalf("operator takeover: %v", err)
	}
	row = reloadChannelSession(t, svc, cs.ID)
	clk.advance(5 * time.Minute)
	svc.loopPauseLiftGate(ctx, row, session, msg("hello? anyone? I still need help with my order please"))
	if row.HandlingMode != HandlingModeHuman || reloadChannelSession(t, svc, cs.ID).HandlingMode != HandlingModeHuman {
		t.Fatal("an operator's takeover must not lift early")
	}
}

// A [NO_REPLY] answer sends nothing on the non-streaming path WhatsApp uses;
// a normal answer goes out and marks the turn answered for the loop guard.
func TestExecuteQARequestNoReplyMarker(t *testing.T) {
	run := func(answer string) (*fullOutputAdapter, *fullOutputOrder, *Service, *IncomingMessage) {
		service, inner, _, order := newFullOutputHarness(answer)
		adapter := &fullOutputNoProgressAdapter{fullOutputAdapter: inner}
		msg := &IncomingMessage{Platform: "whatsapp", UserID: "60123", Content: "Thanks for reaching out! Our business hours are 9am-6pm."}
		service.loops().observeInbound("session-1", msg)
		ctx, cancel := context.WithCancel(context.Background())
		service.executeQARequest(&qaRequest{
			ctx: ctx, cancel: cancel, msg: msg,
			session: &types.Session{ID: "session-1"},
			adapter: adapter,
			channel: &IMChannel{OutputMode: "full"},
			userKey: "user-key",
		})
		return inner, order, service, msg
	}

	inner, order, service, _ := run("[NO_REPLY]")
	if got := order.snapshot(); !reflect.DeepEqual(got, []string{"qa"}) {
		t.Fatalf("lifecycle = %v, want QA only and nothing sent", got)
	}
	if inner.plainReplies != 0 {
		t.Fatalf("plain replies = %d (%q), want none", inner.plainReplies, inner.plainContent)
	}
	if c := service.loops().convs["session-1"]; c == nil || !c.answeredAt.IsZero() {
		t.Fatalf("a silent turn must stay unanswered for the loop guard, got %+v", c)
	}

	inner, order, service, _ = run("We open at 11am.")
	if got := order.snapshot(); !reflect.DeepEqual(got, []string{"qa", "plain-reply"}) {
		t.Fatalf("lifecycle = %v, want the answer sent", got)
	}
	if inner.plainContent != "We open at 11am." {
		t.Fatalf("sent %q, want the answer", inner.plainContent)
	}
	if c := service.loops().convs["session-1"]; c == nil || c.answeredAt.IsZero() {
		t.Fatalf("a delivered answer must be recorded for the loop guard, got %+v", c)
	}
}

// An automated sender flooding past the rate limit gets the notice once per
// window, not once per message.
func TestRateLimitNoticeOncePerWindow(t *testing.T) {
	svc, adapter, _, channel := newManualReplyFixture(t)
	svc.cmdRegistry = NewCommandRegistry()
	svc.rateLimiter = ratelimit.New(nil, "test:", time.Minute, "instance-one")
	svc.rateLimitMax = 1
	svc.rateLimitWindow = time.Minute
	msg := &IncomingMessage{Platform: "whatsapp", UserID: "60330000000", ChatType: ChatTypeDirect, Content: "Auto-reply: we are closed."}
	ctx := context.Background()
	svc.rateLimiter.Allow(ctx, makeUserKey(channel.ID, msg.UserID, msg.ChatID, ""), 1) // window already full

	for i := 0; i < 3; i++ {
		flood := *msg
		if err := svc.HandleMessage(ctx, &flood, channel.ID); err != nil {
			t.Fatalf("HandleMessage(%d) error = %v", i, err)
		}
	}
	if len(adapter.sent) != 1 {
		t.Fatalf("rate-limit notices sent = %d, want 1", len(adapter.sent))
	}
}

// A peer paused as a suspected bot gets no rate-limit notice at all while the
// pause runs: the pause sends nothing.
func TestRateLimitNoticeMutedWhilePaused(t *testing.T) {
	svc, adapter, _, channel := newManualReplyFixture(t)
	svc.cmdRegistry = NewCommandRegistry()
	svc.rateLimiter = ratelimit.New(nil, "test:", time.Minute, "instance-one")
	svc.rateLimitMax = 1
	svc.rateLimitWindow = time.Minute
	clk := newLoopClock()
	svc.loopGuard = newLoopGuard(clk.now)
	msg := &IncomingMessage{Platform: "whatsapp", UserID: "60330000000", ChatType: ChatTypeDirect, Content: "Auto-reply: we are closed."}
	ctx := context.Background()
	svc.rateLimiter.Allow(ctx, peerRateLimitKey(channel, msg), 1) // window already full
	tr := svc.loops().trip("session-paused", rateLimitNoticeKey(peerRateLimitKey(channel, msg)))

	flood := func() {
		t.Helper()
		for i := 0; i < 3; i++ {
			m := *msg
			if err := svc.HandleMessage(ctx, &m, channel.ID); err != nil {
				t.Fatalf("HandleMessage(%d) error = %v", i, err)
			}
		}
	}
	flood()
	if len(adapter.sent) != 0 {
		t.Fatalf("notices while paused = %d, want 0", len(adapter.sent))
	}
	clk.t = tr.until
	flood()
	if len(adapter.sent) != 1 {
		t.Fatalf("notices once the pause ended = %d, want 1", len(adapter.sent))
	}
}
