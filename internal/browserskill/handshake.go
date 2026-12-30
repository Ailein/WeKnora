package browserskill

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/logger"
)

const (
	// handshakeErrorTTL bounds how long a rejected handshake is reported after
	// the extension stops retrying, e.g. once it is updated or removed.
	handshakeErrorTTL = 2 * time.Minute
	// handshakeLogInterval throttles identical warnings: a rejected extension
	// reconnects several times a second.
	handshakeLogInterval = time.Minute
)

// HandshakeRejection is the daemon's typed refusal of an extension handshake,
// for example a protocol major mismatch after only one side was upgraded.
type HandshakeRejection struct {
	Code              string    `json:"code"`
	Message           string    `json:"message"`
	ExtensionVersion  string    `json:"extension_version,omitempty"`
	ExtensionProtocol string    `json:"extension_protocol,omitempty"`
	DaemonVersion     string    `json:"daemon_version,omitempty"`
	DaemonProtocol    string    `json:"daemon_protocol,omitempty"`
	MinProtocol       string    `json:"min_compatible_protocol,omitempty"`
	At                time.Time `json:"at"`
}

func (r *HandshakeRejection) Error() string {
	return "BrowserSkill daemon rejected the extension handshake: " + r.Code + ": " + r.Message
}

// handshakeIdentity is what the extension declares about itself.
type handshakeIdentity struct {
	version  string
	protocol string
}

func extensionIdentity(params map[string]json.RawMessage) handshakeIdentity {
	return handshakeIdentity{
		version:  boundedString(params["version"]),
		protocol: boundedString(params["protocol_version"]),
	}
}

// boundedString decodes a short, extension-supplied string for logs and UI.
func boundedString(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) != nil || len(s) > 64 {
		return ""
	}
	return strings.TrimSpace(s)
}

// rejectionFromReply decodes a daemon error reply into a rejection. It returns
// nil when the reply carries no error object.
func rejectionFromReply(raw json.RawMessage, ext handshakeIdentity) *HandshakeRejection {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var e struct {
		Code    string `json:"code"`
		Message string `json:"message"`
		Data    struct {
			PeerVersion    string `json:"peer_version"`
			PeerProtocol   string `json:"peer_protocol_version"`
			DaemonVersion  string `json:"daemon_version"`
			DaemonProtocol string `json:"daemon_protocol_version"`
			MinProtocol    string `json:"min_compatible_protocol"`
		} `json:"data"`
	}
	_ = json.Unmarshal(raw, &e)
	r := &HandshakeRejection{
		Code:              truncate(e.Code, 64),
		Message:           truncate(e.Message, 512),
		ExtensionVersion:  firstNonEmpty(truncate(e.Data.PeerVersion, 64), ext.version),
		ExtensionProtocol: firstNonEmpty(truncate(e.Data.PeerProtocol, 16), ext.protocol),
		DaemonVersion:     truncate(e.Data.DaemonVersion, 64),
		DaemonProtocol:    truncate(e.Data.DaemonProtocol, 16),
		MinProtocol:       truncate(e.Data.MinProtocol, 16),
		At:                time.Now(),
	}
	if r.Code == "" {
		r.Code = "handshake_rejected"
	}
	if r.Message == "" {
		r.Message = "the daemon refused the extension"
	}
	return r
}

func truncate(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) > n {
		return s[:n]
	}
	return s
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// handshakeFailureLog describes a failed handshake without credentials.
func handshakeFailureLog(recordID string, err error, ext handshakeIdentity) string {
	if r, ok := err.(*HandshakeRejection); ok {
		return fmt.Sprintf(
			"BrowserSkill handshake rejected for device %s: %s: %s "+
				"(extension %s protocol %s, daemon %s protocol %s); "+
				"install a matching extension or rebuild bsk from the same source baseline",
			recordID, r.Code, r.Message,
			orUnknown(r.ExtensionVersion), orUnknown(r.ExtensionProtocol),
			orUnknown(r.DaemonVersion), orUnknown(r.DaemonProtocol),
		)
	}
	return fmt.Sprintf(
		"BrowserSkill handshake failed for device %s (extension %s protocol %s): %v",
		recordID, orUnknown(ext.version), orUnknown(ext.protocol), err,
	)
}

func orUnknown(s string) string {
	if s == "" {
		return "unknown"
	}
	return s
}

// rejectionOf returns the diagnosis carried by a relay error, or nil when the
// handshake failed for another reason than a refusal by the daemon.
func rejectionOf(err error, ext handshakeIdentity) *HandshakeRejection {
	var rejected *handshakeReject
	if !errors.As(err, &rejected) {
		return nil
	}
	var reply struct {
		Error json.RawMessage `json:"error"`
	}
	_ = json.Unmarshal(rejected.frame, &reply)
	return rejectionFromReply(reply.Error, ext)
}

// noteHandshakeFailure records a failed handshake for status reporting and logs
// it, at most once per device and cause per handshakeLogInterval.
func (d *device) noteHandshakeFailure(ctx context.Context, recordID string, err error, ext handshakeIdentity) {
	if rejection := rejectionOf(err, ext); rejection != nil {
		err = rejection
	}
	d.mu.Lock()
	logNow := d.noteHandshakeFailureLocked(err, time.Now())
	d.mu.Unlock()
	if logNow {
		logger.Warn(ctx, handshakeFailureLog(recordID, err, ext))
	}
}

// noteHandshakeFailureLocked records a rejection for status reporting and
// reports whether this failure should be logged now. Callers hold d.mu.
func (d *device) noteHandshakeFailureLocked(err error, now time.Time) bool {
	key := err.Error()
	if r, ok := err.(*HandshakeRejection); ok {
		d.handshakeError = r
		key = r.Code + "|" + r.ExtensionProtocol + "|" + r.DaemonProtocol
	}
	if key == d.handshakeLogKey && now.Sub(d.handshakeLoggedAt) < handshakeLogInterval {
		return false
	}
	d.handshakeLogKey = key
	d.handshakeLoggedAt = now
	return true
}

// clearHandshakeFailureLocked forgets a rejection after a successful handshake.
func (d *device) clearHandshakeFailureLocked() {
	d.handshakeError = nil
	d.handshakeLogKey = ""
	d.handshakeLoggedAt = time.Time{}
}

// handshakeErrorLocked returns a copy of a recent rejection. Callers hold d.mu.
func (d *device) handshakeErrorLocked(now time.Time) *HandshakeRejection {
	if d.handshakeError == nil || now.Sub(d.handshakeError.At) > handshakeErrorTTL {
		return nil
	}
	r := *d.handshakeError
	return &r
}
