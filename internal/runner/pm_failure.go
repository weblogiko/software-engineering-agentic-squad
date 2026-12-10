package runner

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/weblogiko/software-engineering-agentic-squad/internal/api"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/github"
)

// pmLogExcerpt is how much of the transcript a failure comment quotes. The
// full file stays on the host; the comment only needs the end, where a
// startup refusal and the last model lines land.
const pmLogExcerpt = 4000

// Where a failed PM run left the card.
const (
	pmLeftInToDo = iota // the move did not happen; the next Sweep reads it
	pmNowNeedsHuman
	pmAlreadyNeedsHuman // an earlier step of this run put it there
	pmLeftByHuman       // someone moved it off To Do while the run went on
)

// handoffFailedPM comments the error and the end of the transcript, and moves
// a card that is still in To Do to Needs Human. It reports true only when the
// card is in Needs Human and the comment was posted. A comment that fails
// after the move puts the card back in To Do, so the next Sweep reads it
// again instead of leaving a silent Needs Human card. The comment's kind does
// not wait for a reply.
func (s *Sweep) handoffFailedPM(ctx context.Context, gh *github.Client, board *github.Project, cfg api.ConfigBody, ticket, itemID, runID string, res CardResult) bool {
	wctx, cancel := bestEffortCtx(ctx)
	defer cancel()
	repo, num, err := splitTicketKey(ticket)
	if err != nil {
		s.say("  [warn] %s: could not report the PM failure: %s", ticket, oneLine(err.Error()))
		return false
	}
	excerpt, rerr := transcriptTail(res.Run.LogPath, pmLogExcerpt)
	if rerr != nil && s.Log != nil {
		s.Log.Warn("pm transcript", "err", rerr)
	}
	where := s.moveToNeedsHuman(wctx, gh, board, cfg, itemID)
	body := pmFailureComment(runID, pmFailureError(res), res.Run.LogPath, excerpt, where)
	if err := gh.Comment(wctx, repo, num, body); err != nil {
		if s.Log != nil {
			s.Log.Warn("pm failure comment", "err", err)
		}
		s.say("  [warn] %s: could not comment on the PM failure", ticket)
		if where == pmNowNeedsHuman {
			s.moveBackToDo(wctx, gh, board, cfg, itemID)
		}
		return false
	}
	return where == pmNowNeedsHuman || where == pmAlreadyNeedsHuman
}

// moveToNeedsHuman moves the card only when it is still in To Do. A human may
// have moved it while the PM ran; that newer column stands. A card this run
// already put in Needs Human is left there.
func (s *Sweep) moveToNeedsHuman(ctx context.Context, gh *github.Client, board *github.Project, cfg api.ConfigBody, itemID string) int {
	if board == nil || cfg.Board == nil || itemID == "" {
		return pmLeftInToDo
	}
	col := cfg.Board.Columns["Needs Human"]
	todo := cfg.Board.Columns["To Do"]
	if col == "" {
		s.say("  [warn] could not move the card to Needs Human: the Board has no such column")
		return pmLeftInToDo
	}
	items, err := s.boardNow(ctx, gh, board)
	if err != nil {
		if s.Log != nil {
			s.Log.Warn("move card", "stage", "Needs Human", "err", err)
		}
		s.say("  [warn] could not move the card to Needs Human")
		return pmLeftInToDo
	}
	status, found := "", false
	for _, it := range items {
		if it.ID == itemID {
			status, found = it.Status, true
		}
	}
	switch {
	case found && status == col:
		return pmAlreadyNeedsHuman
	case !found || status != todo:
		s.say("  [warn] left the card where it is: it is no longer in To Do")
		return pmLeftByHuman
	}
	if err := gh.MoveItem(ctx, *board, itemID, col); err != nil {
		if s.Log != nil {
			s.Log.Warn("move card", "stage", "Needs Human", "err", err)
		}
		s.say("  [warn] could not move the card to Needs Human")
		return pmLeftInToDo
	}
	s.snap.ok = false
	return pmNowNeedsHuman
}

// moveBackToDo undoes a Needs Human move whose comment did not post, so the
// next Sweep still reads the card.
func (s *Sweep) moveBackToDo(ctx context.Context, gh *github.Client, board *github.Project, cfg api.ConfigBody, itemID string) {
	todo := ""
	if cfg.Board != nil {
		todo = cfg.Board.Columns["To Do"]
	}
	if board == nil || todo == "" || itemID == "" {
		return
	}
	if err := gh.MoveItem(ctx, *board, itemID, todo); err != nil {
		if s.Log != nil {
			s.Log.Warn("move card", "stage", "To Do", "err", err)
		}
		s.say("  [warn] could not move the card back to To Do")
		return
	}
	s.snap.ok = false
}

func pmFailureError(res CardResult) string {
	return firstNonEmpty(res.Detail, firstNonEmpty(res.Run.Error, "the PM run failed"))
}

// pmFailureComment is the issue comment for a PM run that failed. where
// reports what happened to the card.
func pmFailureComment(runID, errText, logPath, excerpt string, where int) string {
	var b strings.Builder
	b.WriteString("<!-- squad:v1 agent=pm kind=run-failed")
	if safeID(runID) {
		b.WriteString(" run=" + runID)
	}
	b.WriteString(" -->\n\n")
	b.WriteString("**PM:** This run failed, so a human needs to look at it.\n\n")
	switch where {
	case pmNowNeedsHuman, pmAlreadyNeedsHuman:
		b.WriteString("The card is now in Needs Human. Move it back to To Do when it should be read again.\n\n")
	case pmLeftByHuman:
		b.WriteString("The card was moved off To Do while this run went on, so it was left where it is.\n\n")
	default:
		b.WriteString("The card could not be moved to Needs Human, so it stays in To Do and the next Sweep will read it again.\n\n")
	}
	b.WriteString("**Error:** " + boundText(errText, 2000) + "\n")
	excerpt = strings.TrimRight(excerpt, "\n")
	if excerpt == "" {
		if logPath != "" {
			b.WriteString("\nNo transcript was written at `" + oneLine(logPath) + "`.\n")
		} else {
			b.WriteString("\nNo transcript was written.\n")
		}
		return b.String()
	}
	b.WriteString("\n**Transcript**")
	if logPath != "" {
		b.WriteString(" (end of `" + oneLine(logPath) + "`)")
	}
	b.WriteString(":\n\n```\n")
	b.WriteString(excerpt)
	b.WriteString("\n```\n")
	return b.String()
}

// boundText keeps a short stretch of untrusted text for a comment: newlines
// and tabs stay, other controls go, and the result is capped.
func boundText(s string, maxBytes int) string {
	s = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, s)
	s = strings.TrimSpace(s)
	if s == "" {
		return "(no error recorded)"
	}
	if maxBytes < 1 || len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && s[cut]&0xC0 == 0x80 {
		cut--
	}
	return s[:cut] + "…"
}

// transcriptTail reads the end of a regular transcript file. A symlink, a
// relative path, or a missing file yields an empty excerpt: the comment must
// not follow a link out of the log directory, and a missing log is not fatal.
func transcriptTail(path string, maxBytes int) (string, error) {
	if path == "" || !filepath.IsAbs(path) || maxBytes < 1 {
		return "", nil
	}
	fi, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", err
	}
	if fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() {
		return "", nil
	}
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	size := fi.Size()
	start := int64(0)
	if size > int64(maxBytes) {
		start = size - int64(maxBytes)
	}
	if _, err := f.Seek(start, io.SeekStart); err != nil {
		return "", err
	}
	buf, err := io.ReadAll(io.LimitReader(f, int64(maxBytes)))
	if err != nil {
		return "", err
	}
	if start > 0 {
		if i := indexByte(buf, '\n'); i >= 0 && i+1 < len(buf) {
			buf = buf[i+1:]
		}
		return "…\n" + sanitizeLog(string(buf)), nil
	}
	return sanitizeLog(string(buf)), nil
}

func indexByte(b []byte, c byte) int {
	for i, x := range b {
		if x == c {
			return i
		}
	}
	return -1
}

// sanitizeLog makes a transcript excerpt safe to drop inside a fenced block.
func sanitizeLog(s string) string {
	s = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, s)
	// A fence inside the excerpt would close the block early.
	return strings.ReplaceAll(s, "```", "'''")
}
