package telegram

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"path"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/im"
)

// sentCall is one Bot API call: a JSON one (fields from its body) or a file
// upload (fields from its form, plus the file part).
type sentCall struct {
	method   string
	fields   map[string]string
	part     string // form name of the file part
	fileName string
	mimeType string
	data     []byte
}

// stubTelegram answers every Bot API call, JSON and upload alike, in place of
// api.telegram.org and records them in order. answer returns the response
// body for a call; "" means success.
func stubTelegram(t *testing.T, answer func(sentCall) string) *[]sentCall {
	t.Helper()
	previousAPI, previousUpload := httpClient, uploadClient
	t.Cleanup(func() { httpClient, uploadClient = previousAPI, previousUpload })

	var calls []sentCall
	client := &http.Client{Transport: apiTransport(func(r *http.Request) (*http.Response, error) {
		call := sentCall{method: path.Base(r.URL.Path), fields: map[string]string{}}
		mediaType, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil {
			t.Errorf("%s content type: %v", call.method, err)
		}
		if mediaType == "multipart/form-data" {
			reader := multipart.NewReader(r.Body, params["boundary"])
			for {
				part, err := reader.NextPart()
				if err == io.EOF {
					break
				}
				if err != nil {
					t.Fatalf("%s form: %v", call.method, err)
				}
				data, _ := io.ReadAll(part)
				if part.FileName() == "" {
					call.fields[part.FormName()] = string(data)
					continue
				}
				call.part, call.fileName, call.data = part.FormName(), part.FileName(), data
				call.mimeType = part.Header.Get("Content-Type")
			}
		} else {
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode %s body: %v", call.method, err)
			}
			for k, v := range body {
				if s, ok := v.(string); ok {
					call.fields[k] = s
				} else {
					raw, _ := json.Marshal(v)
					call.fields[k] = string(raw)
				}
			}
		}
		calls = append(calls, call)

		response := `{"ok":true,"result":{}}`
		if answer != nil {
			if custom := answer(call); custom != "" {
				response = custom
			}
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(response)),
		}, nil
	})}
	httpClient, uploadClient = client, client
	return &calls
}

func methods(calls []sentCall) string {
	names := make([]string, len(calls))
	for i, call := range calls {
		names[i] = call.method
	}
	return strings.Join(names, ",")
}

// A manual reply's envelope: rebuilt from the stored conversation, so it has
// no message ID, and a private chat has no chat ID.
var operatorDM = &im.IncomingMessage{Platform: im.PlatformTelegram, UserID: "7000012345", ChatType: im.ChatTypeDirect}

func TestSendReplySendsFilesAfterTheText(t *testing.T) {
	calls := stubTelegram(t, nil)
	poster := []byte("\x89PNG poster")
	brief := []byte("%PDF brief")

	err := NewWebhookAdapter("token", "").SendReply(context.Background(), operatorDM, &im.ReplyMessage{
		Content: "你好，海报和职位说明在下面",
		IsFinal: true,
		Attachments: []*im.ReplyAttachment{
			{Kind: im.MessageTypeImage, FileName: "poster.png", MimeType: "image/png", Data: poster},
			{Kind: im.MessageTypeFile, FileName: "职位说明.pdf", MimeType: "application/pdf", Data: brief},
		},
	})
	if err != nil {
		t.Fatalf("SendReply: %v", err)
	}
	if got := methods(*calls); got != "sendMessage,sendPhoto,sendDocument" {
		t.Fatalf("calls = %s, want the text, then the photo, then the document", got)
	}
	text, photo, doc := (*calls)[0], (*calls)[1], (*calls)[2]
	if text.fields["chat_id"] != "7000012345" || text.fields["text"] != "你好，海报和职位说明在下面" {
		t.Errorf("text call = %+v, want the reply sent to the user's private chat", text.fields)
	}
	if photo.fields["chat_id"] != "7000012345" || photo.part != "photo" || photo.fileName != "poster.png" ||
		photo.mimeType != "image/png" || !bytes.Equal(photo.data, poster) {
		t.Errorf("photo call = %+v (%s %q %s), want poster.png as the photo part",
			photo.fields, photo.part, photo.fileName, photo.mimeType)
	}
	if _, ok := photo.fields["message_thread_id"]; ok {
		t.Errorf("a private chat has no topic, got message_thread_id %q", photo.fields["message_thread_id"])
	}
	if doc.fields["chat_id"] != "7000012345" || doc.part != "document" || doc.fileName != "职位说明.pdf" ||
		doc.mimeType != "application/pdf" || !bytes.Equal(doc.data, brief) {
		t.Errorf("document call = %+v (%s %q %s), want 职位说明.pdf as the document part",
			doc.fields, doc.part, doc.fileName, doc.mimeType)
	}
}

func TestSendReplySendsFilesInTheTopic(t *testing.T) {
	calls := stubTelegram(t, nil)
	topic := &im.IncomingMessage{
		Platform: im.PlatformTelegram, UserID: "42", ChatID: "-1001234567890", ThreadID: "77",
		ChatType: im.ChatTypeGroup,
	}

	err := NewWebhookAdapter("token", "").SendReply(context.Background(), topic, &im.ReplyMessage{
		Content:     "见附件",
		Attachments: []*im.ReplyAttachment{{Kind: im.MessageTypeFile, FileName: "a.pdf", Data: []byte("pdf")}},
	})
	if err != nil {
		t.Fatalf("SendReply: %v", err)
	}
	for _, call := range *calls {
		if call.fields["chat_id"] != "-1001234567890" || call.fields["message_thread_id"] != "77" {
			t.Errorf("%s went to chat %q topic %q, want the group's topic 77",
				call.method, call.fields["chat_id"], call.fields["message_thread_id"])
		}
	}
	if doc := (*calls)[1]; doc.mimeType != "application/octet-stream" {
		t.Errorf("a file without a type went as %q, want application/octet-stream", doc.mimeType)
	}
}

func TestSendReplySendsFilesWithoutAText(t *testing.T) {
	calls := stubTelegram(t, nil)

	err := NewWebhookAdapter("token", "").SendReply(context.Background(), operatorDM, &im.ReplyMessage{
		Attachments: []*im.ReplyAttachment{{Kind: im.MessageTypeFile, FileName: "a.pdf", Data: []byte("pdf")}},
	})
	if err != nil {
		t.Fatalf("SendReply: %v", err)
	}
	if got := methods(*calls); got != "sendDocument" {
		t.Fatalf("calls = %s, want only the document: Telegram refuses a message with no text", got)
	}
}

func TestSendReplySendsAnImageOverThePhotoLimitAsADocument(t *testing.T) {
	calls := stubTelegram(t, nil)
	big := bytes.Repeat([]byte("x"), maxPhotoBytes+1)

	err := NewWebhookAdapter("token", "").SendReply(context.Background(), operatorDM, &im.ReplyMessage{
		Attachments: []*im.ReplyAttachment{
			{Kind: im.MessageTypeImage, FileName: "big.jpg", MimeType: "image/jpeg", Data: big},
		},
	})
	if err != nil {
		t.Fatalf("SendReply: %v", err)
	}
	if got := methods(*calls); got != "sendDocument" {
		t.Fatalf("calls = %s, want the image sent straight as a document", got)
	}
}

func TestSendReplySendsAnImageTelegramRefusesAsAPhotoAsADocument(t *testing.T) {
	calls := stubTelegram(t, func(call sentCall) string {
		if call.method == "sendPhoto" {
			return `{"ok":false,"error_code":400,"description":"Bad Request: IMAGE_PROCESS_FAILED"}`
		}
		return ""
	})

	err := NewWebhookAdapter("token", "").SendReply(context.Background(), operatorDM, &im.ReplyMessage{
		Attachments: []*im.ReplyAttachment{
			{Kind: im.MessageTypeImage, FileName: "photo.heic", MimeType: "image/heic", Data: []byte("heic")},
		},
	})
	if err != nil {
		t.Fatalf("SendReply: %v", err)
	}
	if got := methods(*calls); got != "sendPhoto,sendDocument" {
		t.Fatalf("calls = %s, want the refused photo retried as a document", got)
	}
	if doc := (*calls)[1]; doc.fileName != "photo.heic" || doc.mimeType != "image/heic" {
		t.Errorf("document = %q %s, want the same file", doc.fileName, doc.mimeType)
	}
}

func TestSendReplyStopsAtAFileTelegramRefuses(t *testing.T) {
	// A blocked bot cannot send a document either: no retry, and the files
	// after it are not sent.
	calls := stubTelegram(t, func(call sentCall) string {
		if call.method == "sendPhoto" {
			return `{"ok":false,"error_code":403,"description":"Forbidden: bot was blocked by the user"}`
		}
		return ""
	})

	err := NewWebhookAdapter("token", "").SendReply(context.Background(), operatorDM, &im.ReplyMessage{
		Content: "你好",
		Attachments: []*im.ReplyAttachment{
			{Kind: im.MessageTypeImage, FileName: "a.png", MimeType: "image/png", Data: []byte("png")},
			{Kind: im.MessageTypeFile, FileName: "b.pdf", MimeType: "application/pdf", Data: []byte("pdf")},
		},
	})
	if err == nil {
		t.Fatal("SendReply reported success with the files unsent")
	}
	for _, want := range []string{"attachment 1/2", "sendPhoto", "403", "blocked"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not contain %q", err, want)
		}
	}
	if got := methods(*calls); got != "sendMessage,sendPhoto" {
		t.Fatalf("calls = %s, want nothing after the refused photo", got)
	}
}

func TestSendReplyRefusesAnEmptyFile(t *testing.T) {
	calls := stubTelegram(t, nil)

	err := NewWebhookAdapter("token", "").SendReply(context.Background(), operatorDM, &im.ReplyMessage{
		Attachments: []*im.ReplyAttachment{{Kind: im.MessageTypeFile, FileName: "empty.pdf"}},
	})
	if err == nil || len(*calls) != 0 {
		t.Fatalf("err = %v, calls = %s; want an error and no upload", err, methods(*calls))
	}
}

func TestUploadFileKeepsAFileNameInsideItsQuotes(t *testing.T) {
	calls := stubTelegram(t, nil)

	err := NewWebhookAdapter("token", "").SendReply(context.Background(), operatorDM, &im.ReplyMessage{
		Attachments: []*im.ReplyAttachment{
			{Kind: im.MessageTypeFile, FileName: "排班 \"终版\"\r\n.pdf", Data: []byte("pdf")},
		},
	})
	if err != nil {
		t.Fatalf("SendReply: %v", err)
	}
	if got := (*calls)[0].fileName; got != `排班 "终版".pdf` {
		t.Fatalf("file name = %q, want the quotes kept and the line break dropped", got)
	}
}
