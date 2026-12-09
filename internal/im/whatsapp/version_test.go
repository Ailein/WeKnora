package whatsapp

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/im"
	"github.com/stretchr/testify/require"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types/events"
)

// stubVersionFetch replaces the web lookup and restores the process-wide
// version state afterwards.
func stubVersionFetch(t *testing.T, fetch func() (*store.WAVersionContainer, error)) *int {
	t.Helper()
	calls := 0
	origFetch, origVersion := fetchLatestVersion, store.GetWAVersion()
	versionMu.Lock()
	origChecked := versionChecked
	versionChecked = time.Time{}
	versionMu.Unlock()
	fetchLatestVersion = func(context.Context) (*store.WAVersionContainer, error) {
		calls++
		return fetch()
	}
	t.Cleanup(func() {
		fetchLatestVersion = origFetch
		store.SetWAVersion(origVersion)
		versionMu.Lock()
		versionChecked = origChecked
		versionMu.Unlock()
	})
	return &calls
}

func bumped(by uint32) *store.WAVersionContainer {
	v := store.GetWAVersion()
	v[2] += by
	return &v
}

func TestNewerVersion(t *testing.T) {
	require.True(t, newerVersion(store.WAVersionContainer{2, 3000, 2}, store.WAVersionContainer{2, 3000, 1}))
	require.True(t, newerVersion(store.WAVersionContainer{2, 3001, 0}, store.WAVersionContainer{2, 3000, 9}))
	require.False(t, newerVersion(store.WAVersionContainer{2, 3000, 1}, store.WAVersionContainer{2, 3000, 1}))
	require.False(t, newerVersion(store.WAVersionContainer{2, 3000, 1}, store.WAVersionContainer{2, 3000, 2}))
}

func TestRefreshWAVersionAdoptsNewerOnlyAndThrottles(t *testing.T) {
	latest := bumped(10)
	calls := stubVersionFetch(t, func() (*store.WAVersionContainer, error) { return latest, nil })
	ctx := context.Background()

	require.True(t, refreshWAVersion(ctx, false))
	require.Equal(t, *latest, store.GetWAVersion())
	require.False(t, refreshWAVersion(ctx, false), "a second check within the interval is skipped")
	require.Equal(t, 1, *calls)

	// Never downgrade, even on a forced check.
	older := bumped(0)
	older[2] -= 5
	latest = older
	require.False(t, refreshWAVersion(ctx, true))
	require.NotEqual(t, *older, store.GetWAVersion())
	require.Equal(t, 2, *calls)
}

func TestRefreshWAVersionKeepsCurrentOnFailure(t *testing.T) {
	before := store.GetWAVersion()
	stubVersionFetch(t, func() (*store.WAVersionContainer, error) { return nil, errors.New("offline") })
	require.False(t, refreshWAVersion(context.Background(), true))
	require.Equal(t, before, store.GetWAVersion())
}

func newRecoveryAdapter(ctx context.Context) (*Adapter, *[]string) {
	ops := &[]string{}
	a := &Adapter{
		channelID: "ch", state: im.ChannelStateConnecting, stateSince: time.Now(),
		connect:    func() error { *ops = append(*ops, "connect"); return nil },
		disconnect: func() { *ops = append(*ops, "disconnect") },
	}
	a.runCtx = ctx
	return a, ops
}

func TestRecoverOutdatedReconnectsWithNewerVersion(t *testing.T) {
	latest := bumped(7)
	stubVersionFetch(t, func() (*store.WAVersionContainer, error) { return latest, nil })
	a, ops := newRecoveryAdapter(context.Background())

	a.trackConnState(&events.ClientOutdated{})
	require.Equal(t, im.ChannelStateError, a.ChannelStatus().State)
	a.recoverOutdated()

	require.Equal(t, []string{"disconnect", "connect"}, *ops)
	require.Equal(t, *latest, store.GetWAVersion())
	require.Equal(t, im.ChannelStateConnecting, a.ChannelStatus().State)
}

func TestRecoverOutdatedWithoutNewerVersionStaysInError(t *testing.T) {
	current := store.GetWAVersion()
	stubVersionFetch(t, func() (*store.WAVersionContainer, error) { return &current, nil })
	a, ops := newRecoveryAdapter(context.Background())

	a.recoverOutdated()

	require.Empty(t, *ops, "retrying with a rejected version is pointless")
	status := a.ChannelStatus()
	require.Equal(t, im.ChannelStateError, status.State)
	require.Contains(t, status.Detail, "upgrade the whatsmeow dependency")
}

func TestRecoverOutdatedNeverReopensAStoppedChannel(t *testing.T) {
	latest := bumped(3)
	stubVersionFetch(t, func() (*store.WAVersionContainer, error) { return latest, nil })
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	a, ops := newRecoveryAdapter(ctx)

	a.recoverOutdated()

	require.Empty(t, *ops, "a stopped channel must not open a second socket")
}
