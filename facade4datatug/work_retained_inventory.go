package facade4datatug

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"reflect"
	"slices"
	"sort"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
)

// This is private source material for the owning usage projector, never an API
// response. It deliberately retains original typed evidence/activity payloads:
// opaque change strings, Watch hashes and external selectors are not project IDs.
// Incident/Postmortem stores, Work control/migration/Watch receipts and session
// context require separate inventories. There is no completeness certificate.
type retainedWorkInventory struct {
	Items         map[string]m.WorkItem
	Links         map[string]m.WorkLink
	Proposals     map[string]m.WorkProposal
	Receipts      map[string]workReceipt
	WatchEvidence map[string]m.WorkWatchEvidence
	Activity      map[string][]m.WorkActivity
}

type retainedWorkDocument struct {
	doc        m.DetectiveDocument
	parentItem string
}

// Unlike readProjectUsageDocuments, this owning reader admits only the exact
// WorkSubjects metadata produced by workUnit.put. The stricter shared reader is
// unchanged. All records, including inactive links/proposals and orphan activity,
// are read; listWorkRelated's visibility/index filters cannot prove retention.
func readRetainedWorkInventory(ctx context.Context, tx dal.ReadTransaction, scope datatug.ProjectLifecycleScope, budget *projectUsageReadBudget) (retainedWorkInventory, error) {
	empty := retainedWorkInventory{}
	if ctx == nil || tx == nil || !validHostedLifecycleScope(scope) || budget == nil || budget.Documents < 0 || budget.Documents > 10000 || budget.Bytes < 0 || budget.Bytes > 16<<20 {
		return empty, datatug.ErrProjectUsageIncomplete
	}
	documents := []retainedWorkDocument{}
	for _, collection := range []string{m.WorkItemsCollection, m.WorkLinksCollection, "workProposals", m.WorkReceiptsCollection, workWatchEvidenceCollection, m.WorkActivityCollection} {
		rows, err := readRetainedWorkCollection(ctx, tx, scope, collection, budget)
		if err != nil {
			return empty, err
		}
		documents = append(documents, rows...)
	}
	return projectRetainedWorkDocuments(ctx, scope, documents)
}

// This typed projection boundary preserves every unsupported/malformed source
// refusal independently of the closed physical collection scanner above.
func projectRetainedWorkDocuments(ctx context.Context, scope datatug.ProjectLifecycleScope, documents []retainedWorkDocument) (retainedWorkInventory, error) {
	empty := retainedWorkInventory{}
	out := retainedWorkInventory{Items: map[string]m.WorkItem{}, Links: map[string]m.WorkLink{}, Proposals: map[string]m.WorkProposal{}, Receipts: map[string]workReceipt{}, WatchEvidence: map[string]m.WorkWatchEvidence{}, Activity: map[string][]m.WorkActivity{}}
	unknown := func() (retainedWorkInventory, error) { return empty, datatug.ErrProjectUsageIncomplete }
	for _, row := range documents {
		if err := ctx.Err(); err != nil {
			return empty, err
		}
		d := row.doc
		expected := []string(nil)
		switch d.Kind {
		case m.WorkItemsCollection:
			var v m.WorkItem
			if strictAssetDecode(d.Payload, &v) != nil || v.ID != d.ID || v.SpaceID != scope.SpaceID || v.ProjectID != scope.Project || v.Version != d.Revision || !detectiveID(v.ContextSessionID) || v.Lifecycle == "" || v.Lifecycle != m.WorkLifecycle(v.Type, v.Status) {
				return unknown()
			}
			out.Items[v.ID] = v
		case m.WorkLinksCollection:
			var v m.WorkLink
			if strictAssetDecode(d.Payload, &v) != nil || v.ID != d.ID || !detectiveID(v.SourceID) || !detectiveID(v.Target.ID) || v.ID != m.WorkLinkID(v.SourceID, v.Relation, v.Target) {
				return unknown()
			}
			if !slices.Contains([]string{"parent", "related", "blocks", "duplicates", "reference"}, v.Relation) {
				return unknown()
			}
			if v.Target.Kind == "work" {
				if v.Relation == "reference" || v.Target.StoreID != "" || v.Target.ProjectID != "" || v.Target.Folder != "" || v.Target.Environment != "" {
					return unknown()
				}
			} else {
				if v.Relation != "reference" || v.Target.StoreID != m.FirestoreStoreID || v.Target.ProjectID != scope.Project || !slices.Contains([]string{"query", "check", "watch"}, v.Target.Kind) {
					return unknown()
				}
				if v.Target.Kind == "query" {
					if validSharedQueryLocation(v.Target.Folder, v.Target.ID) != nil {
						return unknown()
					}
				} else if v.Target.Folder != "" {
					return unknown()
				}
				if v.Target.Kind == "watch" && m.ValidateSharedProjectIdentifier(v.Target.Environment) != nil {
					return unknown()
				}
			}
			if !v.Deleted {
				expected = []string{v.SourceID}
				if v.Target.Kind == "work" {
					expected = append(expected, v.Target.ID)
				} else {
					expected = append(expected, workArtifactSubject(v.Target))
				}
			}
			out.Links[v.ID] = v
		case "workProposals":
			var v m.WorkProposal
			if strictAssetDecode(d.Payload, &v) != nil || v.ID != d.ID || !detectiveID(v.SourceID) || !detectiveID(v.TargetID) || v.SourceID == v.TargetID || v.SourceVersion < 1 || v.TargetVersion < 1 || v.SourceSessionVersion < 1 || v.TargetSessionVersion < 1 || len(v.Selection) == 0 || len(v.Selection) > 400 || !slices.Contains([]string{"proposed", "accepted", "cancelled", "rejected"}, v.State) {
				return unknown()
			}
			seen := map[string]bool{}
			for _, ref := range v.Selection {
				if !detectiveID(ref.EntryID) || !detectiveID(ref.RevisionID) || seen[ref.EntryID] {
					return unknown()
				}
				seen[ref.EntryID] = true
			}
			if v.State == "proposed" {
				expected = []string{v.SourceID, v.TargetID}
			}
			out.Proposals[v.ID] = v
		case m.WorkReceiptsCollection:
			var v workReceipt
			if d.Revision != 1 || strictAssetDecode(d.Payload, &v) != nil || v.Actor == "" || !detectiveID(v.Operation) || v.Digest == "" || d.ID != workHash([]string{v.Actor, v.Operation}) || !detectiveID(v.ItemID) || v.Version < 1 {
				return unknown()
			}
			out.Receipts[d.ID] = v
			digest, err := hex.DecodeString(v.Digest)
			if err != nil || len(digest) != 32 || hex.EncodeToString(digest) != v.Digest || v.ExecutionSessionID != "" && !detectiveID(v.ExecutionSessionID) {
				return unknown()
			}
		case workWatchEvidenceCollection:
			var v m.WorkWatchEvidence
			// Native Watch scope can differ from operational Work scope. Preserve
			// its original selector; the owning provider resolves its authority.
			if d.Revision != 1 || strictAssetDecode(d.Payload, &v) != nil || v.ID != d.ID || !detectiveID(v.ItemID) || !detectiveID(v.WatchID) || v.Event.WatchID != v.WatchID || !detectiveID(v.Event.Namespace) || !detectiveID(v.Event.Project) || !detectiveID(v.Event.ID) || !detectiveID(v.Event.RunID) || !detectiveID(v.Event.Environment) || !detectiveID(v.Event.CheckID) {
				return unknown()
			}
			expected = []string{v.ItemID}
			seen := map[string]bool{}
			for _, id := range v.ContextEntryIDs {
				if !detectiveID(id) || seen[id] {
					return unknown()
				}
				seen[id] = true
			}
			out.WatchEvidence[v.ID] = v
		case m.WorkActivityCollection:
			var v m.WorkActivity
			if d.Revision != 1 || strictAssetDecode(d.Payload, &v) != nil || v.ItemID != row.parentItem || !detectiveID(v.ID) || v.Version < 1 || d.ID != fmt.Sprintf("%020d", int64(math.MaxInt64)-v.Version) || v.At.IsZero() || !sameStoredInstant(v.At, d.UpdatedAt) {
				return unknown()
			}
			out.Activity[v.ItemID] = append(out.Activity[v.ItemID], v)
		default:
			return unknown()
		}
		if d.WorkItemID != "" || !slices.Equal(d.WorkSubjects, expected) {
			return unknown()
		}
	}
	for _, v := range out.Items {
		if v.ParentID != "" {
			if _, ok := out.Items[v.ParentID]; !ok {
				return unknown()
			}
		}
	}
	for _, v := range out.Links {
		if _, ok := out.Items[v.SourceID]; !ok {
			return unknown()
		}
		if v.Target.Kind == "work" {
			if _, ok := out.Items[v.Target.ID]; !ok {
				return unknown()
			}
		}
	}
	for _, v := range out.Proposals {
		a, aOK := out.Items[v.SourceID]
		b, bOK := out.Items[v.TargetID]
		if !aOK || !bOK || v.SourceVersion > a.Version || v.TargetVersion > b.Version {
			return unknown()
		}
	}
	for _, v := range out.Receipts {
		item, ok := out.Items[v.ItemID]
		if !ok || v.Version > item.Version {
			return unknown()
		}
	}
	for _, v := range out.WatchEvidence {
		if _, ok := out.Items[v.ItemID]; !ok {
			return unknown()
		}
	}
	for id, events := range out.Activity {
		item, ok := out.Items[id]
		if !ok {
			return unknown()
		}
		for _, event := range events {
			if event.Version > item.Version {
				return unknown()
			}
		}
		sort.Slice(events, func(i, j int) bool { return events[i].Version > events[j].Version })
	}
	if err := ctx.Err(); err != nil {
		return empty, err
	}
	return out, nil
}

func readRetainedWorkCollection(ctx context.Context, tx dal.ReadTransaction, scope datatug.ProjectLifecycleScope, collection string, budget *projectUsageReadBudget) (out []retainedWorkDocument, retErr error) {
	parent := m.NewDetectiveDocumentKey(scope.SpaceID, scope.Project, collection, "anchor").Parent()
	// Activity is nested below Work items; a group scan also finds orphaned
	// subcollections whose parent item no longer exists. Foreign rows are charged
	// as neutral database values before their physical ancestry is inspected.
	group := collection == m.WorkActivityCollection
	builder := dal.From(dal.NewCollectionRef(collection, "", parent)).NewQuery()
	if group {
		builder = dal.From(dal.NewCollectionGroupRef(collection, "")).NewQuery()
	}
	query := builder.Limit(budget.Documents + 1).SelectIntoRecord(func() record.Record {
		return record.NewRecordWithData(record.NewIncompleteKey(collection, reflect.String, nil), new(map[string]any))
	})
	reader, err := tx.ExecuteQueryToRecordsReader(ctx, query)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err := reader.Close(); err != nil && retErr == nil {
			out, retErr = nil, err
		}
	}()
	seen := map[string]bool{}
	out = []retainedWorkDocument{}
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
		ours := false
		for p := key.Parent(); p != nil; p = p.Parent() {
			if p.String() == parent.String() {
				ours = true
				break
			}
		}
		if group && !ours {
			continue
		}
		if key.Collection() != collection || key.Parent() == nil || !ours || seen[key.String()] {
			return nil, datatug.ErrProjectUsageIncomplete
		}
		seen[key.String()] = true
		parentItem := ""
		if group {
			p := key.Parent()
			itemID, ok := p.ID.(string)
			if !ok || !detectiveID(itemID) || p.Collection() != m.WorkItemsCollection || p.Parent() == nil || p.Parent().String() != parent.String() {
				return nil, datatug.ErrProjectUsageIncomplete
			}
			parentItem = itemID
		} else if key.Parent().String() != parent.String() {
			return nil, datatug.ErrProjectUsageIncomplete
		}
		id, ok := key.ID.(string)
		body, err := json.Marshal(*raw)
		var d m.DetectiveDocument
		if !ok || err != nil || strictAssetDecode(body, &d) != nil || d.Validate(scope.SpaceID, scope.Project, collection, id) != nil {
			return nil, datatug.ErrProjectUsageIncomplete
		}
		out = append(out, retainedWorkDocument{d, parentItem})
	}
}
