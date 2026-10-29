package facade4datatug

import (
	"context"
	"errors"
	"io"
	"reflect"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/backend/template4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
)

// ownedStaleDemo reports whether an existing demo project is provably this
// actor's own (same identity and creation instant as the project record) but
// was seeded from a template pin other than the current one.
func ownedStaleDemo(projectRecord record.Record, linked *models4datatug.SharedLinkedProject, admissionRecord record.Record, admission *models4datatug.DetectiveDemoAdmission, actor, space, projectID string) bool {
	return projectRecord.Exists() && admissionRecord.Exists() && admission.Version == 1 && admission.ActorID == actor && admission.SpaceID == space && admission.ProjectID == projectID &&
		admission.TemplateCommit != template4datatug.DemoProjectCommit && linked.Created != nil && linked.Created.At.Equal(admission.CreatedAt)
}

func sameInstant(a, b time.Time) bool {
	return a.Truncate(time.Microsecond).Equal(b.Truncate(time.Microsecond))
}

// refreshDemoTemplate re-seeds the template-owned content of a demo created from
// an older template pin and re-pins its admission. Template-owned means: an item
// created by the seed, recognised by carrying the admission's creation instant,
// plus anything whose ID the current template defines. The latter is overwritten
// even if the person edited it: this is a private demo and the refresh restores
// the shipped catalogue. Items the template no longer ships are deleted.
// Cases, runs, evidence, sessions, incidents and every other record are not
// touched. The refresh is idempotent: afterwards the pin is current, so a
// replay takes the ordinary path.
func refreshDemoTemplate(ctx context.Context, tx dal.ReadwriteTransaction, admissionRecord record.Record, admission *models4datatug.DetectiveDemoAdmission, seed []datatug.QueryDefWithFolderPath, space, project, actor string) error {
	at := admission.CreatedAt
	// All reads precede all writes.
	projectRecord, _ := models4datatug.NewSharedProjectRecord(space, project)
	var staleQueries []record.Record
	wantQuery := map[[2]string]bool{}
	for _, q := range seed {
		wantQuery[[2]string{q.FolderPath, q.ID}] = true
	}
	err := readDemoRecords(ctx, tx, dal.NewCollectionRef(models4datatug.SharedProjectQueriesCollection, "", projectRecord.Key()), models4datatug.SharedProjectQueriesCollection, func() any { return new(models4datatug.SharedProjectQuery) }, func(data any) {
		stored := data.(*models4datatug.SharedProjectQuery)
		created, perr := time.Parse(time.RFC3339Nano, stored.Query.CreatedAt)
		if perr == nil && sameInstant(created, at) && !wantQuery[[2]string{stored.FolderPath, stored.QueryID}] {
			r, _ := models4datatug.NewSharedProjectQueryRecord(space, project, stored.FolderPath, stored.QueryID)
			staleQueries = append(staleQueries, r)
		}
	})
	if err != nil {
		return err
	}
	checks, scenarios := embeddedDemoDefinitions(actor, at)
	wantDoc := map[string]map[string]bool{models4datatug.DetectiveChecksCollection: {}, models4datatug.DetectiveScenariosCollection: {}}
	for _, c := range checks {
		wantDoc[models4datatug.DetectiveChecksCollection][c.ID] = true
	}
	for _, sc := range scenarios {
		wantDoc[models4datatug.DetectiveScenariosCollection][sc.ID] = true
	}
	var staleDocs []record.Record
	for collection, want := range wantDoc {
		parent := models4datatug.NewDetectiveDocumentKey(space, project, collection, "anchor").Parent()
		err := readDemoRecords(ctx, tx, dal.NewCollectionRef(collection, "", parent), collection, func() any { return new(models4datatug.DetectiveDocument) }, func(data any) {
			doc := data.(*models4datatug.DetectiveDocument)
			if doc.Revision == 1 && sameInstant(doc.UpdatedAt, at) && !want[doc.ID] {
				r, _ := models4datatug.NewDetectiveDocumentRecord(space, project, collection, doc.ID)
				staleDocs = append(staleDocs, r)
			}
		})
		if err != nil {
			return err
		}
	}
	persistReferences, err := prepareUnprojectedProjectWrite(ctx, tx, datatug.ProjectLifecycleScope{ActorID: actor, Storage: models4datatug.FirestoreStoreID, SpaceID: space, Project: project}, at.UTC())
	if err != nil {
		return err
	}
	if err := persistReferences(); err != nil {
		return err
	}
	for _, r := range append(staleQueries, staleDocs...) {
		if err := tx.Delete(ctx, r.Key()); err != nil {
			return err
		}
	}
	for _, query := range seed {
		query.CreatedAt = at.UTC().Format(time.RFC3339Nano)
		r, item := models4datatug.NewSharedProjectQueryRecord(space, project, query.FolderPath, query.ID)
		*item = models4datatug.SharedProjectQuery{Version: 1, SpaceID: space, ProjectID: project, FolderPath: query.FolderPath, QueryID: query.ID, Query: query, Revision: models4datatug.SharedProjectQueryRevision(query), UpdatedAt: at}
		if err := tx.Set(ctx, r); err != nil {
			return err
		}
	}
	for _, c := range checks {
		if err := setDemoDocument(ctx, tx, space, project, models4datatug.DetectiveChecksCollection, c.ID, c, at); err != nil {
			return err
		}
	}
	for _, sc := range scenarios {
		if err := setDemoDocument(ctx, tx, space, project, models4datatug.DetectiveScenariosCollection, sc.ID, sc, at); err != nil {
			return err
		}
	}
	admission.TemplateCommit = template4datatug.DemoProjectCommit
	return tx.Set(ctx, admissionRecord)
}

func setDemoDocument(ctx context.Context, tx dal.ReadwriteTransaction, space, project, collection, id string, payload any, at time.Time) error {
	r, doc := models4datatug.NewDetectiveDocumentRecord(space, project, collection, id)
	if err := prepareDetectiveDocument(doc, space, project, collection, id, 1, payload, at, time.Time{}); err != nil {
		return err
	}
	return tx.Set(ctx, r)
}

// readDemoRecords visits every record of a collection, bounded by the catalogue limit.
func readDemoRecords(ctx context.Context, tx dal.ReadTransaction, ref dal.CollectionRef, collection string, newData func() any, visit func(any)) error {
	query := dal.From(ref).NewQuery().OrderBy(dal.Ascending(dal.DocumentID())).Limit(detectiveCatalogLimit + 1).SelectIntoRecord(func() record.Record {
		return record.NewRecordWithIncompleteKey(collection, reflect.String, newData())
	})
	reader, err := tx.ExecuteQueryToRecordsReader(ctx, query)
	if err != nil {
		return err
	}
	defer func() { _ = reader.Close() }()
	for count := 0; ; count++ {
		row, err := reader.Next()
		if errors.Is(err, dal.ErrNoMoreRecords) || errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if count >= detectiveCatalogLimit {
			return ErrDetectiveCapacity
		}
		visit(row.Data())
	}
}
