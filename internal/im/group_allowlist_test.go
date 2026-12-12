package im

import "testing"

func TestGroupAllowlistEmptyAllowsNone(t *testing.T) {
	for _, raw := range []string{"", "  ", " , \n"} {
		g := ParseGroupAllowlist(raw)
		if g.Allows("120363000000000001@g.us") || g.Allows("-1001234567890") || g.Allows("") {
			t.Errorf("%q: an empty list must keep the bot out of every group", raw)
		}
	}
	var none *GroupAllowlist
	if none.Allows("-1001234567890") {
		t.Error("a nil list must allow no group")
	}
}

func TestGroupAllowlistStarAllowsEvery(t *testing.T) {
	g := ParseGroupAllowlist("*")
	if !g.Allows("120363000000000001@g.us") || !g.Allows("-1001234567890") {
		t.Fatal(`"*" must allow every group`)
	}
}

func TestGroupAllowlistListedOnly(t *testing.T) {
	g := ParseGroupAllowlist("120363000000000001@g.us， 60123456789-1612345678 ;-1001234567890\n-42")
	for _, id := range []string{
		"120363000000000001@g.us", // as listed
		"120363000000000001",      // without the server part
		"60123456789-1612345678@g.us",
		"-1001234567890",
		"-42",
	} {
		if !g.Allows(id) {
			t.Errorf("%s should be allowed", id)
		}
	}
	for _, id := range []string{"120363000000000002@g.us", "-1009999999999", "42", "", "@g.us"} {
		if g.Allows(id) {
			t.Errorf("%q should be refused", id)
		}
	}
}

func TestGroupAllowlistFirstRefusalOncePerGroup(t *testing.T) {
	g := ParseGroupAllowlist("")
	if !g.FirstRefusal("-1") || g.FirstRefusal("-1") {
		t.Fatal("a group's first refusal is reported once")
	}
	if !g.FirstRefusal("-2") {
		t.Fatal("another group's first refusal is reported too")
	}
}
