package runner

import (
	"strings"
	"testing"

	"github.com/weblogiko/software-engineering-agentic-squad/internal/api"
)

func TestFinishSummaryOmitsBoardRowsThatWouldBeRefused(t *testing.T) {
	small := Result{Summary: Summary{PerStage: map[string]int{"To Do": 1}, Boards: []BoardFetch{{Owner: "acme", Project: 1, Items: 2}}}}
	got := finishSummary(small)
	fetched, ok := got["fetched"].(Summary)
	if !ok || len(fetched.Boards) != 1 || got["boards_omitted"] != nil {
		t.Fatalf("%+v", got)
	}

	boards := make([]BoardFetch, 400)
	for i := range boards {
		boards[i] = BoardFetch{Owner: "a-very-long-organisation-name", Project: i + 1, Items: 1000, Truncated: true}
	}
	large := Result{
		Checks:  []api.Check{{Name: "board", Status: api.CheckOK, Detail: "ok"}},
		Summary: Summary{PerStage: map[string]int{"To Do": 3}, BoardItems: 400000, Boards: boards},
		Work:    &WorkSummary{Reviews: 1},
	}
	got = finishSummary(large)
	fetched, ok = got["fetched"].(Summary)
	if !ok || len(fetched.Boards) != 0 || fetched.BoardItems != 400000 {
		t.Fatalf("fetched %+v", fetched)
	}
	if got["boards_omitted"] != 400 || got["work"] == nil {
		t.Fatalf("%+v", got)
	}
	if !summaryFits(got) {
		t.Fatal("the stored summary is still over the finish limit")
	}
	if large.Summary.Boards[0].Owner == "" || !strings.Contains(large.Summary.Boards[0].Owner, "organisation") {
		t.Fatal("the in-memory fetch record was cleared")
	}
}
