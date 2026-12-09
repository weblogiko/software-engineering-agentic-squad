package github

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// StatusOption is one column of the Project's Status field.
type StatusOption struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Color       string `json:"color"`
	Description string `json:"description"`
}

// Project is a GitHub Project (v2) and its Status field.
type Project struct {
	ID     string
	Number int
	Title  string
	Owner  string
	Closed bool
	// StatusFieldID is empty if the Project has no single-select Status field.
	StatusFieldID string
	Columns       []StatusOption
	// RoleFieldID and Roles describe the optional single-select "Role" field a
	// child Ticket carries; empty until EnsureRoleField has run.
	RoleFieldID string
	Roles       []StatusOption
}

// Fields are listed by name. GitHub's field(name:) returns NOT_FOUND when
// that name is absent, and the client treats any NOT_FOUND as a failure, so
// a Project with no Role field yet would look like a Project that cannot be
// opened. A missing name here just leaves that field empty.
const projectFields = `id number title closed
  fields(first: 100) {
    nodes { ... on ProjectV2SingleSelectField { id name options { id name color description } } }
  }`

const findProjectQuery = `query($owner: String!, $number: Int!) {
  repositoryOwner(login: $owner) {
    login
    ... on Organization { projectV2(number: $number) { ` + projectFields + ` } }
    ... on User { projectV2(number: $number) { ` + projectFields + ` } }
  }
}`

type projectNode struct {
	ID     string `json:"id"`
	Number int    `json:"number"`
	Title  string `json:"title"`
	Closed bool   `json:"closed"`
	Fields struct {
		Nodes []struct {
			ID      string         `json:"id"`
			Name    string         `json:"name"`
			Options []StatusOption `json:"options"`
		} `json:"nodes"`
	} `json:"fields"`
}

// FindProject loads a Project by owner (organization or user) and number.
func (c *Client) FindProject(ctx context.Context, owner string, number int) (Project, error) {
	var d struct {
		RepositoryOwner *struct {
			Login     string       `json:"login"`
			ProjectV2 *projectNode `json:"projectV2"`
		} `json:"repositoryOwner"`
	}
	if err := c.graphql(ctx, findProjectQuery, map[string]any{"owner": owner, "number": number}, &d); err != nil {
		return Project{}, err
	}
	if d.RepositoryOwner == nil {
		return Project{}, fmt.Errorf("%w: no organization or user %q", ErrNotFound, owner)
	}
	n := d.RepositoryOwner.ProjectV2
	if n == nil {
		return Project{}, fmt.Errorf("%w: project %d of %s (or the token cannot see it)", ErrNotFound, number, owner)
	}
	p := Project{ID: n.ID, Number: n.Number, Title: n.Title, Owner: d.RepositoryOwner.Login, Closed: n.Closed}
	for _, f := range n.Fields.Nodes {
		switch strings.ToLower(f.Name) {
		case "status":
			if p.StatusFieldID == "" {
				p.StatusFieldID, p.Columns = f.ID, f.Options
			}
		case strings.ToLower(RoleFieldName):
			if p.RoleFieldID == "" {
				p.RoleFieldID, p.Roles = f.ID, f.Options
			}
		}
	}
	return p, nil
}

// Item is one card on the Board. Titles and states are untrusted text.
type Item struct {
	ID        string
	Type      string // ISSUE, PULL_REQUEST or DRAFT_ISSUE
	Repo      string // owner/name; empty for drafts
	Number    int
	Title     string
	State     string
	Status    string // the Status column name; empty if none
	StatusID  string
	UpdatedAt time.Time
	// Role is the card's Role field value; empty if none.
	Role string
	// Parent is the "owner/name#number" of the parent issue; empty if none.
	Parent string
	// BlockedBy lists the "owner/name#number" of issues that block this one and
	// are still open.
	BlockedBy []string
	// Author is the login of whoever opened the issue and AuthorAssociation is
	// GitHub's association for them. They ride on the Board read so that a
	// Ticket opened by a stranger can be refused without another request.
	Author, AuthorAssociation string
}

// AuthorTrusted reports whether the card's issue was opened by an authorised
// author (the Runner's own login self, or OWNER, MEMBER or COLLABORATOR).
func (it Item) AuthorTrusted(self string) bool {
	return authorised(self, it.Author, it.AuthorAssociation)
}

const itemsQuery = `query($project: ID!, $after: String) {
  node(id: $project) { ... on ProjectV2 { items(first: 100, after: $after) {
    pageInfo { hasNextPage endCursor }
    nodes { id type updatedAt
      content {
        ... on Issue { number title state repository { nameWithOwner } author { login } authorAssociation
          parent { number repository { nameWithOwner } }
          blockedBy(first: 20) { nodes { number state repository { nameWithOwner } } } }
        ... on PullRequest { number title state repository { nameWithOwner } }
        ... on DraftIssue { title }
      }
      status: fieldValueByName(name: "Status") { ... on ProjectV2ItemFieldSingleSelectValue { name optionId } }
      role: fieldValueByName(name: "Role") { ... on ProjectV2ItemFieldSingleSelectValue { name } }
    }
  } } }
}`

// ListItems returns up to max cards, newest-updated order not guaranteed. The
// bool reports whether more existed.
func (c *Client) ListItems(ctx context.Context, projectID string, max int) ([]Item, bool, error) {
	var items []Item
	after := ""
	for {
		var d struct {
			Node struct {
				Items struct {
					PageInfo struct {
						HasNextPage bool   `json:"hasNextPage"`
						EndCursor   string `json:"endCursor"`
					} `json:"pageInfo"`
					Nodes []struct {
						ID        string    `json:"id"`
						Type      string    `json:"type"`
						UpdatedAt time.Time `json:"updatedAt"`
						Content   *struct {
							Number     int    `json:"number"`
							Title      string `json:"title"`
							State      string `json:"state"`
							Repository *struct {
								NameWithOwner string `json:"nameWithOwner"`
							} `json:"repository"`
							Author *struct {
								Login string `json:"login"`
							} `json:"author"`
							Association string `json:"authorAssociation"`
							Parent      *struct {
								Number     int `json:"number"`
								Repository struct {
									NameWithOwner string `json:"nameWithOwner"`
								} `json:"repository"`
							} `json:"parent"`
							BlockedBy *struct {
								Nodes []struct {
									Number     int    `json:"number"`
									State      string `json:"state"`
									Repository struct {
										NameWithOwner string `json:"nameWithOwner"`
									} `json:"repository"`
								} `json:"nodes"`
							} `json:"blockedBy"`
						} `json:"content"`
						Role *struct {
							Name string `json:"name"`
						} `json:"role"`
						Status *struct {
							Name     string `json:"name"`
							OptionID string `json:"optionId"`
						} `json:"status"`
					} `json:"nodes"`
				} `json:"items"`
			} `json:"node"`
		}
		vars := map[string]any{"project": projectID}
		if after != "" {
			vars["after"] = after
		}
		if err := c.graphql(ctx, itemsQuery, vars, &d); err != nil {
			return nil, false, err
		}
		for _, n := range d.Node.Items.Nodes {
			it := Item{ID: n.ID, Type: n.Type, UpdatedAt: n.UpdatedAt}
			if n.Content != nil {
				it.Number, it.Title, it.State = n.Content.Number, n.Content.Title, n.Content.State
				if n.Content.Repository != nil {
					it.Repo = n.Content.Repository.NameWithOwner
				}
				if n.Content.Author != nil {
					it.Author = n.Content.Author.Login
				}
				it.AuthorAssociation = n.Content.Association
			}
			if n.Status != nil {
				it.Status, it.StatusID = n.Status.Name, n.Status.OptionID
			}
			if n.Role != nil {
				it.Role = n.Role.Name
			}
			if n.Content != nil {
				if pa := n.Content.Parent; pa != nil {
					it.Parent = fmt.Sprintf("%s#%d", pa.Repository.NameWithOwner, pa.Number)
				}
				if bb := n.Content.BlockedBy; bb != nil {
					for _, b := range bb.Nodes {
						if strings.EqualFold(b.State, "OPEN") {
							it.BlockedBy = append(it.BlockedBy, fmt.Sprintf("%s#%d", b.Repository.NameWithOwner, b.Number))
						}
					}
				}
			}
			items = append(items, it)
			if len(items) >= max {
				return items, d.Node.Items.PageInfo.HasNextPage || len(d.Node.Items.Nodes) > len(items), nil
			}
		}
		if !d.Node.Items.PageInfo.HasNextPage {
			return items, false, nil
		}
		after = d.Node.Items.PageInfo.EndCursor
	}
}

// Aliases lets an existing GitHub default column stand in for a Stage, so
// `squad init` does not create "To Do" next to the default "Todo".
var Aliases = map[string][]string{
	"To Do": {"Todo", "To do", "TODO"},
}

// ResolveColumns maps each wanted Stage to an existing column (exact name
// first, then an alias, both case-insensitive) and lists the Stages that have
// no column yet. The mapping is Stage -> column name.
func ResolveColumns(stages []string, have []StatusOption) (mapping map[string]string, missing []string) {
	mapping = map[string]string{}
	byLower := map[string]string{}
	for _, o := range have {
		byLower[strings.ToLower(o.Name)] = o.Name
	}
	for _, st := range stages {
		if n, ok := byLower[strings.ToLower(st)]; ok {
			mapping[st] = n
			continue
		}
		found := false
		for _, a := range Aliases[st] {
			if n, ok := byLower[strings.ToLower(a)]; ok {
				mapping[st], found = n, true
				break
			}
		}
		if !found {
			missing = append(missing, st)
		}
	}
	return mapping, missing
}

var palette = []string{"BLUE", "ORANGE", "RED", "PURPLE", "GREEN", "YELLOW", "PINK", "GRAY"}

const updateFieldMutation = `mutation($field: ID!, $options: [ProjectV2SingleSelectFieldOptionInput!]!) {
  updateProjectV2Field(input: { fieldId: $field, singleSelectOptions: $options }) {
    projectV2Field { ... on ProjectV2SingleSelectField { id options { id name color description } } }
  }
}`

// ErrColumnIDsChanged means an update would have wiped the Status of every
// card, so it was aborted or detected after the fact.
var ErrColumnIDsChanged = errors.New("github: column ids changed; cards may have lost their Status")

// AddColumns appends columns to the Status field and returns the new option
// list. GitHub replaces the whole option list on update and gives every option
// without an id a new id, which clears the Status of every card (verified in
// the M1a spike). So existing options are always resent with their ids, and the
// result is checked: if any existing id changed, ErrColumnIDsChanged is returned.
func (c *Client) AddColumns(ctx context.Context, p Project, names []string) ([]StatusOption, error) {
	if p.StatusFieldID == "" {
		return nil, errors.New("github: the Project has no Status field")
	}
	if len(names) == 0 {
		return p.Columns, nil
	}
	have := map[string]bool{}
	opts := make([]map[string]any, 0, len(p.Columns)+len(names))
	for _, o := range p.Columns {
		if o.ID == "" {
			return nil, errors.New("github: refusing to update columns: an existing column has no id")
		}
		have[strings.ToLower(o.Name)] = true
		opts = append(opts, map[string]any{"id": o.ID, "name": o.Name, "color": o.Color, "description": o.Description})
	}
	for i, n := range names {
		if have[strings.ToLower(n)] {
			continue
		}
		opts = append(opts, map[string]any{"name": n, "color": palette[i%len(palette)], "description": ""})
	}
	var d struct {
		UpdateProjectV2Field struct {
			ProjectV2Field struct {
				Options []StatusOption `json:"options"`
			} `json:"projectV2Field"`
		} `json:"updateProjectV2Field"`
	}
	if err := c.graphql(ctx, updateFieldMutation, map[string]any{"field": p.StatusFieldID, "options": opts}, &d); err != nil {
		return nil, err
	}
	got := d.UpdateProjectV2Field.ProjectV2Field.Options
	ids := map[string]string{}
	for _, o := range got {
		ids[o.Name] = o.ID
	}
	for _, o := range p.Columns {
		if ids[o.Name] != o.ID {
			return got, fmt.Errorf("%w (column %q)", ErrColumnIDsChanged, o.Name)
		}
	}
	return got, nil
}
