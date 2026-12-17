package handlers

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/akmatori/akmatori/internal/alerts/extraction"
	"github.com/slack-go/slack"
)

func msg(ts, user, text string) slack.Message {
	return slack.Message{Msg: slack.Msg{Timestamp: ts, User: user, Text: text}}
}

// A canary PR is posted, the bot reviews it, the author posts the master PR in
// the same thread, then a human asks the bot "please review". The master PR
// link must reach the prompt.
func TestSelectThreadMessages_NewLinkAfterBotReply(t *testing.T) {
	msgs := []slack.Message{
		msg("1794985158.149059", "UAUTHOR", "please check pulls/7878 (canary)"),
		msg("1794985456.406249", "BOT", "review of 7878 ... Verdict: APPROVED"),
		msg("1794988297.342589", "UHUMAN", "Ok merged"),
		msg("1794996112.337899", "UAUTHOR", "please check pulls/7886 (master)"),
		msg("1794996435.924419", "UHUMAN", "<@BOT> please review"),
	}
	got := selectThreadMessagesSinceBotReply(msgs, "BOT", "1794996435.924419")
	want := []string{"<@UHUMAN>: Ok merged", "<@UAUTHOR>: please check pulls/7886 (master)"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("got %q, want %q", got, want)
	}

	text := formatThreadRequest(extractSlackMessageText(msgs[0]), got, "please review")
	for _, s := range []string{"pulls/7878", "pulls/7886", "Newer messages in this thread", "User request: please review"} {
		if !strings.Contains(text, s) {
			t.Errorf("prompt misses %q:\n%s", s, text)
		}
	}
	if strings.Index(text, "pulls/7886") < strings.Index(text, "pulls/7878") {
		t.Errorf("newer message must come after the original message:\n%s", text)
	}
}

// No bot reply yet: every reply between the parent and the mention counts.
func TestSelectThreadMessages_NoBotReply(t *testing.T) {
	msgs := []slack.Message{
		msg("100.000001", "U1", "alert"),
		msg("100.000002", "U2", "looks like fr5"),
		msg("100.000003", "U3", "<@BOT> check"),
	}
	got := selectThreadMessagesSinceBotReply(msgs, "BOT", "100.000003")
	if len(got) != 1 || got[0] != "<@U2>: looks like fr5" {
		t.Fatalf("got %q", got)
	}
}

// The mention is the first reply: no newer messages, and the prompt keeps the
// historic format byte for byte.
func TestFormatThreadRequest_HistoricFormatWithoutNewer(t *testing.T) {
	msgs := []slack.Message{msg("1.000001", "U1", "alert"), msg("1.000002", "U2", "<@BOT> check")}
	got := selectThreadMessagesSinceBotReply(msgs, "BOT", "1.000002")
	if len(got) != 0 {
		t.Fatalf("got %q, want none", got)
	}
	want := "Context — original message in this thread:\n---\nalert\n---\n\nUser request: check"
	if s := formatThreadRequest("alert", got, "check"); s != want {
		t.Fatalf("got %q, want %q", s, want)
	}
	if s := formatThreadRequest("", nil, "check"); s != "check" {
		t.Fatalf("empty context: got %q", s)
	}
}

// Messages after the current mention (a race with a fast reply) are ignored.
func TestSelectThreadMessages_IgnoresMessagesAfterCurrent(t *testing.T) {
	msgs := []slack.Message{
		msg("1.000001", "U1", "alert"),
		msg("1.000002", "U2", "before"),
		msg("1.000003", "U2", "<@BOT> check"),
		msg("1.000004", "U2", "after"),
	}
	got := selectThreadMessagesSinceBotReply(msgs, "BOT", "1.000003")
	if len(got) != 1 || got[0] != "<@U2>: before" {
		t.Fatalf("got %q", got)
	}
}

// The count cap keeps the newest messages.
func TestSelectThreadMessages_CountCap(t *testing.T) {
	msgs := []slack.Message{msg("1.000000", "U1", "parent")}
	for i := 1; i <= 15; i++ {
		msgs = append(msgs, msg(fmt.Sprintf("1.%06d", i), "U2", fmt.Sprintf("m%d", i)))
	}
	got := selectThreadMessagesSinceBotReply(msgs, "BOT", "")
	if len(got) != threadContextMaxMessages || got[0] != "<@U2>: m6" || got[len(got)-1] != "<@U2>: m15" {
		t.Fatalf("count cap: got %q", got)
	}
}

// The mention classifier cuts its input after extraction.MaxMessageLen bytes,
// so the newer messages must never push the user request past that limit.
func TestFormatThreadRequest_FitsClassifierLimit(t *testing.T) {
	const request = "please review"
	big := strings.Repeat("x", 1500)
	newer := []string{"<@U2>: " + big + "OLDMSG", "<@U2>: " + big + "NEWMSG"}
	got := formatThreadRequest("alert", newer, request)
	if len(got) > extraction.MaxMessageLen {
		t.Fatalf("prompt is %d bytes, limit %d", len(got), extraction.MaxMessageLen)
	}
	if !strings.HasSuffix(got, "User request: "+request) {
		t.Fatalf("prompt must end with the request:\n%s", got)
	}
	if strings.Contains(got, "OLDMSG") || !strings.Contains(got, "NEWMSG") {
		t.Fatalf("the newest message must be kept, the oldest dropped:\n%s", got)
	}

	// A single message that is too long is cut to the room that is left.
	huge := "<@U2>: pulls/7886 " + strings.Repeat("y", extraction.MaxMessageLen)
	got = formatThreadRequest("alert", []string{huge}, request)
	if len(got) != extraction.MaxMessageLen {
		t.Fatalf("cut prompt is %d bytes, want %d", len(got), extraction.MaxMessageLen)
	}
	if !strings.Contains(got, "pulls/7886") || !strings.HasSuffix(got, "User request: "+request) {
		t.Fatalf("cut prompt must keep the message start and the request:\n%s", got)
	}

	// No room left after the parent and the request: historic format.
	parent := strings.Repeat("p", extraction.MaxMessageLen)
	want := formatThreadRequest(parent, nil, request)
	if got := formatThreadRequest(parent, []string{"<@U2>: pulls/7886"}, request); got != want {
		t.Fatalf("no room: got %d bytes, want the historic format", len(got))
	}
}

// fakeThreadReplies serves conversations.replies from pages; failPage
// (1-based, 0 = never) answers with a Slack error.
type fakeThreadReplies struct {
	pages    [][]slack.Message
	failPage int
	calls    int
}

func (f *fakeThreadReplies) handler(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	w.Header().Set("Content-Type", "application/json")
	if !strings.HasSuffix(r.URL.Path, "/conversations.replies") {
		_, _ = w.Write([]byte(`{"ok":true}`))
		return
	}
	f.calls++
	page := 0
	if c := r.Form.Get("cursor"); c != "" {
		page, _ = strconv.Atoi(strings.TrimPrefix(c, "page"))
	}
	if page+1 == f.failPage {
		_, _ = w.Write([]byte(`{"ok":false,"error":"internal_error"}`))
		return
	}
	resp := map[string]any{"ok": true, "messages": f.pages[page]}
	if page+1 < len(f.pages) {
		resp["has_more"] = true
		resp["response_metadata"] = map[string]string{"next_cursor": fmt.Sprintf("page%d", page+1)}
	}
	_ = json.NewEncoder(w).Encode(resp)
}

func newThreadContextHandler(t *testing.T, f *fakeThreadReplies) *SlackHandler {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(f.handler))
	t.Cleanup(srv.Close)
	return &SlackHandler{client: slack.New("xoxb-test", slack.OptionAPIURL(srv.URL+"/")), botUserID: "BOT"}
}

// fetchThreadContext pages through conversations.replies and returns the
// messages after the bot's last reply, which may sit on a later page.
func TestFetchThreadContext_Pages(t *testing.T) {
	f := &fakeThreadReplies{pages: [][]slack.Message{
		{msg("1794985158.149059", "UAUTHOR", "please check pulls/7878 (canary)"), msg("1794985456.406249", "BOT", "review of 7878: APPROVED")},
		{msg("1794996112.337899", "UAUTHOR", "please check pulls/7886 (master)"), msg("1794996435.924419", "UHUMAN", "<@BOT> please review")},
	}}
	h := newThreadContextHandler(t, f)
	parent, newer := h.fetchThreadContext("C1", "1794985158.149059", "1794996435.924419")
	if parent != "please check pulls/7878 (canary)" {
		t.Fatalf("parent = %q", parent)
	}
	if len(newer) != 1 || newer[0] != "<@UAUTHOR>: please check pulls/7886 (master)" {
		t.Fatalf("newer = %q", newer)
	}
	if f.calls != 2 {
		t.Fatalf("calls = %d, want 2", f.calls)
	}
}

// When paging stops early the newest messages are missing, so the newer
// block is left out and only the parent is used.
func TestFetchThreadContext_IncompleteReadKeepsOnlyParent(t *testing.T) {
	page := func(n int) []slack.Message {
		return []slack.Message{msg(fmt.Sprintf("1.%06d", n), "U2", fmt.Sprintf("m%d", n))}
	}
	t.Run("error on a later page", func(t *testing.T) {
		f := &fakeThreadReplies{pages: [][]slack.Message{{msg("1.000000", "U1", "parent"), msg("1.000001", "U2", "old link")}, page(2)}, failPage: 2}
		h := newThreadContextHandler(t, f)
		parent, newer := h.fetchThreadContext("C1", "1.000000", "1.000099")
		if parent != "parent" || newer != nil {
			t.Fatalf("got parent %q, newer %q; want parent only", parent, newer)
		}
	})
	t.Run("page limit", func(t *testing.T) {
		pages := [][]slack.Message{{msg("1.000000", "U1", "parent")}}
		for i := 1; i <= threadContextMaxPages; i++ {
			pages = append(pages, page(i))
		}
		f := &fakeThreadReplies{pages: pages}
		h := newThreadContextHandler(t, f)
		parent, newer := h.fetchThreadContext("C1", "1.000000", "1.000099")
		if parent != "parent" || newer != nil {
			t.Fatalf("got parent %q, newer %q; want parent only", parent, newer)
		}
		if f.calls != threadContextMaxPages {
			t.Fatalf("calls = %d, want %d", f.calls, threadContextMaxPages)
		}
	})
	t.Run("error on the first page", func(t *testing.T) {
		f := &fakeThreadReplies{pages: [][]slack.Message{{msg("1.000000", "U1", "parent")}}, failPage: 1}
		h := newThreadContextHandler(t, f)
		parent, newer := h.fetchThreadContext("C1", "1.000000", "1.000099")
		if parent != "" || newer != nil {
			t.Fatalf("got parent %q, newer %q; want nothing", parent, newer)
		}
	})
}

func TestSlackTSAtOrAfter(t *testing.T) {
	cases := []struct {
		a, b string
		want bool
	}{
		{"1794996435.924419", "1794996435.924419", true},
		{"1794996435.924420", "1794996435.924419", true},
		{"1794996112.337899", "1794996435.924419", false},
		{"999999999.000001", "1000000000.000000", false},
	}
	for _, c := range cases {
		if got := slackTSAtOrAfter(c.a, c.b); got != c.want {
			t.Errorf("slackTSAtOrAfter(%q,%q)=%v, want %v", c.a, c.b, got, c.want)
		}
	}
}
