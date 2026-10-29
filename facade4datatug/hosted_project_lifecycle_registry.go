package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
	"io"
	"reflect"
	"slices"
	"sort"
)

// Unsupported families prove EMPTY only. Groups find nested/orphan leaves.
// Session groups span all namespaces so owning descriptors can prove foreign
// targets while malformed, erased or unsupported histories remain unknown.
func hostedLifecycleCollections() []string {
	out := []string{"queries", "querySaveReceipts", "boards", "cards", "entities", "environments", projectAssetReceipts, projectMeaningsCollection,
		m.DetectiveChecksCollection, m.DetectiveValidatorsCollection, m.DetectiveQueryValidatorsCollection, m.DetectiveCasesCollection, m.DetectiveScenariosCollection, m.DetectiveRunsCollection, m.DetectiveProducedRunsCollection, m.DetectiveQuerySnapshotsCollection, m.DetectivePinnedQuerySnapshotsCollection, m.DetectiveQueryAcceptancesCollection, m.DetectiveRunAcceptancesCollection, m.DetectiveCaseEventsCollection, m.DetectiveCaseRunLinksCollection, m.DetectiveReceiptsCollection, m.DetectiveAuditCollection, m.DetectiveKnowledgeCollection, m.DetectiveAIProposalsCollection, m.DetectiveIncidentIntentsCollection, m.DetectiveIncidentRecordsCollection, m.DetectiveIncidentEventsCollection, m.DetectiveIncidentReceiptsCollection, m.DetectiveIncidentCountersCollection, sessionInputEvidenceCollection, nativeSemanticReceipts,
		m.WorkItemsCollection, m.WorkLinksCollection, m.WorkReceiptsCollection, m.WorkControlCollection, m.WorkActivityCollection, "workProposals", workWatchEvidenceCollection, workWatchReceiptsCollection, workLegacyMappings, workLegacyOriginals, WorkPostmortemRefsCollection,
		m.PostmortemReportsCollection, m.PostmortemRevisionsCollection, m.PostmortemPublicationsCollection, m.PostmortemLinksCollection, m.PostmortemCandidatesCollection, m.PostmortemSendsCollection,
		"postmortemProposals", "postmortemEvidence", "postmortemPromotions", "postmortemPromotionOutcomes", "postmortemPromotionRequests", "postmortemReconciliations", "postmortemApprovals", "postmortemEmailBudgets",
		"shippingSources", "shippingGenerations", "shippingRevisions", m.ShippingBlobCollection, "shippingActionReceipts", "shippingPublications", "shippingPublicationReceipts", "shippingEvidenceCapacity", shippingComponentInstallations, shippingComponentReceipts,
		watchSourceManifests, watchSourceBindings, watchEnrollmentSourceManifests, "watchRunnerEnrollments", "watchRunnerCapacity", watchChangesCollection, watchScopesCollection,
		"dt_watch_events", "dt_watch_definitions", "dt_watch_observations", "dt_watch_runs", "dt_watch_runners", "dt_watch_subscriptions", "dt_watch_inbox", "dt_watch_outbox", "dt_watch_audit", "dt_watch_operations", "dt_watch_telegram_links", "dt_watch_telegram_requests", "dt_watch_telegram_providers"}
	out = append(out, sessioncontext.Collections()...)
	sort.Strings(out)
	return slices.Compact(out)
}

type hostedLifecycleRow struct {
	key *record.Key
	raw map[string]any
}

func readHostedLifecycleGroup(ctx context.Context, tx dal.ReadTransaction, scope datatug.ProjectLifecycleScope, collection string, budget *projectUsageReadBudget) (out []hostedLifecycleRow, retErr error) {
	parent, _ := m.NewSharedProjectRecord(scope.SpaceID, scope.Project)
	private := m.NewDetectiveDocumentKey(scope.SpaceID, scope.Project, collection, "anchor").Parent()
	directPrivate := collection == projectAssetReceipts || collection == projectMeaningsCollection
	session := slices.Contains(sessioncontext.Collections(), collection)
	q := dal.From(dal.NewCollectionGroupRef(collection, "")).NewQuery().Limit(budget.Documents + 1).SelectIntoRecord(func() record.Record {
		return record.NewRecordWithData(record.NewIncompleteKey(collection, reflect.String, nil), new(map[string]any))
	})
	reader, err := tx.ExecuteQueryToRecordsReader(ctx, q)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err := reader.Close(); err != nil && retErr == nil {
			out = nil
			retErr = err
		}
	}()
	seen := map[string]bool{}
	out = []hostedLifecycleRow{}
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		row, err := reader.Next()
		if canceled := ctx.Err(); canceled != nil {
			return nil, canceled
		}
		if errors.Is(err, dal.ErrNoMoreRecords) || errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return nil, err
		}
		if budget.Documents == 0 || row == nil || row.Key() == nil || row.Key().Validate() != nil {
			return nil, datatug.ErrProjectUsageIncomplete
		}
		budget.Documents--
		key := row.Key()
		raw, ok := row.Data().(*map[string]any)
		cost := len(key.String()) + 128
		if !ok || raw == nil || *raw == nil || cost > budget.Bytes {
			return nil, datatug.ErrProjectUsageIncomplete
		}
		budget.Bytes -= cost
		if !chargeNeutralInventoryValue(reflect.ValueOf(*raw), &budget.Bytes, 0) {
			return nil, datatug.ErrProjectUsageIncomplete
		}
		if key.Collection() != collection || seen[key.String()] {
			return nil, datatug.ErrProjectUsageIncomplete
		}
		seen[key.String()] = true
		if collection == watchChangesCollection || collection == watchScopesCollection {
			owned := false
			for p := key.Parent(); p != nil; p = p.Parent() {
				if p.String() == watchGlobalRoot().String() {
					owned = true
					break
				}
			}
			if owned {
				if key.Parent() == nil || key.Parent().String() != watchGlobalRoot().String() {
					return nil, datatug.ErrProjectUsageIncomplete
				}
				matches, err := hostedLifecycleWatchMetadata(scope, key, *raw, collection)
				if err != nil {
					return nil, err
				}
				if matches {
					out = append(out, hostedLifecycleRow{key, *raw})
				}
				continue
			}
		}
		ours := session
		for p := key.Parent(); p != nil; p = p.Parent() {
			if p.String() == parent.Key().String() || p.String() == private.String() {
				ours = true
			}
			if session && p.Collection() == "sessionProjects" {
				ours = true
			}
		}
		if !ours {
			continue
		}
		if collection == "queries" || collection == "querySaveReceipts" || collection == "boards" || collection == "cards" || directPrivate {
			expectedParent := parent.Key()
			if directPrivate {
				expectedParent = private
			}
			if key.Parent() == nil || key.Parent().String() != expectedParent.String() {
				return nil, datatug.ErrProjectUsageIncomplete
			}
		}
		out = append(out, hostedLifecycleRow{key, *raw})
	}
}

// Global scheduler metadata carries typed scope identities but no query/check
// identity: ResourceID is a wakeup hash. Until its owning metadata-only contract
// is projected, matching retained rows make this family unknown.
func hostedLifecycleWatchMetadata(scope datatug.ProjectLifecycleScope, key *record.Key, raw map[string]any, collection string) (bool, error) {
	body, err := json.Marshal(raw)
	if err != nil {
		return false, datatug.ErrProjectUsageIncomplete
	}
	space, project := "", ""
	if collection == watchChangesCollection {
		var value WatchChange
		if strictAssetDecode(body, &value) != nil || value.ID != key.ID || len(value.ID) != 64 || !shippingHex(value.ID) || m.ValidateSharedProjectIdentifier(value.SpaceID) != nil || m.ValidateSharedProjectIdentifier(value.ProjectID) != nil || (value.Environment != "" && !detectiveID(value.Environment)) || !detectiveID(value.Kind) || value.ResourceID == "" || value.Revision == "" || value.CreatedAt.IsZero() || value.NotBefore.IsZero() || !slices.Contains([]string{"pending", "queued", "done"}, value.State) {
			return false, datatug.ErrProjectUsageIncomplete
		}
		space, project = value.SpaceID, value.ProjectID
	} else {
		var value watchActiveScope
		if strictAssetDecode(body, &value) != nil || m.ValidateSharedProjectIdentifier(value.SpaceID) != nil || m.ValidateSharedProjectIdentifier(value.ProjectID) != nil || !detectiveID(value.Environment) || value.Generation < 0 || key.ID != watchHash([]string{value.SpaceID, value.ProjectID}) {
			return false, datatug.ErrProjectUsageIncomplete
		}
		space, project = value.SpaceID, value.ProjectID
	}
	return space == scope.SpaceID && project == scope.Project, nil
}
