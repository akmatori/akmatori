package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/akmatori/akmatori/internal/alerts/extraction"
	"github.com/akmatori/akmatori/internal/database"
	"github.com/akmatori/akmatori/internal/services"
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
func TestFormatThreadClassifierText_FitsClassifierLimit(t *testing.T) {
	const request = "please review"
	big := strings.Repeat("x", 1500)
	newer := []string{"<@U2>: " + big + "OLDMSG", "<@U2>: " + big + "NEWMSG"}
	got := formatThreadClassifierText("alert", newer, request)
	if len(got) > extraction.MaxMessageLen {
		t.Fatalf("prompt is %d bytes, limit %d", len(got), extraction.MaxMessageLen)
	}
	if !strings.HasSuffix(got, "User request: "+request) {
		t.Fatalf("prompt must end with the request:\n%s", got)
	}
	if strings.Contains(got, "OLDMSG") || !strings.Contains(got, "NEWMSG") {
		t.Fatalf("the newest message must be kept, the oldest dropped:\n%s", got)
	}

	// A single message that is too long is cut at a word boundary to the
	// room that is left, and the cut is marked.
	huge := "<@U2>: pulls/7886 " + strings.Repeat("y", extraction.MaxMessageLen)
	got = formatThreadClassifierText("alert", []string{huge}, request)
	if len(got) > extraction.MaxMessageLen {
		t.Fatalf("cut prompt is %d bytes, limit %d", len(got), extraction.MaxMessageLen)
	}
	if !strings.Contains(got, "pulls/7886"+threadContextCutMarker) || !strings.HasSuffix(got, "User request: "+request) {
		t.Fatalf("cut prompt must keep the message start, the marker and the request:\n%s", got)
	}
}

// A long parent (a monitoring alert) must not push the request or the newer
// messages past the classifier limit: the parent is cut instead.
func TestFormatThreadClassifierText_LongParent(t *testing.T) {
	const request = "please review"
	parent := strings.Repeat("alert line ", extraction.MaxMessageLen/10)
	prefix := "Context — original message in this thread:\n---\nalert line "

	t.Run("with newer messages", func(t *testing.T) {
		got := formatThreadClassifierText(parent, []string{"<@U2>: please check pulls/7886"}, request)
		if len(got) > extraction.MaxMessageLen {
			t.Fatalf("prompt is %d bytes, limit %d", len(got), extraction.MaxMessageLen)
		}
		if !strings.HasPrefix(got, prefix) || !strings.Contains(got, threadContextCutMarker) {
			t.Fatalf("the parent must be kept in part and marked as cut:\n%s", got)
		}
		if !strings.Contains(got, "pulls/7886") || !strings.HasSuffix(got, "User request: "+request) {
			t.Fatalf("the newer message and the request must be kept:\n%s", got)
		}
	})
	t.Run("first mention", func(t *testing.T) {
		got := formatThreadClassifierText(parent, nil, request)
		if len(got) > extraction.MaxMessageLen {
			t.Fatalf("prompt is %d bytes, limit %d", len(got), extraction.MaxMessageLen)
		}
		if !strings.HasPrefix(got, prefix) || !strings.HasSuffix(got, "---\n\nUser request: "+request) {
			t.Fatalf("historic layout with a cut parent and the request expected:\n%s", got)
		}
	})
	t.Run("newer messages keep their share", func(t *testing.T) {
		var newer []string
		for i := 0; i < 10; i++ {
			newer = append(newer, fmt.Sprintf("<@U2>: m%d %s", i, strings.Repeat("z ", 100)))
		}
		got := formatThreadClassifierText(parent, newer, request)
		if len(got) > extraction.MaxMessageLen || !strings.HasSuffix(got, "User request: "+request) {
			t.Fatalf("prompt is %d bytes or misses the request", len(got))
		}
		// The newer block (each message is 210 bytes) fills up to
		// threadContextNewerBytes with the newest messages.
		if !strings.Contains(got, "<@U2>: m9 ") || !strings.Contains(got, "<@U2>: m4 ") || strings.Contains(got, "<@U2>: m3 ") {
			t.Fatalf("the newest messages up to %d bytes must be kept:\n%s", threadContextNewerBytes, got)
		}
	})
}

// A request that leaves no room for the context headers is classified alone:
// with the parent in front, the classifier cut would drop the request.
func TestFormatThreadClassifierText_LongRequest(t *testing.T) {
	request := strings.Repeat("r", 2950)
	for _, parent := range []string{"alert", strings.Repeat("alert line ", 400)} {
		for _, newer := range [][]string{nil, {"<@U2>: pulls/7886"}} {
			if got := formatThreadClassifierText(parent, newer, request); got != request {
				t.Fatalf("parent %d bytes, newer %q: got %d bytes, want the request alone", len(parent), newer, len(got))
			}
		}
	}
}

// The agent task is not bound by the classifier limit: it keeps the whole
// parent (the historic format when there are no newer messages) and caps
// only the newer messages.
func TestFormatThreadRequest_KeepsWholeParent(t *testing.T) {
	const request = "please review"
	parent := strings.Repeat("alert line ", 320) + "https://github.com/o/r/pull/7886"
	want := "Context — original message in this thread:\n---\n" + parent + "\n---\n\nUser request: " + request
	if got := formatThreadRequest(parent, nil, request); got != want {
		t.Fatalf("historic format with the whole parent expected, got %d bytes:\n%s", len(got), got)
	}

	var newer []string
	for i := 0; i < 10; i++ {
		newer = append(newer, fmt.Sprintf("<@U2>: m%d %s", i, strings.Repeat("z ", 500)))
	}
	got := formatThreadRequest(parent, newer, request)
	if !strings.Contains(got, parent) || !strings.HasSuffix(got, "User request: "+request) {
		t.Fatalf("the whole parent and the request must be kept")
	}
	if !strings.Contains(got, "<@U2>: m9 ") || strings.Contains(got, "<@U2>: m0 ") {
		t.Fatalf("the newest messages must be kept, the oldest dropped")
	}
	if n := newerBlockLen(fitNewer(newer, threadContextTaskNewerChars, utf8.RuneCountInString), utf8.RuneCountInString); n > threadContextTaskNewerChars {
		t.Fatalf("newer block is %d characters, cap %d", n, threadContextTaskNewerChars)
	}
}

// The agent task cap counts characters, not bytes: a multibyte reply under
// the cap keeps the link at its end. The classifier limit stays in bytes.
func TestFormatThreadRequest_MultibyteNewerMessage(t *testing.T) {
	const request = "please review"
	const link = "https://github.com/o/r/pull/7886"

	reply := "<@U2>: " + strings.Repeat("请", 1400) + " " + link
	if len(reply) <= threadContextTaskNewerChars {
		t.Fatalf("setup: reply is %d bytes, want more than %d", len(reply), threadContextTaskNewerChars)
	}
	got := formatThreadRequest("pull/7878", []string{reply}, request)
	if want := buildThreadRequest("pull/7878", []string{reply}, request); got != want {
		t.Fatalf("the whole reply with its link must be kept, got %d of %d bytes", len(got), len(want))
	}
	got = formatThreadClassifierText("pull/7878", []string{reply}, request)
	if len(got) > extraction.MaxMessageLen || !strings.HasSuffix(got, "User request: "+request) {
		t.Fatalf("classifier input is %d bytes or misses the request", len(got))
	}

	// A multibyte reply over the cap is cut to fill the cap in characters.
	long := "<@U2>: " + strings.Repeat("请 ", threadContextTaskNewerChars)
	fitted := fitNewer([]string{long}, threadContextTaskNewerChars, utf8.RuneCountInString)
	n := newerBlockLen(fitted, utf8.RuneCountInString)
	if n > threadContextTaskNewerChars || n < threadContextTaskNewerChars-2 {
		t.Fatalf("cut block is %d characters, cap %d", n, threadContextTaskNewerChars)
	}
	if !utf8.ValidString(fitted[0]) || !strings.HasSuffix(fitted[0], "请"+threadContextCutMarker) {
		t.Fatalf("the cut must keep whole characters and be marked")
	}
}

// A cut that lands inside a PR number must not leave a shorter, different PR
// number in the prompt.
func TestFormatThreadClassifierText_CutInsidePRNumber(t *testing.T) {
	const request = "please review"
	const link = "https://github.com/o/r/pull/7886"
	room := extraction.MaxMessageLen - len(buildThreadRequest("alert", []string{""}, request))
	// Place the link so that the room ends after "/pull/788".
	pad := room - len(threadContextCutMarker) - len("<@U2>: ") - len(link) + 1
	msgText := "<@U2>: " + strings.Repeat("a", pad-1) + " " + link + " " + strings.Repeat("b", 100)
	got := formatThreadClassifierText("alert", []string{msgText}, request)
	if len(got) > extraction.MaxMessageLen {
		t.Fatalf("prompt is %d bytes, limit %d", len(got), extraction.MaxMessageLen)
	}
	if strings.Contains(got, "/pull/788") {
		t.Fatalf("partial PR link kept:\n%s", got[len(got)-200:])
	}
	if !strings.Contains(got, threadContextCutMarker) {
		t.Fatalf("cut not marked:\n%s", got[len(got)-200:])
	}

	long := "see " + link + " " + strings.Repeat("c", 100)
	if got := cutAtSpace(long, len("see "+link)-1+len(threadContextCutMarker), byteLen); got != "see"+threadContextCutMarker {
		t.Fatalf("cutAtSpace inside the link: got %q", got)
	}
	if got := cutAtSpace(long, len("see "+link)+len(threadContextCutMarker), byteLen); got != "see "+link+threadContextCutMarker {
		t.Fatalf("cutAtSpace right after the link: got %q", got)
	}
	if got := cutAtSpace(link, 10, byteLen); got != "" {
		t.Fatalf("cutAtSpace with no whole word: got %q", got)
	}
}

// fakeThreadReplies serves conversations.replies from pages; failPage
// (1-based, 0 = never) answers with a Slack error.
//
// noCursor sends has_more without a next_cursor; noHasMore sends the
// next_cursor without has_more.
type fakeThreadReplies struct {
	pages     [][]slack.Message
	failPage  int
	noCursor  bool
	noHasMore bool
	calls     int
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
		if !f.noHasMore {
			resp["has_more"] = true
		}
		if !f.noCursor {
			resp["response_metadata"] = map[string]string{"next_cursor": fmt.Sprintf("page%d", page+1)}
		}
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

	// A next_cursor without has_more is still followed.
	f = &fakeThreadReplies{pages: f.pages, noHasMore: true}
	h = newThreadContextHandler(t, f)
	_, newer = h.fetchThreadContext("C1", "1794985158.149059", "1794996435.924419")
	if len(newer) != 1 || newer[0] != "<@UAUTHOR>: please check pulls/7886 (master)" || f.calls != 2 {
		t.Fatalf("cursor without has_more: newer = %q, calls = %d", newer, f.calls)
	}
}

// A follow-up in a known thread (the bot already replied, nothing newer) is
// not classified: the agent gets the historic format with the whole long
// parent, so a link at its end is kept. Only the classifier input is bounded.
func TestThreadRequest_KnownThreadLongParent(t *testing.T) {
	const link = "https://github.com/o/r/pull/7886"
	parent := strings.Repeat("alert line ", 320) + link
	f := &fakeThreadReplies{pages: [][]slack.Message{{
		msg("1.000000", "UAUTHOR", parent),
		msg("1.000001", "BOT", "review done"),
		msg("1.000002", "UHUMAN", "<@BOT> please review again"),
	}}}
	h := newThreadContextHandler(t, f)
	task, classifyText := h.threadRequest("C1", "1.000000", "1.000002", "please review again")
	want := "Context — original message in this thread:\n---\n" + parent + "\n---\n\nUser request: please review again"
	if task != want {
		t.Fatalf("task must be the historic format with the whole parent, got %d bytes", len(task))
	}
	if len(classifyText) > extraction.MaxMessageLen || !strings.HasSuffix(classifyText, "User request: please review again") {
		t.Fatalf("classifier input is %d bytes or misses the request", len(classifyText))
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
	t.Run("has_more without a cursor", func(t *testing.T) {
		f := &fakeThreadReplies{pages: [][]slack.Message{{msg("1.000000", "U1", "parent"), msg("1.000001", "U2", "old link")}, page(2)}, noCursor: true}
		h := newThreadContextHandler(t, f)
		parent, newer := h.fetchThreadContext("C1", "1.000000", "1.000099")
		if parent != "parent" || newer != nil {
			t.Fatalf("got parent %q, newer %q; want parent only", parent, newer)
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

// Without the bot user ID (auth.test failed at startup) the bot's last reply
// cannot be found: an immediate follow-up keeps the historic format instead of
// showing the bot's review and older links as newer messages.
func TestThreadRequest_UnknownBotUserIDKeepsOnlyParent(t *testing.T) {
	f := &fakeThreadReplies{pages: [][]slack.Message{{
		msg("1.000000", "UAUTHOR", "please check this change"),
		msg("1.000001", "UAUTHOR", "pulls/7878 (canary)"),
		msg("1.000002", "BOT", "review of 7878: APPROVED"),
		msg("1.000003", "UHUMAN", "<@BOT> please explain"),
	}}}
	h := newThreadContextHandler(t, f)
	h.botUserID = ""
	task, classifyText := h.threadRequest("C1", "1.000000", "1.000003", "<@BOT> please explain")
	want := "Context — original message in this thread:\n---\nplease check this change\n---\n\nUser request: <@BOT> please explain"
	if task != want {
		t.Errorf("task = %q, want %q", task, want)
	}
	if classifyText != want {
		t.Errorf("classifier input = %q, want %q", classifyText, want)
	}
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

// promptRecordingCaller answers every one-shot call with respond and keeps
// the user prompts.
type promptRecordingCaller struct {
	respond string
	prompts []string
}

func (c *promptRecordingCaller) OneShotLLM(_ context.Context, _ *services.LLMSettingsForWorker, _, user string, _ int, _ float64) (string, error) {
	c.prompts = append(c.prompts, user)
	return c.respond, nil
}

// A first mention under a long parent that is classified as an alert: the
// classifier gets the bounded input, but the reported alert keeps the whole
// thread request as its original message and description, so a link at the
// end of the parent is not lost.
func TestClassifyNewMention_AlertKeepsFullOriginalMessage(t *testing.T) {
	db := setupEventsHandlerDB(t)
	caller := &promptRecordingCaller{respond: `{"alert_name":"api errors","event_kind":"alert","event_confidence":0.95,"event_reasoning":"outage report"}`}
	svc := &eventsSkillService{corrGateSkillService: &corrGateSkillService{spawnUUID: "inc-new"}}
	alertHandler, fake := newSlackAlertHandler(t, svc)
	h := &SlackHandler{
		alertHandler:   alertHandler,
		alertExtractor: extraction.NewAlertExtractor(caller),
		eventService:   services.NewEventService(db, caller),
	}

	const link = "https://grafana.example/d/api-errors"
	parent := strings.Repeat("error rate line ", 220) + link
	task := formatThreadRequest(parent, nil, "is this an outage?")
	classifyText := formatThreadClassifierText(parent, nil, "is this an outage?")
	if len(task) <= extraction.MaxMessageLen || len(classifyText) > extraction.MaxMessageLen {
		t.Fatalf("setup: task %d bytes, classifier input %d bytes", len(task), len(classifyText))
	}

	evUUID, handled := h.classifyNewMention("C1", "1700.1", "1700.2", task, classifyText, "U1")
	if !handled || evUUID == "" {
		t.Fatalf("handled=%v event=%q, want the alert handled with an event", handled, evUUID)
	}
	if len(caller.prompts) != 1 || strings.Contains(caller.prompts[0], link) ||
		!strings.Contains(caller.prompts[0], "User request: is this an outage?") {
		t.Fatalf("classifier prompts = %d, want one bounded prompt with the request and without the cut link", len(caller.prompts))
	}
	// The investigation runs in the background; with no worker it ends with
	// a reaction on the thread.
	waitFor(t, func() bool { return len(fake.reactionsOn("C1")) > 0 })
	svc.mu.Lock()
	defer svc.mu.Unlock()
	if len(svc.spawnContexts) != 1 {
		t.Fatalf("spawned %d incidents, want 1", len(svc.spawnContexts))
	}
	ctx := svc.spawnContexts[0].Context
	raw, _ := ctx["raw_payload"].(database.JSONB)
	if got, _ := raw["original_message"].(string); got != task {
		t.Fatalf("original_message is %d bytes, want the full %d-byte task with the link", len(got), len(task))
	}
	if got, _ := ctx["description"].(string); got != task {
		t.Fatalf("description is %d bytes, want the full %d-byte task", len(got), len(task))
	}
}
