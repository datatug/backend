package facade4datatug

import (
	"context"
	"errors"
	"fmt"
	"io"
	"reflect"
	"slices"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/dal-go/record/update"

	"github.com/datatug/backend/models4datatug"
)

var (
	// ErrProjectIDRequired is returned when a lifecycle command names no project.
	ErrProjectIDRequired = errors.New("project id is required")

	// ErrProjectNotFound is returned for a project that does not exist or that
	// the caller is not a member of: the two are not told apart, so a lifecycle
	// call never reveals that someone else's project exists.
	ErrProjectNotFound = errors.New("project not found")

	// ErrProjectNotEmpty is returned when deleting a project that holds content.
	// Such a project can be archived instead.
	ErrProjectNotEmpty = errors.New("project is not empty")
)

// projectQueriesCollection holds a cloud project's query folders:
// ext/datatug/projects/{projectID}/queries/{folderID}, as the web client reads them.
const projectQueriesCollection = "queries"

// projectContentCollections are every subcollection a cloud project may hold. A
// delete must find all of them empty: Firestore does not cascade, so a document
// left under a deleted project would be orphaned. Extend this list with any new
// writer under ext/datatug/projects/{projectID}.
var projectContentCollections = []string{projectQueriesCollection, "folders", "boards", "cards", "entities", "environments"}

// DeleteEmptyProject permanently deletes a personal DataTug cloud project the
// user is a member of, together with its brief in the user's DataTug index. It
// refuses with ErrProjectNotEmpty when the project holds environments or any
// document in projectContentCollections; a project with content is archived
// instead (SetProjectArchived). Only the caller's own index brief is removed:
// a personal project has one member.
func (f Facade) DeleteEmptyProject(ctx context.Context, userID, projectID string) error {
	if err := validateLifecycleCall(userID, projectID); err != nil {
		return err
	}
	return f.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		// Every read precedes the first write (Firestore transaction rule).
		projectRecord, project, err := readMemberProject(ctx, tx, userID, projectID)
		if err != nil {
			return err
		}
		userExtRecord, userExt, indexExists, err := readProjectIndex(ctx, tx, userID)
		if err != nil {
			return err
		}
		if len(project.EnvironmentIndex) > 0 || len(project.EnvironmentOrder) > 0 {
			return ErrProjectNotEmpty
		}
		// An emptied root query folder is no content, but it is deleted with the
		// project, after every read, so it is not left orphaned.
		var emptiedFolder *record.Key
		for _, collection := range projectContentCollections {
			hasContent, emptied, err := projectHasContent(ctx, tx, projectRecord.Key(), collection)
			if err != nil {
				return err
			}
			if hasContent {
				return ErrProjectNotEmpty
			}
			if emptied != nil {
				emptiedFolder = emptied
			}
		}
		if emptiedFolder != nil {
			if err = tx.Delete(ctx, emptiedFolder); err != nil {
				return fmt.Errorf("failed to delete emptied query folder: %w", err)
			}
		}
		if err = tx.Delete(ctx, projectRecord.Key()); err != nil {
			return fmt.Errorf("failed to delete project record: %w", err)
		}
		if !hasBrief(userExt, indexExists, projectID) {
			return nil
		}
		if err = tx.Update(ctx, userExtRecord.Key(), []update.Update{
			update.DeleteByFieldPath("stores", models4datatug.FirestoreStoreID, "projects", projectID),
		}); err != nil {
			return fmt.Errorf("failed to remove project brief: %w", err)
		}
		return nil
	})
}

// SetProjectArchived archives (or restores) a personal DataTug cloud project the
// user is a member of. Archiving keeps everything; it stamps the project and
// flags its brief so lists can set it aside.
func (f Facade) SetProjectArchived(ctx context.Context, userID, projectID string, archived bool) error {
	if err := validateLifecycleCall(userID, projectID); err != nil {
		return err
	}
	return f.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		projectRecord, _, err := readMemberProject(ctx, tx, userID, projectID)
		if err != nil {
			return err
		}
		userExtRecord, userExt, indexExists, err := readProjectIndex(ctx, tx, userID)
		if err != nil {
			return err
		}
		var stamp any = update.DeleteField
		var flag any = update.DeleteField
		if archived {
			stamp = &models4datatug.Created{At: time.Now().UTC()}
			flag = true
		}
		if err = tx.Update(ctx, projectRecord.Key(), []update.Update{update.ByFieldName("archived", stamp)}); err != nil {
			return fmt.Errorf("failed to update project record: %w", err)
		}
		if !hasBrief(userExt, indexExists, projectID) {
			return nil
		}
		if err = tx.Update(ctx, userExtRecord.Key(), []update.Update{
			update.ByFieldPath([]string{"stores", models4datatug.FirestoreStoreID, "projects", projectID, "archived"}, flag),
		}); err != nil {
			return fmt.Errorf("failed to update project brief: %w", err)
		}
		return nil
	})
}

func validateLifecycleCall(userID, projectID string) error {
	if userID == "" {
		return ErrUserIDRequired
	}
	if projectID == "" {
		return ErrProjectIDRequired
	}
	return nil
}

// readMemberProject reads a cloud project and confirms the user is one of its
// members; a missing project and a foreign one both read as ErrProjectNotFound.
func readMemberProject(
	ctx context.Context, tx dal.ReadwriteTransaction, userID, projectID string,
) (record.Record, *models4datatug.Project, error) {
	projectRecord, project := models4datatug.NewProjectRecord(projectID)
	if err := tx.Get(ctx, projectRecord); err != nil {
		if record.IsNotFound(err) {
			return nil, nil, ErrProjectNotFound
		}
		return nil, nil, fmt.Errorf("failed to read project record: %w", err)
	}
	if !slices.Contains(project.UserIDs, userID) {
		return nil, nil, ErrProjectNotFound
	}
	return projectRecord, project, nil
}

func hasBrief(userExt *models4datatug.UserExt, indexExists bool, projectID string) bool {
	if !indexExists {
		return false
	}
	store := userExt.Stores[models4datatug.FirestoreStoreID]
	return store != nil && store.Projects[projectID] != nil
}

// rootQueryFolderID is the root query folder document the web client reads and
// writes: queries/~ lists the root's queries ("items") and subfolders ("folders").
const rootQueryFolderID = "~"

// projectHasContent reports whether the project holds content in the
// collection. Any document is content, except an emptied root query folder
// (queries/~ with no items and no folders): it stays behind when the last query
// is removed and holds nothing; its key is returned so a delete can remove it.
// Only queries can hold that one exempt document, so only it reads two.
func projectHasContent(ctx context.Context, tx dal.ReadwriteTransaction, projectKey *record.Key, collection string) (hasContent bool, emptiedFolder *record.Key, err error) {
	limit := 1
	if collection == projectQueriesCollection {
		limit = 2
	}
	query := dal.From(dal.NewCollectionRef(collection, "", projectKey)).NewQuery().Limit(limit).SelectIntoRecord(func() record.Record {
		return record.NewRecordWithIncompleteKey(collection, reflect.String, &map[string]any{})
	})
	reader, err := tx.ExecuteQueryToRecordsReader(ctx, query)
	if err != nil {
		return false, nil, fmt.Errorf("failed to list project %s: %w", collection, err)
	}
	defer func() { _ = reader.Close() }()
	for {
		doc, err := reader.Next()
		switch {
		case errors.Is(err, dal.ErrNoMoreRecords) || errors.Is(err, io.EOF):
			return false, emptiedFolder, nil
		case err != nil:
			return false, nil, fmt.Errorf("failed to list project %s: %w", collection, err)
		case !isEmptyRootQueryFolder(collection, doc):
			return true, nil, nil
		default:
			emptiedFolder = doc.Key()
		}
	}
}

func isEmptyRootQueryFolder(collection string, doc record.Record) bool {
	if collection != projectQueriesCollection || doc.Key().ID != rootQueryFolderID {
		return false
	}
	data, ok := doc.Data().(*map[string]any)
	if !ok || data == nil {
		return false
	}
	for _, field := range []string{"items", "folders"} {
		value, present := (*data)[field]
		if !present || value == nil {
			continue
		}
		if list := reflect.ValueOf(value); list.Kind() != reflect.Slice || list.Len() > 0 {
			return false
		}
	}
	return true
}
