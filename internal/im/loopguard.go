package im

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
)

// Bot-loop protection (fork addition). Another automated sender — an away
// message, a numbered-menu bot, an AI assistant like this one — can keep a
// conversation going forever: every reply we send triggers theirs and theirs
// triggers ours, burning model tokens with no person reading. Two layers end
// it:
//
//   - Content: an agent may answer NoReplyMarker when an inbound message needs
//     no reply (an automated notice, a bare "ok"). Nothing is sent, so a
//     reactive bot has nothing to answer and the exchange stops there.
//   - Rhythm: loopGuard watches each conversation and pauses the bot for the
//     peer (a silent, time-bounded human takeover) when the peer behaves like
//     a machine — consecutive replies arriving faster than anyone can read and
//     type, the same text over and over, or more messages than a guest sends.
//     Nothing is sent when it trips: any message would feed the other bot.
//
// A pause is short at first and lifts early when the peer writes like a
// person: once we stop answering, a looping bot has nothing to answer and goes
// quiet, so a message after a quiet spell most likely comes from someone
// reading the chat, and the agent judges it like any other message. A peer
// that trips again within a day is paused for longer each time, and is on
// probation meanwhile — two machine-speed answers in a row instead of four
// trip again — so a persistent bot costs a handful of replies a day.

// NoReplyMarker is the whole answer an agent gives when an inbound IM message
// needs no reply. Non-streaming deliveries (WhatsApp among them) send nothing
// for it, and the stored answer keeps the marker so the console shows the
// decision. Agents only produce it when their prompt asks them to; streaming
// and card deliveries have already shown progress and do not honor it.
const NoReplyMarker = "[NO_REPLY]"

// isNoReplyAnswer reports whether the agent chose not to reply. Any answer
// carrying the marker counts: the marker must never reach a user, and a model
// that wrapped it in formatting still meant it.
func isNoReplyAnswer(answer string) bool {
	return strings.Contains(strings.ToUpper(answer), NoReplyMarker)
}

const (
	// A peer message is "machine-speed" when it answers our reply (arrives
	// after it, with nothing else pending) at loopFastMinCharsPerSec or more,
	// counted from the moment our reply went out — no time to read it, let
	// alone type an answer. Short texts never count: "ok" can come instantly.
	loopFastMinRunes       = 20
	loopFastMinCharsPerSec = 12.0
	loopFastMinDelta       = 500 * time.Millisecond
	loopFastStreakTrip     = 4

	// The same text (case, spacing and digits ignored — ticket numbers and
	// times change between automated messages) this many times in the window.
	loopRepeatMinRunes = 10
	loopRepeatTrip     = 4
	loopRepeatWindow   = 30 * time.Minute

	// Messages from one peer that reached the bot: generous for a guest, a
	// hard ceiling on what a slow loop can cost.
	loopBurstTrip   = 30
	loopBurstWindow = 30 * time.Minute
	loopDailyTrip   = 100
	loopDailyWindow = 24 * time.Hour

	// A peer's trips are remembered for loopStrikeWindow: each one pauses for
	// the next step of loopPauseSteps, and meanwhile the peer is on probation —
	// a streak of loopProbationFastTrip machine-speed answers trips again.
	loopStrikeWindow      = 24 * time.Hour
	loopProbationFastTrip = 2

	// While paused, a message that follows loopResumeQuietGap of silence from
	// the peer and says something new lifts the pause, except on the last
	// step, which only the clock or an operator ends. loopPauseTextsMax bounds
	// the texts a pause remembers for that "something new" check.
	loopResumeQuietGap = time.Minute
	loopPauseTextsMax  = 100

	loopSweepInterval  = 10 * time.Minute
	loopNoticeRetained = 24 * time.Hour
)

// loopPauseSteps are the pause lengths for a peer's first, second and later
// trips within loopStrikeWindow. Operators can answer, or hand the
// conversation back to the bot, from the console at any time.
var loopPauseSteps = [...]time.Duration{30 * time.Minute, 2 * time.Hour, 12 * time.Hour}

// Loop signals, reported in logs and webhook notifications.
const (
	LoopSignalFastReplies  = "fast_replies"
	LoopSignalRepeatedText = "repeated_text"
	LoopSignalBurst        = "burst"
	LoopSignalDailyVolume  = "daily_volume"
)

// loopSignalLabel is the operator-facing wording of a loop signal.
func loopSignalLabel(signal string) string {
	switch signal {
	case LoopSignalFastReplies:
		return "连续秒回长消息"
	case LoopSignalRepeatedText:
		return "反复发送相同内容"
	case LoopSignalBurst:
		return "半小时内消息过多"
	case LoopSignalDailyVolume:
		return "一天内消息过多"
	}
	return signal
}

// formatLoopPause renders a pause length for operators: "30 分钟", "2 小时".
func formatLoopPause(minutes int) string {
	h, m := minutes/60, minutes%60
	switch {
	case h == 0:
		return fmt.Sprintf("%d 分钟", m)
	case m == 0:
		return fmt.Sprintf("%d 小时", h)
	}
	return fmt.Sprintf("%d 小时 %d 分钟", h, m)
}

// loopGuard keeps a short rhythm history per conversation, keyed by session
// ID. It is in-memory and per instance: a restart forgets the history and the
// early lift of running pauses, while the pauses themselves live on the
// conversation rows and still end on time.
type loopGuard struct {
	mu      sync.Mutex
	now     func() time.Time
	convs   map[string]*loopConv
	notices map[string]time.Time
	// mutes silences a canned notice until the given time: a paused peer is
	// sent nothing at all, not even "too many messages".
	mutes map[string]time.Time
	// strikes holds each peer's trips within loopStrikeWindow.
	strikes map[string][]time.Time
	// pauses holds the running pauses this guard started.
	pauses    map[string]*loopPause
	lastSweep time.Time
}

type loopConv struct {
	// lastInbound is the peer's latest message; answeredAt is when our reply
	// to exactly that message went out (zero while pending, or when the bot
	// stayed silent). Only a message arriving after that reply counts as an
	// answer to us — a person firing several messages while the bot is still
	// replying never does.
	lastInbound *IncomingMessage
	answeredAt  time.Time
	fastStreak  int
	handled     []time.Time // messages that reached the bot, within loopDailyWindow
	texts       []loopText  // normalized typed texts, within loopRepeatWindow
	lastSeen    time.Time
}

type loopText struct {
	at   time.Time
	norm string
}

// loopPause is the guard's side of a pause; the takeover itself is on the
// conversation row (human mode until `until`).
type loopPause struct {
	until       time.Time
	lastInbound time.Time  // the peer's latest message, the triggering one included
	texts       []loopText // typed texts from just before and during the pause
	canLift     bool
	noticeKey   string
}

// loopTrip describes the pause a trip starts.
type loopTrip struct {
	pause   time.Duration
	until   time.Time
	strike  int  // trips within loopStrikeWindow, this one included
	canLift bool // lifts early when the peer writes like a person
}

func newLoopGuard(now func() time.Time) *loopGuard {
	if now == nil {
		now = time.Now
	}
	return &loopGuard{
		now:     now,
		convs:   make(map[string]*loopConv),
		notices: make(map[string]time.Time),
		mutes:   make(map[string]time.Time),
		strikes: make(map[string][]time.Time),
		pauses:  make(map[string]*loopPause),
	}
}

// observeInbound records a message about to reach the bot and returns the
// loop signal it completes, or "" while the conversation looks human.
func (g *loopGuard) observeInbound(key string, msg *IncomingMessage) string {
	if g == nil || key == "" || msg == nil {
		return ""
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	g.sweepLocked(now)

	c := g.convs[key]
	if c == nil {
		c = &loopConv{}
		g.convs[key] = c
	}

	answersUs := c.lastInbound != nil && !c.answeredAt.IsZero() && now.After(c.answeredAt)
	if answersUs && isMachineSpeedReply(msg, now.Sub(c.answeredAt)) {
		c.fastStreak++
	} else {
		c.fastStreak = 0
	}
	fastTrip := loopFastStreakTrip
	if g.strikesLocked(key, now) > 0 {
		fastTrip = loopProbationFastTrip
	}

	repeats := 0
	c.texts = pruneLoopTexts(c.texts, now.Add(-loopRepeatWindow))
	if norm := normalizeLoopText(msg); norm != "" {
		c.texts = append(c.texts, loopText{at: now, norm: norm})
		for _, t := range c.texts {
			if t.norm == norm {
				repeats++
			}
		}
	}

	c.handled = append(pruneLoopTimes(c.handled, now.Add(-loopDailyWindow)), now)
	burst := len(pruneLoopTimes(c.handled, now.Add(-loopBurstWindow)))

	c.lastInbound = msg
	c.answeredAt = time.Time{}
	c.lastSeen = now

	switch {
	case c.fastStreak >= fastTrip:
		return LoopSignalFastReplies
	case repeats >= loopRepeatTrip:
		return LoopSignalRepeatedText
	case burst >= loopBurstTrip:
		return LoopSignalBurst
	case len(c.handled) >= loopDailyTrip:
		return LoopSignalDailyVolume
	}
	return ""
}

// noteReplySent records that our reply to msg went out. A reply to anything
// but the peer's latest message (they kept typing meanwhile) changes nothing:
// the latest one is still pending.
func (g *loopGuard) noteReplySent(key string, msg *IncomingMessage) {
	if g == nil || key == "" || msg == nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if c := g.convs[key]; c != nil && c.lastInbound == msg {
		c.answeredAt = g.now()
	}
}

// trip records a loop for the peer and starts its pause: the rhythm history
// is dropped (counting starts over once the bot answers again), and
// noticeKey's canned notices are muted while the pause runs.
func (g *loopGuard) trip(key, noticeKey string) loopTrip {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	strike := g.strikesLocked(key, now) + 1
	g.strikes[key] = append(g.strikes[key], now)
	step := strike - 1
	if step >= len(loopPauseSteps) {
		step = len(loopPauseSteps) - 1
	}
	t := loopTrip{pause: loopPauseSteps[step], strike: strike, canLift: strike < len(loopPauseSteps)}
	t.until = now.Add(t.pause)

	p := &loopPause{until: t.until, lastInbound: now, canLift: t.canLift, noticeKey: noticeKey}
	if c := g.convs[key]; c != nil {
		p.texts = append([]loopText(nil), c.texts...)
	}
	if old := g.pauses[key]; old != nil {
		g.dropPauseLocked(key, old)
	}
	g.pauses[key] = p
	delete(g.convs, key)
	if noticeKey != "" {
		g.mutes[noticeKey] = t.until
	}
	return t
}

// liftPause decides whether a message arriving while the guard holds the peer
// ends the pause. It does when the pause may lift, the conversation row still
// carries this pause (rowExpires: an operator who took over or replied owns
// the takeover now), the peer had been quiet for loopResumeQuietGap, and the
// message says something new. The caller hands the conversation back to the
// bot, then calls endPause.
func (g *loopGuard) liftPause(key string, msg *IncomingMessage, rowExpires *time.Time) bool {
	if g == nil || key == "" || msg == nil {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	p := g.pauses[key]
	if p == nil {
		return false
	}
	now := g.now()
	if !now.Before(p.until) || rowExpires == nil || absDuration(rowExpires.Sub(p.until)) > time.Second {
		// Over (the takeover gate hands the peer back), or no longer ours.
		g.dropPauseLocked(key, p)
		return false
	}

	quiet := now.Sub(p.lastInbound)
	p.lastInbound = now
	repeat := false
	if norm := normalizeLoopText(msg); norm != "" {
		for _, t := range p.texts {
			if t.norm == norm {
				repeat = true
				break
			}
		}
		p.texts = append(p.texts, loopText{at: now, norm: norm})
		if len(p.texts) > loopPauseTextsMax {
			p.texts = p.texts[len(p.texts)-loopPauseTextsMax:]
		}
	}
	says := strings.TrimSpace(msg.Content) != "" || msg.MessageType == MessageTypeVoice
	return p.canLift && says && !repeat && quiet >= loopResumeQuietGap
}

// endPause drops the guard's pause for a peer: lifted, or taken over by an
// operator, whose takeover never lifts on its own. forgive also clears the
// peer's strikes, for an operator handing the conversation back to the bot:
// they vouched for whoever is writing.
func (g *loopGuard) endPause(key string, forgive bool) {
	if g == nil || key == "" {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if p := g.pauses[key]; p != nil {
		g.dropPauseLocked(key, p)
	}
	if forgive {
		delete(g.strikes, key)
	}
}

func (g *loopGuard) dropPauseLocked(key string, p *loopPause) {
	delete(g.pauses, key)
	if p.noticeKey != "" {
		delete(g.mutes, p.noticeKey)
	}
}

// strikesLocked prunes the peer's trips to loopStrikeWindow and counts them.
func (g *loopGuard) strikesLocked(key string, now time.Time) int {
	ts := pruneLoopTimes(g.strikes[key], now.Add(-loopStrikeWindow))
	if len(ts) == 0 {
		delete(g.strikes, key)
		return 0
	}
	g.strikes[key] = ts
	return len(ts)
}

// allowNotice rate-limits a canned notice: true at most once per interval for
// a key, and never while the key is muted. Keeps a notice like "too many
// messages" from becoming its own ping-pong with an automated sender.
func (g *loopGuard) allowNotice(key string, interval time.Duration) bool {
	if g == nil {
		return true
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	g.sweepLocked(now)
	if until, ok := g.mutes[key]; ok && now.Before(until) {
		return false
	}
	if last, ok := g.notices[key]; ok && now.Sub(last) < interval {
		return false
	}
	g.notices[key] = now
	return true
}

func (g *loopGuard) sweepLocked(now time.Time) {
	if now.Sub(g.lastSweep) < loopSweepInterval {
		return
	}
	g.lastSweep = now
	for key, c := range g.convs {
		if now.Sub(c.lastSeen) > loopDailyWindow {
			delete(g.convs, key)
		}
	}
	for key, at := range g.notices {
		if now.Sub(at) > loopNoticeRetained {
			delete(g.notices, key)
		}
	}
	for key, until := range g.mutes {
		if !now.Before(until) {
			delete(g.mutes, key)
		}
	}
	for key, p := range g.pauses {
		if !now.Before(p.until) {
			delete(g.pauses, key)
		}
	}
	for key := range g.strikes {
		g.strikesLocked(key, now)
	}
}

// isTypedText reports whether the message text is the peer's own typing.
// File and image messages carry a generated stand-in, voice a transcript, and
// a one-tap share the text the adapter rendered from it.
func isTypedText(msg *IncomingMessage) bool {
	if msg.MessageType != "" && msg.MessageType != MessageTypeText {
		return false
	}
	return !isRenderedShare(msg)
}

// isRenderedShare reports whether the adapter wrote the message text itself,
// from something the peer shared with one tap (raw_msgtype): the coordinates
// of a location, the name and numbers of a contact card.
func isRenderedShare(msg *IncomingMessage) bool {
	switch msg.Extra["raw_msgtype"] {
	case "location", "contact":
		return true
	}
	return false
}

// isMachineSpeedReply: typed text answering our reply faster than a person
// could have read it and typed it.
func isMachineSpeedReply(msg *IncomingMessage, sinceReply time.Duration) bool {
	if !isTypedText(msg) {
		return false
	}
	runes := len([]rune(strings.TrimSpace(msg.Content)))
	if runes < loopFastMinRunes {
		return false
	}
	if sinceReply < loopFastMinDelta {
		sinceReply = loopFastMinDelta
	}
	return float64(runes)/sinceReply.Seconds() >= loopFastMinCharsPerSec
}

// normalizeLoopText folds typed text for repeat detection. Generated texts
// and short ones return "" and never count.
func normalizeLoopText(msg *IncomingMessage) string {
	if !isTypedText(msg) {
		return ""
	}
	var b strings.Builder
	pendingSpace := false
	for _, r := range strings.ToLower(strings.TrimSpace(msg.Content)) {
		switch {
		case unicode.IsDigit(r):
			continue
		case unicode.IsSpace(r):
			pendingSpace = true
			continue
		}
		if pendingSpace && b.Len() > 0 {
			b.WriteByte(' ')
		}
		pendingSpace = false
		b.WriteRune(r)
	}
	norm := b.String()
	if len([]rune(norm)) < loopRepeatMinRunes {
		return ""
	}
	return norm
}

func pruneLoopTimes(ts []time.Time, cutoff time.Time) []time.Time {
	i := 0
	for i < len(ts) && ts[i].Before(cutoff) {
		i++
	}
	return ts[i:]
}

func pruneLoopTexts(ts []loopText, cutoff time.Time) []loopText {
	i := 0
	for i < len(ts) && ts[i].at.Before(cutoff) {
		i++
	}
	return ts[i:]
}

func absDuration(d time.Duration) time.Duration {
	if d < 0 {
		return -d
	}
	return d
}

// loops returns the service's loop guard, created on first use so hand-built
// test services work.
func (s *Service) loops() *loopGuard {
	s.loopGuardOnce.Do(func() {
		if s.loopGuard == nil {
			s.loopGuard = newLoopGuard(time.Now)
		}
	})
	return s.loopGuard
}

// rateLimitNoticeInterval is how often a rate-limited peer is told so.
func (s *Service) rateLimitNoticeInterval() time.Duration {
	if s.rateLimitWindow > 0 {
		return s.rateLimitWindow
	}
	return defaultRateLimitWindow
}

// peerRateLimitKey is the rate-limit key of msg's sender on channel; the
// thread is only part of it in thread mode.
func peerRateLimitKey(channel *IMChannel, msg *IncomingMessage) string {
	threadID := ""
	if channel.SessionMode == string(SessionModeThread) {
		threadID = msg.ThreadID
	}
	return makeUserKey(channel.ID, msg.UserID, msg.ChatID, threadID)
}

// rateLimitNoticeKey is the allowNotice key of the "too many messages" notice.
func rateLimitNoticeKey(rateLimitKey string) string {
	return "ratelimit:" + rateLimitKey
}

// loopGuardGate runs for every inbound message that would reach the bot,
// right after the takeover gate. When the conversation completes a loop
// signal it pauses the bot for this peer and reports true: the caller must
// send nothing.
func (s *Service) loopGuardGate(
	ctx context.Context, channel *IMChannel, cs *ChannelSession, session *types.Session, msg *IncomingMessage,
) bool {
	if cs == nil || session == nil || msg == nil {
		return false
	}
	signal := s.loops().observeInbound(session.ID, msg)
	if signal == "" {
		return false
	}
	noticeKey := ""
	if channel != nil {
		noticeKey = rateLimitNoticeKey(peerRateLimitKey(channel, msg))
	}
	s.pauseForBotLoop(ctx, channel, cs, session, msg, signal, s.loops().trip(session.ID, noticeKey))
	return true
}

// loopPauseLiftGate runs right before the takeover gate. When the guard holds
// the peer and the message looks like a person writing again (see liftPause),
// it hands the conversation back to the bot, so this message is answered — or
// met with [NO_REPLY] when the agent sees an automated one. Probation keeps a
// bot that slipped through from costing more than two replies.
func (s *Service) loopPauseLiftGate(ctx context.Context, cs *ChannelSession, session *types.Session, msg *IncomingMessage) {
	if cs == nil || session == nil || msg == nil || cs.HandlingMode != HandlingModeHuman {
		return
	}
	if !s.loops().liftPause(session.ID, msg, cs.HandlingExpiresAt) {
		return
	}
	if err := s.db.Model(&ChannelSession{}).
		Where("id = ? AND handling_mode = ?", cs.ID, HandlingModeHuman).
		Updates(map[string]interface{}{
			"handling_mode":            HandlingModeBot,
			"handling_expires_at":      nil,
			"handling_timeout_minutes": 0,
			"updated_at":               time.Now(),
		}).Error; err != nil {
		// Still paused: the takeover gate records this message, and the next
		// one after another quiet spell tries again.
		logger.Warnf(ctx, "[IM] Failed to lift the bot-loop pause for session %s: %v", session.ID, err)
		return
	}
	s.loops().endPause(session.ID, false)
	cs.HandlingMode = HandlingModeBot
	cs.HandlingExpiresAt = nil
	cs.HandlingTimeoutMinutes = 0
	s.publishInboxItemUpdate(ctx, session.ID)
	logger.Infof(ctx, "[IM] Bot-loop pause lifted, the peer wrote again after a quiet spell: platform=%s session=%s user=%s",
		cs.Platform, session.ID, msg.UserID)
}

// pauseForBotLoop silences the bot for the peer: a bounded human takeover
// (operators can answer, or hand back to the bot, from the console), the
// triggering message recorded for the console, and operators notified when
// the channel has a handoff webhook. It never sends anything to the peer.
func (s *Service) pauseForBotLoop(
	ctx context.Context, channel *IMChannel, cs *ChannelSession, session *types.Session,
	msg *IncomingMessage, signal string, trip loopTrip,
) {
	minutes := int(trip.pause / time.Minute)
	expires := trip.until // the row must carry exactly the guard's pause: liftPause checks it
	if err := s.db.Model(&ChannelSession{}).Where("id = ?", cs.ID).Updates(map[string]interface{}{
		"handling_mode":            HandlingModeHuman,
		"handling_expires_at":      expires,
		"handling_timeout_minutes": minutes,
		"updated_at":               time.Now(),
	}).Error; err != nil {
		// This message is still swallowed: answering it is what feeds the loop.
		logger.Errorf(ctx, "[IM] Failed to pause the bot for a suspected loop on session %s: %v", session.ID, err)
	}
	cs.HandlingMode = HandlingModeHuman
	cs.HandlingExpiresAt = &expires
	cs.HandlingTimeoutMinutes = minutes

	// A turn still queued or running for this peer would answer anyway.
	s.cancelPendingQAForChannelSession(ctx, cs)
	// Records the message for the console and resurfaces the conversation.
	s.takeoverGate(ctx, cs, session, msg)
	s.publishInboxItemUpdate(ctx, session.ID)
	logger.Warnf(ctx, "[IM] Suspected bot loop (%s): platform=%s session=%s user=%s, trip %d within 24h, bot paused for %s (lifts early: %t), nothing sent",
		signal, cs.Platform, session.ID, msg.UserID, trip.strike, trip.pause, trip.canLift)

	if channel == nil {
		return
	}
	cfg := ParseHandoffConfig(channel.HandoffConfig)
	if cfg.WebhookURL == "" {
		return
	}
	notification := HandoffNotification{
		Event:        "im.bot_loop_paused",
		Reason:       HandoffReasonBotLoop,
		LoopSignal:   signal,
		PauseMinutes: minutes,
		Platform:     cs.Platform,
		ChannelID:    channel.ID,
		ChannelName:  channel.Name,
		SessionID:    session.ID,
		UserID:       msg.UserID,
		ChatID:       msg.ChatID,
		Message:      handoffExcerpt(msg.Content),
		TriggeredAt:  time.Now(),
	}
	notifyCtx := logger.CloneContext(context.WithoutCancel(ctx))
	go s.sendHandoffWebhook(notifyCtx, cfg.WebhookURL, cfg.WebhookFormat, notification)
}
