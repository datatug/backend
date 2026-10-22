package facade4datatug

import (
	"context"
	"errors"
	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/incidents"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
	"io"
	"reflect"
)

// Acceptance records are typed raw records, not DetectiveDocument payloads.
// Exhaustion and an unclassifiable record are never interpreted as no history.
func (s *DetectiveService) criterionHasAcceptedRoot(ctx context.Context, tx dal.ReadTransaction, scope hostedIncidentScope, state nativeCriterionState) (bool, error) {
	collection := models4datatug.DetectiveRunAcceptancesCollection
	parent := models4datatug.NewDetectiveDocumentKey(scope.space, scope.project, collection, "anchor").Parent()
	q := dal.From(dal.NewCollectionRef(collection, "", parent)).NewQuery().OrderBy(dal.Ascending(dal.DocumentID())).Limit(criterionLimit + 1).SelectIntoRecord(func() record.Record {
		return record.NewRecordWithIncompleteKey(collection, reflect.String, new(models4datatug.DetectiveRunAcceptance))
	})
	reader, err := tx.ExecuteQueryToRecordsReader(ctx, q)
	if err != nil {
		return false, err
	}
	defer func() { _ = reader.Close() }()
	found := false
	count := 0
	for {
		row, e := reader.Next()
		if errors.Is(e, dal.ErrNoMoreRecords) || errors.Is(e, io.EOF) {
			return found, nil
		}
		if e != nil {
			return false, e
		}
		count++
		if count > criterionLimit {
			return false, ErrDetectiveCapacity
		}
		a, ok := row.Data().(*models4datatug.DetectiveRunAcceptance)
		if !ok || a.Version != 1 || a.SpaceID != scope.space || a.ProjectID != scope.project || !detectiveID(a.ActorID) || !detectiveID(a.OperationID) || a.RunID != detectiveRunID(a.ActorID, a.OperationID) || a.RequestDigest == "" || a.Generation < 1 {
			return false, ErrDetectiveUnavailable
		}
		expected, _ := models4datatug.NewDetectiveRunAcceptanceRecord(scope.space, scope.project, a.ActorID, a.OperationID)
		if !reflect.DeepEqual(row.Key(), expected.Key()) {
			return false, ErrDetectiveUnavailable
		}
		run, e := readDetectiveRun(ctx, tx, scope.space, scope.project, a.RunID)
		if e != nil || run == nil || run.ID != a.RunID || run.Actor != a.ActorID || run.Environment == "" {
			return false, ErrDetectiveUnavailable
		}
		if run.Kind == "query-validators" {
			if a.Root != nil {
				return false, ErrDetectiveUnavailable
			}
			continue
		}
		if run.Kind != "check" || !detectiveID(run.CheckID) {
			return false, ErrDetectiveUnavailable
		}
		if a.Root != nil {
			root := a.Root
			if root.Version != 1 || root.CheckID != run.CheckID || root.Environment != run.Environment || root.ServerStartedAt.IsZero() || !root.ServerStartedAt.Equal(run.StartedAt) {
				return false, ErrDetectiveUnavailable
			}
			_, digest, e := sessioncontext.CanonicalDetectiveDefinition(ctx, root.Definition)
			if e != nil || digest != root.DefinitionDigest || root.Definition.Check.ID != root.CheckID {
				return false, ErrDetectiveUnavailable
			}
			for name, v := range root.Inputs {
				if !detectiveID(name) || v.Validate() != nil {
					return false, ErrDetectiveUnavailable
				}
			}
			for _, association := range root.Associations {
				ref, e := incidents.ParseIncidentRef(association.IncidentRef)
				if e != nil || association.SpaceID != scope.space || association.ProjectID != scope.project || ref.StoreID != hostedIncidentStoreID(s.incidentStoreID, scope.space, scope.project) {
					return false, ErrDetectiveUnavailable
				}
			}
			if a.Manifest != nil && a.Manifest.Ref != root.ManifestRef {
				return false, ErrDetectiveUnavailable
			}
			matches, e := rootMatchesState(root, state)
			if e != nil {
				return false, e
			}
			found = found || matches
			continue
		}
		// Historical roots with different root identity/environment cannot match;
		// nested use of the designated Check is not root acceptance.
		if run.CheckID != state.Criterion.CheckID || run.Environment != state.Criterion.Scope.Project.Environment {
			continue
		}
		if a.Manifest != nil {
			manifest := *a.Manifest
			ref, audit := manifest.Ref, manifest.AuditSHA256
			if _, e = sealShippingManifest(&manifest); e != nil || ref != manifest.Ref || audit != manifest.AuditSHA256 {
				return false, ErrDetectiveUnavailable
			}
			root := &models4datatug.DetectiveRootAcceptance{CheckID: run.CheckID, Environment: run.Environment, Inputs: criterionInputs(manifest.Inputs), ManifestRef: manifest.Ref, Associations: []models4datatug.IncidentNativeAssociation{{SpaceID: scope.space, ProjectID: scope.project, IncidentRef: manifest.IncidentRef}}}
			for _, q := range a.AcceptedQueries {
				if q.SourcePin != nil {
					if root.Source != nil && !reflect.DeepEqual(root.Source, q.SourcePin) {
						return false, ErrDetectiveUnavailable
					}
					root.Source = q.SourcePin
				}
			}
			matches, e := rootMatchesState(root, state)
			if e != nil {
				return false, e
			}
			found = found || matches
			continue
		}
		if run.CaseID != "" {
			var c detective.Case
			if e = readDetectiveTyped(ctx, tx, scope.space, scope.project, models4datatug.DetectiveCasesCollection, run.CaseID, &c); e != nil {
				return false, e
			}
			// A mutable present Case cannot prove the complete original selected scope.
			// Relevant same-root Case history without retained inputs fails closed.
			for _, ref := range c.IncidentRefs {
				if ref == state.Association.IncidentRef {
					return false, ErrDetectiveUnavailable
				}
			}
			// A removed historical link cannot be classified from the current Case.
			return false, ErrDetectiveUnavailable
		}
		// No Case, native incident linkage or explicit Evidence is a standalone root;
		// it cannot later be substituted as Incident-bound criterion proof.
		if a.SessionPin != nil && a.SessionPin.Dispatch.CaseID != "" {
			return false, ErrDetectiveUnavailable
		}
	}
}
