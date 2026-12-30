package browserskill

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
)

// fakeDaemon answers the first frame with reply(id, params).
func fakeDaemon(t *testing.T, reply func(id string, params map[string]any) map[string]any) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = c.Close() }()
		var req struct {
			ID     string         `json:"id"`
			Params map[string]any `json:"params"`
		}
		if c.ReadJSON(&req) != nil {
			return
		}
		_ = c.WriteJSON(reply(req.ID, req.Params))
		// Like the daemon, close once the refusal is written.
		_, _, _ = c.ReadMessage()
	}))
	t.Cleanup(server.Close)
	return "ws" + strings.TrimPrefix(server.URL, "http")
}

type relayOutcome struct {
	reply []byte
	ext   handshakeIdentity
	err   error
}

// relayThrough runs relayHandshake between a test extension and the daemon,
// delivering any reply the way ServeHTTP does, and returns what the extension
// received.
func relayThrough(t *testing.T, daemonURL string, handshake map[string]any) (map[string]any, relayOutcome) {
	t.Helper()
	outcomes := make(chan relayOutcome, 1)
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		up, _, err := websocket.DefaultDialer.Dial(daemonURL, nil)
		if err != nil {
			outcomes <- relayOutcome{err: err}
			return
		}
		defer func() { _ = up.Close() }()
		conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			outcomes <- relayOutcome{err: err}
			return
		}
		defer func() { _ = conn.Close() }()
		reply, ext, err := relayHandshake(conn, up, "gateway-lease")
		reportHandshakeRejection(conn, err)
		if err == nil {
			_ = conn.WriteMessage(websocket.TextMessage, reply)
		}
		outcomes <- relayOutcome{reply, ext, err}
		if err == nil || rejectionOf(err, ext) != nil {
			_, _, _ = conn.ReadMessage()
		}
	}))
	defer gateway.Close()
	ws, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(gateway.URL, "http"), nil)
	require.NoError(t, err)
	defer func() { _ = ws.Close() }()
	require.NoError(t, ws.WriteJSON(handshake))
	var got map[string]any
	require.NoError(t, ws.SetReadDeadline(time.Now().Add(5*time.Second)))
	if ws.ReadJSON(&got) != nil {
		got = nil // the gateway closed without forwarding a reply
	}
	select {
	case o := <-outcomes:
		return got, o
	case <-time.After(5 * time.Second):
		t.Fatal("relay did not finish")
		return nil, relayOutcome{}
	}
}

func extensionHandshake(version, protocol string) map[string]any {
	return map[string]any{
		"id": "hs-1", "method": "system.handshake",
		"params": map[string]any{
			"client": "browser-skill-extension", "version": version,
			"protocol_version": protocol, "min_compatible_protocol": protocol,
			"instance_id": "extension-claimed", "label": "fixture",
			"browser": map[string]string{"name": "chrome", "version": "140"},
		},
	}
}

func TestRelayHandshakeDiagnosesDaemonRejection(t *testing.T) {
	daemon := fakeDaemon(t, func(id string, params map[string]any) map[string]any {
		return map[string]any{"id": id, "error": map[string]any{
			"code":    "version_too_old",
			"message": "protocol major mismatch (peer=2.0, local=1.8)",
			"data": map[string]any{
				"peer_protocol_version":   params["protocol_version"],
				"peer_version":            params["version"],
				"daemon_protocol_version": "1.8",
				"daemon_version":          "0.4.1",
				"min_compatible_protocol": "1.6",
			},
		}}
	})
	got, outcome := relayThrough(t, daemon, extensionHandshake("0.6.0", "2.0"))

	// The extension receives the daemon's typed refusal, not a bare disconnect.
	require.Equal(t, "hs-1", got["id"])
	require.Equal(t, "version_too_old", got["error"].(map[string]any)["code"])

	rejection := rejectionOf(outcome.err, outcome.ext)
	require.NotNil(t, rejection, "err = %v", outcome.err)
	require.Equal(t, "version_too_old", rejection.Code)
	require.Equal(t, "0.6.0", rejection.ExtensionVersion)
	require.Equal(t, "2.0", rejection.ExtensionProtocol)
	require.Equal(t, "0.4.1", rejection.DaemonVersion)
	require.Equal(t, "1.8", rejection.DaemonProtocol)

	msg := handshakeFailureLog("device-1", rejection, outcome.ext)
	for _, want := range []string{"device-1", "version_too_old", "extension 0.6.0 protocol 2.0", "daemon 0.4.1 protocol 1.8"} {
		require.Contains(t, msg, want)
	}

	// The relay's error reaches the connection status with the same diagnosis.
	d := &device{}
	d.noteHandshakeFailure(t.Context(), "device-1", outcome.err, outcome.ext)
	d.mu.Lock()
	defer d.mu.Unlock()
	reported := d.handshakeErrorLocked(time.Now())
	require.NotNil(t, reported)
	require.Equal(t, "version_too_old", reported.Code)
	require.Equal(t, "0.6.0", reported.ExtensionVersion)
	require.Equal(t, "0.4.1", reported.DaemonVersion)
}

func TestRelayHandshakeAcceptsCompatibleDaemon(t *testing.T) {
	var sentInstance any
	daemon := fakeDaemon(t, func(id string, params map[string]any) map[string]any {
		sentInstance = params["instance_id"]
		return map[string]any{"id": id, "result": map[string]any{
			"server": "bsk", "version": "0.6.0", "protocol_version": "2.0",
		}}
	})
	got, outcome := relayThrough(t, daemon, extensionHandshake("0.6.0", "2.0"))
	require.NoError(t, outcome.err)
	require.Nil(t, got["error"])
	require.Equal(t, "0.6.0", outcome.ext.version)
	require.Equal(t, "gateway-lease", sentInstance, "the gateway, not the extension, assigns the instance id")
}

func TestRelayHandshakeRejectsReplyWithoutProtocol(t *testing.T) {
	daemon := fakeDaemon(t, func(id string, _ map[string]any) map[string]any {
		return map[string]any{"id": id, "result": map[string]any{}}
	})
	got, outcome := relayThrough(t, daemon, extensionHandshake("0.6.0", "2.0"))
	require.Nil(t, got, "a malformed success is not forwarded")
	require.Nil(t, outcome.reply)
	require.Error(t, outcome.err)
	require.Nil(t, rejectionOf(outcome.err, outcome.ext))
	require.Contains(t, handshakeFailureLog("device-1", outcome.err, outcome.ext), "extension 0.6.0 protocol 2.0")
}

func TestRejectionFromReply(t *testing.T) {
	ext := handshakeIdentity{version: "0.6.0", protocol: "2.0"}
	require.Nil(t, rejectionFromReply(nil, ext))
	require.Nil(t, rejectionFromReply(json.RawMessage(`null`), ext))
	// An untyped error still yields a usable diagnosis from the extension's declaration.
	r := rejectionFromReply(json.RawMessage(`{"message":"first frame must be system.handshake"}`), ext)
	require.Equal(t, "handshake_rejected", r.Code)
	require.Equal(t, "0.6.0", r.ExtensionVersion)
	require.Equal(t, "2.0", r.ExtensionProtocol)
	// Oversized daemon text is bounded before it reaches logs or the UI.
	r = rejectionFromReply(json.RawMessage(`{"code":"x","message":"`+strings.Repeat("m", 2000)+`"}`), ext)
	require.Len(t, r.Message, 512)
}

func TestHandshakeFailureLogThrottleAndStatus(t *testing.T) {
	m := NewManager()
	m.binary = "/nonexistent/bsk"
	t.Cleanup(m.Close)
	scope := Scope{1, "alice"}
	d := &device{tasks: map[string]*task{}}
	m.mu.Lock()
	m.devices[scope.key()] = d
	m.mu.Unlock()

	now := time.Now()
	rejection := &HandshakeRejection{
		Code: "version_too_old", Message: "protocol major mismatch",
		ExtensionProtocol: "2.0", DaemonProtocol: "1.8", At: now,
	}
	d.mu.Lock()
	require.True(t, d.noteHandshakeFailureLocked(rejection, now), "first failure is logged")
	require.False(t, d.noteHandshakeFailureLocked(rejection, now.Add(time.Second)), "reconnect storm is throttled")
	require.True(t, d.noteHandshakeFailureLocked(rejection, now.Add(handshakeLogInterval+time.Second)))
	other := errors.New("i/o timeout")
	require.True(t, d.noteHandshakeFailureLocked(other, now.Add(handshakeLogInterval+2*time.Second)),
		"a different failure is logged at once")
	d.mu.Unlock()

	status := m.Status(scope, "")
	require.False(t, status.Connected)
	require.NotNil(t, status.HandshakeError)
	require.Equal(t, "version_too_old", status.HandshakeError.Code)

	d.mu.Lock()
	d.handshakeError.At = time.Now().Add(-handshakeErrorTTL - time.Second)
	d.mu.Unlock()
	require.Nil(t, m.Status(scope, "").HandshakeError, "stale rejections expire")

	d.mu.Lock()
	d.handshakeError = rejection
	d.handshakeError.At = time.Now()
	d.clearHandshakeFailureLocked()
	d.mu.Unlock()
	require.Nil(t, m.Status(scope, "").HandshakeError, "a successful handshake clears the rejection")
}
