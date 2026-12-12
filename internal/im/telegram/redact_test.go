package telegram

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"syscall"
	"testing"

	"github.com/Tencent/WeKnora/internal/im"
)

const secretToken = "123456:AAH-secret-token"

// failNetwork makes every Bot API call fail before Telegram answers, the way a
// dropped connection does: the client's error then quotes the request URL.
func failNetwork(t *testing.T) {
	t.Helper()
	previousAPI, previousUpload := httpClient, uploadClient
	t.Cleanup(func() { httpClient, uploadClient = previousAPI, previousUpload })
	client := &http.Client{Transport: apiTransport(func(*http.Request) (*http.Response, error) {
		return nil, syscall.ECONNRESET
	})}
	httpClient, uploadClient = client, client
}

func assertNoToken(t *testing.T, what string, err error) {
	t.Helper()
	if err == nil {
		t.Fatalf("%s: expected an error", what)
	}
	if strings.Contains(err.Error(), secretToken) {
		t.Errorf("%s error shows the bot token: %v", what, err)
	}
	if !strings.Contains(err.Error(), "<bot-token>") || !errors.Is(err, syscall.ECONNRESET) {
		t.Errorf("%s error = %v, want the redacted URL and the cause", what, err)
	}
}

func TestFailedCallsKeepTheBotTokenOutOfTheirErrors(t *testing.T) {
	failNetwork(t)
	adapter := NewWebhookAdapter(secretToken, "")

	err := adapter.SendReply(context.Background(), operatorDM, &im.ReplyMessage{Content: "你好"})
	assertNoToken(t, "sendMessage", err)

	err = adapter.SendReply(context.Background(), operatorDM, &im.ReplyMessage{
		Attachments: []*im.ReplyAttachment{{Kind: im.MessageTypeFile, FileName: "a.pdf", Data: []byte("pdf")}},
	})
	assertNoToken(t, "sendDocument", err)

	client := NewLongConnClient(secretToken, nil)
	client.httpClient = httpClient
	_, err = client.getUpdates(context.Background())
	assertNoToken(t, "getUpdates", err)
}

func TestRedactTokenLeavesOtherErrorsAlone(t *testing.T) {
	plain := errors.New("decode response: EOF")
	if got := redactToken(plain, secretToken); got != plain {
		t.Errorf("redactToken changed an error without a URL: %v", got)
	}
	if got := redactToken(nil, secretToken); got != nil {
		t.Errorf("redactToken(nil) = %v", got)
	}
}
