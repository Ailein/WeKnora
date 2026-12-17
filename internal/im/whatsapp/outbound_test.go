package whatsapp

import (
	"context"
	"errors"
	"testing"

	"go.mau.fi/whatsmeow"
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
