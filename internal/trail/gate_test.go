package trail

import "testing"

func gate(v string, round int, sha string) *Header {
	return &Header{Agent: Architect, Kind: KindGate, Verdict: v, Round: round, SHA: sha}
}

func TestGateHeader(t *testing.T) {
	for _, h := range []Header{
		{Agent: Architect, Kind: KindGate, Verdict: Go, Round: 2, SHA: "abc", Run: "run_9"},
		{Agent: Architect, Kind: KindGate, Verdict: NoGo, Round: 1},
	} {
		s, err := h.Format()
		if err != nil {
			t.Fatalf("%+v: %v", h, err)
		}
		if got, ok := Parse(s + "\nmore"); !ok || got != h {
			t.Errorf("%q: got %+v ok=%v", s, got, ok)
		}
	}
	for _, h := range []Header{
		{Agent: Architect, Kind: KindGate, Round: 1},
		{Agent: Architect, Kind: KindGate, Verdict: Approved, Round: 1},
		{Agent: Reviewer, Kind: KindGate, Verdict: Go, Round: 1},
		{Agent: Architect, Kind: KindVerdict, Verdict: Approved, Round: 1},
		{Agent: Architect, Kind: KindPush, Round: 1},
		{Agent: Architect, Kind: KindQuestion, Round: 1},
		{Agent: Implementation, Kind: KindGate, Verdict: NoGo, Round: 1},
	} {
		if _, err := h.Format(); err == nil {
			t.Errorf("%+v: want error", h)
		}
	}
}

func TestRouteWithArchitectGate(t *testing.T) {
	question := &Header{Agent: Implementation, Kind: KindQuestion, Round: 1}
	// n change requests, each after a push, then extra comments.
	crs := func(t *testing.T, n int, extra ...Comment) PR {
		var cs []Comment
		for r := 1; r <= n; r++ {
			cs = append(cs, c(t, bot, push(r, "a"), ""), c(t, bot, verdict(ChangesRequested, r, "a"), ""))
		}
		return PR{CI: CIGreen, HeadSHA: "a", Comments: append(cs, extra...)}
	}
	tests := []struct {
		name string
		pr   func(t *testing.T) PR
		want string
		rnd  int
	}{
		{"change request goes to the architect", func(t *testing.T) PR { return crs(t, 1) }, ActArchitect, 2},
		{"gate go after the request goes to implementation", func(t *testing.T) PR {
			return crs(t, 1, c(t, bot, gate(Go, 2, "a"), ""))
		}, ActImplementation, 2},
		{"gate no_go after the request waits for a human", func(t *testing.T) PR {
			return crs(t, 1, c(t, bot, gate(NoGo, 2, "a"), ""))
		}, ActWait, 2},
		{"a human comment after gate go is a new request", func(t *testing.T) PR {
			return crs(t, 1, c(t, bot, gate(Go, 2, "a"), ""), c(t, "alice", nil, "also this"))
		}, ActArchitect, 2},
		{"a human comment after gate no_go reopens the question", func(t *testing.T) PR {
			return crs(t, 1, c(t, bot, gate(NoGo, 2, "a"), ""), c(t, "alice", nil, "please do it anyway"))
		}, ActArchitect, 2},
		{"a gate forged by someone else is ignored", func(t *testing.T) PR {
			return crs(t, 1, c(t, "mallory", gate(Go, 2, "a"), ""))
		}, ActArchitect, 2},
		{"a gate older than the request does not cover it", func(t *testing.T) PR {
			return PR{CI: CIGreen, HeadSHA: "a", Comments: []Comment{
				c(t, bot, push(1, "a"), ""), c(t, bot, gate(Go, 1, "a"), ""),
				c(t, bot, verdict(ChangesRequested, 1, "a"), "")}}
		}, ActArchitect, 2},
		{"human comment on a fresh push goes to the architect", func(t *testing.T) PR {
			return PR{CI: CIGreen, HeadSHA: "a", Comments: []Comment{c(t, bot, push(1, "a"), ""), c(t, "alice", nil, "rename x")}}
		}, ActArchitect, 1},
		{"human comment after an approval goes to the architect", func(t *testing.T) PR {
			return PR{CI: CIGreen, HeadSHA: "a", Comments: []Comment{c(t, bot, verdict(Approved, 1, "a"), ""), c(t, "alice", nil, "also rename x")}}
		}, ActArchitect, 1},
		{"a human on the Runner's own account goes to the architect", func(t *testing.T) PR {
			return PR{CI: CIGreen, HeadSHA: "a", Comments: []Comment{c(t, bot, verdict(Approved, 1, "a"), ""), c(t, bot, nil, "handle nil")}}
		}, ActArchitect, 1},
		{"a human's answer to a question is not gated", func(t *testing.T) PR {
			return PR{CI: CIGreen, Comments: []Comment{c(t, bot, question, ""), c(t, "alice", nil, "use sqlite")}}
		}, ActImplementation, 1},
		{"CI failing on pushed changes is not gated", func(t *testing.T) PR {
			return PR{CI: CIFailed, HeadSHA: "a", Comments: []Comment{c(t, bot, push(1, "a"), "")}}
		}, ActImplementation, 1},
		{"approved but CI failing is not gated", func(t *testing.T) PR {
			return PR{CI: CIFailed, HeadSHA: "a", Comments: []Comment{c(t, bot, verdict(Approved, 1, "a"), "")}}
		}, ActImplementation, 1},
		{"after the revision the reviewer looks again", func(t *testing.T) PR {
			return crs(t, 1, c(t, bot, gate(Go, 2, "a"), ""), c(t, bot, push(2, "b"), ""))
		}, ActReviewer, 2},
		{"second change request goes to the architect", func(t *testing.T) PR { return crs(t, 2) }, ActArchitect, 3},
		{"gate go on the second request", func(t *testing.T) PR {
			return crs(t, 2, c(t, bot, gate(Go, 3, "a"), ""))
		}, ActImplementation, 3},
		{"the third change request still escalates, ungated", func(t *testing.T) PR { return crs(t, MaxRounds) }, ActNeedsHuman, MaxRounds + 1},
		{"no trail", func(t *testing.T) PR { return PR{Comments: []Comment{c(t, "alice", nil, "hi")}} }, ActNone, 0},
	}
	for _, tt := range tests {
		got := Route(tt.pr(t), bot, WithArchitectGate())
		if got.Action != tt.want || got.Round != tt.rnd || got.Reason == "" {
			t.Errorf("%s: got %+v, want action %s round %d", tt.name, got, tt.want, tt.rnd)
		}
	}
}

func TestRouteWithoutTheGateOptionIsUnchanged(t *testing.T) {
	pr := PR{CI: CIGreen, HeadSHA: "a", Comments: []Comment{c(t, bot, push(1, "a"), ""), c(t, bot, verdict(ChangesRequested, 1, "a"), "")}}
	if d := Route(pr, bot); d.Action != ActImplementation {
		t.Errorf("%+v", d)
	}
	pr.Comments = append(pr.Comments, c(t, "alice", nil, "hi"))
	if d := Route(pr, bot); d.Action != ActImplementation {
		t.Errorf("%+v", d)
	}
	// A gate already in the trail is honoured even when the option is off.
	pr = PR{CI: CIGreen, HeadSHA: "a", Comments: []Comment{c(t, bot, verdict(ChangesRequested, 1, "a"), ""), c(t, bot, gate(NoGo, 2, "a"), "")}}
	if d := Route(pr, bot); d.Action != ActWait {
		t.Errorf("%+v", d)
	}
}
