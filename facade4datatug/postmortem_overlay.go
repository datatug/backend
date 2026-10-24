package facade4datatug

import (
	"context"
	"encoding/json"
	"github.com/dal-go/dalgo/dal"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-cli/pkg/watch"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/detective"
	"strconv"
)

type postmortemOverlay struct {
	detectiveCatalogReader
	checks      map[string]detective.Check
	queries     map[string]datatug.QueryDefWithFolderPath
	access      sharedProjectQueryAccess
	environment string
	detective   *DetectiveService
}

func (o postmortemOverlay) GetCheck(ctx context.Context, id string) (detective.Check, error) {
	if c, ok := o.checks[id]; ok {
		return c, nil
	}
	return o.detectiveCatalogReader.GetCheck(ctx, id)
}
func (o postmortemOverlay) QueryExists(ctx context.Context, id string) (bool, error) {
	q, ok := o.queries[id]
	if !ok {
		folder, key, e := splitDetectiveQueryID(id)
		if e != nil {
			return false, e
		}
		r, item := m.NewSharedProjectQueryRecord(o.space, o.project, folder, key)
		if e = o.tx.Get(ctx, r); e != nil {
			return false, e
		}
		if item.Validate() != nil {
			return false, ErrDetectiveInvalid
		}
		q = item.Query
	}
	if q.Validate() != nil || validatePostmortemReadOnlyQuery(q) != nil {
		return false, ErrDetectiveInvalid
	}
	raw, _ := json.Marshal(q)
	admit := func(env string) bool {
		if o.detective == nil {
			return false
		}
		_, e := o.detective.admitExecutionSource(ctx, o.tx, o.space, o.project, env, raw, o.access, nil)
		return e == nil
	}
	if o.environment != "" {
		return admit(o.environment), nil
	}
	for _, env := range o.access.Environments {
		if admit(env) {
			return true, nil
		}
	}
	return false, ErrDetectiveUnauthorized
}
func (s *PostmortemService) validateOverlaySnapshot(ctx context.Context, tx dal.ReadTransaction, actor string, w m.WorkItem, draft m.PostmortemDraft, selected ...string) error {
	if e := validatePostmortemBindings(draft, selected...); e != nil {
		return e
	}
	if len(draft.Recommendations) == 0 {
		return nil
	}
	native := s.nativeDetective()
	if native == nil {
		return ErrDetectiveUnavailable
	}
	access, e := native.detectiveExecutionAccess(ctx, tx, actor, w.SpaceID, w.ProjectID)
	if e != nil {
		return e
	}
	o := postmortemOverlay{detectiveCatalogReader: detectiveCatalogReader{tx: tx, space: w.SpaceID, project: w.ProjectID}, checks: map[string]detective.Check{}, queries: map[string]datatug.QueryDefWithFolderPath{}, access: access, detective: native}
	for _, p := range draft.Recommendations {
		if p.State == "rejected" || p.State == "ignored" {
			continue
		}
		switch p.Kind {
		case "query":
			var q datatug.QueryDefWithFolderPath
			_ = json.Unmarshal(p.DTO, &q)
			id := q.ID
			if q.FolderPath != "" && q.FolderPath != "~" {
				id = q.FolderPath + "/" + id
			}
			if _, ok := o.queries[id]; ok {
				return ErrDetectiveInvalid
			}
			o.queries[id] = q
		case "check":
			var c detective.Check
			_ = json.Unmarshal(p.DTO, &c)
			if _, ok := o.checks[c.ID]; ok {
				return ErrDetectiveInvalid
			}
			if p.Target == nil {
				c.Version = p.Revision
			}
			o.checks[c.ID] = c
		}
	}
	for _, p := range draft.Recommendations {
		if p.State == "rejected" || p.State == "ignored" {
			continue
		}
		if len(selected) > 0 && p.ID != selected[0] {
			continue
		}
		if e = validatePostmortemNative(p); e != nil {
			return e
		}
		switch p.Kind {
		case "query":
			var q datatug.QueryDefWithFolderPath
			_ = json.Unmarshal(p.DTO, &q)
			id := q.ID
			if q.FolderPath != "" && q.FolderPath != "~" {
				id = q.FolderPath + "/" + id
			}
			exists, e := o.QueryExists(ctx, id)
			if e != nil || !exists {
				return ErrDetectiveUnauthorized
			}
		case "check":
			var c detective.Check
			_ = json.Unmarshal(p.DTO, &c)
			if _, e = detective.LoadCatalog(ctx, c.ID, "", o); e != nil {
				return e
			}
		case "watch":
			var definition watch.Definition
			_ = json.Unmarshal(p.DTO, &definition)
			if definition.Namespace != "" && definition.Namespace != w.SpaceID || definition.Project != "" && definition.Project != w.ProjectID {
				return ErrDetectiveInvalid
			}
			check, e := o.GetCheck(ctx, definition.CheckID)
			if e != nil {
				return e
			}
			version := check.Version
			if version == 0 {
				for _, embedded := range draft.Recommendations {
					if embedded.Kind == "check" {
						var c detective.Check
						_ = json.Unmarshal(embedded.DTO, &c)
						if c.ID == definition.CheckID {
							version = embedded.Revision
						}
					}
				}
			}
			if definition.CheckVersion != strconv.FormatInt(version, 10) {
				return ErrDetectiveConflict
			}
			o.environment = definition.Environment
			catalog, err := detective.LoadCatalog(ctx, definition.CheckID, "", o)
			if err != nil {
				return err
			}
			if e = detective.ValidateInputs(catalog.Checks[definition.CheckID].Inputs, definition.Inputs); e != nil {
				return e
			}
			o.environment = ""
		}
	}
	return nil
}
