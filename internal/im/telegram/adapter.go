package telegram

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"path"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf16"

	"github.com/gin-gonic/gin"

	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/logger"
	secutils "github.com/Tencent/WeKnora/internal/utils"
)

// Compile-time checks.
var (
	_ im.Adapter        = (*Adapter)(nil)
	_ im.StreamSender   = (*Adapter)(nil)
	_ im.FileDownloader = (*Adapter)(nil)
)

// Adapter implements im.Adapter for Telegram Bot API.
type Adapter struct {
	botToken    string
	secretToken string // optional X-Telegram-Bot-Api-Secret-Token for webhook verification
	client      *LongConnClient
	// gate limits which groups and senders the bot answers in webhook mode;
	// long polling filters in its handler instead (see filterHandler).
	gate gate
}

// extraChatTitle carries a group's title, for the log line that tells an
// operator which group an ID outside allow_groups belongs to.
const extraChatTitle = "chat_title"

// NewWebhookAdapter creates a Telegram adapter for webhook mode.
func NewWebhookAdapter(botToken, secretToken string) *Adapter {
	startStreamReaper()
	return &Adapter{
		botToken:    botToken,
		secretToken: secretToken,
	}
}

// NewAdapter creates a Telegram adapter backed by a long-polling client.
func NewAdapter(client *LongConnClient, botToken string) *Adapter {
	startStreamReaper()
	return &Adapter{
		botToken: botToken,
		client:   client,
	}
}

func (a *Adapter) Platform() im.Platform {
	return im.PlatformTelegram
}

func (a *Adapter) HandleURLVerification(c *gin.Context) bool {
	return false // Telegram does not require URL verification challenges.
}

func (a *Adapter) VerifyCallback(c *gin.Context) error {
	if a.secretToken == "" {
		return fmt.Errorf("webhook verification secret is required")
	}
	token := c.GetHeader("X-Telegram-Bot-Api-Secret-Token")
	if subtle.ConstantTimeCompare([]byte(token), []byte(a.secretToken)) != 1 {
		return fmt.Errorf("invalid secret token")
	}
	return nil
}

// telegramUpdate represents an incoming Telegram update (subset of fields).
type telegramUpdate struct {
	UpdateID int          `json:"update_id"`
	Message  *telegramMsg `json:"message"`
}

type telegramMsg struct {
	MessageID       int             `json:"message_id"`
	MessageThreadID int             `json:"message_thread_id"`
	IsTopicMessage  bool            `json:"is_topic_message"`
	From            *telegramUser   `json:"from"`
	Chat            telegramChat    `json:"chat"`
	Text            string          `json:"text"`
	Caption         string          `json:"caption"`
	Document        *telegramDoc    `json:"document"`
	Photo           []telegramPhoto `json:"photo"`
	Voice           *telegramAudio  `json:"voice"`
	Audio           *telegramAudio  `json:"audio"`
}

type telegramUser struct {
	ID        int64  `json:"id"`
	FirstName string `json:"first_name"`
	LastName  string `json:"last_name"`
	Username  string `json:"username"`
	// LanguageCode is the IETF tag of the language the person's Telegram app
	// is set to ("en", "zh-hans", "ms"), when Telegram knows it.
	LanguageCode string `json:"language_code"`
}

type telegramChat struct {
	ID    int64  `json:"id"`
	Type  string `json:"type"` // "private", "group", "supergroup", "channel"
	Title string `json:"title"`
}

type telegramDoc struct {
	FileID   string `json:"file_id"`
	FileName string `json:"file_name"`
	FileSize int64  `json:"file_size"`
	MimeType string `json:"mime_type"`
}

// telegramAudio is a voice note (Message.voice, OGG/Opus from the record
// button) or an audio file (Message.audio).
type telegramAudio struct {
	FileID   string `json:"file_id"`
	FileSize int64  `json:"file_size"`
	MimeType string `json:"mime_type"`
}

type telegramPhoto struct {
	FileID   string `json:"file_id"`
	FileSize int    `json:"file_size"`
	Width    int    `json:"width"`
	Height   int    `json:"height"`
}

func (a *Adapter) ParseCallback(c *gin.Context) (*im.IncomingMessage, error) {
	im.LimitWebhookBody(c)
	bodyBytes, err := io.ReadAll(c.Request.Body)
	if err != nil {
		return nil, fmt.Errorf("read body: %w", err)
	}
	c.Request.Body = io.NopCloser(bytes.NewReader(bodyBytes))

	var update telegramUpdate
	if err := json.Unmarshal(bodyBytes, &update); err != nil {
		return nil, fmt.Errorf("parse update: %w", err)
	}

	msg := parseUpdate(&update)
	if msg != nil && !a.gate.admits(c.Request.Context(), msg) {
		return nil, nil
	}
	return msg, nil
}

func parseUpdate(update *telegramUpdate) *im.IncomingMessage {
	if update.Message == nil {
		return nil
	}
	return parseTelegramMessage(update.Message)
}

func parseTelegramMessage(msg *telegramMsg) *im.IncomingMessage {
	if msg == nil {
		return nil
	}

	chatType := im.ChatTypeDirect
	chatID := ""
	if msg.Chat.Type == "group" || msg.Chat.Type == "supergroup" {
		chatType = im.ChatTypeGroup
		chatID = fmt.Sprintf("%d", msg.Chat.ID)
	}

	userID := ""
	userName := ""
	if msg.From != nil {
		userID = fmt.Sprintf("%d", msg.From.ID)
		userName = strings.TrimSpace(msg.From.FirstName + " " + msg.From.LastName)
		if userName == "" {
			userName = msg.From.Username
		}
	}

	// message_thread_id names a forum topic only when is_topic_message is set.
	// A reply in a group without topics carries the id of its reply chain
	// there, and sending to that id fails with "message thread not found".
	threadID := ""
	if msg.IsTopicMessage && msg.MessageThreadID != 0 {
		threadID = fmt.Sprintf("%d", msg.MessageThreadID)
	}

	// A photo, file or audio message carries its words in caption, not text.
	text := msg.Text
	if text == "" {
		text = msg.Caption
	}

	incoming := &im.IncomingMessage{
		Platform:    im.PlatformTelegram,
		UserID:      userID,
		UserName:    userName,
		ChatID:      chatID,
		ChatType:    chatType,
		MessageID:   fmt.Sprintf("%d", msg.MessageID),
		ThreadID:    threadID,
		MessageType: im.MessageTypeText,
		Content:     text,
	}

	if chatType == im.ChatTypeGroup {
		if msg.Chat.Title != "" {
			incoming.Extra = map[string]string{extraChatTitle: msg.Chat.Title}
		}
		incoming.Content = stripGroupAddressing(text)
	}
	language := ""
	if msg.From != nil {
		language = msg.From.LanguageCode
	}
	if said, ok := startText(incoming.Content, language); ok {
		incoming.Content = said
	}

	// Handle document
	if msg.Document != nil {
		incoming.MessageType = im.MessageTypeFile
		incoming.FileKey = msg.Document.FileID
		incoming.FileName = msg.Document.FileName
		incoming.FileSize = msg.Document.FileSize
	}

	// Handle photo (use the largest photo)
	if len(msg.Photo) > 0 {
		largest := msg.Photo[len(msg.Photo)-1]
		incoming.MessageType = im.MessageTypeImage
		incoming.FileKey = largest.FileID
		incoming.FileName = "photo.jpg"
		incoming.FileSize = int64(largest.FileSize)
	}

	// Voice notes and audio files go through the agent's ASR, like WhatsApp's.
	// DownloadFile hands FileName to the ASR model, which reads the format from
	// its extension: Telegram's own file path ends in ".oga" for voice notes.
	audio := msg.Voice
	if audio == nil {
		audio = msg.Audio
	}
	if audio != nil {
		incoming.MessageType = im.MessageTypeVoice
		incoming.FileKey = audio.FileID
		incoming.FileName = voiceFileName(audio.MimeType)
		incoming.FileSize = audio.FileSize
	}

	return incoming
}

// voiceFileName names a voice message for the ASR model by its MIME type
// (voice notes are "audio/ogg"). It matches the WhatsApp adapter's.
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

// startText says what a person meant by Telegram's /start, which no command of
// WeKnora's answers. Telegram sends it when someone presses Start in a chat with
// the bot: the first time they open it, and every time they open a link to it
// with a start parameter (https://t.me/<bot>?start=<parameter>), whose
// parameter comes after it, "/start <parameter>". The parameter is what the
// link was made to say (a sign-in code, a reference), so it reaches the agent
// as the message; a bare /start is a greeting, in the language of the person's
// Telegram app. ok is false for anything else, which is left as it is.
func startText(content, languageCode string) (said string, ok bool) {
	fields := strings.Fields(content)
	if len(fields) == 0 || !strings.EqualFold(fields[0], "/start") {
		return "", false
	}
	if len(fields) > 1 {
		return strings.Join(fields[1:], " "), true
	}
	lang := strings.ToLower(languageCode)
	switch {
	case strings.HasPrefix(lang, "zh"):
		return "你好", true
	case strings.HasPrefix(lang, "ms"), strings.HasPrefix(lang, "id"):
		return "Hai", true
	default:
		return "Hi", true
	}
}

// addressedCommandRe matches a bot command with the bot's name attached, the
// form Telegram clients send in a group: "/command@botname".
var addressedCommandRe = regexp.MustCompile(`^(/[A-Za-z0-9_]+)@[A-Za-z0-9_]+$`)

// stripGroupAddressing removes the way a group message addresses the bot and
// keeps what was said to it: "@botname question" becomes "question" and
// "/command@botname args" becomes "/command args".
func stripGroupAddressing(text string) string {
	content := strings.TrimSpace(text)
	first, rest := content, ""
	if idx := strings.IndexFunc(content, unicode.IsSpace); idx > 0 {
		first, rest = content[:idx], strings.TrimSpace(content[idx:])
	}
	if m := addressedCommandRe.FindStringSubmatch(first); m != nil {
		return strings.TrimSpace(m[1] + " " + rest)
	}
	if rest != "" && strings.Contains(first, "@") {
		return rest
	}
	return content
}

// resolveChatID returns ChatID if set, otherwise falls back to UserID (for direct messages).
func resolveChatID(incoming *im.IncomingMessage) string {
	if incoming.ChatID != "" {
		return incoming.ChatID
	}
	return incoming.UserID
}

// ── Send reply ──

func (a *Adapter) SendReply(ctx context.Context, incoming *im.IncomingMessage, reply *im.ReplyMessage) error {
	chatID := resolveChatID(incoming)
	text := im.FormatIMDisplayContent(reply.Content, im.StreamDisplayFinal)

	for _, part := range splitMessageText(text) {
		if strings.TrimSpace(part) == "" {
			continue // Telegram rejects a message with no text; files can come alone
		}
		if err := a.sendMessage(ctx, chatID, incoming.ThreadID, part); err != nil {
			return err
		}
	}
	// Files follow the text in the order they were attached. A failed upload
	// stops the rest, as a failed text part does: the caller treats the whole
	// reply as undelivered.
	for i, att := range reply.Attachments {
		if err := a.sendAttachment(ctx, chatID, incoming.ThreadID, att); err != nil {
			return fmt.Errorf("telegram send attachment %d/%d: %w", i+1, len(reply.Attachments), err)
		}
	}
	return nil
}

// maxPhotoBytes is the Bot API's limit on a photo sent with sendPhoto. A larger
// image goes as a document, which may be up to 50 MB (im.MaxIMAttachmentBytes
// keeps every file under that).
const maxPhotoBytes = 10 << 20

// uploadClient sends files. A 32 MB document needs longer than the 15 seconds
// httpClient allows a whole call.
var uploadClient = secutils.NewSSRFSafeHTTPClient(secutils.SSRFSafeHTTPClientConfig{
	Timeout:      2 * time.Minute,
	MaxRedirects: 5,
})

// apiError is a Bot API call that answered ok=false.
type apiError struct {
	method      string
	code        int
	description string
}

func (e *apiError) Error() string {
	return fmt.Sprintf("telegram API %s failed (%d): %s", e.method, e.code, e.description)
}

// sendAttachment sends one file: an image as a photo, anything else as a
// document. An image over the photo limit, or one Telegram refuses as a photo
// (a format or a size it cannot shrink, answered with 400), goes as a document,
// which Telegram takes as it is.
func (a *Adapter) sendAttachment(ctx context.Context, chatID, threadID string, att *im.ReplyAttachment) error {
	if att == nil || len(att.Data) == 0 {
		return fmt.Errorf("empty attachment payload")
	}
	if att.Kind == im.MessageTypeImage && len(att.Data) <= maxPhotoBytes {
		err := a.uploadFile(ctx, "sendPhoto", "photo", chatID, threadID, att)
		var refused *apiError
		if !errors.As(err, &refused) || refused.code != http.StatusBadRequest {
			return err
		}
		logger.Warnf(ctx, "[Telegram] Photo refused, sending %s as a document: %v", att.FileName, err)
	}
	return a.uploadFile(ctx, "sendDocument", "document", chatID, threadID, att)
}

// formQuoteEscaper escapes a quoted form value as multipart.Writer does, and
// drops line breaks, which would end the part's header early.
var formQuoteEscaper = strings.NewReplacer("\\", "\\\\", `"`, "\\\"", "\r", "", "\n", "")

// uploadFile posts one file to a Bot API send method as multipart/form-data,
// the only way the API takes a file that is not already on Telegram.
func (a *Adapter) uploadFile(
	ctx context.Context, method, field, chatID, threadID string, att *im.ReplyAttachment,
) error {
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	if err := form.WriteField("chat_id", chatID); err != nil {
		return fmt.Errorf("write chat_id: %w", err)
	}
	if _, err := strconv.Atoi(threadID); err == nil {
		if err := form.WriteField("message_thread_id", threadID); err != nil {
			return fmt.Errorf("write message_thread_id: %w", err)
		}
	}
	name := path.Base(att.FileName)
	if name == "" || name == "." || name == "/" {
		name = "file"
	}
	mimeType := att.MimeType
	if mimeType == "" {
		mimeType = "application/octet-stream"
	}
	// The file name goes in as UTF-8 inside quotes, as multipart.CreateFormFile
	// writes it (and as Telegram reads it): Chinese names arrive intact.
	header := make(textproto.MIMEHeader)
	header.Set("Content-Disposition",
		fmt.Sprintf(`form-data; name="%s"; filename="%s"`, field, formQuoteEscaper.Replace(name)))
	header.Set("Content-Type", mimeType)
	part, err := form.CreatePart(header)
	if err != nil {
		return fmt.Errorf("create %s part: %w", field, err)
	}
	if _, err := part.Write(att.Data); err != nil {
		return fmt.Errorf("write %s part: %w", field, err)
	}
	if err := form.Close(); err != nil {
		return fmt.Errorf("close form: %w", err)
	}

	url := fmt.Sprintf("https://api.telegram.org/bot%s/%s", a.botToken, method)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, &body)
	if err != nil {
		return fmt.Errorf("create request: %w", redactToken(err, a.botToken))
	}
	req.Header.Set("Content-Type", form.FormDataContentType())

	resp, err := uploadClient.Do(req)
	if err != nil {
		return fmt.Errorf("do request: %w", redactToken(err, a.botToken))
	}
	defer resp.Body.Close()

	var apiResp struct {
		OK          bool   `json:"ok"`
		ErrorCode   int    `json:"error_code"`
		Description string `json:"description"`
	}
	if err := im.DecodeIMResponse(resp.Body, &apiResp); err != nil {
		return fmt.Errorf("decode response: %w", err)
	}
	if !apiResp.OK {
		return &apiError{method: method, code: apiResp.ErrorCode, description: apiResp.Description}
	}
	return nil
}

// maxMessageUnits is the Bot API limit on the text of sendMessage and
// editMessageText: "1-4096 characters after entities parsing". It is counted
// here in UTF-16 code units, the unit of the API's entity offsets; a text never
// has fewer of them than code points, so a part fits under either reading. The
// text before parsing is never shorter than after.
const maxMessageUnits = 4096

// splitMessageText cuts text into parts of at most maxMessageUnits, at a rune
// boundary and at a line break when one falls in the second half of a part.
// The parts joined together are the text again.
func splitMessageText(text string) []string {
	var parts []string
	for {
		cut, units := 0, 0
		for i, r := range text {
			if units += utf16.RuneLen(r); units > maxMessageUnits {
				cut = i
				break
			}
		}
		if cut == 0 {
			return append(parts, text)
		}
		if newline := strings.LastIndexByte(text[:cut], '\n'); newline >= cut/2 {
			cut = newline + 1
		}
		parts = append(parts, text[:cut])
		text = text[cut:]
	}
}

// sendMessage sends one message. A part of a split answer can end inside a
// Markdown entity, which Telegram rejects, so it is retried as plain text.
func (a *Adapter) sendMessage(ctx context.Context, chatID, threadID, text string) error {
	body := map[string]interface{}{
		"chat_id":    chatID,
		"text":       text,
		"parse_mode": "Markdown",
	}
	if threadID != "" {
		if tid, err := strconv.Atoi(threadID); err == nil {
			body["message_thread_id"] = tid
		}
	}
	err := a.callAPI(ctx, "sendMessage", body)
	if err != nil {
		logger.Warnf(ctx, "[Telegram] Markdown send failed, retrying plain: %v", err)
		delete(body, "parse_mode")
		err = a.callAPI(ctx, "sendMessage", body)
	}
	return err
}

func (a *Adapter) editMessage(ctx context.Context, chatID, messageID, text, parseMode string) error {
	body := map[string]interface{}{
		"chat_id":    chatID,
		"message_id": json.Number(messageID),
		"text":       text,
	}
	if parseMode != "" {
		body["parse_mode"] = parseMode
	}
	return a.callAPI(ctx, "editMessageText", body)
}

// httpClient is a shared HTTP client with a reasonable timeout for Telegram API calls.
var httpClient = secutils.NewSSRFSafeHTTPClient(secutils.SSRFSafeHTTPClientConfig{
	Timeout:      15 * time.Second,
	MaxRedirects: 5,
})

// callAPI calls the Telegram Bot API, discarding the result.
func (a *Adapter) callAPI(ctx context.Context, method string, body interface{}) error {
	return a.callAPIWithResult(ctx, method, body, nil)
}

// callAPIWithResult calls the Telegram Bot API and optionally decodes the result field.
func (a *Adapter) callAPIWithResult(ctx context.Context, method string, body interface{}, result interface{}) error {
	url := fmt.Sprintf("https://api.telegram.org/bot%s/%s", a.botToken, method)

	jsonBody, err := json.Marshal(body)
	if err != nil {
		return fmt.Errorf("marshal body: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(jsonBody))
	if err != nil {
		return fmt.Errorf("create request: %w", redactToken(err, a.botToken))
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("do request: %w", redactToken(err, a.botToken))
	}
	defer resp.Body.Close()

	// A failed call carries error_code and description and no result.
	var apiResp struct {
		OK          bool            `json:"ok"`
		Result      json.RawMessage `json:"result"`
		ErrorCode   int             `json:"error_code"`
		Description string          `json:"description"`
	}
	if err := im.DecodeIMResponse(resp.Body, &apiResp); err != nil {
		return fmt.Errorf("decode response: %w", err)
	}
	if !apiResp.OK {
		return fmt.Errorf("telegram API %s failed (%d): %s", method, apiResp.ErrorCode, apiResp.Description)
	}
	if result != nil {
		if err := json.Unmarshal(apiResp.Result, result); err != nil {
			return fmt.Errorf("decode result: %w", err)
		}
	}
	return nil
}

// ── StreamSender implementation (edit message in-place) ──

// minEditInterval is the minimum time between consecutive editMessageText calls
// to avoid hitting Telegram's rate limit (~30 msg/sec global, ~20 edit/min per chat).
const minEditInterval = 500 * time.Millisecond

type streamState struct {
	mu        sync.Mutex
	content   strings.Builder
	msgID     string // Telegram message ID of the "thinking" message
	chatID    string
	lastEdit  time.Time // last successful editMessageText timestamp
	createdAt time.Time // for orphan stream detection
}

const (
	streamOrphanTTL      = 5 * time.Minute
	streamReaperInterval = 1 * time.Minute
)

var (
	streamsMu       sync.Mutex
	streams         = map[string]*streamState{}
	startReaperOnce sync.Once
	reaperStopCh    = make(chan struct{})
)

// startStreamReaper starts a background goroutine (once) that periodically
// removes orphaned stream entries. This prevents memory leaks when EndStream
// is never called due to panics or pipeline errors.
func startStreamReaper() {
	startReaperOnce.Do(func() {
		go func() {
			ticker := time.NewTicker(streamReaperInterval)
			defer ticker.Stop()
			for {
				select {
				case <-ticker.C:
					cutoff := time.Now().Add(-streamOrphanTTL)
					streamsMu.Lock()
					for id, state := range streams {
						if state.createdAt.Before(cutoff) {
							delete(streams, id)
						}
					}
					streamsMu.Unlock()
				case <-reaperStopCh:
					return
				}
			}
		}()
	})
}

func (a *Adapter) StartStream(ctx context.Context, incoming *im.IncomingMessage) (string, error) {
	chatID := resolveChatID(incoming)

	// Send initial "thinking" message
	body := map[string]interface{}{
		"chat_id": chatID,
		"text":    im.ThinkingPlaceholder(ctx),
	}
	if incoming.ThreadID != "" {
		if tid, err := strconv.Atoi(incoming.ThreadID); err == nil {
			body["message_thread_id"] = tid
		}
	}
	var sentMsg struct {
		MessageID int `json:"message_id"`
	}
	if err := a.callAPIWithResult(ctx, "sendMessage", body, &sentMsg); err != nil {
		return "", fmt.Errorf("telegram start stream: %w", err)
	}

	msgID := fmt.Sprintf("%d", sentMsg.MessageID)
	streamID := fmt.Sprintf("%s:%s", chatID, msgID)

	streamsMu.Lock()
	streams[streamID] = &streamState{
		msgID:     msgID,
		chatID:    chatID,
		createdAt: time.Now(),
	}
	streamsMu.Unlock()

	logger.Infof(ctx, "[Telegram] Streaming started: stream_id=%s", streamID)
	return streamID, nil
}

func (a *Adapter) UpdateStreamContent(ctx context.Context, incoming *im.IncomingMessage, streamID string, fullContent string) error {
	if fullContent == "" {
		return nil
	}

	streamsMu.Lock()
	state, ok := streams[streamID]
	streamsMu.Unlock()
	if !ok {
		return fmt.Errorf("unknown stream ID: %s", streamID)
	}

	state.mu.Lock()
	if time.Since(state.lastEdit) < minEditInterval {
		state.content.Reset()
		state.content.WriteString(fullContent)
		state.mu.Unlock()
		return nil
	}
	state.content.Reset()
	state.content.WriteString(fullContent)
	chatID := state.chatID
	msgID := state.msgID
	state.lastEdit = time.Now()
	state.mu.Unlock()

	if err := a.editMessage(ctx, chatID, msgID, fullContent, ""); err != nil {
		logger.Warnf(ctx, "[Telegram] Failed to update stream content: %v", err)
	}
	return nil
}

func (a *Adapter) FinalizeStream(ctx context.Context, incoming *im.IncomingMessage, streamID string, finalContent string) error {
	streamsMu.Lock()
	state, ok := streams[streamID]
	streamsMu.Unlock()
	if !ok {
		return fmt.Errorf("unknown stream ID: %s", streamID)
	}

	state.mu.Lock()
	state.content.Reset()
	state.content.WriteString(finalContent)
	chatID := state.chatID
	msgID := state.msgID
	state.mu.Unlock()

	// The placeholder holds the first part of an answer over the message
	// limit; the rest follows as new messages.
	parts := splitMessageText(finalContent)
	if err := a.editMessage(ctx, chatID, msgID, parts[0], "Markdown"); err != nil {
		logger.Warnf(ctx, "[Telegram] Markdown finalize failed, retrying plain: %v", err)
		if retryErr := a.editMessage(ctx, chatID, msgID, parts[0], ""); retryErr != nil {
			logger.Warnf(ctx, "[Telegram] Failed to finalize stream: %v", retryErr)
		}
	}
	for _, part := range parts[1:] {
		if strings.TrimSpace(part) == "" {
			continue // Telegram rejects a message with no text
		}
		if err := a.sendMessage(ctx, chatID, incoming.ThreadID, part); err != nil {
			return fmt.Errorf("telegram finalize stream: %w", err)
		}
	}
	return nil
}

func (a *Adapter) SendStreamChunk(ctx context.Context, incoming *im.IncomingMessage, streamID string, content string) error {
	return a.UpdateStreamContent(ctx, incoming, streamID, content)
}

func (a *Adapter) EndStream(ctx context.Context, incoming *im.IncomingMessage, streamID string) error {
	streamsMu.Lock()
	_, ok := streams[streamID]
	delete(streams, streamID)
	streamsMu.Unlock()

	if !ok {
		return nil
	}

	logger.Infof(ctx, "[Telegram] Streaming ended: stream_id=%s", streamID)
	return nil
}

// ── FileDownloader implementation ──

func (a *Adapter) DownloadFile(ctx context.Context, msg *im.IncomingMessage) (io.ReadCloser, string, error) {
	if msg.FileKey == "" {
		return nil, "", fmt.Errorf("file_key is required")
	}

	// Get file path via getFile API
	var fileInfo struct {
		FilePath string `json:"file_path"`
		FileSize int64  `json:"file_size"`
	}
	if err := a.callAPIWithResult(ctx, "getFile", map[string]string{"file_id": msg.FileKey}, &fileInfo); err != nil {
		return nil, "", fmt.Errorf("get file info: %w", err)
	}

	// Download the file
	downloadURL := fmt.Sprintf("https://api.telegram.org/file/bot%s/%s", a.botToken, fileInfo.FilePath)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, downloadURL, nil)
	if err != nil {
		return nil, "", fmt.Errorf("create download request: %w", redactToken(err, a.botToken))
	}

	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, "", fmt.Errorf("download file: %w", redactToken(err, a.botToken))
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, "", fmt.Errorf("download failed with status %d", resp.StatusCode)
	}

	return resp.Body, msg.FileName, nil
}
