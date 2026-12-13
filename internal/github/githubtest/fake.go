// Package githubtest is an in-memory fake of the parts of GitHub the Runner
// uses, for tests. It reproduces the behaviours the M1a spike found, including
// the hazard that updating a Status field without option ids regenerates every
// id and clears the Status of every card.
package githubtest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Option is a Status column.
type Option struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Color       string `json:"color"`
	Description string `json:"description"`
}

// Card is a Project item.
type Card struct {
	ID       string
	Type     string
	Repo     string
	Number   int
	Title    string
	State    string
	StatusID string
	// Role is the Role field's option name; Parent is "owner/name#n"; Blockers
	// are "owner/name#n" of issues blocking this one.
	Role     string
	Parent   string
	Blockers []string
}

// Project is a Project v2.
type Project struct {
	ID       string
	Owner    string
	Number   int
	Title    string
	FieldID  string
	Options  []Option
	Cards    []Card
	NoStatus bool
	// RoleFieldID and RoleOptions are set once a Role field exists.
	RoleFieldID string
	RoleOptions []Option
}

// Protection configures a repo's branch protection answer.
type Protection struct {
	// Mode: "none" (404), "classic", "forbidden" (403 upgrade), "ruleset".
	Mode         string
	Conversation bool
}

// Repo is a repository.
type Repo struct {
	FullName string
	Branch   string
	Push     bool
	Admin    bool
	// Public makes the repo report private=false (the default is private).
	Public bool
	Prot   Protection
	PRs    []PR
	Issues []Issue
	// PRPage, when greater than zero, is how many matching pull requests one
	// PRsByHead page returns. Zero returns every match in one page.
	PRPage int
}

// Issue is a Ticket's issue.
type Issue struct {
	Number      int
	Title, Body string
	Closed      bool
	// Author and Association (GitHub's author_association) say who opened the
	// issue. Empty means the repo owner ("owner-user", OWNER), so that tests
	// that do not care get a trusted Ticket; use "NONE" for a stranger.
	Author, Association string
	// Parent is "owner/name#n" of the parent issue; Blockers likewise.
	Parent   string
	Blockers []string
	// Comments are conversation comments made through the API.
	Comments []Comment
}

// Comment is a conversation comment, a review summary or an inline review
// comment. At is RFC 3339.
type Comment struct {
	Author string
	// Association is GitHub's authorAssociation (OWNER, MEMBER, NONE...).
	Association string
	Body        string
	At          string
}

// PR is an open pull request.
type PR struct {
	Number int
	Title  string
	Author string
	Draft  bool
	// Closed marks a PR that is not open (state MERGED). State, when set, is
	// the GraphQL state (OPEN, MERGED or CLOSED) and wins over Closed.
	Closed  bool
	State   string
	HeadSHA string
	// Head and Base are the branches of a PR opened through the API.
	// HeadRepo, when set, is the head repository; empty means this repo.
	Head, Base, HeadRepo string
	// Body is the description.
	Body string
	// Rollup is the head's statusCheckRollup state ("" for none).
	Rollup   string
	Comments []Comment
	Reviews  []Comment
	// Threads are inline review threads, each a list of comments.
	Threads [][]Comment
}

// Fake is the server state. Fields may be changed between requests.
type Fake struct {
	mu       sync.Mutex
	Server   *httptest.Server
	Token    string
	Login    string
	Scopes   *string // nil: no X-OAuth-Scopes header (fine-grained token)
	Projects []*Project
	Repos    map[string]*Repo
	// Requests counts all requests; AuthSeen records distinct Authorization headers.
	Requests int
	// Mutations counts GraphQL mutations and non-GET REST calls: a read-only
	// Sweep must leave this at zero.
	Mutations int
	// IssueCommentStatus, when set, is called with the fake lock held on an
	// issue-comment POST. A non-zero status is returned and the comment is
	// not stored, so a test can move a card and then fail the comment.
	IssueCommentStatus func(number int) int
	AuthSeen           map[string]bool
	idSeq              int
}

// New starts a fake accepting the token. Call Close when done.
func New(token string) *Fake {
	scopes := "repo, project, read:org"
	f := &Fake{Token: token, Login: "squad-bot", Scopes: &scopes, Repos: map[string]*Repo{}, AuthSeen: map[string]bool{}}
	f.Server = httptest.NewServer(http.HandlerFunc(f.handle))
	return f
}

// Close stops the server.
func (f *Fake) Close() { f.Server.Close() }

// URL is the API base.
func (f *Fake) URL() string { return f.Server.URL }

// IssueNodeID is the GraphQL id the fake gives an issue.
func IssueNodeID(full string, number int) string { return "I_" + full + "#" + strconv.Itoa(number) }

// issueByNode finds the issue behind a node id.
func (f *Fake) issueByNode(node string) (*Repo, *Issue) {
	for _, r := range f.Repos {
		for i := range r.Issues {
			if IssueNodeID(r.FullName, r.Issues[i].Number) == node {
				return r, &r.Issues[i]
			}
		}
	}
	return nil, nil
}

func (f *Fake) nextID(prefix string) string {
	f.idSeq++
	return fmt.Sprintf("%s%06d", prefix, f.idSeq)
}

// AddProject creates a Project with GitHub's three default columns.
func (f *Fake) AddProject(owner string, number int) *Project {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := &Project{ID: f.nextID("PVT_"), Owner: owner, Number: number, Title: "Board", FieldID: f.nextID("PVTSSF_")}
	for _, n := range []string{"Todo", "In Progress", "Done"} {
		p.Options = append(p.Options, Option{ID: f.nextID("opt"), Name: n, Color: "GRAY"})
	}
	f.Projects = append(f.Projects, p)
	return p
}

// AddCard adds an item in the named column ("" for none).
func (f *Fake) AddCard(p *Project, c Card, column string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c.ID = f.nextID("PVTI_")
	for _, o := range p.Options {
		if o.Name == column {
			c.StatusID = o.ID
		}
	}
	p.Cards = append(p.Cards, c)
}

// AddRepo adds a repository the token can push to.
func (f *Fake) AddRepo(full string, prot Protection) *Repo {
	f.mu.Lock()
	defer f.mu.Unlock()
	r := &Repo{FullName: full, Branch: "main", Push: true, Admin: true, Prot: prot}
	f.Repos[full] = r
	return r
}

// Lock lets tests mutate state safely.
func (f *Fake) Lock()   { f.mu.Lock() }
func (f *Fake) Unlock() { f.mu.Unlock() }

// ResetCounts zeroes the request and mutation counters after test setup.
func (f *Fake) ResetCounts() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Requests, f.Mutations = 0, 0
}

// RequestCount returns the number of requests so far.
func (f *Fake) RequestCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.Requests
}

func (f *Fake) handle(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Requests++
	if r.Method != "GET" && r.URL.Path != "/graphql" {
		f.Mutations++
	}
	auth := r.Header.Get("Authorization")
	f.AuthSeen[auth] = true
	if auth != "Bearer "+f.Token {
		jsonOut(w, 401, map[string]any{"message": "Bad credentials"})
		return
	}
	switch {
	case r.URL.Path == "/user":
		if f.Scopes != nil {
			w.Header().Set("X-OAuth-Scopes", *f.Scopes)
		}
		jsonOut(w, 200, map[string]any{"login": f.Login})
	case r.URL.Path == "/graphql":
		f.graphql(w, r)
	case strings.HasPrefix(r.URL.Path, "/repos/"):
		f.repos(w, r)
	default:
		jsonOut(w, 404, map[string]any{"message": "Not Found"})
	}
}

func jsonOut(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (f *Fake) repos(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/repos/")
	parts := strings.Split(rest, "/")
	if len(parts) < 2 {
		jsonOut(w, 404, map[string]any{"message": "Not Found"})
		return
	}
	full := parts[0] + "/" + parts[1]
	repo := f.Repos[full]
	if repo == nil {
		jsonOut(w, 404, map[string]any{"message": "Not Found"})
		return
	}
	tail := strings.Join(parts[2:], "/")
	switch {
	case tail == "":
		jsonOut(w, 200, map[string]any{"full_name": repo.FullName, "default_branch": repo.Branch, "private": !repo.Public, "archived": false,
			"permissions": map[string]any{"push": repo.Push, "admin": repo.Admin}})
	case tail == "branches/"+repo.Branch+"/protection":
		switch repo.Prot.Mode {
		case "classic":
			jsonOut(w, 200, map[string]any{"required_conversation_resolution": map[string]any{"enabled": repo.Prot.Conversation}})
		case "forbidden":
			jsonOut(w, 403, map[string]any{"message": "Upgrade to GitHub Pro or make this repository public to enable this feature."})
		default:
			jsonOut(w, 404, map[string]any{"message": "Branch not protected"})
		}
	case tail == "rules/branches/"+repo.Branch:
		switch repo.Prot.Mode {
		case "ruleset":
			jsonOut(w, 200, []any{map[string]any{"type": "pull_request", "parameters": map[string]any{"required_review_thread_resolution": repo.Prot.Conversation}}})
		case "forbidden":
			jsonOut(w, 403, map[string]any{"message": "Upgrade to GitHub Pro or make this repository public to enable this feature."})
		default:
			jsonOut(w, 200, []any{})
		}
	case tail == "pulls" && r.Method == "POST":
		var in struct {
			Title, Body, Head, Base string
			Draft                   bool
		}
		if json.NewDecoder(r.Body).Decode(&in) != nil || in.Title == "" || in.Head == "" || in.Base == "" {
			jsonOut(w, 422, map[string]any{"message": "Validation Failed"})
			return
		}
		n := len(repo.PRs) + 1
		for _, p := range repo.PRs {
			if p.Number >= n {
				n = p.Number + 1
			}
			if p.Head == in.Head && !p.Closed {
				jsonOut(w, 422, map[string]any{"message": "A pull request already exists for " + in.Head})
				return
			}
		}
		repo.PRs = append(repo.PRs, PR{Number: n, Title: in.Title, Author: f.Login, Draft: in.Draft, Head: in.Head, Base: in.Base, Body: in.Body})
		jsonOut(w, 201, map[string]any{"number": n, "html_url": "https://github.test/" + full + "/pull/" + strconv.Itoa(n)})
	case tail == "issues" && r.Method == "POST":
		var in struct{ Title, Body string }
		if json.NewDecoder(r.Body).Decode(&in) != nil || in.Title == "" {
			jsonOut(w, 422, map[string]any{"message": "Validation Failed"})
			return
		}
		n := 1
		for _, is := range repo.Issues {
			if is.Number >= n {
				n = is.Number + 1
			}
		}
		for _, p := range repo.PRs { // issues and PRs share one number space
			if p.Number >= n {
				n = p.Number + 1
			}
		}
		repo.Issues = append(repo.Issues, Issue{Number: n, Title: in.Title, Body: in.Body, Author: f.Login, Association: "OWNER"})
		jsonOut(w, 201, map[string]any{"node_id": IssueNodeID(full, n), "number": n})
	case len(parts) == 4 && parts[2] == "issues" && r.Method == "GET":
		n, _ := strconv.Atoi(parts[3])
		for _, is := range repo.Issues {
			if is.Number == n {
				st := "open"
				if is.Closed {
					st = "closed"
				}
				jsonOut(w, 200, map[string]any{"node_id": IssueNodeID(full, n), "number": n, "title": is.Title, "body": is.Body, "state": st,
					"user": map[string]any{"login": orDefault(is.Author, "owner-user")}, "author_association": orDefault(is.Association, "OWNER")})
				return
			}
		}
		jsonOut(w, 404, map[string]any{"message": "Not Found"})
	case len(parts) == 5 && parts[2] == "issues" && parts[4] == "comments" && r.Method == "GET":
		n, _ := strconv.Atoi(parts[3])
		var cs []Comment
		for _, p := range repo.PRs {
			if p.Number == n {
				cs = p.Comments
			}
		}
		for _, is := range repo.Issues {
			if is.Number == n {
				cs = is.Comments
			}
		}
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		per, _ := strconv.Atoi(r.URL.Query().Get("per_page"))
		if page < 1 || per < 1 {
			page, per = 1, 30
		}
		lo, hi := min((page-1)*per, len(cs)), min(page*per, len(cs))
		out := []any{}
		for _, c := range cs[lo:hi] {
			var u any
			if c.Author != "" {
				u = map[string]any{"login": c.Author}
			}
			out = append(out, map[string]any{"user": u, "author_association": c.Association, "body": c.Body, "created_at": orDefault(c.At, "2026-12-02T10:00:00Z")})
		}
		jsonOut(w, 200, out)
	case len(parts) == 5 && parts[2] == "issues" && parts[4] == "comments" && r.Method == "POST":
		n, _ := strconv.Atoi(parts[3])
		var in struct{ Body string }
		if json.NewDecoder(r.Body).Decode(&in) != nil || in.Body == "" {
			jsonOut(w, 422, map[string]any{"message": "Validation Failed"})
			return
		}
		if f.IssueCommentStatus != nil {
			if status := f.IssueCommentStatus(n); status != 0 {
				jsonOut(w, status, map[string]any{"message": "comment failed"})
				return
			}
		}
		for i := range repo.PRs {
			if repo.PRs[i].Number == n {
				repo.PRs[i].Comments = append(repo.PRs[i].Comments, Comment{Author: f.Login, Body: in.Body, At: time.Now().UTC().Format(time.RFC3339)})
				jsonOut(w, 201, map[string]any{"id": 1})
				return
			}
		}
		for i := range repo.Issues {
			if repo.Issues[i].Number == n {
				repo.Issues[i].Comments = append(repo.Issues[i].Comments, Comment{Author: f.Login, Body: in.Body, At: time.Now().UTC().Format(time.RFC3339)})
				jsonOut(w, 201, map[string]any{"id": 1})
				return
			}
		}
		jsonOut(w, 404, map[string]any{"message": "Not Found"})
	default:
		jsonOut(w, 404, map[string]any{"message": "Not Found"})
	}
}

// splitRef splits "owner/name#n".
func splitRef(ref string) (string, int) {
	repo, num, _ := strings.Cut(ref, "#")
	n, _ := strconv.Atoi(num)
	return repo, n
}

// syncCards copies an issue's links onto the cards that show it.
func (f *Fake) syncCards(full string, is *Issue) {
	for _, p := range f.Projects {
		for i := range p.Cards {
			if p.Cards[i].Repo == full && p.Cards[i].Number == is.Number {
				p.Cards[i].Parent, p.Cards[i].Blockers = is.Parent, is.Blockers
			}
		}
	}
}

func (f *Fake) graphql(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Query     string         `json:"query"`
		Variables map[string]any `json:"variables"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		jsonOut(w, 400, map[string]any{"message": "bad json"})
		return
	}
	if strings.HasPrefix(strings.TrimSpace(req.Query), "mutation") {
		f.Mutations++
	}
	if f.Scopes != nil && !strings.Contains(*f.Scopes, "project") && (strings.Contains(req.Query, "repositoryOwner") || strings.Contains(req.Query, "ProjectV2")) {
		jsonOut(w, 200, map[string]any{"errors": []any{map[string]any{"type": "INSUFFICIENT_SCOPES",
			"message": "Your token has not been granted the required scopes to execute this query. The 'id' field requires one of the following scopes: ['read:project']"}}})
		return
	}
	switch {
	case strings.Contains(req.Query, "issue(number"):
		owner, _ := req.Variables["owner"].(string)
		name, _ := req.Variables["name"].(string)
		number, _ := req.Variables["number"].(float64)
		before, _ := req.Variables["before"].(string)
		repo := f.Repos[owner+"/"+name]
		if repo == nil {
			jsonOut(w, 200, map[string]any{"data": map[string]any{"repository": nil}})
			return
		}
		for _, is := range repo.Issues {
			if is.Number != int(number) {
				continue
			}
			page, hasPrev, start := pageBack(is.Comments, before)
			jsonOut(w, 200, map[string]any{"data": map[string]any{"repository": map[string]any{"issue": map[string]any{"comments": map[string]any{
				"pageInfo": map[string]any{"hasPreviousPage": hasPrev, "startCursor": start},
				"nodes":    commentNodes(page, "createdAt")}}}}})
			return
		}
		jsonOut(w, 200, map[string]any{"data": map[string]any{"repository": map[string]any{"issue": nil}}})
	case strings.Contains(req.Query, "addProjectV2ItemById"):
		proj, _ := req.Variables["project"].(string)
		content, _ := req.Variables["content"].(string)
		repo, is := f.issueByNode(content)
		for _, p := range f.Projects {
			if p.ID != proj || is == nil {
				continue
			}
			full := repo.FullName
			for _, c := range p.Cards {
				if c.Repo == full && c.Number == is.Number {
					jsonOut(w, 200, map[string]any{"data": map[string]any{"addProjectV2ItemById": map[string]any{"item": map[string]any{"id": c.ID}}}})
					return
				}
			}
			c := Card{ID: f.nextID("PVTI_"), Type: "ISSUE", Repo: full, Number: is.Number, Title: is.Title, State: "OPEN", Parent: is.Parent, Blockers: is.Blockers}
			p.Cards = append(p.Cards, c)
			jsonOut(w, 200, map[string]any{"data": map[string]any{"addProjectV2ItemById": map[string]any{"item": map[string]any{"id": c.ID}}}})
			return
		}
		jsonOut(w, 200, map[string]any{"errors": []any{map[string]any{"type": "NOT_FOUND", "message": "project or issue not found"}}})
	case strings.Contains(req.Query, "updateProjectV2ItemFieldValue"):
		proj, _ := req.Variables["project"].(string)
		item, _ := req.Variables["item"].(string)
		field, _ := req.Variables["field"].(string)
		opt, _ := req.Variables["option"].(string)
		for _, p := range f.Projects {
			if p.ID != proj {
				continue
			}
			for i := range p.Cards {
				if p.Cards[i].ID != item {
					continue
				}
				switch field {
				case p.FieldID:
					p.Cards[i].StatusID = opt
				case p.RoleFieldID:
					p.Cards[i].Role = ""
					for _, o := range p.RoleOptions {
						if o.ID == opt {
							p.Cards[i].Role = o.Name
						}
					}
				default:
					jsonOut(w, 200, map[string]any{"errors": []any{map[string]any{"type": "NOT_FOUND", "message": "field not found"}}})
					return
				}
				jsonOut(w, 200, map[string]any{"data": map[string]any{"updateProjectV2ItemFieldValue": map[string]any{"projectV2Item": map[string]any{"id": item}}}})
				return
			}
		}
		jsonOut(w, 200, map[string]any{"errors": []any{map[string]any{"type": "NOT_FOUND", "message": "item not found"}}})
	case strings.Contains(req.Query, "createProjectV2Field"):
		proj, _ := req.Variables["project"].(string)
		name, _ := req.Variables["name"].(string)
		raw, _ := req.Variables["options"].([]any)
		for _, p := range f.Projects {
			if p.ID != proj {
				continue
			}
			if p.RoleFieldID != "" || name != "Role" {
				jsonOut(w, 200, map[string]any{"errors": []any{map[string]any{"type": "UNPROCESSABLE", "message": "Name has already been taken"}}})
				return
			}
			p.RoleFieldID = f.nextID("PVTSSF_")
			for _, ro := range raw {
				m := ro.(map[string]any)
				p.RoleOptions = append(p.RoleOptions, Option{ID: f.nextID("opt"), Name: str(m["name"]), Color: str(m["color"])})
			}
			jsonOut(w, 200, map[string]any{"data": map[string]any{"createProjectV2Field": map[string]any{"projectV2Field": map[string]any{"id": p.RoleFieldID, "options": p.RoleOptions}}}})
			return
		}
		jsonOut(w, 200, map[string]any{"errors": []any{map[string]any{"type": "NOT_FOUND", "message": "project not found"}}})
	case strings.Contains(req.Query, "addSubIssue"):
		parent, _ := req.Variables["parent"].(string)
		child, _ := req.Variables["child"].(string)
		pr, pi := f.issueByNode(parent)
		cr, ci := f.issueByNode(child)
		if pi == nil || ci == nil {
			jsonOut(w, 200, map[string]any{"errors": []any{map[string]any{"type": "NOT_FOUND", "message": "issue not found"}}})
			return
		}
		if ci.Parent != "" {
			jsonOut(w, 200, map[string]any{"errors": []any{map[string]any{"type": "UNPROCESSABLE", "message": "Sub issue may only have one parent"}}})
			return
		}
		ci.Parent = pr.FullName + "#" + strconv.Itoa(pi.Number)
		f.syncCards(cr.FullName, ci)
		jsonOut(w, 200, map[string]any{"data": map[string]any{"addSubIssue": map[string]any{"issue": map[string]any{"id": parent}}}})
	case strings.Contains(req.Query, "addBlockedBy"):
		issue, _ := req.Variables["issue"].(string)
		blocker, _ := req.Variables["blocker"].(string)
		ir, ii := f.issueByNode(issue)
		br, bi := f.issueByNode(blocker)
		if ii == nil || bi == nil {
			jsonOut(w, 200, map[string]any{"errors": []any{map[string]any{"type": "NOT_FOUND", "message": "issue not found"}}})
			return
		}
		ii.Blockers = append(ii.Blockers, br.FullName+"#"+strconv.Itoa(bi.Number))
		f.syncCards(ir.FullName, ii)
		jsonOut(w, 200, map[string]any{"data": map[string]any{"addBlockedBy": map[string]any{"issue": map[string]any{"id": issue}}}})
	case strings.Contains(req.Query, "repositoryOwner"):
		owner, _ := req.Variables["owner"].(string)
		number := int(req.Variables["number"].(float64))
		var found *Project
		known := false
		for _, p := range f.Projects {
			if strings.EqualFold(p.Owner, owner) {
				known = true
				if p.Number == number {
					found = p
				}
			}
		}
		if !known && owner != "orgwithnoprojects" {
			jsonOut(w, 200, map[string]any{"data": map[string]any{"repositoryOwner": nil}})
			return
		}
		var node any
		if found != nil {
			nodes := []any{}
			if !found.NoStatus {
				nodes = append(nodes, map[string]any{"id": found.FieldID, "name": "Status", "options": found.Options})
			}
			if found.RoleFieldID != "" {
				nodes = append(nodes, map[string]any{"id": found.RoleFieldID, "name": "Role", "options": found.RoleOptions})
			}
			node = map[string]any{
				"id": found.ID, "number": found.Number, "title": found.Title, "closed": false,
				"fields": map[string]any{"nodes": nodes},
			}
			// field(name:) is NOT_FOUND when that field is absent, even though
			// the Project itself was found. Listing fields does not do this.
			if (strings.Contains(req.Query, `field(name: "Status")`) && found.NoStatus) ||
				(strings.Contains(req.Query, `field(name: "Role")`) && found.RoleFieldID == "") {
				jsonOut(w, 200, map[string]any{
					"data":   map[string]any{"repositoryOwner": map[string]any{"login": owner, "projectV2": node}},
					"errors": []any{map[string]any{"type": "NOT_FOUND", "message": "Could not resolve to a field with that name"}},
				})
				return
			}
		}
		jsonOut(w, 200, map[string]any{"data": map[string]any{"repositoryOwner": map[string]any{"login": owner, "projectV2": node}}})
	case strings.Contains(req.Query, "updateProjectV2Field"):
		fieldID, _ := req.Variables["field"].(string)
		raw, _ := req.Variables["options"].([]any)
		for _, p := range f.Projects {
			if p.FieldID != fieldID {
				continue
			}
			old := map[string]string{}
			for _, o := range p.Options {
				old[o.ID] = o.ID
			}
			var next []Option
			regenerated := false
			for _, ro := range raw {
				m := ro.(map[string]any)
				o := Option{Name: m["name"].(string), Color: str(m["color"]), Description: str(m["description"])}
				if id, ok := m["id"].(string); ok && old[id] != "" {
					o.ID = id
				} else {
					o.ID = f.nextID("opt")
					regenerated = true
				}
				next = append(next, o)
			}
			// GitHub clears the Status of cards whose option id disappeared.
			valid := map[string]bool{}
			for _, o := range next {
				valid[o.ID] = true
			}
			for i := range p.Cards {
				if !valid[p.Cards[i].StatusID] {
					p.Cards[i].StatusID = ""
				}
			}
			_ = regenerated
			p.Options = next
			jsonOut(w, 200, map[string]any{"data": map[string]any{"updateProjectV2Field": map[string]any{"projectV2Field": map[string]any{"id": p.FieldID, "options": p.Options}}}})
			return
		}
		jsonOut(w, 200, map[string]any{"errors": []any{map[string]any{"type": "NOT_FOUND", "message": "field not found"}}})
	case strings.Contains(req.Query, "node(id: $project)"):
		id, _ := req.Variables["project"].(string)
		after, _ := req.Variables["after"].(string)
		for _, p := range f.Projects {
			if p.ID != id {
				continue
			}
			start := 0
			if after != "" {
				fmt.Sscanf(after, "c%d", &start)
			}
			end := start + 100
			if end > len(p.Cards) {
				end = len(p.Cards)
			}
			nodes := []any{}
			for _, c := range p.Cards[start:end] {
				n := map[string]any{"id": c.ID, "type": c.Type, "updatedAt": "2026-12-01T10:00:00Z", "status": nil}
				content := map[string]any{"title": c.Title}
				if c.Type != "DRAFT_ISSUE" {
					content["number"], content["state"] = c.Number, c.State
					content["repository"] = map[string]any{"nameWithOwner": c.Repo}
					if rp := f.Repos[c.Repo]; rp != nil {
						for _, is := range rp.Issues {
							if is.Number == c.Number {
								content["author"] = map[string]any{"login": orDefault(is.Author, "owner-user")}
								content["authorAssociation"] = orDefault(is.Association, "OWNER")
							}
						}
					}
					if c.Parent != "" {
						pr, pn := splitRef(c.Parent)
						content["parent"] = map[string]any{"number": pn, "repository": map[string]any{"nameWithOwner": pr}}
					}
					blk := []any{}
					for _, b := range c.Blockers {
						br, bn := splitRef(b)
						st := "OPEN"
						if rp := f.Repos[br]; rp != nil {
							for _, is := range rp.Issues {
								if is.Number == bn && is.Closed {
									st = "CLOSED"
								}
							}
						}
						blk = append(blk, map[string]any{"number": bn, "state": st, "repository": map[string]any{"nameWithOwner": br}})
					}
					content["blockedBy"] = map[string]any{"nodes": blk}
				}
				if c.Role != "" {
					n["role"] = map[string]any{"name": c.Role}
				}
				n["content"] = content
				for _, o := range p.Options {
					if o.ID == c.StatusID && c.StatusID != "" {
						n["status"] = map[string]any{"name": o.Name, "optionId": o.ID}
					}
				}
				nodes = append(nodes, n)
			}
			jsonOut(w, 200, map[string]any{"data": map[string]any{"node": map[string]any{"items": map[string]any{
				"pageInfo": map[string]any{"hasNextPage": end < len(p.Cards), "endCursor": fmt.Sprintf("c%d", end)}, "nodes": nodes}}}})
			return
		}
		jsonOut(w, 200, map[string]any{"data": map[string]any{"node": nil}})
	case strings.Contains(req.Query, "pullRequest(number"):
		owner, _ := req.Variables["owner"].(string)
		name, _ := req.Variables["name"].(string)
		number := int(req.Variables["number"].(float64))
		repo := f.Repos[owner+"/"+name]
		if repo == nil {
			jsonOut(w, 200, map[string]any{"data": map[string]any{"repository": nil}})
			return
		}
		var pr *PR
		for i := range repo.PRs {
			if repo.PRs[i].Number == number {
				pr = &repo.PRs[i]
			}
		}
		if pr == nil {
			jsonOut(w, 200, map[string]any{"data": map[string]any{"repository": map[string]any{"pullRequest": nil}}})
			return
		}
		before, _ := req.Variables["before"].(string)
		threadNodes := func(ths [][]Comment) []any {
			out := []any{}
			for _, th := range ths {
				last, _, _ := pageBack(th, "")
				out = append(out, map[string]any{"comments": map[string]any{"nodes": commentNodes(last, "createdAt")}})
			}
			return out
		}
		pageInfo := func(hasPrev bool, start string) map[string]any {
			return map[string]any{"hasPreviousPage": hasPrev, "startCursor": start}
		}
		// Follow-up pages of one connection, as the Runner's backwards walk asks.
		switch {
		case strings.Contains(req.Query, "PRCommentsBefore"):
			page, hp, st := pageBack(pr.Comments, before)
			jsonOut(w, 200, map[string]any{"data": map[string]any{"repository": map[string]any{"pullRequest": map[string]any{
				"comments": map[string]any{"pageInfo": pageInfo(hp, st), "nodes": commentNodes(page, "createdAt")}}}}})
			return
		case strings.Contains(req.Query, "PRReviewsBefore"):
			page, hp, st := pageBack(pr.Reviews, before)
			jsonOut(w, 200, map[string]any{"data": map[string]any{"repository": map[string]any{"pullRequest": map[string]any{
				"reviews": map[string]any{"pageInfo": pageInfo(hp, st), "nodes": commentNodes(page, "submittedAt")}}}}})
			return
		case strings.Contains(req.Query, "PRThreadsBefore"):
			page, hp, st := pageBack(pr.Threads, before)
			jsonOut(w, 200, map[string]any{"data": map[string]any{"repository": map[string]any{"pullRequest": map[string]any{
				"reviewThreads": map[string]any{"pageInfo": pageInfo(hp, st), "nodes": threadNodes(page)}}}}})
			return
		}
		cPage, cHP, cSt := pageBack(pr.Comments, "")
		rPage, rHP, rSt := pageBack(pr.Reviews, "")
		tPage, tHP, tSt := pageBack(pr.Threads, "")
		state := "OPEN"
		if pr.Closed {
			state = "MERGED"
		}
		var rollup any
		if pr.Rollup != "" {
			rollup = map[string]any{"state": pr.Rollup}
		}
		jsonOut(w, 200, map[string]any{"data": map[string]any{"repository": map[string]any{"pullRequest": map[string]any{
			"state": state, "isDraft": pr.Draft, "headRefOid": pr.HeadSHA, "body": pr.Body,
			"comments":      map[string]any{"pageInfo": pageInfo(cHP, cSt), "nodes": commentNodes(cPage, "createdAt")},
			"reviews":       map[string]any{"pageInfo": pageInfo(rHP, rSt), "nodes": commentNodes(rPage, "submittedAt")},
			"reviewThreads": map[string]any{"pageInfo": pageInfo(tHP, tSt), "nodes": threadNodes(tPage)},
			"commits":       map[string]any{"nodes": []any{map[string]any{"commit": map[string]any{"statusCheckRollup": rollup}}}},
		}}}})
	case strings.Contains(req.Query, "PRsByHead"):
		owner, _ := req.Variables["owner"].(string)
		name, _ := req.Variables["name"].(string)
		head, _ := req.Variables["head"].(string)
		repo := f.Repos[owner+"/"+name]
		if repo == nil {
			jsonOut(w, 200, map[string]any{"data": map[string]any{"repository": nil}})
			return
		}
		var matched []PR
		for _, p := range repo.PRs {
			if p.Head == head {
				matched = append(matched, p)
			}
		}
		start := 0
		if after, _ := req.Variables["after"].(string); after != "" {
			if n, err := strconv.Atoi(after); err == nil {
				for i, p := range matched {
					if p.Number == n {
						start = i + 1
						break
					}
				}
			}
		}
		end := len(matched)
		if repo.PRPage > 0 && start+repo.PRPage < end {
			end = start + repo.PRPage
		}
		page := matched[start:end]
		nodes := []any{}
		for _, p := range page {
			state := "OPEN"
			switch {
			case p.State != "":
				state = p.State
			case p.Closed:
				state = "MERGED"
			}
			headRepo := owner + "/" + name
			if p.HeadRepo != "" {
				headRepo = p.HeadRepo
			}
			nodes = append(nodes, map[string]any{"number": p.Number, "state": state,
				"headRepository": map[string]any{"nameWithOwner": headRepo}})
		}
		cursor := ""
		if len(page) > 0 {
			cursor = strconv.Itoa(page[len(page)-1].Number)
		}
		jsonOut(w, 200, map[string]any{"data": map[string]any{"repository": map[string]any{"pullRequests": map[string]any{
			"pageInfo": map[string]any{"hasNextPage": end < len(matched), "endCursor": cursor}, "nodes": nodes}}}})
	case strings.Contains(req.Query, "pullRequests"):
		owner, _ := req.Variables["owner"].(string)
		name, _ := req.Variables["name"].(string)
		repo := f.Repos[owner+"/"+name]
		if repo == nil {
			jsonOut(w, 200, map[string]any{"data": map[string]any{"repository": nil}})
			return
		}
		nodes := []any{}
		for _, p := range repo.PRs {
			nodes = append(nodes, map[string]any{"number": p.Number, "title": p.Title, "isDraft": p.Draft, "updatedAt": "2026-12-02T10:00:00Z",
				"baseRefName": orDefault(p.Base, "main"), "headRefName": orDefault(p.Head, "feat/x"), "headRefOid": orDefault(p.HeadSHA, "abc123"), "reviewDecision": "", "author": map[string]any{"login": p.Author}})
		}
		jsonOut(w, 200, map[string]any{"data": map[string]any{"repository": map[string]any{"pullRequests": map[string]any{
			"pageInfo": map[string]any{"hasNextPage": false}, "nodes": nodes}}}})
	default:
		jsonOut(w, 200, map[string]any{"errors": []any{map[string]any{"type": "UNKNOWN", "message": "unsupported query in fake"}}})
	}
}

func str(v any) string {
	s, _ := v.(string)
	return s
}

func orDefault(v, d string) string {
	if v == "" {
		return d
	}
	return v
}

// pageBack returns the page of up to 100 items that ends before the cursor
// (the end of the list when empty), as GraphQL's last/before does, and the
// cursor of the page's first item.
func pageBack[T any](items []T, before string) (page []T, hasPrev bool, start string) {
	end := len(items)
	if before != "" {
		if _, err := fmt.Sscanf(before, "i%d", &end); err != nil || end > len(items) || end < 0 {
			end = len(items)
		}
	}
	st := max(0, end-100)
	return items[st:end], st > 0, fmt.Sprintf("i%d", st)
}

func commentNodes(cs []Comment, timeKey string) []any {
	out := []any{}
	for _, c := range cs {
		var a any
		if c.Author != "" {
			a = map[string]any{"login": c.Author}
		}
		out = append(out, map[string]any{"author": a, "authorAssociation": c.Association, "body": c.Body, timeKey: orDefault(c.At, "2026-12-02T10:00:00Z")})
	}
	return out
}
