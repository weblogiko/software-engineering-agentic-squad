package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
)

// Roles a child Ticket can carry in the Project's "Role" field: which Agent
// the PM expects to pick it up (ADR 0004). A Ticket with no Role is for a
// human or for the PM's own triage.
const (
	RolePO             = "PO"
	RoleArchitect      = "Architect"
	RoleImplementation = "Implementation"
)

// RoleFieldName is the Project field that holds a Ticket's Role.
const RoleFieldName = "Role"

// Roles is every valid Role, in the order the field's options are created.
var Roles = []string{RolePO, RoleArchitect, RoleImplementation}

// ValidRole reports whether r is a Role the Runner may set.
func ValidRole(r string) bool {
	for _, x := range Roles {
		if x == r {
			return true
		}
	}
	return false
}

// Bounds on what an Agent's structured output may put in a new Ticket. The
// Runner, never the Agent, performs the write (ADR 0002); these keep a
// runaway Agent from filling a Board.
const (
	MaxTitleLen = 256
	MaxBodyLen  = 20000
)

// NewIssue is an issue to create.
type NewIssue struct {
	Title string
	Body  string
}

// CreateIssue opens an issue and returns it, with its node id.
func (c *Client) CreateIssue(ctx context.Context, full string, in NewIssue) (Issue, error) {
	owner, name, err := splitRepo(full)
	if err != nil {
		return Issue{}, err
	}
	title := strings.TrimSpace(in.Title)
	if title == "" || len(title) > MaxTitleLen || strings.ContainsAny(title, "\r\n") {
		return Issue{}, fmt.Errorf("github: an issue needs a one-line title of at most %d bytes", MaxTitleLen)
	}
	if len(in.Body) > MaxBodyLen {
		return Issue{}, fmt.Errorf("github: the issue body is over %d bytes", MaxBodyLen)
	}
	title, in.Body = Neutralise(title), Neutralise(in.Body)
	resp, raw, err := c.do(ctx, http.MethodPost, "/repos/"+owner+"/"+name+"/issues", map[string]any{"title": title, "body": in.Body})
	if err != nil {
		return Issue{}, err
	}
	if resp.StatusCode != http.StatusCreated {
		return Issue{}, c.apiError(resp, raw)
	}
	var out struct {
		NodeID string `json:"node_id"`
		Number int    `json:"number"`
	}
	if err := json.Unmarshal(raw, &out); err != nil || out.Number == 0 || out.NodeID == "" {
		return Issue{}, errors.New("github: unexpected response creating an issue")
	}
	return Issue{NodeID: out.NodeID, Number: out.Number, Title: title, Body: in.Body, Open: true}, nil
}

const addItemMutation = `mutation($project: ID!, $content: ID!) {
  addProjectV2ItemById(input: { projectId: $project, contentId: $content }) { item { id } }
}`

// AddToProject puts an issue on the Board and returns the card's item id.
// Adding an issue that is already on the Board returns its existing item.
func (c *Client) AddToProject(ctx context.Context, p Project, issueNodeID string) (string, error) {
	if p.ID == "" || issueNodeID == "" {
		return "", errors.New("github: adding to a Project needs the Project and the issue ids")
	}
	var d struct {
		Add struct {
			Item struct {
				ID string `json:"id"`
			} `json:"item"`
		} `json:"addProjectV2ItemById"`
	}
	if err := c.graphql(ctx, addItemMutation, map[string]any{"project": p.ID, "content": issueNodeID}, &d); err != nil {
		return "", err
	}
	if d.Add.Item.ID == "" {
		return "", errors.New("github: unexpected response adding a card")
	}
	return d.Add.Item.ID, nil
}

const setFieldMutation = `mutation($project: ID!, $item: ID!, $field: ID!, $option: String!) {
  updateProjectV2ItemFieldValue(input: { projectId: $project, itemId: $item, fieldId: $field, value: { singleSelectOptionId: $option } }) { projectV2Item { id } }
}`

func (c *Client) setSelect(ctx context.Context, p Project, itemID, fieldID string, options []StatusOption, name string) error {
	if itemID == "" || fieldID == "" {
		return errors.New("github: the card or the field is missing")
	}
	for _, o := range options {
		if strings.EqualFold(o.Name, name) {
			return c.graphql(ctx, setFieldMutation, map[string]any{"project": p.ID, "item": itemID, "field": fieldID, "option": o.ID}, &struct{}{})
		}
	}
	return fmt.Errorf("github: the Project has no %q option", name)
}

// MoveItem sets a card's Status column. column is the Board's own column name
// (after Stage mapping).
func (c *Client) MoveItem(ctx context.Context, p Project, itemID, column string) error {
	return c.setSelect(ctx, p, itemID, p.StatusFieldID, p.Columns, column)
}

// SetRole sets a card's Role. The Project must have the Role field
// (EnsureRoleField).
func (c *Client) SetRole(ctx context.Context, p Project, itemID, role string) error {
	if !ValidRole(role) {
		return fmt.Errorf("github: %q is not a Role", role)
	}
	return c.setSelect(ctx, p, itemID, p.RoleFieldID, p.Roles, role)
}

const createRoleFieldMutation = `mutation($project: ID!, $name: String!, $options: [ProjectV2SingleSelectFieldOptionInput!]) {
  createProjectV2Field(input: { projectId: $project, dataType: SINGLE_SELECT, name: $name, singleSelectOptions: $options }) {
    projectV2Field { ... on ProjectV2SingleSelectField { id options { id name color description } } }
  }
}`

// EnsureRoleField creates the Role field if the Project lacks it and returns
// the Project with it set. It never edits an existing field: rewriting a
// single-select field's options clears the values of every card that used a
// dropped option (see AddColumns), so an existing Role field is used as is
// and a missing Role option is an error for the Operator to fix.
func (c *Client) EnsureRoleField(ctx context.Context, p Project) (Project, error) {
	if p.RoleFieldID == "" {
		opts := make([]map[string]any, 0, len(Roles))
		for i, r := range Roles {
			opts = append(opts, map[string]any{"name": r, "color": palette[i%len(palette)], "description": ""})
		}
		var d struct {
			Create struct {
				Field struct {
					ID      string         `json:"id"`
					Options []StatusOption `json:"options"`
				} `json:"projectV2Field"`
			} `json:"createProjectV2Field"`
		}
		if err := c.graphql(ctx, createRoleFieldMutation, map[string]any{"project": p.ID, "name": RoleFieldName, "options": opts}, &d); err != nil {
			// Another card in this Sweep, or another process, may have created
			// Role after this copy of the Project was read. Use that field
			// instead of failing the rest of the Sweep.
			again, ferr := c.FindProject(ctx, p.Owner, p.Number)
			if ferr != nil || again.RoleFieldID == "" {
				return p, err
			}
			p.RoleFieldID, p.Roles = again.RoleFieldID, again.Roles
		} else {
			if d.Create.Field.ID == "" {
				return p, errors.New("github: unexpected response creating the Role field")
			}
			p.RoleFieldID, p.Roles = d.Create.Field.ID, d.Create.Field.Options
		}
	}
	have := map[string]bool{}
	for _, o := range p.Roles {
		have[strings.ToLower(o.Name)] = true
	}
	for _, r := range Roles {
		if !have[strings.ToLower(r)] {
			return p, fmt.Errorf("github: the Project's %s field has no %q option; add it on GitHub", RoleFieldName, r)
		}
	}
	return p, nil
}

const subIssueMutation = `mutation($parent: ID!, $child: ID!) {
  addSubIssue(input: { issueId: $parent, subIssueId: $child }) { issue { id } }
}`

// LinkSubIssue makes child a sub-issue of parent (both are issue node ids).
func (c *Client) LinkSubIssue(ctx context.Context, parentNodeID, childNodeID string) error {
	if parentNodeID == "" || childNodeID == "" || parentNodeID == childNodeID {
		return errors.New("github: a sub-issue link needs two different issues")
	}
	return c.graphql(ctx, subIssueMutation, map[string]any{"parent": parentNodeID, "child": childNodeID}, &struct{}{})
}

const blockedByMutation = `mutation($issue: ID!, $blocker: ID!) {
  addBlockedBy(input: { issueId: $issue, blockingIssueId: $blocker }) { issue { id } }
}`

// AddBlockedBy records that issue cannot start until blocker is closed.
func (c *Client) AddBlockedBy(ctx context.Context, issueNodeID, blockerNodeID string) error {
	if issueNodeID == "" || blockerNodeID == "" || issueNodeID == blockerNodeID {
		return errors.New("github: a blocked-by link needs two different issues")
	}
	return c.graphql(ctx, blockedByMutation, map[string]any{"issue": issueNodeID, "blocker": blockerNodeID}, &struct{}{})
}
