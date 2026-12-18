package telegram

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/Mundo-Dolphins/local-newsroom/internal/audit"
	"github.com/Mundo-Dolphins/local-newsroom/internal/flow"
	"github.com/Mundo-Dolphins/local-newsroom/internal/notify"
)

// The refusals a review press can earn.
//
// They are this surface's own rather than internal/flow's, because a review
// button is not a pending conversation: the errors below mean the payload was
// not written by this newsroom, and reusing a conversation's error names would
// say the wrong thing in the log.
var (
	// ErrReviewPrefix is the refusal for a callback that is not this surface's.
	ErrReviewPrefix = errors.New("that button is not one this newsroom wrote")
	// ErrReviewID is the refusal for a payload with no run id, or a page that
	// does not exist.
	ErrReviewID = errors.New("that button names no run")
	// ErrReviewCode is the refusal for a code no review button sends.
	ErrReviewCode = errors.New("that button asks for something this newsroom does not offer")
)

// This file is the chat's own review router: the buttons that act on a finished
// run (issue #254, requirement 4).
//
// # Why the chat mints its own callbacks instead of pressing #250's
//
// The buttons #250 put on a finished run are signed with the bot credential and
// their action set is closed in internal/notify, deliberately: the review
// surface's callback route serves them over HTTP too, and that route is mounted
// without a publication service, so it cannot approve anything. Extending that
// set would either give the HTTP route an approval path nobody asked for or
// leave one surface with buttons the other refuses.
//
// So this surface routes its own callbacks, on its own prefix, and proves them
// the way the rest of this surface proves them: the run id is re-resolved
// against the chat's binding at press time. A payload somebody invented names a
// run the chat does not serve and is refused exactly the way a forged
// /approve 999 is refused.
//
// # Why a chain and not one router
//
// Two kinds of callback now arrive in the same chat: the signed run buttons and
// these. The pattern this follows is the review-router chain from the reference
// repository — each router claims only its own prefix, and the first one that
// accepts the update gets it. It is written here as a dispatch on the prefix
// rather than as a package because both routers live in this file's package and
// neither needs to be reachable from outside it.

// reviewPrefix is the callback prefix this surface's review buttons carry.
//
// It is a second prefix rather than another code under "nr" because the two
// mean different things: "nr" is a pending conversation the registry can lose,
// and "rv" is a decision about a run that exists on disk and outlives any
// conversation about it.
const reviewPrefix = "rv"

// The codes a review button sends.
//
// Two characters each: short enough that the payload stays well inside the
// Bot API's 64-byte budget even with a full run id, and long enough to be told
// apart by eye in a log line.
const (
	// ReviewApprove marks the run approved. It publishes nothing.
	ReviewApprove = "ap"
	// ReviewReject withdraws every approval the run holds.
	ReviewReject = "rj"
	// ReviewChanges sends the run back for another pass.
	ReviewChanges = "ch"
	// ReviewSources shows the source selection the run read.
	ReviewSources = "sr"
	// ReviewChecks shows the readiness verdict and the numbers behind it.
	ReviewChecks = "ck"
	// ReviewPagePrefix begins a code that reads one page of a thread,
	// followed by the page number: "pg2" is the second page.
	ReviewPagePrefix = "pg"
)

// reviewPress is one decoded review callback.
type reviewPress struct {
	// RunID is the short run id the button carried. It is resolved against the
	// chat's binding before anything is done with it.
	RunID string
	// Code is what the button asked for.
	Code string
	// Page is the thread page a paging button asked for (0 when the button
	// does not page).
	Page int
}

// parseReviewPress decodes "rv:<run id>:<code>".
//
// It is deliberately strict about the shape: exactly three fields, a non-empty
// run id and a code this surface knows. A payload with a fourth field is a
// payload this surface did not write, and guessing at what the extra field meant
// is how a button becomes a request the operator did not press.
func parseReviewPress(data string) (reviewPress, error) {
	fields := strings.Split(strings.TrimSpace(data), ":")
	if len(fields) != 3 || fields[0] != reviewPrefix {
		return reviewPress{}, fmt.Errorf("%w: %q", ErrReviewPrefix, data)
	}
	id, code := fields[1], fields[2]
	if strings.TrimSpace(id) == "" {
		return reviewPress{}, fmt.Errorf("%w: the run id is empty", ErrReviewID)
	}
	press := reviewPress{RunID: id, Code: code}
	rest, ok := strings.CutPrefix(code, ReviewPagePrefix)
	if !ok {
		if !knownReviewCode(code) {
			return reviewPress{}, fmt.Errorf("%w: %q", ErrReviewCode, code)
		}
		return press, nil
	}
	page, err := parseIntStrict(rest)
	if err != nil {
		return reviewPress{}, err
	}
	if page < 1 {
		return reviewPress{}, fmt.Errorf("%w: page %d does not exist", ErrReviewID, page)
	}
	press.Page = page
	return press, nil
}

// knownReviewCode reports whether a code is one this surface offers.
func knownReviewCode(code string) bool {
	switch code {
	case ReviewApprove, ReviewReject, ReviewChanges, ReviewSources, ReviewChecks:
		return true
	default:
		return false
	}
}

// parseIntStrict reads a page number, refusing one with anything after it.
func parseIntStrict(raw string) (int, error) {
	if raw == "" {
		return 0, fmt.Errorf("%w: the page number is empty", ErrReviewID)
	}
	page := 0
	if _, err := fmt.Sscanf(raw, "%d", &page); err != nil || fmt.Sprintf("%d", page) != raw {
		return 0, fmt.Errorf("%w: %q is not a page number", ErrReviewID, raw)
	}
	return page, nil
}

// isReviewPress reports whether a callback belongs to this surface's review
// buttons.
func isReviewPress(data string) bool {
	return strings.HasPrefix(strings.TrimSpace(data), reviewPrefix+":")
}

// reviewButtons are the buttons a finished run's message carries.
//
// The set is the ticket's: approve, request changes, reject, show sources and
// show checks, plus the paging buttons when the run has more than one page to
// read. The decisions are offered together because an operator reading a thread
// wants all three in front of them at once; the newsroom refuses the ones that
// do not apply to the run's state.
//
// # Why the paging buttons are a window
//
// A thread of fifty posts would put fifty buttons under one message, and the list
// of them would be longer than the thread. The window is five pages wide,
// centred on the page being read, and it slides as the operator pages: the
// buttons name a neighbourhood of the thread rather than the whole of it.
//
// No button is offered when there is a single page: a paging button on a
// one-page thread says the same thing twice.
func reviewButtons(id string, pages int, page int) []notify.Button {
	if !reviewFits(id) {
		// A payload over the Bot API's ceiling is not sent and not truncated: cut
		// to 64 bytes it parses as a shorter, different payload, and a keyboard
		// Telegram refuses to deliver is a keyboard nobody pressed. So the run gets
		// no review buttons and the operator is told why, which is a worse
		// experience than a long id but not a broken one.
		return nil
	}
	out := []notify.Button{
		{Label: "✅ Approve", Token: reviewData(id, ReviewApprove)},
		{Label: "🔁 Request changes", Token: reviewData(id, ReviewChanges)},
		{Label: "⛔ Reject", Token: reviewData(id, ReviewReject)},
		{Label: "🔎 Show sources", Token: reviewData(id, ReviewSources)},
		{Label: "🧪 Show checks", Token: reviewData(id, ReviewChecks)},
	}
	if pages < 2 {
		return out
	}
	if page < 1 || page > pages {
		page = 1
	}
	first := page - maxReviewPages/2
	if first < 1 {
		first = 1
	}
	if last := first + maxReviewPages - 1; last > pages {
		first = pages - maxReviewPages + 1
		if first < 1 {
			first = 1
		}
	}
	for i := first; i <= first+maxReviewPages-1 && i <= pages; i++ {
		label := fmt.Sprintf("Post %d/%d", i, pages)
		if i == page {
			label = "\u2022 " + label
		}
		out = append(out, notify.Button{Label: label, Token: reviewData(id, reviewPageCode(i))})
	}
	return out
}

// reviewPageCode is the code a paging button carries.
func reviewPageCode(page int) string { return ReviewPagePrefix + fmt.Sprint(page) }

// reviewData is the callback payload of one review button.
func reviewData(id, code string) string { return reviewPrefix + ":" + id + ":" + code }

// reviewMaxCodeBytes is the longest code a review button carries: "pg" plus four
// page digits, which is a thread of ten thousand posts and more than any run
// renders.
const reviewMaxCodeBytes = 6

// reviewIDBudget is the longest run id a review button can name.
//
// The payload is "<prefix>:<id>:<code>" and the Bot API allows 64 bytes in it, so
// the id has to fit inside what the prefix, the two separators and the longest
// code leave over. A run id is "run-" plus a body the manifest bounds at 128
// characters, which is longer than that budget, so the bound is real and not a
// formality: an id at the manifest's ceiling gets no review buttons.
const reviewIDBudget = flow.MaxCallbackBytes - len(reviewPrefix) - 2 - reviewMaxCodeBytes

// reviewFits reports whether a review button can name this run at all.
func reviewFits(id string) bool { return len(id) <= reviewIDBudget }

// maxReviewPages is how many paging buttons one message carries at once.
//
// The Bot API documents no ceiling on the number of buttons in a keyboard, so
// this is not a workaround for a limit; it is the width of a window an operator
// on a phone can page through. What the Bot API does bound is the callback payload
// at 64 bytes; see reviewIDBudget for what that leaves of a run id.
const maxReviewPages = 5

// pageWindow is the run's answer to "show me page N of the thread".
//
// # Why the split is on blank lines
//
// output/thread.txt joins its posts with a blank line — that is the file's own
// documented form, and it is what a reader on a phone sees. The canonical
// publication content uses a NUL separator and is a different document; paging
// the rendered file is paging what the run rendered.
//
// A post that itself contains a blank line therefore reads as two pages. That is
// a defect of the rendered file rather than of this split, and it is the reason
// the paging buttons say "Post N/M" and not "Page N/M": the count is the count of
// blocks the file has.
func pageWindow(thread string, page int) (string, int, int) {
	posts := strings.Split(strings.TrimSpace(thread), "\n\n")
	if len(posts) == 0 {
		return "", 0, 0
	}
	if page < 1 || page > len(posts) {
		page = 1
	}
	text := strings.TrimSpace(posts[page-1])
	if text == "" && len(posts) == 1 {
		// A thread that rendered to nothing has no pages. Saying "Post 1 of 1"
		// over an empty message would be a page the operator cannot read.
		return "", 0, 0
	}
	return text, page, len(posts)
}

// answerReviewPress routes one review callback.
func (c *Chat) answerReviewPress(ctx context.Context, cb *notify.CallbackQuery, ev *audit.Event) error {
	press, err := parseReviewPress(cb.Data)
	if err != nil {
		return c.answerReviewMistake(ctx, cb, ev, err)
	}
	t := thread{c: c, chatID: cb.ChatID, messageID: cb.MessageID, ev: ev}
	binding, ok := c.table.Resolve(cb.ChatID, cb.UserID)
	if !ok {
		return c.answerReviewMistake(ctx, cb, ev, ErrUnboundChat)
	}
	resolved, err := c.resolveRun(ctx, binding, press.RunID)
	if err != nil {
		return c.answerReviewMistake(ctx, cb, ev, err)
	}
	ev.RunID = resolved
	ev.Outcome = audit.OutcomeAnswered

	switch press.Code {
	case ReviewApprove:
		return c.reviewDecide(ctx, t, resolved, true, ApprovalNote, "✅ Approved. Nothing was published from this chat.")
	case ReviewReject:
		return c.reviewDecide(ctx, t, resolved, false, RejectionNote, "⛔ Rejected. The approvals the run held were withdrawn.")
	case ReviewChanges:
		return c.reviewChanges(ctx, t, resolved)
	case ReviewSources:
		return c.reviewShow(ctx, t, resolved, "sources", SourcesHeading, "sources")
	case ReviewChecks:
		return c.reviewChecks(ctx, t, resolved)
	default:
		return c.reviewPage(ctx, t, resolved, press.Page, cb.QueryID)
	}
}

// reviewDecide makes or withdraws a decision, through the same path /approve and
// /reject use.
//
// The newsroom publishes nothing from this process: the approval is a record, and
// the credential that publishes lives in the service that publishes.
func (c *Chat) reviewDecide(ctx context.Context, t thread, resolved string, approve bool, note, answer string) error {
	if c.pub == nil {
		return t.refuse(ctx, escapeHTML(noPublisher(approve)))
	}
	t.note("", resolved, "")
	if err := decidePublication(ctx, c.pub, resolved, approve, note); err != nil {
		return t.refuse(ctx, fmt.Sprintf("⛔ Run <code>%s</code> was not %s: %s",
			escapeHTML(resolved), verb(approve), escapeHTML(err.Error())))
	}
	c.log("telegram: run %s %s from a review button", resolved, verb(approve))
	return t.reply(ctx, fmt.Sprintf("%s\n\nRun <code>%s</code>", answer, escapeHTML(resolved)))
}

// reviewChanges sends the run back for another pass.
func (c *Chat) reviewChanges(ctx context.Context, t thread, resolved string) error {
	if err := c.svc.ResumeRun(ctx, resolved); err != nil {
		return t.refuse(ctx, fmt.Sprintf("⛔ Run <code>%s</code> was not sent back: %s",
			escapeHTML(resolved), escapeHTML(err.Error())))
	}
	t.note(audit.OutcomeStarted, resolved, "")
	return t.reply(ctx, fmt.Sprintf("🔁 Run <code>%s</code> is going round again. Nothing was published.",
		escapeHTML(resolved)))
}

// SourcesHeading names what the sources button shows.
const SourcesHeading = "Sources the run read"

// reviewShow reads one artifact of the run and shows it.
//
// The button is a read, and it shows the document rather than confirming that a
// file exists: an operator on a phone deciding whether to approve wants the
// source selection, not the byte count. The text is bounded to what the Bot API
// accepts and the cut is announced.
func (c *Chat) reviewShow(ctx context.Context, t thread, resolved, kind, heading, label string) error {
	art, err := c.svc.RunArtifact(resolved, kind)
	if err != nil {
		return t.refuse(ctx, fmt.Sprintf("⛔ The %s of run <code>%s</code> could not be read: %s",
			escapeHTML(label), escapeHTML(resolved), escapeHTML(err.Error())))
	}
	body := clampReply(fmt.Sprintf("<b>%s</b>\n\n<pre>%s</pre>", escapeHTML(heading),
		escapeHTML(truncateBytes(art.Data, maxArtifactBytes))))
	return t.reply(ctx, body)
}

// maxArtifactBytes bounds how much of an artifact one message carries.
//
// The Bot API allows 4096 characters in a message and the clampReply bound is
// 3500, so this is the number of bytes that survive the trip with the heading and
// the markup intact.
const maxArtifactBytes = 3000

// truncateBytes cuts an artifact to a byte budget without splitting a rune.
func truncateBytes(data []byte, max int) string {
	if len(data) <= max {
		return string(data)
	}
	cut := max
	for cut > 0 && !utf8RuneStart(data[cut]) {
		cut--
	}
	return string(data[:cut])
}

// utf8RuneStart reports whether a byte begins a rune.
func utf8RuneStart(b byte) bool { return b&0xC0 != 0x80 }

// reviewChecks shows the readiness verdict: the rule, the numbers, and what is
// missing.
func (c *Chat) reviewChecks(ctx context.Context, t thread, resolved string) error {
	verdict, err := c.svc.Review(resolved)
	if err != nil {
		return t.refuse(ctx, fmt.Sprintf("⛔ The checks of run <code>%s</code> could not be read: %s",
			escapeHTML(resolved), escapeHTML(err.Error())))
	}
	return t.reply(ctx, Checks(verdict))
}

// reviewPage edits the message to one page of the run's thread.
func (c *Chat) reviewPage(ctx context.Context, t thread, resolved string, page int, queryID string) error {
	art, err := c.svc.RunArtifact(resolved, "thread")
	if err != nil {
		return t.refuse(ctx, fmt.Sprintf("⛔ The thread of run <code>%s</code> could not be read: %s",
			escapeHTML(resolved), escapeHTML(err.Error())))
	}
	text, shown, pages := pageWindow(string(art.Data), page)
	if pages == 0 {
		return t.refuse(ctx, "That thread is empty, so there is no page to show.")
	}
	buttons := reviewButtons(resolved, pages, shown)
	body := clampReply(fmt.Sprintf("<b>Post %d of %d</b>\n\n<pre>%s</pre>",
		shown, pages, escapeHTML(truncateBytes([]byte(text), maxArtifactBytes))))
	if err := c.bot.EditMessage(ctx, notify.Edit{
		ChatID:    t.chatID,
		MessageID: t.messageID,
		Body:      notify.Message{Text: body, ParseMode: notify.ParseModeHTML, Buttons: buttons},
	}); err != nil {
		return err
	}
	return c.bot.AnswerCallbackQuery(ctx, queryID, fmt.Sprintf("Post %d of %d", shown, pages))
}

// answerReviewMistake answers a review press the newsroom cannot act on.
func (c *Chat) answerReviewMistake(ctx context.Context, cb *notify.CallbackQuery, ev *audit.Event, err error) error {
	ev.Outcome = audit.OutcomeRefused
	ev.Detail = err.Error()
	if aerr := c.bot.AnswerCallbackQuery(ctx, cb.QueryID, toast(reviewMistake(err))); aerr != nil {
		return aerr
	}
	c.log("telegram: review press refused from chat %s: %v", cb.ChatID, err)
	return thread{c: c, chatID: cb.ChatID, messageID: cb.MessageID, ev: ev}.refuse(ctx, reviewMistake(err))
}

// reviewMistake is what the operator is told for a review press that could not be
// used. A run id that resolves to nothing is the common case and gets its own
// wording, because it means the run is gone rather than that the button was
// forged.
func reviewMistake(err error) string {
	switch {
	case errors.Is(err, ErrReviewPrefix), errors.Is(err, ErrReviewCode):
		return UnknownButton
	case errors.Is(err, ErrUnboundChat):
		return UnboundChat()
	default:
		return fmt.Sprintf("⛔ That review button could not be used: %s", escapeHTML(err.Error()))
	}
}
