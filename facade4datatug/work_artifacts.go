package facade4datatug

import (
	"context"
	"encoding/json"
	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	m "github.com/datatug/backend/models4datatug"
	"sort"
)

// An artifact's definition identity is independent of an execution environment.
// Each returned edge retains its optional environment for the UI to label.
func workArtifactSubject(target m.WorkTarget) string {
	if target.Kind != "watch" {
		target.Environment = ""
	}
	return "artifact-" + workHash(target)
}
func (s *WorkService) ArtifactLinks(ctx context.Context, actor, space, project, kind, id, folder string) (m.WorkArtifactLinks, error) {
	out := m.WorkArtifactLinks{Items: []m.WorkItem{}, Links: []m.WorkLink{}}
	if s == nil || detectiveScope(actor, space, project) != nil || kind != "check" && kind != "query" || kind == "check" && (!detectiveID(id) || folder != "") || kind == "query" && validSharedQueryLocation(folder, id) != nil {
		return out, ErrDetectiveInvalid
	}
	target := m.WorkTarget{Kind: kind, ID: id, StoreID: m.FirestoreStoreID, ProjectID: project, Folder: folder}
	e := s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		if _, e := s.access(ctx, tx, actor, space, project); e != nil {
			return e
		}
		if kind == "check" {
			r, _, e := readDetectiveDocument(ctx, tx, space, project, m.DetectiveChecksCollection, id)
			if e != nil {
				return e
			}
			if !r.Exists() {
				return ErrWorkNotFound
			}
		} else {
			r, q := m.NewSharedProjectQueryRecord(space, project, folder, id)
			if e := tx.Get(ctx, r); e != nil {
				if record.IsNotFound(e) {
					return ErrWorkNotFound
				}
				return e
			}
			if q.Validate() != nil {
				return ErrDetectiveUnavailable
			}
		}
		seen := map[string]bool{}
		return listWorkRelated(ctx, tx, space, project, m.WorkLinksCollection, workArtifactSubject(target), 201, func(raw []byte) error {
			if len(out.Links) >= 200 {
				return ErrDetectiveCapacity
			}
			var link m.WorkLink
			if json.Unmarshal(raw, &link) != nil || link.Deleted || workArtifactSubject(link.Target) != workArtifactSubject(target) {
				return ErrDetectiveUnavailable
			}
			out.Links = append(out.Links, link)
			if !seen[link.SourceID] {
				item, e := readWork(ctx, tx, space, project, link.SourceID)
				if e != nil {
					return e
				}
				out.Items = append(out.Items, item)
				seen[link.SourceID] = true
			}
			return nil
		})
	})
	sort.Slice(out.Items, func(i, j int) bool { return out.Items[i].UpdatedAt.After(out.Items[j].UpdatedAt) })
	return out, e
}
