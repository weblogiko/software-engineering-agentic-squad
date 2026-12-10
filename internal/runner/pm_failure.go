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

// handoffFailedPM moves a card the PM could not finish to Needs Human and
// comments the error plus the end of the transcript. moved is true only when
// the card is now in Needs Human. The comment is posted either way, so a move
// that fails still leaves the error on the Ticket. The comment's kind is not
// one that waits for a reply: if the card stays in To Do, the next Sweep
// reads it.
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
	moved := s.moveToNeedsHuman(wctx, gh, board, cfg, itemID)
	body := pmFailureComment(runID, pmFailureError(res), res.Run.LogPath, excerpt, moved)
	if err := gh.Comment(wctx, repo, num, body); err != nil {
		if s.Log != nil {
			s.Log.Warn("pm failure comment", "err", err)
		}
		s.say("  [warn] %s: could not comment on the PM failure", ticket)
	}
	return moved
}

func (s *Sweep) moveToNeedsHuman(ctx context.Context, gh *github.Client, board *github.Project, cfg api.ConfigBody, itemID string) bool {
	if board == nil || cfg.Board == nil || itemID == "" {
		return false
	}
	col := cfg.Board.Columns["Needs Human"]
	if col == "" {
		s.say("  [warn] could not move the card to Needs Human: the Board has no such column")
		return false
	}
	if err := gh.MoveItem(ctx, *board, itemID, col); err != nil {
		if s.Log != nil {
			s.Log.Warn("move card", "stage", "Needs Human", "err", err)
		}
		s.say("  [warn] could not move the card to Needs Human")
		return false
	}
	return true
}

func pmFailureError(res CardResult) string {
	return firstNonEmpty(res.Detail, firstNonEmpty(res.Run.Error, "the PM run failed"))
}

// pmFailureComment is the issue comment for a PM run that failed. moved
// reports whether the card is now in Needs Human.
func pmFailureComment(runID, errText, logPath, excerpt string, moved bool) string {
	var b strings.Builder
	b.WriteString("<!-- squad:v1 agent=pm kind=run-failed")
	if safeID(runID) {
		b.WriteString(" run=" + runID)
	}
	b.WriteString(" -->\n\n")
	b.WriteString("**PM:** This run failed, so a human needs to look at it.\n\n")
	if moved {
		b.WriteString("The card is now in Needs Human. Move it back to To Do when it should be read again.\n\n")
	} else {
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
