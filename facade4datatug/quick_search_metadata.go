package facade4datatug

import (
	"context"
	"encoding/json"
	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	qs "github.com/datatug/backend/quicksearch4datatug"
	"github.com/datatug/datatug-core/pkg/detective"
	"reflect"
)

// ReadQuickSearchMetadata uses serving readers; source-binding existence never
// substitutes for a physical schema inventory.
func (s *DetectiveService) ReadQuickSearchMetadata(ctx context.Context, actor, space, project, environment string) (qs.MetadataSnapshot, error) {
	out := qs.MetadataSnapshot{Documents: []qs.Document{}, SourceCoverage: []qs.Coverage{}}
	if s == nil || s.project == nil || s.project.db == nil {
		return out, qs.ErrDenied
	}
	var before sharedProjectQueryAccess
	readAccess := func(target *sharedProjectQueryAccess) error {
		return s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
			var e error
			*target, e = s.detectiveAccess(ctx, tx, actor, space, project, false)
			return e
		})
	}
	if readAccess(&before) != nil {
		return out, qs.ErrDenied
	}
	if environment != "" {
		found := false
		for _, name := range before.Environments {
			if name == environment {
				found = true
			}
		}
		if !found {
			return out, qs.ErrDenied
		}
	}
	for _, kind := range []string{"table", "column", "view", "query", "dashboard", "entity", "environment", "check", "server", "tag"} {
		docs := []qs.Document{}
		var failure error
		switch kind {
		case "environment":
			for _, name := range before.Environments {
				docs = append(docs, qs.NamedDocument(kind, name, name, nil, qs.Reference{ObjectID: name, EnvironmentID: name}))
			}
		case "query":
			if environment == "" {
				failure = qs.ErrUnavailable
				break
			}
			items, e := s.project.ListSharedProjectQueries(ctx, actor, space, project)
			failure = e
			for _, item := range items {
				folder := item.FolderPath
				id := item.ID
				if folder != "~" {
					id = folder + "/" + id
				}
				d := qs.NamedDocument(kind, id, item.Title, item.Tags, qs.Reference{ObjectID: item.ID, Folder: folder, EnvironmentID: environment})
				if s.AdmitQuickSearchItem(ctx, actor, space, project, d) != nil {
					failure = qs.ErrDenied
					break
				}
				docs = append(docs, d)
			}
		case "dashboard":
			if environment == "" {
				failure = qs.ErrUnavailable
				break
			}
			items, e := s.ListProjectBoards(ctx, actor, space, project, environment)
			failure = e
			for _, item := range items {
				docs = append(docs, qs.NamedDocument(kind, item.ID, item.Title, item.Tags, qs.Reference{ObjectID: item.ID, EnvironmentID: environment}))
			}
		case "entity":
			if environment == "" {
				failure = qs.ErrUnavailable
				break
			}
			items, e := s.ListProjectEntities(ctx, actor, space, project, environment)
			failure = e
			for _, item := range items {
				docs = append(docs, qs.NamedDocument(kind, item.ID, item.Title, item.Tags, qs.Reference{ObjectID: item.ID, EnvironmentID: environment}))
			}
		case "check":
			if environment == "" {
				failure = qs.ErrUnavailable
				break
			}
			failure = s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
				if _, e := s.assetAccess(ctx, tx, actor, space, project, environment, false); e != nil {
					return e
				}
				return listDetectiveDocuments(ctx, tx, space, project, models4datatug.DetectiveChecksCollection, "", detectiveCatalogLimit, func(body []byte) error {
					var item detective.Check
					if json.Unmarshal(body, &item) != nil || detective.ValidateCheck(item) != nil {
						return qs.ErrUnavailable
					}
					docs = append(docs, qs.NamedDocument(kind, item.ID, item.Title, nil, qs.Reference{ObjectID: item.ID, EnvironmentID: environment}))
					return nil
				})
			})
		default:
			failure = qs.ErrUnavailable
		}
		c := qs.Coverage{Kind: kind, Status: "complete", Count: len(docs)}
		if failure != nil {
			docs = nil
			c.Status = "unavailable"
			c.Count = 0
			c.Error = "source_unavailable"
		}
		out.Documents = append(out.Documents, docs...)
		out.SourceCoverage = append(out.SourceCoverage, c)
	}
	var after sharedProjectQueryAccess
	if readAccess(&after) != nil || !reflect.DeepEqual(before, after) {
		return qs.MetadataSnapshot{}, qs.ErrDenied
	}
	if (qs.Snapshot{Documents: out.Documents, SourceCoverage: out.SourceCoverage}).Validate() != nil {
		return qs.MetadataSnapshot{}, qs.ErrCapacity
	}
	return out, nil
}
func (s *DetectiveService) admitQuickSearchCheck(ctx context.Context, tx dal.ReadTransaction, space, project string, d qs.Document) error {
	var check detective.Check
	if readDetectiveTyped(ctx, tx, space, project, models4datatug.DetectiveChecksCollection, d.Reference.ObjectID, &check) != nil || check.ID != d.Reference.ObjectID || detective.ValidateCheck(check) != nil {
		return qs.ErrDenied
	}
	// Project only typed metadata, never Inputs/Steps/results.
	canonical := qs.NamedDocument("check", check.ID, check.Title, nil, qs.Reference{ObjectID: check.ID, EnvironmentID: d.Reference.EnvironmentID})
	if !qs.EqualMetadata(d, canonical) {
		return qs.ErrDenied
	}
	return nil
}
