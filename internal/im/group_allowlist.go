package im

import (
	"strings"
	"sync"
	"unicode"
)

// GroupAllowlist is a channel's optional "allow_groups" credential: the group
// chats the bot may answer in. Empty means none, so a bot set up for direct
// chats stays out of every group someone adds it to; "*" allows every group,
// as before the setting existed. Entries are the platform's group IDs
// (WhatsApp "120363…@g.us", with or without "@g.us"; Telegram "-100…"),
// separated by commas, semicolons, spaces or new lines.
type GroupAllowlist struct {
	all bool
	ids map[string]bool

	mu      sync.Mutex
	refused map[string]bool
}

// ParseGroupAllowlist reads the "allow_groups" credential.
func ParseGroupAllowlist(raw string) *GroupAllowlist {
	g := &GroupAllowlist{ids: map[string]bool{}, refused: map[string]bool{}}
	for _, part := range strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == '，' || r == ';' || r == '；' || unicode.IsSpace(r)
	}) {
		if part == "*" {
			g.all = true
		} else if id := groupKey(part); id != "" {
			g.ids[id] = true
		}
	}
	return g
}

// groupKey drops a JID's "@server" part, so "120363…@g.us" and "120363…"
// name the same WhatsApp group. Telegram chat IDs have no "@".
func groupKey(id string) string {
	key, _, _ := strings.Cut(strings.TrimSpace(id), "@")
	return key
}

// Allows reports whether the bot may answer in the group. A nil list allows
// none.
func (g *GroupAllowlist) Allows(groupID string) bool {
	if g == nil {
		return false
	}
	if g.all {
		return true
	}
	key := groupKey(groupID)
	return key != "" && g.ids[key]
}

// FirstRefusal records that a message from the group was dropped and reports
// whether it was the group's first, so an adapter logs each group's ID once:
// that log line is where an operator finds the ID to add.
func (g *GroupAllowlist) FirstRefusal(groupID string) bool {
	if g == nil {
		return true
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.refused[groupID] {
		return false
	}
	g.refused[groupID] = true
	return true
}
