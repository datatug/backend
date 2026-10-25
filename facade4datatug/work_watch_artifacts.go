package facade4datatug

import (
	"context"
	"encoding/json"
	"github.com/dal-go/dalgo/dal"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-cli/pkg/watch"
	"sort"
)

type workWatchArtifactAdmission func(context.Context, dal.ReadTransaction, string, string, string, string, string) error

// ConfigureWatchArtifacts binds native Watch visibility and source admission.
// Configure only during host composition, before requests are served.
func (s *WorkService) ConfigureWatchArtifacts(cloud *CloudWatchService) {
	if cloud == nil {
		s.watchArtifact = nil
		return
	}
	s.watchArtifact = func(ctx context.Context, tx dal.ReadTransaction, actor, space, project, environment, id string) error {
		_, e := cloud.readWorkWatch(ctx, tx, actor, WatchCloudScope{SpaceID: space, ProjectID: project, Environment: environment}, id)
		return e
	}
}
func (cloud *CloudWatchService) readWorkWatch(ctx context.Context, tx dal.ReadTransaction, actor string, scope WatchCloudScope, id string) (watch.Definition, error) {
	var empty watch.Definition
	identity, access, e := cloud.currentUser(ctx, tx, actor, scope, false)
	if e != nil {
		return empty, e
	}
	store, e := cloud.store(scope, func(ctx context.Context, tx dal.ReadTransaction) error {
		_, _, e := cloud.currentUser(ctx, tx, actor, scope, false)
		return e
	})
	if e != nil {
		return empty, e
	}
	tier := "free"
	if identity.Paid {
		tier = "paid"
	}
	a := watch.Actor{ID: actor, Email: identity.Email, Phone: identity.Phone, AccountID: identity.AccountID, Tier: tier, Scope: scope.Scope(), SharedEditor: access.CanSave}
	definition, e := store.ReadDefinitionInTransaction(ctx, tx, a, id)
	if e != nil {
		return empty, e
	}
	if _, e = cloud.admitWatchDefinition(ctx, tx, scope, definition, "reference"); e != nil {
		return empty, e
	}
	return definition, nil
}
func (s *WorkService) WatchArtifactLinks(ctx context.Context, actor, space, project, environment, id string) (m.WorkArtifactLinks, error) {
	out := m.WorkArtifactLinks{Items: []m.WorkItem{}, Links: []m.WorkLink{}}
	if s == nil || s.watchArtifact == nil {
		return out, ErrDetectiveUnavailable
	}
	if detectiveScope(actor, space, project) != nil || m.ValidateSharedProjectIdentifier(environment) != nil || !detectiveID(id) {
		return out, ErrDetectiveInvalid
	}
	target := m.WorkTarget{Kind: "watch", ID: id, StoreID: "firestore", ProjectID: project, Environment: environment}
	e := s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		if _, e := s.access(ctx, tx, actor, space, project); e != nil {
			return e
		}
		if e := s.watchArtifact(ctx, tx, actor, space, project, environment, id); e != nil {
			return e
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
