package telegram

import (
	"errors"
	"net/url"
	"strings"
)

// redactToken keeps the bot token out of a failed request's error. Every Bot
// API URL carries the token, the HTTP client quotes the URL in its error, and
// these errors reach the logs and, for an operator's manual reply, the
// console. The error chain is kept, so errors.Is still finds a timeout.
func redactToken(err error, token string) error {
	var urlErr *url.Error
	if token == "" || !errors.As(err, &urlErr) || !strings.Contains(urlErr.URL, token) {
		return err
	}
	redacted := *urlErr
	redacted.URL = strings.ReplaceAll(urlErr.URL, token, "<bot-token>")
	return &redacted
}
