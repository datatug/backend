package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"path"
	"reflect"
	"sort"
	"strings"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/storage/filestore"
	"github.com/sneat-co/sneat-core-modules/linkage/contract4linkage"
	"github.com/sneat-co/sneat-go-core/coretypes"
)

// Direct, bounded project descendants only. Visibility needs current targets,
// not collection-group scans of other tenants' retained histories.
func readVisibilityRows(ctx context.Context, tx dal.ReadTransaction, parent *record.Key, collection string, visit func(hostedLifecycleRow) error) error {
	query := dal.From(dal.NewCollectionRef(collection, "", parent)).NewQuery().Limit(10001).SelectIntoRecord(func() record.Record {
		return record.NewRecordWithData(record.NewIncompleteKey(collection, reflect.String, parent), new(map[string]any))
	})
	reader, err := tx.ExecuteQueryToRecordsReader(ctx, query)
	if err != nil {
		return err
	}
	defer func() { _ = reader.Close() }()
	size, count := 0, 0
	for {
		row, err := reader.Next()
		if errors.Is(err, dal.ErrNoMoreRecords) || errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		count++
		raw, ok := row.Data().(*map[string]any)
		if !ok || raw == nil || count > 10000 {
			return datatug.ErrProjectUsageIncomplete
		}
		body, e := json.Marshal(*raw)
		if e != nil {
			return e
		}
		size += len(body)
		if size > 16<<20 {
			return datatug.ErrProjectUsageIncomplete
		}
		if err = visit(hostedLifecycleRow{row.Key(), *raw}); err != nil {
			return err
		}
	}
}
func addVisibilityTarget(out *ProjectVisibilityTargets, kind, id, title, revision string, manage bool) error {
	ref := datatug.ProjectObjectRef{Kind: kind, ID: id}
	if ref.Validate() != nil || !validLifecycleDefinition(ref) {
		return datatug.ErrProjectUsageIncomplete
	}
	if _, exists := out.Access[ref]; exists {
		return nil
	}
	out.Objects = append(out.Objects, datatug.ProjectObjectUsage{Ref: ref, Title: title, ContentRevision: revision, References: []datatug.ProjectObjectRef{}})
	out.Access[ref] = ProjectLifecyclePermissions{CanRead: true, CanManage: manage}
	return nil
}
func (s *SharedProjectService) readCloudProjectVisibility(ctx context.Context, tx dal.ReadTransaction, scope datatug.ProjectLifecycleScope) (ProjectVisibilityTargets, error) {
	out := ProjectVisibilityTargets{SpaceID: scope.SpaceID, ProjectID: scope.Project, Objects: []datatug.ProjectObjectUsage{}, Access: map[datatug.ProjectObjectRef]ProjectLifecyclePermissions{}}
	access, err := s.readProjectAccessAdmittingPrivateOwner(ctx, tx, scope.ActorID, scope.SpaceID, scope.Project, false)
	if err != nil {
		return out, err
	}
	parent, project := m.NewSharedProjectRecord(scope.SpaceID, scope.Project)
	if err = tx.Get(ctx, parent); err != nil {
		return out, err
	}
	// The owning Cloud read gate above rejects GitHub storage/bindings.
	manage := access.CanSave && !access.Demo
	// Visibility uses current source role authority. Definition writes and
	// execution retain their separate current-service gates.

	for folder, title := range project.QueryFolders {
		if validSharedQueryLocation(folder, "placeholder") != nil {
			return out, datatug.ErrProjectUsageIncomplete
		}
		if err = addVisibilityTarget(&out, "query-folder", folder, title, "", manage); err != nil {
			return out, err
		}
		parts := strings.Split(folder, "/")
		for i := 1; i < len(parts); i++ {
			// A prefix of the validated folder ref has the same valid segments.
			_ = addVisibilityTarget(&out, "query-folder", strings.Join(parts[:i], "/"), parts[i-1], "", manage)
		}

	}
	for _, collection := range []string{"queries", "boards", "cards", "entities", "environments"} {
		err = readVisibilityRows(ctx, tx, parent.Key(), collection, func(row hostedLifecycleRow) error {
			if collection == "queries" {
				var query m.SharedProjectQuery
				if decodeHostedLifecycleNative(row.raw, &query) != nil || query.Validate() != nil || query.SpaceID != scope.SpaceID || query.ProjectID != scope.Project {
					return datatug.ErrProjectUsageIncomplete
				}
				ref := hostedQueryObject(query.FolderPath, query.QueryID)
				if err := addVisibilityTarget(&out, ref.Kind, ref.ID, query.Query.Title, query.Revision, manage); err != nil {
					return err
				}
				if query.FolderPath != "~" {
					parts := strings.Split(query.FolderPath, "/")
					for i := range parts {
						id := strings.Join(parts[:i+1], "/")
						_ = addVisibilityTarget(&out, "query-folder", id, parts[i], "", manage)
					}
				}
				return nil
			}
			var doc cloudCloneAssetDocument
			if decodeHostedLifecycleNative(row.raw, &doc) != nil || !json.Valid(doc.Content) {
				return datatug.ErrProjectUsageIncomplete
			}
			var head struct{ ID, Title string }
			if json.Unmarshal(doc.Content, &head) != nil {
				return datatug.ErrProjectUsageIncomplete
			}
			id, ok := row.key.ID.(string)
			if !ok {
				return datatug.ErrProjectUsageIncomplete
			}
			kind := map[string]string{"boards": "board", "cards": "card", "entities": "entity", "environments": "environment"}[collection]
			if head.ID != "" && head.ID != id {
				return datatug.ErrProjectUsageIncomplete
			}
			if head.Title == "" {
				head.Title = id
			}
			revision := projectLifecycleHash(json.RawMessage(doc.Content))
			if kind == "entity" && (doc.CloneReadOnly || len(doc.CloneDefinition) > 0) {
				var definition map[string]json.RawMessage
				if json.Unmarshal(doc.CloneDefinition, &definition) != nil || definition == nil {
					return datatug.ErrProjectUsageIncomplete
				}
				revision = projectLifecycleHash(struct {
					Content, Definition json.RawMessage
					ReadOnly            bool
				}{doc.Content, doc.CloneDefinition, doc.CloneReadOnly})
			}
			return addVisibilityTarget(&out, kind, id, head.Title, revision, manage)
		})
		if err != nil {
			return out, err
		}
	}
	if project.CloneSource != nil {
		files, e := copiedProjectFiles(project.CloneFiles)
		if e != nil {
			return out, e
		}
		// The shared native classifier can recognize additional owning layouts.
		// Preserve the ordinary-reader metadata boundary across catalog and direct
		// review too; incomplete server visibility is unsupported, never partial.
		if !manage {
			if _, e = projectServerDefinitionRefs(ctx, files, true); e != nil {
				return out, e
			}
		}
		for name, body := range files {
			ref, ok := filestore.ProjectFileVisibilityObject(name)
			if !ok || (ref.Kind != "data-model" && ref.Kind != "server") {
				continue
			}
			if _, duplicate := out.Access[ref]; ref.Kind == "server" && duplicate {
				return out, datatug.ErrProjectUsageIncomplete
			}
			var head struct{ ID, Title string }
			if json.Unmarshal(body, &head) != nil {
				return out, datatug.ErrProjectUsageIncomplete
			}
			expectedID := ref.ID
			if ref.Kind == "server" {
				expectedID = path.Base(ref.ID)
			}
			if head.ID != "" && head.ID != expectedID {
				return out, datatug.ErrProjectUsageIncomplete
			}
			if head.Title == "" || !manage && ref.Kind == "server" {
				// Reader server identity was admitted by the summary headers above;
				// do not additionally publish a private owning-file label.
				head.Title = ref.ID
			}
			// The shared source mapper already validated this exact ref.
			_ = addVisibilityTarget(&out, ref.Kind, ref.ID, head.Title, projectLifecycleHash(json.RawMessage(body)), manage)
		}
	}
	for id, body := range project.Connections {
		var head struct {
			Title string `json:"title"`
			Label string `json:"label"`
		}
		if json.Unmarshal([]byte(body), &head) != nil {
			return out, datatug.ErrProjectUsageIncomplete
		}
		title := head.Title
		if title == "" {
			title = head.Label
		}
		if title == "" {
			title = id
		}
		if err = addVisibilityTarget(&out, "connection", id, title, projectLifecycleHash(body), manage); err != nil {
			return out, err
		}
	}
	// Explicitly persisted Meaning definitions are mutable project items. Inferred
	// database/catalog/schema resources remain source-owned, not invented items.
	_, _, meanings, err := readProjectMeanings(ctx, tx, scope.SpaceID, scope.Project)
	if err != nil {
		return out, err
	}
	for _, entity := range meanings.Entities {
		// readProjectMeanings validated bounded canonical identity segments.
		_ = addVisibilityTarget(&out, "meaning", entity.DocumentID+"/"+entity.ConceptID, entity.Name, projectLifecycleHash(entity), manage)
		for _, field := range entity.Fields {
			_ = addVisibilityTarget(&out, "meaning", field.DocumentID+"/"+field.ConceptID, field.Name, projectLifecycleHash(field), manage)
		}
	}
	// Definition catalogs have project-wide source ACLs. Cases/Incidents with
	// operational Work ownership are supplied by their own ACL adapter instead.
	for _, spec := range []struct{ collection, kind string }{{m.DetectiveChecksCollection, "check"}, {m.DetectiveValidatorsCollection, "validator"}, {m.DetectiveQueryValidatorsCollection, "query-validator"}, {m.DetectiveScenariosCollection, "scenario"}} {
		err = listDetectiveDocumentsWithID(ctx, tx, scope.SpaceID, scope.Project, spec.collection, "", 10001, func(id string, body []byte) error {
			var head struct {
				ID, Title string
				QueryID   string `json:"queryId"`
			}
			if json.Unmarshal(body, &head) != nil {
				return datatug.ErrProjectUsageIncomplete
			}
			if spec.kind == "query-validator" {
				if head.QueryID == "" || queryDocumentID(head.QueryID) != id {
					return datatug.ErrProjectUsageIncomplete
				}
				id = head.QueryID
				head.Title = "Validators for " + head.QueryID
			} else if head.ID != id {
				return datatug.ErrProjectUsageIncomplete
			}
			return addVisibilityTarget(&out, spec.kind, id, head.Title, projectLifecycleHash(json.RawMessage(body)), manage)
		})
		if err != nil {
			return out, err
		}
	}
	sort.Slice(out.Objects, func(i, j int) bool {
		a, b := out.Objects[i].Ref, out.Objects[j].Ref
		return a.Kind < b.Kind || a.Kind == b.Kind && a.ID < b.ID
	})
	out.SourceRevision = projectLifecycleHash(out.Objects)
	return out, nil
}

// ReadGitHubVisibilityAccess rechecks current project/contact admission and the
// immutable repository binding in the caller's transaction. Provider authority
// and a pinned branch snapshot must additionally be supplied by the API adapter.
func (s *SharedProjectService) ReadGitHubVisibilityAccess(ctx context.Context, tx dal.ReadTransaction, actor, space, project string, binding m.GitHubProjectBinding) (bool, error) {
	if s == nil || s.ownerLinks == nil || sharedProjectPortAbsent(s.ownerLinks.contacts) || sharedProjectPortAbsent(tx) {
		return false, ErrSharedProjectUnavailable
	}
	if actor == "" || m.ValidateSharedProjectIdentifier(space) != nil || m.ValidateSharedProjectIdentifier(project) != nil || binding.Validate() != nil {
		return false, ErrSharedProjectUnauthorized
	}
	locatorRecord, locator := m.NewGitHubProjectLocatorRecord(binding.RepositoryID, binding.Folder)
	if err := tx.Get(ctx, locatorRecord); err != nil {
		return false, err
	}
	if locator.Validate() != nil || locator.Status != m.GitHubProjectReady || locator.SpaceID != space || locator.ProjectID != project {
		return false, ErrSharedProjectUnauthorized
	}
	r, p := m.NewSharedLinkedProjectRecord(space, project)
	if err := tx.Get(ctx, r); err != nil {
		return false, err
	}
	if p.GitHub == nil || !reflect.DeepEqual(*p.GitHub, binding) || p.Storage != m.GithubStoreID || p.Status != m.GitHubProjectReady || p.Access != m.AccessProtected || len(p.UserIDs) != 0 {
		return false, ErrSharedProjectUnauthorized
	}
	ref := contract4linkage.RelationshipEntityRef{SpaceID: coretypes.SpaceID(space), ItemRef: contract4linkage.ItemRef{ExtID: "datatug", Collection: "projects", ItemID: project}}
	admission, err := readCurrentGitHubProjectMember(ctx, tx, *s.ownerLinks, s.rootLifecycle, ref, p, actor, configuredBusinessMode(s))
	if err != nil {
		return false, keepTxAbort(ErrSharedProjectUnauthorized, err)
	}
	if err = verifyGitHubAdmissionSource(ctx, tx, admission, p); err != nil {
		return false, err
	}
	access, _, err := s.resolveActorProjectAccess(ctx, tx, actor, ref, p, admission)
	if err != nil {
		return false, err
	}
	if access == nil || !access.CanRun {
		return false, ErrSharedProjectUnauthorized
	}
	return access.CanSave, nil
}

// ReadGitHubArchivedItems is called after the source adapter freshly authorizes
// GitHub read access. It rechecks DataTug membership/binding and returns only
// visibility flags; it cannot grant access to repository data.
func (s *SharedProjectService) ReadGitHubArchivedItems(ctx context.Context, actor string, access GitHubProjectAccess, externalProject, branch string) (map[datatug.ProjectObjectRef]bool, error) {
	out := map[datatug.ProjectObjectRef]bool{}
	err := s.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		if _, err := s.ReadGitHubVisibilityAccess(ctx, tx, actor, access.SpaceID, access.SharedProjectID, access.Binding); err != nil {
			return err
		}
		scope := datatug.ProjectLifecycleScope{ActorID: actor, Storage: m.GithubStoreID, Project: externalProject, Branch: branch}
		state, err := readVisibilityLifecycleState(ctx, tx, scope, ProjectVisibilityTargets{SpaceID: access.SpaceID, ProjectID: access.SharedProjectID})
		if err != nil {
			return err
		}
		for ref, archived := range state.archived {
			if archived {
				out[ref] = true
			}
		}

		return nil
	})
	return out, err
}
