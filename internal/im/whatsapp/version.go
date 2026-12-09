package whatsapp

import (
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/Tencent/WeKnora/internal/logger"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/store"
)

// WhatsApp rejects clients whose web version falls below a moving minimum
// (stream error 405, surfaced as events.ClientOutdated), and whatsmeow then
// stops reconnecting. The version compiled into whatsmeow ages between
// dependency upgrades, so before connecting we adopt web.whatsapp.com's current
// client revision when it is newer. The setting is process-wide.

const (
	versionRefreshInterval = time.Hour
	versionFetchTimeout    = 15 * time.Second
)

var (
	versionMu      sync.Mutex
	versionChecked time.Time
	// fetchLatestVersion is replaced in tests.
	fetchLatestVersion = func(ctx context.Context) (*store.WAVersionContainer, error) {
		return whatsmeow.GetLatestVersion(ctx, &http.Client{Timeout: versionFetchTimeout})
	}
)

// refreshWAVersion adopts the latest published web client version if it is
// newer than the one in use, and reports whether the version changed. Without
// force it checks at most once per versionRefreshInterval. A failed lookup
// keeps the current version: whatsmeow's built-in one is still a valid client.
func refreshWAVersion(ctx context.Context, force bool) bool {
	versionMu.Lock()
	defer versionMu.Unlock()
	if !force && !versionChecked.IsZero() && time.Since(versionChecked) < versionRefreshInterval {
		return false
	}
	versionChecked = time.Now()

	fetchCtx, cancel := context.WithTimeout(ctx, versionFetchTimeout)
	defer cancel()
	latest, err := fetchLatestVersion(fetchCtx)
	if err != nil || latest == nil {
		logger.Warnf(ctx, "[WhatsApp] Could not fetch the latest web client version (keeping %s): %v",
			store.GetWAVersion(), err)
		return false
	}
	current := store.GetWAVersion()
	if !newerVersion(*latest, current) {
		return false
	}
	store.SetWAVersion(*latest)
	logger.Infof(ctx, "[WhatsApp] Updated web client version %s -> %s", current, *latest)
	return true
}

// newerVersion reports whether a is strictly newer than b.
func newerVersion(a, b store.WAVersionContainer) bool {
	for i := range a {
		if a[i] != b[i] {
			return a[i] > b[i]
		}
	}
	return false
}
