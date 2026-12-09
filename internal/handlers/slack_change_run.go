package handlers

import (
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"time"

	"github.com/akmatori/akmatori/internal/database"
	"github.com/akmatori/akmatori/internal/services"
	"github.com/slack-go/slack/slackevents"
)

// changeRunMatches reports whether a listener message that was classified as
// "change" starts an agent run: the channel has on_change=run and can post,
// the message is a thread root (a reply in the thread is discussion, not a
// new change), and the on_change_filter regex (if any) matches the raw text.
func changeRunMatches(channel *database.Channel, event *slackevents.MessageEvent, rawText string) bool {
	if event.ThreadTimeStamp != "" && event.ThreadTimeStamp != event.TimeStamp {
		return false
	}
	return changeFilterMatches(channel, rawText)
}

// changeFilterMatches reports whether a message classified as "change" on
// this channel starts an agent run: the channel has on_change=run and can
// post, and the on_change_filter regex (if any) matches the text.
func changeFilterMatches(channel *database.Channel, text string) bool {
	if channel == nil || services.NormalizeOnChange(channel.OnChange) != database.ChannelOnChangeRun || !channel.CanPost {
		return false
	}
	if channel.OnChangeFilter == "" {
		return true
	}
	re, err := regexp.Compile(channel.OnChangeFilter)
	if err != nil {
		// The API rejects an invalid regex; a bad stored value runs nothing.
		slog.Warn("invalid on_change_filter; change message not run", "channel", channel.UUID, "err", err)
		return false
	}
	return re.MatchString(text)
}

// changeRunTask is the agent task for a change announced in a listener
// channel. The message is quoted as posted (Slack link syntax keeps the URLs).
func changeRunTask(message, skill string) string {
	var b strings.Builder
	b.WriteString("A message in this channel announces a change (for example a pull request to review and merge, a deploy or a config change). ")
	b.WriteString("Review the change before it ships:\n")
	b.WriteString("- what changes, and what can break (risk and blast radius);\n")
	b.WriteString("- the test evidence in the message or the change, and what is missing;\n")
	b.WriteString("- how to roll it back.\n")
	b.WriteString("Read the change itself (for example the pull request diff) when your tools reach it. ")
	b.WriteString("Do not merge, deploy or change anything. Reply with a short review.\n")
	if skill != "" {
		fmt.Fprintf(&b, "Use the `%s` skill for this review.\n", skill)
	}
	b.WriteString("\nMessage:\n")
	b.WriteString(message)
	return b.String()
}

// runChangeReview starts request work for a change message and answers in
// the message thread. It never opens an incident. A later @mention in the
// thread continues the same work (lookupSlackThread finds the run).
//
// One message starts at most one run. The in-memory key is the one the
// app_mention path uses, so an @mention of the bot in the same post (which
// that path answers first: it does not wait for classification) wins.
// classifyNewMention then starts the same review when it classifies the
// mention as a change. The thread lookup catches a Slack redelivery after the
// key expired: the first run already stored the thread on its agent_runs row.
func (h *SlackHandler) runChangeReview(channel *database.Channel, event *slackevents.MessageEvent, threadTS, rawText, eventUUID string) {
	dedupeKey := event.Channel + ":" + event.TimeStamp
	if _, loaded := h.processedMsgs.LoadOrStore(dedupeKey, struct{}{}); loaded {
		slog.Info("change message already handled; no change run", "dedupe_key", dedupeKey, "event_uuid", eventUUID)
		return
	}
	go func() {
		time.Sleep(60 * time.Second)
		h.processedMsgs.Delete(dedupeKey)
	}()
	h.startChangeReview(changeReview{
		Channel:    channel,
		ChannelID:  event.Channel,
		ThreadTS:   threadTS,
		User:       event.User,
		Text:       rawText,
		EventUUID:  eventUUID,
		SourceKind: database.IncidentSourceKindSlackListener,
	})
}

// changeReview is one change review to start in a Slack thread.
type changeReview struct {
	Channel    *database.Channel
	ChannelID  string // Slack channel id
	ThreadTS   string // thread root ts; the review answers there
	User       string
	Text       string // the message as posted (Slack link syntax keeps the URLs)
	EventUUID  string
	SourceKind string // slack_listener or slack_mention
}

// startChangeReview starts request work for a change and answers in the
// thread. It never opens an incident. The caller owns message dedup; a thread
// that already has work gets no second run. Two mentions in one thread that
// are classified at the same time both pass the thread lookup (the agent_runs
// row does not exist yet), so an in-memory thread key lets only the first one
// start.
func (h *SlackHandler) startChangeReview(r changeReview) {
	threadKey := "change-review:" + r.ChannelID + ":" + r.ThreadTS
	if _, loaded := h.processedMsgs.LoadOrStore(threadKey, struct{}{}); loaded {
		slog.Info("change review already starting in this thread; no second run", "thread_ts", r.ThreadTS, "event_uuid", r.EventUUID)
		return
	}
	time.AfterFunc(60*time.Second, func() { h.processedMsgs.Delete(threadKey) })
	if work, err := lookupSlackThread(r.ThreadTS); err == nil && work != nil {
		slog.Info("thread already has work; no change run", "thread_ts", r.ThreadTS, "scope", work.ScopeUUID, "incident", work.IncidentUUID)
		return
	}

	scopeUUID, _, err := h.skillService.PrepareRequestScope("incident-manager", r.EventUUID)
	if err != nil {
		slog.Error("failed to prepare change run", "channel", r.ChannelID, "err", err)
		// No run row exists: let the next mention in the thread try again.
		h.processedMsgs.Delete(threadKey)
		h.postThreadError(r.ChannelID, r.ThreadTS, fmt.Sprintf("❌ Failed to start the agent: %v", err))
		return
	}
	h.runInThread(threadRun{
		Channel:    r.ChannelID,
		ThreadID:   r.ThreadTS,
		User:       r.User,
		Text:       r.Text,
		Task:       changeRunTask(r.Text, r.Channel.OnChangeSkill),
		Work:       &slackThreadWork{ScopeUUID: scopeUUID},
		EventUUID:  r.EventUUID,
		SourceKind: r.SourceKind,
		SourceUUID: r.Channel.UUID,
	})
}
