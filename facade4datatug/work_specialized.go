package facade4datatug

import (
	"context"
	"encoding/json"
	"github.com/dal-go/record"
	"slices"
	"strings"
	"time"

	"github.com/dal-go/dalgo/dal"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/incidents"
)

func stripWorkMetadata(kind string, raw []byte) ([]byte, error) {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || fields == nil {
		return nil, ErrDetectiveInvalid
	}
	switch kind {
	case m.DetectiveCasesCollection:
		for _, key := range []string{"title", "status", "createdAt", "updatedAt", "closureReason"} {
			delete(fields, key)
		}
	case m.DetectiveIncidentRecordsCollection:
		for _, key := range []string{"title", "description", "status", "outcome"} {
			delete(fields, key)
		}
	default:
		return nil, ErrDetectiveInvalid
	}
	return json.Marshal(fields)
}

// Hydration is a read projection. Specialised stores cannot become a second
// mutable authority for Work title/status/closure metadata.
func hydrateWorkDocument(ctx context.Context, tx dal.ReadTransaction, doc *m.DetectiveDocument) error {
	if doc.WorkItemID == "" {
		return nil
	}
	w, e := readWork(ctx, tx, doc.SpaceID, doc.ProjectID, doc.WorkItemID)
	if e != nil {
		return e
	}
	var fields map[string]any
	if json.Unmarshal(doc.Payload, &fields) != nil || fields == nil {
		return ErrDetectiveUnavailable
	}
	fields["title"] = w.Title
	fields["status"] = w.Status
	fields["workItemId"] = w.ID
	switch doc.Kind {
	case m.DetectiveCasesCollection:
		if w.Type != "case" || w.Case == nil || w.Case.LegacyCaseID != doc.ID {
			return ErrDetectiveUnavailable
		}
		var legacy detective.Case
		if json.Unmarshal(doc.Payload, &legacy) != nil {
			return ErrDetectiveUnavailable
		}
		refs, err := workCaseIncidentRefs(ctx, tx, w, legacy.IncidentRefs)
		if err != nil {
			return err
		}
		fields["incidentRefs"] = refs
		fields["createdAt"] = w.CreatedAt
		fields["updatedAt"] = w.UpdatedAt
		fields["closureReason"] = ""
		if w.Closure != nil {
			fields["closureReason"] = w.Closure.Summary
		}
	case m.DetectiveIncidentRecordsCollection:
		if w.Type != "incident" || w.Incident == nil || w.Incident.LegacyRef == nil || w.Incident.LegacyRef.IncidentID != doc.ID {
			return ErrDetectiveUnavailable
		}
		fields["description"] = w.Description
		fields["outcome"] = ""
		if w.Closure != nil {
			fields["outcome"] = w.Closure.Outcome
		}
	default:
		return ErrDetectiveUnavailable
	}
	doc.Payload, e = json.Marshal(fields)
	return e
}

func (u *workUnit) putExtension(ctx context.Context, kind, id, workID string, revision int64, value any) error {
	r, d, e := readDetectiveDocument(ctx, u.tx, u.space, u.project, kind, id)
	if e != nil {
		return e
	}
	if d.WorkItemID != "" && d.WorkItemID != workID {
		return ErrDetectiveConflict
	}
	d.WorkItemID = workID
	if e = prepareDetectiveDocument(d, u.space, u.project, kind, id, revision, value, u.at, time.Time{}); e != nil {
		return e
	}
	u.writes = append(u.writes, workWrite{r})
	return nil
}

func (s *WorkService) specializedMutation(ctx context.Context, u *workUnit, actor string, item *m.WorkItem, r m.WorkAction) error {
	if r.Action == "create" && item.Type == "case" {
		c, _, e := detective.CreateCase(detective.Case{ID: item.ID, Title: item.Title}, actor, u.at)
		if e != nil {
			return e
		}
		item.Case.LegacyCaseID = c.ID
		c.WorkItemID = item.ID
		return u.putExtension(ctx, m.DetectiveCasesCollection, c.ID, item.ID, c.Version, c)
	}
	if item.Type != "incident" {
		return nil
	}
	if r.Action == "create" {
		scope := hostedIncidentScope{actor: actor, space: u.space, project: u.project, environment: item.Incident.Environment}
		store, e := NewHostedIncidentStore(s.project, "firestore")
		if e != nil {
			return e
		}
		ref := incidents.IncidentRef{StoreID: store.scopedStoreID(scope), IncidentID: "WI-" + strings.TrimPrefix(item.ID, "w-")}
		item.Incident.LegacyRef = &ref
		who := incidents.Actor{Kind: incidents.ActorHuman, ID: actor, Via: incidents.ActorViaWeb}
		// This payload contains only strings, typed structs and slices; none
		// implement MarshalJSON. Domain validation remains in Fold below.
		payload, _ := json.Marshal(incidents.CreatedPayload{UID: item.ID, Title: item.Title, Description: item.Description, Projects: []incidents.ProjectRef{store.projectRef(scope)}, Reporter: who})
		event := incidents.Event{ID: r.OperationID, Seq: 1, At: u.at, VisibleAt: u.at, Incident: ref, Actor: who, Type: incidents.EventIncidentCreated, Assertion: incidents.Assertion{Kind: incidents.AssertionClaim}, Payload: payload}
		projection, e := incidents.Fold([]incidents.Event{event}, nil)
		if e != nil {
			return e
		}
		if e = u.put(ctx, m.DetectiveIncidentEventsCollection, hostedIncidentEventID(ref.IncidentID, 1), 1, event); e != nil {
			return e
		}
		return u.putExtension(ctx, m.DetectiveIncidentRecordsCollection, ref.IncidentID, item.ID, 1, projection)
	}
	if r.Action != "transition" {
		return nil
	}
	return s.transitionWorkIncident(ctx, u, actor, item, r)
}

func (s *WorkService) transitionWorkIncident(ctx context.Context, u *workUnit, actor string, item *m.WorkItem, r m.WorkAction) error {
	if item.Incident.LegacyRef == nil {
		return ErrDetectiveUnavailable
	}
	ref := *item.Incident.LegacyRef
	_, doc, e := readDetectiveDocument(ctx, u.tx, u.space, u.project, m.DetectiveIncidentRecordsCollection, ref.IncidentID)
	if e != nil {
		return e
	}
	var current incidents.Incident
	if json.Unmarshal(doc.Payload, &current) != nil || current.LastSeq == 0 || current.LastSeq > hostedIncidentMaxEvents-2 {
		return ErrDetectiveUnavailable
	}
	events := make([]incidents.Event, 0, current.LastSeq+2)
	for seq := uint64(1); seq <= current.LastSeq; seq++ {
		var event incidents.Event
		if e = readDetectiveTyped(ctx, u.tx, u.space, u.project, m.DetectiveIncidentEventsCollection, hostedIncidentEventID(ref.IncidentID, seq), &event); e != nil {
			return e
		}
		events = append(events, event)
	}
	who := incidents.Actor{Kind: incidents.ActorHuman, ID: actor, Via: incidents.ActorViaWeb}
	appendEvent := func(kind incidents.EventType, payload any, suffix string) error {
		// Closed local call sites pass only ReopenedPayload, StatusPayload or
		// OutcomePayload (strings and integers, with no MarshalJSON methods).
		b, _ := json.Marshal(payload)
		event := incidents.Event{ID: "we_" + workHash([]string{actor, r.OperationID, item.ID, suffix}), Seq: uint64(len(events) + 1), At: u.at, VisibleAt: u.at, Incident: ref, Actor: who, Type: kind, Assertion: incidents.Assertion{Kind: incidents.AssertionClaim}, Payload: b}
		events = append(events, event)
		return u.put(ctx, m.DetectiveIncidentEventsCollection, hostedIncidentEventID(ref.IncidentID, event.Seq), 1, event)
	}
	if r.Status == "investigating" && (current.Status == incidents.StatusResolved || current.Status == incidents.StatusWatching || current.Status == incidents.StatusClosed) {
		e = appendEvent(incidents.EventIncidentReopened, incidents.ReopenedPayload{Reason: r.Summary, ExpectedResolutionEpoch: current.ResolutionEpoch}, "-reopen")
	} else {
		if r.Status == "resolved" && current.ResolutionCriterion != nil && current.Resolution == nil {
			return m.ErrWorkTransition
		}
		if r.Status == "watching" || r.Status == "closed" {
			if current.Outcome == "" && current.Resolution != nil {
				// Historical verified resolution v0 did not record an outcome.
				// Admit only the verified result and append a new event; never
				// rewrite retained proof or fabricate an imported outcome.
				if r.Outcome != string(incidents.OutcomeResolved) {
					return m.ErrWorkTransition
				}
				if e = appendEvent(incidents.EventIncidentOutcome, incidents.OutcomePayload{Outcome: incidents.OutcomeResolved}, "-outcome"); e != nil {
					return e
				}
			} else if string(current.Outcome) != r.Outcome {
				return m.ErrWorkTransition
			}
		}
		e = appendEvent(incidents.EventIncidentStatus, incidents.StatusPayload{Status: incidents.Status(r.Status), LifecycleVersion: 1}, "-status")
		if e == nil && r.Status == "resolved" && current.Outcome == "" {
			e = appendEvent(incidents.EventIncidentOutcome, incidents.OutcomePayload{Outcome: incidents.Outcome(r.Outcome)}, "-outcome")
		}
	}
	if e != nil {
		return e
	}
	projection, e := incidents.Fold(events, nil)
	if e != nil {
		return e
	}
	// Fold verified the contiguous event sequence; its revision equals this
	// bounded event count, avoiding an unchecked unsigned-to-signed conversion.
	return u.putExtension(ctx, m.DetectiveIncidentRecordsCollection, ref.IncidentID, item.ID, int64(len(events)), projection)
}

// authorizeLegacyWorkMutation joins legacy admission to the canonical authority.
// The migration fence is read even for unmarked records, so a concurrent first
// migration batch invalidates the old writer before it can commit.
func authorizeLegacyWorkMutation(ctx context.Context, tx dal.ReadTransaction, project *SharedProjectService, actor, space, projectID, kind, id string, ownerOnly bool) (*m.WorkItem, error) {
	item, err := workLegacyAuthority(ctx, tx, space, projectID, kind, id)
	if err != nil || item == nil {
		return item, err
	}
	access, err := project.readSharedProjectQueryAccess(ctx, tx, actor, space, projectID, true)
	if err != nil {
		return nil, err
	}
	allowed := item.Participant(actor)
	if ownerOnly {
		allowed = item.OwnerID == actor
	}
	if !access.CanManageAssignments && !allowed {
		return nil, ErrDetectiveUnauthorized
	}
	if item.Lifecycle == "archived" {
		return nil, ErrDetectiveConflict
	}
	return item, nil
}

// Work links are authoritative for mapped incidents. Unmapped historical refs
// remain visible, but materializing a legacy response cannot resurrect an edge
// that was removed through Work.
func workCaseIncidentRefs(ctx context.Context, tx dal.ReadTransaction, item m.WorkItem, legacy []string) ([]string, error) {
	refs := []string{}
	add := func(ref string) {
		if !slices.Contains(refs, ref) {
			refs = append(refs, ref)
		}
	}
	for _, value := range legacy {
		ref, err := incidents.ParseIncidentRef(value)
		if err != nil {
			add(value)
			continue
		}
		r, d := m.NewDetectiveDocumentRecord(item.SpaceID, item.ProjectID, m.DetectiveIncidentRecordsCollection, ref.IncidentID)
		if err = tx.Get(ctx, r); err != nil && !record.IsNotFound(err) {
			return nil, err
		}
		mapped := false
		if r.Exists() && d.WorkItemID != "" {
			target, e := readWork(ctx, tx, item.SpaceID, item.ProjectID, d.WorkItemID)
			if e != nil {
				return nil, e
			}
			mapped = target.Incident != nil && target.Incident.LegacyRef != nil && *target.Incident.LegacyRef == ref
		}
		if !mapped {
			add(value)
		}
	}
	err := listWorkRelated(ctx, tx, item.SpaceID, item.ProjectID, m.WorkLinksCollection, item.ID, 201, func(raw []byte) error {
		var link m.WorkLink
		if json.Unmarshal(raw, &link) != nil {
			return ErrDetectiveUnavailable
		}
		if link.Deleted || link.Target.Kind != "work" || (link.Relation != "parent" && link.Relation != "related") {
			return nil
		}
		targetID := link.Target.ID
		if targetID == item.ID {
			targetID = link.SourceID
		} else if link.SourceID != item.ID {
			return ErrDetectiveUnavailable
		}
		target, err := readWork(ctx, tx, item.SpaceID, item.ProjectID, targetID)
		if err != nil {
			return err
		}
		if target.Type == "incident" && target.Incident != nil && target.Incident.LegacyRef != nil {
			add(target.Incident.LegacyRef.String())
		}
		return nil
	})
	slices.Sort(refs)
	return refs, err
}

// prepareWorkResolve stages the shared half of an explicit, native verified
// resolution. Native proof verifies the machine criterion; independent manual
// Work criteria require explicit caller acceptance. The ordinary Work edge
// still requires recovering -> resolved. All staging reads
// precede both the Incident stream writes and these canonical writes.
func prepareWorkResolve(ctx context.Context, tx dal.ReadwriteTransaction, scope hostedIncidentScope, item m.WorkItem, request HostedIncidentAction, at time.Time) (*workUnit, error) {
	before := item
	if err := item.Transition("resolved", request.HumanNote, "resolved", scope.actor, request.CriteriaAccepted, at); err != nil {
		return nil, ErrDetectiveConflict
	}
	item.Version++
	item.UpdatedAt = at
	u := &workUnit{tx: tx, space: scope.space, project: scope.project, at: at}
	if err := u.prepareReferences(ctx, scope.actor); err != nil {
		return nil, err
	}
	if err := u.put(ctx, m.WorkItemsCollection, item.ID, item.Version, item); err != nil {
		return nil, err
	}
	id := workHash([]string{scope.actor, request.OperationID, "native-resolve"})
	activity := m.WorkActivity{ID: id, ItemID: item.ID, Version: item.Version, ActorID: scope.actor, Action: "transition", Fields: []string{"status", "closure"}, Summary: request.HumanNote, Outcome: "resolved", Changes: workChanges(before, item), At: at}
	if err := u.put(ctx, m.WorkActivityCollection, id, 1, activity); err != nil {
		return nil, err
	}
	return u, nil
}
