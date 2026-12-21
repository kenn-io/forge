package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/oklog/ulid/v2"
	"go.kenn.io/forge/internal/kata"
	"go.kenn.io/forge/worklist"
)

type getWorklistInput struct {
	WorklistID int64               `json:"worklist_id"`
	KataChecks []worklistKataInput `json:"kata_checks,omitempty" jsonschema:"optional fresh evidence for selected directly linked items on the owning node"`
}

type worklistKataInput struct {
	Item       itemRefInput   `json:"item"`
	DaemonID   string         `json:"daemon_id"`
	ProjectUID string         `json:"project_uid"`
	IssueUID   string         `json:"issue_uid"`
	Requires   []kata.TaskKey `json:"requires" jsonschema:"expected direct prerequisites on that daemon; use [] for a known root"`
}

type WorklistKataCheck struct {
	Item        ItemIdentity
	DaemonID    string
	Task        kata.TaskKey
	Requires    []kata.TaskKey
	MissingLive bool
}

func (s *Server) getWorklist(ctx context.Context, in getWorklistInput) (Worklist, error) {
	if in.WorklistID <= 0 {
		return Worklist{}, FieldError("worklist_id", "worklist_id is required")
	}
	if len(in.KataChecks) > worklist.MaxItems {
		return Worklist{}, FieldError("kata_checks", "too many checked items")
	}
	list, err := s.backend.GetWorklist(ctx, in.WorklistID)
	if err != nil || len(in.KataChecks) == 0 {
		return list, err
	}
	indices := make(map[worklistItemKey]int, len(list.Items))
	for i, row := range list.Items {
		indices[newWorklistItemKey(row.Item)] = i
	}
	positions := make([]int, len(in.KataChecks))
	checks := make([]WorklistKataCheck, len(in.KataChecks))
	for i, input := range in.KataChecks {
		field := fmt.Sprintf("kata_checks[%d].", i)
		item, err := input.Item.normalize(field + "item.")
		if err != nil {
			return Worklist{}, err
		}
		key := newWorklistItemKey(item)
		pos, ok := indices[key]
		if item.RepoKey.IsZero() || !ok {
			return Worklist{}, FieldError(field+"item", "copy a unique keyed item from this worklist")
		}
		delete(indices, key)
		positions[i] = pos
		row := list.Items[pos]
		if err := input.validate(field); err != nil {
			return Worklist{}, err
		}
		checks[i] = WorklistKataCheck{
			Item: row.Item, DaemonID: strings.TrimSpace(input.DaemonID),
			Task:     kata.TaskKey{ProjectUID: input.ProjectUID, IssueUID: input.IssueUID},
			Requires: input.Requires, MissingLive: row.Live == nil,
		}
	}
	evidence, err := s.backend.CheckWorklistKata(ctx, checks)
	if err != nil {
		return Worklist{}, err
	}
	if len(evidence) != len(checks) {
		return Worklist{}, errors.New("incomplete worklist check results")
	}
	for i, pos := range positions {
		list.Items[pos].KataEvidence = &evidence[i]
	}
	return list, nil
}

func (in worklistKataInput) validate(field string) error {
	if strings.TrimSpace(in.DaemonID) == "" {
		return FieldError(field+"daemon_id", "daemon_id is required")
	}
	if !fullKataUID(in.ProjectUID) {
		return FieldError(field+"project_uid", "expected a full uppercase project UID")
	}
	if !fullKataUID(in.IssueUID) {
		return FieldError(field+"issue_uid", "expected a full uppercase issue UID")
	}
	if in.Requires == nil || len(in.Requires) > worklist.MaxItems {
		return FieldError(field+"requires", fmt.Sprintf("supply an array of up to %d prerequisites", worklist.MaxItems))
	}
	seen := map[string]bool{in.IssueUID: true}
	for j, key := range in.Requires {
		if !fullKataUID(key.ProjectUID) || !fullKataUID(key.IssueUID) || seen[key.IssueUID] {
			return FieldError(fmt.Sprintf("%srequires[%d]", field, j), "expected a distinct prerequisite with full uppercase project and issue UIDs")
		}
		seen[key.IssueUID] = true
	}
	return nil
}

func fullKataUID(uid string) bool {
	id, err := ulid.ParseStrict(uid)
	return err == nil && id.String() == uid
}
