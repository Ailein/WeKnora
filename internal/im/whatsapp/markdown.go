package whatsapp

import (
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// WhatsApp renders its own lightweight markup: *bold*, _italic_, ~strike~,
// ```code blocks```, `inline code`, "- " bullets, "1. " ordered lists and
// "> " quotes. LLM answers arrive as standard Markdown, so the common
// constructs that differ are rewritten here; unknown constructs pass through.

var (
	mdBoldStars      = regexp.MustCompile(`\*\*(.+?)\*\*`)
	mdBoldUnderscore = regexp.MustCompile(`__(.+?)__`)
	mdStrike         = regexp.MustCompile(`~~(.+?)~~`)
	mdHeading        = regexp.MustCompile(`^\s{0,3}#{1,6}\s+(.*)$`)
	mdLink           = regexp.MustCompile(`\[([^\]]+)\]\(([^)\s]+)\)`)
	mdInlineCode     = regexp.MustCompile("`[^`\n]*`")
	// mdAddress finds a URL or an email address inside a bold span.
	mdAddress = regexp.MustCompile(`(?i)://|\bwww\.|[a-z0-9._%+-]+@[a-z0-9-]+\.[a-z0-9.-]+|\b[a-z0-9-]+\.[a-z]{2,}/`)
	// mdGluedURL is a URL run directly followed by a non-ASCII character.
	mdGluedURL = regexp.MustCompile(`(https?://[!-~]+)([^\x00-\x7F])`)
)

// protectInlineCode swaps inline `code` spans for placeholders so the markup
// rewrites cannot mangle their contents (e.g. the ** pair in `f(*a, **kw)`).
func protectInlineCode(line string) (string, []string) {
	if !strings.Contains(line, "`") {
		return line, nil
	}
	var spans []string
	line = mdInlineCode.ReplaceAllStringFunc(line, func(m string) string {
		spans = append(spans, m)
		return "\x00" + strconv.Itoa(len(spans)-1) + "\x00"
	})
	return line, spans
}

func restoreInlineCode(line string, spans []string) string {
	for i, span := range spans {
		line = strings.Replace(line, "\x00"+strconv.Itoa(i)+"\x00", span, 1)
	}
	return line
}

// toWhatsAppMarkup converts standard Markdown to WhatsApp markup.
// Fenced code block contents are preserved verbatim (the ``` fences
// themselves are valid WhatsApp markup, but language tags are dropped).
func toWhatsAppMarkup(text string) string {
	lines := strings.Split(text, "\n")
	out := make([]string, 0, len(lines))
	inFence := false
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") {
			if !inFence {
				// Drop the language tag: "```go" → "```".
				line = strings.Repeat(" ", indentOf(line)) + "```"
			}
			inFence = !inFence
			out = append(out, line)
			continue
		}
		if inFence {
			out = append(out, line)
			continue
		}
		var codeSpans []string
		line, codeSpans = protectInlineCode(line)
		if m := mdHeading.FindStringSubmatch(line); m != nil {
			// The whole heading becomes one bold line, so nested bold markers
			// are stripped rather than converted — "*a *b* c*" renders as
			// literal asterisks on WhatsApp. Strike and links convert as usual.
			inner := mdBoldStars.ReplaceAllString(m[1], "$1")
			inner = mdBoldUnderscore.ReplaceAllString(inner, "$1")
			inner = mdStrike.ReplaceAllString(inner, "~$1~")
			inner = mdLink.ReplaceAllString(inner, "$1 ($2)")
			out = append(out, "*"+strings.TrimSpace(restoreInlineCode(inner, codeSpans))+"*")
			continue
		}
		line = whatsAppBold(line, mdBoldStars)
		line = whatsAppBold(line, mdBoldUnderscore)
		line = mdStrike.ReplaceAllString(line, "~$1~")
		line = mdLink.ReplaceAllString(line, "$1 ($2)")
		line = separateGluedURLs(line)
		out = append(out, restoreInlineCode(line, codeSpans))
	}
	return strings.Join(out, "\n")
}

// whatsAppBold rewrites the Markdown bold spans re matches into WhatsApp's
// *bold* — or into plain text wherever WhatsApp would show the asterisks
// instead of bold: a marker with a letter or ideograph on its outer side
// (WhatsApp only renders markers set off by whitespace or punctuation, and
// Chinese sentences have no spaces: 告诉我*分店*，), whitespace on its inner
// side, or a span around a URL or email address, where the client reads the
// "*" as part of the address and the link opens the wrong target.
func whatsAppBold(line string, re *regexp.Regexp) string {
	matches := re.FindAllStringSubmatchIndex(line, -1)
	if matches == nil {
		return line
	}
	var b strings.Builder
	last := 0
	for _, m := range matches {
		start, end, inner := m[0], m[1], line[m[2]:m[3]]
		b.WriteString(line[last:start])
		if boldRenders(line, start, end, inner) {
			b.WriteString("*" + inner + "*")
		} else {
			b.WriteString(inner)
		}
		last = end
	}
	b.WriteString(line[last:])
	return b.String()
}

func boldRenders(line string, start, end int, inner string) bool {
	if inner == "" || strings.TrimSpace(inner) != inner || mdAddress.MatchString(inner) {
		return false
	}
	// The line's own start and end count as boundaries.
	if start > 0 {
		if before, _ := utf8.DecodeLastRuneInString(line[:start]); !boldBoundary(before) {
			return false
		}
	}
	if end < len(line) {
		if after, _ := utf8.DecodeRuneInString(line[end:]); !boldBoundary(after) {
			return false
		}
	}
	return true
}

// boldBoundary reports whether r may sit just outside a WhatsApp bold marker:
// whitespace, ASCII punctuation, or the placeholder of a protected code span.
func boldBoundary(r rune) bool {
	if r == '\x00' || unicode.IsSpace(r) {
		return true
	}
	return r < utf8.RuneSelf && (unicode.IsPunct(r) || unicode.IsSymbol(r))
}

// separateGluedURLs puts a space between a URL and a non-ASCII character
// written straight after it. Chat clients extend the link over such
// characters — "https://wa.me/60123｜设有游乐区" opens a URL ending in "｜设有…".
func separateGluedURLs(line string) string {
	if !strings.Contains(line, "://") {
		return line
	}
	return mdGluedURL.ReplaceAllString(line, "$1 $2")
}

func indentOf(line string) int {
	return len(line) - len(strings.TrimLeft(line, " \t"))
}

// maxSegmentRunes keeps each outgoing message comfortably under WhatsApp's
// 4096-character hard limit.
const maxSegmentRunes = 4000

// splitMessage splits text into segments of at most limit runes, preferring
// paragraph boundaries, then line boundaries, then a hard cut. Boundary cuts
// are only taken in the second half of the window to avoid tiny fragments.
func splitMessage(text string, limit int) []string {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil
	}

	var segments []string
	runes := []rune(text)
	for len(runes) > limit {
		window := string(runes[:limit])
		cut := limit
		// strings.LastIndex returns a byte offset; "\n" is ASCII so the
		// offset is a rune boundary and window[:idx] converts cleanly.
		if idx := strings.LastIndex(window, "\n\n"); idx >= 0 && len([]rune(window[:idx])) >= limit/2 {
			cut = len([]rune(window[:idx]))
		} else if idx := strings.LastIndex(window, "\n"); idx >= 0 && len([]rune(window[:idx])) >= limit/2 {
			cut = len([]rune(window[:idx]))
		}
		if segment := strings.TrimSpace(string(runes[:cut])); segment != "" {
			segments = append(segments, segment)
		}
		runes = []rune(strings.TrimSpace(string(runes[cut:])))
	}
	if rest := strings.TrimSpace(string(runes)); rest != "" {
		segments = append(segments, rest)
	}
	return segments
}
