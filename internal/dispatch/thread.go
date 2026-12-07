package dispatch

import "strings"

// Kinds of comment the PM, PO and Architect write on a Ticket, in the marker
// `<!-- squad:v1 agent=po|pm|architect kind=... -->` at the top of the body.
const (
	// KindAsk: the Agent asked the humans questions and waits for a reply.
	KindAsk = "ask"
	// KindReadyForHuman: the PO wrote acceptance criteria and waits for a
	// human to read them and move the card to Ready (or comment).
	KindReadyForHuman = "ready-for-human"
	// KindRefine: the PM refined the Ticket itself, wrote the criteria and
	// moved it to Refining for a human to review. Like ready-for-human, the
	// PO must not run on it until a human comments or moves the card.
	KindRefine = "refine"
)

// waitsForHuman lists the kinds after which no Agent acts until a human
// comments (or moves the card).
var waitsForHuman = map[string]bool{KindAsk: true, KindReadyForHuman: true, KindRefine: true}

// Comment is one comment on a Ticket, reduced to what waiting needs.
type Comment struct {
	Author string
	// Trusted is true when GitHub's author association for the author is
	// OWNER, MEMBER or COLLABORATOR (github.Comment.Trusted); it does not
	// imply write access to the repo. Only such comments count as replies.
	Trusted bool
	Body    string
}

// Marker is the squad marker of an Agent comment.
type Marker struct {
	Agent string // po, pm or architect
	Kind  string
}

// ParseMarker reads the marker on the first line of a comment body. It is
// strict: a known Agent, a kind of lowercase letters and hyphens, then an
// optional run id, and nothing else.
func ParseMarker(body string) (Marker, bool) {
	line, _, _ := strings.Cut(strings.TrimLeft(body, " \t\r\n"), "\n")
	line = strings.TrimSpace(line)
	const open, closing = "<!-- squad:v1 ", " -->"
	if !strings.HasPrefix(line, open) || !strings.HasSuffix(line, closing) {
		return Marker{}, false
	}
	fields := strings.Fields(strings.TrimSuffix(strings.TrimPrefix(line, open), closing))
	if len(fields) < 2 || len(fields) > 3 {
		return Marker{}, false
	}
	agent, ok1 := strings.CutPrefix(fields[0], "agent=")
	kind, ok2 := strings.CutPrefix(fields[1], "kind=")
	if !ok1 || !ok2 || (agent != "po" && agent != "pm" && agent != "architect") || !validKind(kind) {
		return Marker{}, false
	}
	if len(fields) == 3 && !strings.HasPrefix(fields[2], "run=") {
		return Marker{}, false
	}
	return Marker{Agent: agent, Kind: kind}, true
}

func validKind(k string) bool {
	if k == "" || len(k) > 40 {
		return false
	}
	for _, c := range k {
		if !(c >= 'a' && c <= 'z' || c == '-') {
			return false
		}
	}
	return true
}

// WaitingForReply reports whether a Ticket's conversation (oldest first) ends
// with an Agent waiting for a human. Only two kinds of comment count: the
// Runner's own (author self) and trusted humans'; every other comment is
// ignored, so a stranger can neither wake a waiting Ticket nor stop one from
// being asked again. The last counted comment decides: an Agent comment of
// kind ask (or ready-for-human) means waiting; anything else, including a
// trusted human comment without a squad marker, means a human has replied. A
// comment by self without a marker is a human using the Runner's account.
func WaitingForReply(comments []Comment, self string) bool {
	for i := len(comments) - 1; i >= 0; i-- {
		c := comments[i]
		isSelf := self != "" && strings.EqualFold(c.Author, self)
		if !isSelf && !c.Trusted {
			continue
		}
		if isSelf {
			if m, ok := ParseMarker(c.Body); ok {
				return waitsForHuman[m.Kind]
			}
		}
		// Anything else counted is a reply. That includes a trusted human who
		// pastes a squad marker into their own comment: the marker is honoured
		// only when the author is the Runner (isSelf, above), so a human's
		// marker cannot fake an Agent's question. It counts as the human's
		// reply, which is the safe outcome: it can wake a Ticket, never hold
		// or forge one. This is the anti-forgery rule.
		return false
	}
	return false
}

// HasCounted reports whether any comment would count for WaitingForReply:
// one by the Runner or by a trusted human. A caller that read only a window of
// recent comments uses it to tell "nothing waiting" from "the window holds
// only comments that do not count, so the deciding comment may lie outside it".
func HasCounted(comments []Comment, self string) bool {
	for _, c := range comments {
		if c.Trusted || (self != "" && strings.EqualFold(c.Author, self)) {
			return true
		}
	}
	return false
}
