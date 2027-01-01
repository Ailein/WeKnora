package whatsapp

import (
	"context"
	"errors"
	"testing"

	_ "github.com/mattn/go-sqlite3"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waAdv"
	"go.mau.fi/whatsmeow/store/sqlstore"
	"go.mau.fi/whatsmeow/types"

	"github.com/Tencent/WeKnora/internal/im"
)

func pn(user string) types.JID  { return types.NewJID(user, types.DefaultUserServer) }
func lid(user string) types.JID { return types.NewJID(user, types.HiddenUserServer) }

func TestResolveOutboundPeer(t *testing.T) {
	const typed = "60123456789"
	cases := []struct {
		name     string
		allow    string
		check    bool
		answer   []types.IsOnWhatsAppResponse
		lookErr  error
		wantUser string
		wantErr  error
	}{
		{
			// Current WhatsApp answers with the LID and the number beside it;
			// the number is what inbound messages are keyed by.
			name: "LID answer with number", allow: "*", check: true,
			answer:   []types.IsOnWhatsAppResponse{{IsIn: true, JID: lid("2000011112222"), PhoneNumber: pn(typed)}},
			wantUser: typed,
		},
		{
			name: "canonical number differs from the typed one", allow: "*", check: true,
			answer:   []types.IsOnWhatsAppResponse{{IsIn: true, JID: lid("2000011112222"), PhoneNumber: pn("60123450000")}},
			wantUser: "60123450000",
		},
		{
			name: "number-only answer", allow: "*", check: true,
			answer:   []types.IsOnWhatsAppResponse{{IsIn: true, JID: pn(typed)}},
			wantUser: typed,
		},
		{
			name: "LID-only answer keeps the typed number", allow: "*", check: true,
			answer:   []types.IsOnWhatsAppResponse{{IsIn: true, JID: lid("2000011112222")}},
			wantUser: typed,
		},
		{
			name: "not registered", allow: "*", check: true,
			answer:  []types.IsOnWhatsAppResponse{{IsIn: false, JID: pn(typed)}},
			wantErr: im.ErrOutboundNotOnPlatform,
		},
		{name: "no answer at all", allow: "*", check: true, wantErr: im.ErrOutboundNotOnPlatform},
		{name: "unchecked", allow: "*", check: false, wantUser: typed},
		{
			name: "allow_from listing the number", allow: "+60 123456789", check: true,
			answer:   []types.IsOnWhatsAppResponse{{IsIn: true, JID: pn(typed)}},
			wantUser: typed,
		},
		{
			// The reply would be dropped by parseMessage.
			name: "allow_from without the number", allow: "60111111111", check: true,
			answer:  []types.IsOnWhatsAppResponse{{IsIn: true, JID: pn(typed)}},
			wantErr: im.ErrOutboundPeerNotAllowed,
		},
		{name: "empty allow_from", allow: "", check: false, wantErr: im.ErrOutboundPeerNotAllowed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := newAdapter("ch-test", nil, parseAllowFrom(tc.allow), nil)
			var queried []string
			a.isOnWhatsApp = func(_ context.Context, phones []string) ([]types.IsOnWhatsAppResponse, error) {
				queried = append(queried, phones...)
				return tc.answer, tc.lookErr
			}
			peer, err := a.ResolveOutboundPeer(context.Background(), typed, tc.check)
			if tc.check && (len(queried) != 1 || queried[0] != "+"+typed) {
				t.Fatalf("lookup queried %v, want [+%s]", queried, typed)
			}
			if !tc.check && len(queried) != 0 {
				t.Fatalf("unchecked resolve looked the number up: %v", queried)
			}
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("err = %v, want %v", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("err = %v", err)
			}
			if peer.UserID != tc.wantUser || peer.Address != tc.wantUser+"@s.whatsapp.net" {
				t.Fatalf("peer = %+v, want user %s", peer, tc.wantUser)
			}
		})
	}
}

// A follow-up to someone WhatsApp gave no number of goes to the chat they wrote
// in. There is no number to look up, and a lookup of the digits would say that
// nobody has them.
func TestResolveOutboundPeerHiddenUser(t *testing.T) {
	const hidden = "251000000000001"
	a := newAdapter("ch-test", nil, parseAllowFrom("*"), nil)
	a.isHiddenUser = func(_ context.Context, user string) bool { return user == hidden }
	a.isOnWhatsApp = func(context.Context, []string) ([]types.IsOnWhatsAppResponse, error) {
		t.Error("a LID was looked up as a number")
		return nil, nil
	}
	for _, check := range []bool{false, true} {
		peer, err := a.ResolveOutboundPeer(context.Background(), hidden, check)
		if err != nil || peer.UserID != hidden || peer.Address != hidden+"@lid" {
			t.Errorf("check=%v: peer = %+v, err %v", check, peer, err)
		}
	}
}

// knownHiddenUser over whatsmeow's own store, as messages leave it.
func TestKnownHiddenUser(t *testing.T) {
	ctx := context.Background()
	container, err := sqlstore.New(ctx, "sqlite3", "file:"+t.TempDir()+"/wa.db?_foreign_keys=on", nil)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = container.Close() })
	device := container.NewDevice()
	self := types.NewJID(testSelfPhone, types.DefaultUserServer)
	self.Device = 12
	device.ID = &self
	device.LID = types.NewJID(testSelfLID, types.HiddenUserServer)
	device.Account = &waAdv.ADVSignedDeviceIdentity{
		Details: []byte{1}, AccountSignatureKey: make([]byte, 32),
		AccountSignature: make([]byte, 64), DeviceSignature: make([]byte, 64),
	}
	if err := container.PutDevice(ctx, device); err != nil {
		t.Fatalf("save device: %v", err)
	}

	const (
		bySession = "251000000000001"
		byContact = "251000000000002"
		mapped    = "15550001111"
		number    = "15550002222"
		stranger  = "15550003333"
	)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(device.Sessions.PutSession(ctx, lid(bySession).SignalAddress().String(), []byte{1}))
	_, _, err = device.Contacts.PutPushName(ctx, lid(byContact), "Ah Seng")
	must(err)
	must(device.LIDs.PutLIDMapping(ctx, lid("251000000000003"), pn(mapped)))
	must(device.Sessions.PutSession(ctx, pn(number).SignalAddress().String(), []byte{1}))
	_, _, err = device.Contacts.PutPushName(ctx, pn(number), "Mei")
	must(err)

	a := newAdapter("ch-test", whatsmeow.NewClient(device, nil), parseAllowFrom("*"), nil)
	for user, want := range map[string]bool{
		bySession: true, byContact: true, mapped: false, number: false, stranger: false,
	} {
		if got := a.knownHiddenUser(ctx, user); got != want {
			t.Errorf("knownHiddenUser(%s) = %v, want %v", user, got, want)
		}
	}
	// A client without a store, as in tests, knows no LID.
	if newAdapter("ch-test", nil, nil, nil).knownHiddenUser(ctx, bySession) {
		t.Error("a LID recognised without a store")
	}
}

func TestResolveOutboundPeerLookupFailure(t *testing.T) {
	a := newAdapter("ch-test", nil, parseAllowFrom("*"), nil)
	a.isOnWhatsApp = func(context.Context, []string) ([]types.IsOnWhatsAppResponse, error) {
		return nil, whatsmeow.ErrNotConnected
	}
	_, err := a.ResolveOutboundPeer(context.Background(), "60123456789", true)
	if !errors.Is(err, whatsmeow.ErrNotConnected) {
		t.Fatalf("err = %v, want the lookup failure", err)
	}
	if errors.Is(err, im.ErrOutboundNotOnPlatform) {
		t.Fatal("a failed lookup must not read as an unregistered number")
	}
}

// A send WhatsApp may hold although it failed must say so, or an outbound
// opening would remove its record and send again on retry.
func TestSegmentSendErrorMarksUncertainSends(t *testing.T) {
	plain := errors.New("encrypt failed")
	if err := segmentSendError(0, 1, plain); errors.Is(err, im.ErrDeliveryUncertain) || !errors.Is(err, plain) {
		t.Fatalf("first-segment failure = %v, want a plain failure", err)
	}
	if err := segmentSendError(0, 1, whatsmeow.ErrMessageTimedOut); !errors.Is(err, im.ErrDeliveryUncertain) ||
		!errors.Is(err, whatsmeow.ErrMessageTimedOut) {
		t.Fatalf("unacknowledged send = %v, want uncertain", err)
	}
	if err := segmentSendError(1, 2, plain); !errors.Is(err, im.ErrDeliveryUncertain) {
		t.Fatalf("second-segment failure = %v, want uncertain (the first went out)", err)
	}
}
