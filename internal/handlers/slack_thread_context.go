package handlers

import (
	"fmt"
	"log/slog"
	"strings"
	"unicode/utf8"

	"github.com/akmatori/akmatori/internal/alerts/extraction"
	"github.com/slack-go/slack"
)

// Limits for the thread messages that go into a follow-up prompt. The
// classifier input is also kept within extraction.MaxMessageLen (see
// formatThreadClassifierText).
const (
	threadContextMaxMessages = 10
	threadContextMaxPages    = 5
	threadContextPageSize    = 200
	// threadContextTaskNewerChars caps the newer messages in the agent task,
	// in characters (Unicode code points).
	threadContextTaskNewerChars = 4000
	// threadContextNewerBytes is the room in bytes the newer messages keep in
	// the classifier input when the parent is long; they take more when the
	// parent leaves it free.
	threadContextNewerBytes = 1500
	// threadContextCutMarker ends a message that was shortened to fit.
	threadContextCutMarker = " [message cut]"
)

// fetchThreadContext reads a Slack thread and returns the parent message text
// plus the human/bot messages posted after the bot's last reply and before
// the current message (currentTS). Without these newer messages a follow-up
// @mention only sees the parent, so a request like "please review" in a
// thread where someone later posted a new link runs against the old target.
//
// When paging stops early (an API error or the page limit) the newest
// messages are missing, so only the parent is returned: an old message
// shown as "newer" would point the request at the wrong target.
func (h *SlackHandler) fetchThreadContext(channelID, threadTS, currentTS string) (string, []string) {
	var msgs []slack.Message
	cursor := ""
	complete := false
	for page := 0; page < threadContextMaxPages; page++ {
		batch, hasMore, next, err := h.client.GetConversationReplies(&slack.GetConversationRepliesParameters{
			ChannelID: channelID,
			Timestamp: threadTS,
			Limit:     threadContextPageSize,
			Inclusive: true,
			Cursor:    cursor,
		})
		if err != nil {
			slog.Error("failed to fetch thread messages", "channel", channelID, "thread_ts", threadTS, "err", err)
			break
		}
		msgs = append(msgs, batch...)
		if next != "" {
			cursor = next
			continue
		}
		// has_more without a cursor: the rest cannot be read.
		complete = !hasMore
		break
	}
	if len(msgs) == 0 {
		return "", nil
	}
	parent := extractSlackMessageText(msgs[0])
	if !complete {
		slog.Warn("thread read incomplete, using only the parent message", "channel", channelID, "thread_ts", threadTS, "messages", len(msgs))
		return parent, nil
	}
	return parent, selectThreadMessagesSinceBotReply(msgs, h.botUserID, currentTS)
}

// selectThreadMessagesSinceBotReply returns the text of the replies after the
// bot's last reply and before currentTS, oldest first, capped to the newest
// threadContextMaxMessages. msgs[0] is the thread parent and is never
// returned. Without a botUserID (the startup auth.test failed) the bot's last
// reply cannot be found, so nothing is returned: its own review and the
// messages before it would be shown as "newer".
func selectThreadMessagesSinceBotReply(msgs []slack.Message, botUserID, currentTS string) []string {
	if botUserID == "" || len(msgs) < 2 {
		return nil
	}
	replies := msgs[1:]

	// Drop the current message and everything after it.
	end := len(replies)
	for i, m := range replies {
		if currentTS != "" && slackTSAtOrAfter(m.Timestamp, currentTS) {
			end = i
			break
		}
	}
	replies = replies[:end]

	// Start after the bot's last reply.
	start := 0
	for i := len(replies) - 1; i >= 0; i-- {
		if replies[i].User == botUserID {
			start = i + 1
			break
		}
	}
	replies = replies[start:]

	var out []string
	for i := len(replies) - 1; i >= 0 && len(out) < threadContextMaxMessages; i-- {
		text := strings.TrimSpace(extractSlackMessageText(replies[i]))
		if text == "" {
			continue
		}
		line := text
		if replies[i].User != "" {
			line = fmt.Sprintf("<@%s>: %s", replies[i].User, text)
		}
		out = append(out, line)
	}
	// Reverse to oldest first.
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out
}

// threadRequest reads the thread context for a mention in a thread and
// returns the agent task (formatThreadRequest) and the classifier input
// (formatThreadClassifierText) for the request.
func (h *SlackHandler) threadRequest(channelID, threadTS, messageTS, request string) (task, classifyText string) {
	parent, newer := h.fetchThreadContext(channelID, threadTS, messageTS)
	return formatThreadRequest(parent, newer, request), formatThreadClassifierText(parent, newer, request)
}

// formatThreadRequest builds the agent task text for an @mention in a thread:
// the whole parent, the newer messages (the newest that fit
// threadContextTaskNewerChars) and the request. A thread with no newer
// messages keeps the historic format exactly.
func formatThreadRequest(parent string, newer []string, request string) string {
	return buildThreadRequest(parent, fitNewer(newer, threadContextTaskNewerChars, utf8.RuneCountInString), request)
}

// formatThreadClassifierText builds the mention classifier input for the
// same thread request. The classifier cuts its input after
// extraction.MaxMessageLen bytes and the user request comes last, so the
// request is kept whole and the context is fitted in front of it: the newer
// messages get at least threadContextNewerBytes (the oldest are dropped
// first, a single remaining message is cut), and the parent gets the rest and
// is cut when it is longer. A request that leaves no room for the context is
// returned alone.
func formatThreadClassifierText(parent string, newer []string, request string) string {
	limit := extraction.MaxMessageLen
	if text := buildThreadRequest(parent, newer, request); len(text) <= limit {
		return text
	}
	// Room for the parent text plus the newer block.
	room := limit - len(buildThreadRequest("x", nil, request)) + 1
	if room <= 0 {
		return request
	}
	newer = fitNewer(newer, min(room, max(threadContextNewerBytes, room-len(parent))), byteLen)
	return buildThreadRequest(cutAtSpace(parent, room-newerBlockLen(newer, byteLen), byteLen), newer, request)
}

// byteLen measures a text in bytes, the unit of the classifier limit. The
// agent task cap uses utf8.RuneCountInString instead.
func byteLen(s string) int { return len(s) }

// fitNewer keeps the newest messages whose block (see newerBlockLen) fits in
// room, measured with size; a single message that is still too long is cut.
func fitNewer(newer []string, room int, size func(string) int) []string {
	for len(newer) > 1 && newerBlockLen(newer, size) > room {
		newer = newer[1:]
	}
	if len(newer) == 1 {
		if over := newerBlockLen(newer, size) - room; over > 0 {
			cut := cutAtSpace(newer[0], size(newer[0])-over, size)
			if cut == "" {
				return nil
			}
			return []string{cut}
		}
	}
	return newer
}

// newerBlockLen is the length, measured with size, that the newer block adds
// to the text.
func newerBlockLen(newer []string, size func(string) int) int {
	return size(buildThreadRequest("x", newer, "")) - size(buildThreadRequest("x", nil, ""))
}

// cutAtSpace shortens s to at most n, measured with size. It cuts at
// whitespace so that no partial word, link or PR number is kept, and marks
// the cut; it returns "" when nothing whole fits.
func cutAtSpace(s string, n int, size func(string) int) string {
	if size(s) <= n {
		return s
	}
	keep := n - size(threadContextCutMarker)
	if keep <= 0 {
		return ""
	}
	end := 0
	for {
		_, width := utf8.DecodeRuneInString(s[end:])
		if keep -= size(s[end : end+width]); keep < 0 {
			break
		}
		end += width
	}
	// s[end] is the first byte left out: when it is whitespace, the last
	// kept word is whole.
	i := strings.LastIndexAny(s[:end+1], " \t\n")
	if i <= 0 {
		return ""
	}
	cut := strings.TrimRight(s[:i], " \t\n")
	if cut == "" {
		return ""
	}
	return cut + threadContextCutMarker
}

func buildThreadRequest(parent string, newer []string, request string) string {
	if parent == "" && len(newer) == 0 {
		return request
	}
	var b strings.Builder
	if parent != "" {
		fmt.Fprintf(&b, "Context — original message in this thread:\n---\n%s\n---\n\n", parent)
	}
	if len(newer) > 0 {
		b.WriteString("Newer messages in this thread (after the last bot reply, oldest first). The request below most likely refers to these, not to the original message:\n---\n")
		b.WriteString(strings.Join(newer, "\n---\n"))
		b.WriteString("\n---\n\n")
	}
	fmt.Fprintf(&b, "User request: %s", request)
	return b.String()
}

// slackTSAtOrAfter reports whether Slack timestamp a is at or after b.
// Slack timestamps are "<seconds>.<6-digit micros>", so equal-length strings
// compare correctly; fall back to comparing the integer part first.
func slackTSAtOrAfter(a, b string) bool {
	as, af, _ := strings.Cut(a, ".")
	bs, bf, _ := strings.Cut(b, ".")
	if len(as) != len(bs) {
		return len(as) > len(bs)
	}
	if as != bs {
		return as > bs
	}
	return af >= bf
}
