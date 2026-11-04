package facade4datatug

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"sort"

	"github.com/dal-go/dalgo/dal"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
)

const workWatchEvidenceCollection = "workWatchEvidence"
const workWatchReceiptsCollection = "workWatchReceipts"

func (s *WorkService) watchAdmission(ctx context.Context, actor, space, project string) error {
	if s == nil || detectiveScope(actor, space, project) != nil {
		return ErrDetectiveInvalid
	}
	return s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		_, e := s.access(ctx, tx, actor, space, project)
		return e
	})
}
func watchDefinition(remote workWatchRemote, id string) (m.WorkWatchDefinition, error) {
	for _, d := range remote.definitions {
		if d.ID == id {
			return d, nil
		}
	}
	return m.WorkWatchDefinition{}, ErrWorkNotFound
}
func watchPreview(event workWatchNativeEvent, binding WorkWatchBinding, envs []m.WorkEnvironment) (m.WorkWatchContextPreview, WorkWatchCheckMapping, error) {
	out := m.WorkWatchContextPreview{EventID: event.ID, Entries: []m.WorkWatchContextEntry{}, Omitted: []string{}}
	mapping, ok := binding.check(event.CheckID, event.CheckVersion)
	if !ok {
		return out, mapping, ErrDetectiveUnavailable
	}
	out.Scope = mapping.Scope
	var environment *m.WorkEnvironment
	for i := range envs {
		if envs[i].EnvironmentID == mapping.Scope.EnvironmentID && envs[i].IdentityDomain == mapping.Scope.IdentityDomain {
			environment = &envs[i]
		}
	}
	if environment == nil {
		return out, mapping, ErrDetectiveUnauthorized
	}
	names := make([]string, 0, len(event.Inputs))
	for name := range event.Inputs {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		input := event.Inputs[name]
		var allowed *WorkWatchInputMapping
		for i := range mapping.Inputs {
			if mapping.Inputs[i].Name == name {
				allowed = &mapping.Inputs[i]
			}
		}
		var subject *m.WorkSubject
		if allowed != nil {
			for i := range environment.Subjects {
				if environment.Subjects[i].ID == allowed.SubjectID {
					subject = &environment.Subjects[i]
				}
			}
		}
		// Only exact configured scalar subjects are shared. Sets/ranges/raw rows
		// require a future explicit, bounded import contract; no inferred mappings.
		if allowed == nil || subject == nil || subject.Shape != "scalar" || subject.Type != allowed.Type || input.Validate() != nil || input.Scalar == nil || string(input.Scalar.Type) != allowed.Type {
			out.Omitted = append(out.Omitted, name)
			continue
		}
		encoded, _ := json.Marshal(input.Scalar)
		if len(encoded) > 4096 {
			out.Omitted = append(out.Omitted, name)
			continue
		}
		scalar := *input.Scalar
		out.Entries = append(out.Entries, m.WorkWatchContextEntry{Name: name, Label: subject.Label, SubjectID: subject.ID, Subject: subject.Subject, Type: subject.Type, Value: sessioncontext.ValueEnvelope{SchemaVersion: 1, Kind: "scalar", Scalar: &scalar}})
	}
	return out, mapping, nil
}

func (s *WorkService) WatchEvents(ctx context.Context, actor, space, project, watchID string) (m.WorkWatchView, error) {
	out := m.WorkWatchView{Watches: []m.WorkWatchDefinition{}, Events: []m.WorkWatchEvent{}, LinkedItems: []m.WorkItem{}, Contexts: []m.WorkWatchContextPreview{}, Notifications: []m.WorkWatchNotification{}, Deliveries: []m.WorkWatchDelivery{}}
	if watchID != "" && !detectiveID(watchID) {
		return out, ErrDetectiveInvalid
	}
	if e := s.watchAdmission(ctx, actor, space, project); e != nil {
		return out, e
	}
	remote, e := s.watchRemote(ctx, actor, space, project, watchID, "")
	if e != nil {
		return out, e
	}
	envs, e := s.environments(ctx, actor, space, project)
	if e != nil {
		return out, e
	}
	out.Environments = envs
	out.Watches = remote.definitions
	for i := range out.Watches {
		if mapping, ok := remote.binding.check(out.Watches[i].CheckID, out.Watches[i].CheckVersion); ok {
			out.Watches[i].WorkCheckID = mapping.WorkCheckID
		}
	}
	for _, event := range remote.events {
		preview, _, e := watchPreview(event, remote.binding, envs)
		if e != nil {
			preview = m.WorkWatchContextPreview{EventID: event.ID, Entries: []m.WorkWatchContextEntry{}, Omitted: []string{"Context mapping unavailable"}}
		}
		definition, _ := watchDefinition(remote, event.WatchID)
		preview.RequiresSharing = definition.Visibility == "personal" || event.Visibility == "personal"
		out.Events = append(out.Events, event.WorkWatchEvent)
		out.Contexts = append(out.Contexts, preview)
	}
	var status struct {
		Observations []struct {
			WatchID string `json:"watchId"`
			m.WorkWatchObservation
		} `json:"observations"`
	}
	if e = s.watchGet(ctx, remote.binding, remote.actor, "status", nil, &status); e != nil {
		return out, e
	}
	for i := range out.Watches {
		for _, o := range status.Observations {
			if o.WatchID == out.Watches[i].ID {
				copy := o.WorkWatchObservation
				out.Watches[i].Observation = &copy
			}
		}
	}
	var inbox struct {
		Notifications []m.WorkWatchNotification `json:"notifications"`
	}
	if e = s.watchGet(ctx, remote.binding, remote.actor, "inbox", nil, &inbox); e != nil {
		return out, e
	}
	for _, n := range inbox.Notifications {
		if watchID == "" || n.WatchID == watchID {
			out.Notifications = append(out.Notifications, n)
		}
	}
	for _, d := range out.Watches {
		var deliveries struct {
			Deliveries []m.WorkWatchDelivery `json:"deliveries"`
		}
		if e = s.watchGet(ctx, remote.binding, remote.actor, "deliveries", url.Values{"watchId": {d.ID}}, &deliveries); e != nil {
			return out, e
		}
		for _, delivery := range deliveries.Deliveries {
			if delivery.WatchID == d.ID {
				out.Deliveries = append(out.Deliveries, delivery)
			}
		}
	}
	e = s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		a, e := s.access(ctx, tx, actor, space, project)
		if e != nil {
			return e
		}
		s.applyWriteCapability(ctx, tx, &a)
		out.Capabilities = a.capabilities(actor, nil)
		out.Members = a.members
		seen := map[string]bool{}
		for _, d := range out.Watches {
			if e = collectWatchLinkedItems(ctx, tx, space, project, d.ID, remote.binding, seen, &out.LinkedItems); e != nil {
				return e
			}
		}
		return nil
	})
	return out, e
}

type workWatchCorrelation struct{ ItemID, Key string }
type workWatchReceipt struct{ Actor, Operation, Digest, ItemID string }

func validateWatchAction(r m.WorkWatchAction) error {
	if detectiveScope("request", r.SpaceID, r.ProjectID) != nil || !detectiveID(r.OperationID) || !detectiveID(r.WatchID) || r.EventID != "" && !detectiveID(r.EventID) {
		return ErrDetectiveInvalid
	}
	switch r.Action {
	case "create":
		// A postmortem requires a parent Incident/Case and initialised payload,
		// which the Watch handoff does not supply. WorkDraft.Validate accepts the
		// type, so reject it here before any coordinator/remote admission.
		if r.Draft == nil || r.Draft.Validate() != nil || r.Draft.Type == "postmortem" || r.ItemID != "" || r.ExpectedVersion != 0 || r.EventID == "" {
			return ErrDetectiveInvalid
		}
	case "link":
		if r.Draft != nil || !detectiveID(r.ItemID) || r.ExpectedVersion < 1 || r.EventID == "" {
			return ErrDetectiveInvalid
		}
	case "sync":
		if r.Draft != nil || !detectiveID(r.ItemID) || r.ExpectedVersion < 1 || r.EventID != "" {
			return ErrDetectiveInvalid
		}
	default:
		return ErrDetectiveInvalid
	}
	return nil
}

// WatchAction accepts only immutable event identities and editable work fields.
// Remote reads happen before the local transaction; local Work/context/links/
// receipts/history commit together. Retried transactions never call the network.
func (s *WorkService) WatchAction(ctx context.Context, actor string, r m.WorkWatchAction) (m.WorkDetail, error) {
	var out m.WorkDetail
	if e := validateWatchAction(r); e != nil {
		return out, e
	}
	if e := s.watchAdmission(ctx, actor, r.SpaceID, r.ProjectID); e != nil {
		return out, e
	}
	if id, found, e := s.watchOperationReplay(ctx, actor, r); e != nil {
		return out, e
	} else if found {
		return s.Get(ctx, actor, r.SpaceID, r.ProjectID, id)
	}
	remote, e := s.watchRemote(ctx, actor, r.SpaceID, r.ProjectID, r.WatchID, r.EventID)
	var definition m.WorkWatchDefinition
	if e == nil {
		definition, e = watchDefinition(remote, r.WatchID)
	}
	if e != nil {
		return out, e
	}
	if definition.Lifecycle != "enabled" && definition.Lifecycle != "completed" {
		return out, ErrDetectiveConflict
	}
	if definition.Visibility == "personal" && (!r.SharePersonal || definition.Owner != remote.actor.ActorID) {
		return out, ErrDetectiveUnauthorized
	}
	envs, e := s.environments(ctx, actor, r.SpaceID, r.ProjectID)
	if e != nil {
		return out, e
	}
	previews := map[string]m.WorkWatchContextPreview{}
	mappings := map[string]WorkWatchCheckMapping{}
	for _, event := range remote.events {
		if event.WatchID != r.WatchID || event.DefinitionVersion > definition.Version {
			return out, ErrDetectiveConflict
		}
		if event.Visibility == "personal" && (!r.SharePersonal || event.Owner != remote.actor.ActorID) {
			return out, ErrDetectiveUnauthorized
		}
		preview, mapping, e := watchPreview(event, remote.binding, envs)
		if e != nil {
			return out, e
		}
		previews[event.ID], mappings[event.ID] = preview, mapping
	}
	if r.Action == "create" && (len(remote.events) != 1 || remote.events[0].Kind != "trigger" && r.Draft.Type == "incident") {
		return out, ErrDetectiveInvalid
	}
	digest := workHash(r)
	receiptID := "watch-op-" + workHash([]string{actor, r.OperationID})
	id := r.ItemID
	correlationKey := ""
	if r.Action == "create" {
		correlationKey = workHash([]string{remote.binding.ID, remote.binding.Namespace, remote.binding.CoordinatorProject, remote.binding.Environment, r.WatchID, r.EventID, r.Draft.Type})
		id = "w-" + correlationKey[:32]
	}
	e = s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		a, e := s.access(ctx, tx, actor, r.SpaceID, r.ProjectID)
		if e != nil {
			return e
		}
		if e = s.project.verifyQueryProjectWriteService(ctx, tx, a.access, s.project.now().UTC()); e != nil {
			return e
		}
		if e = watchProjectBinding(ctx, tx, remote.binding); e != nil {
			return e
		}
		if !a.access.CanSave {
			return ErrDetectiveUnauthorized
		}
		receiptRecord, receiptData, e := readDetectiveDocument(ctx, tx, r.SpaceID, r.ProjectID, workWatchReceiptsCollection, receiptID)
		if e != nil {
			return e
		}
		replay := false
		if receiptRecord.Exists() {
			var old workWatchReceipt
			if json.Unmarshal(receiptData.Payload, &old) != nil || old.Actor != actor || old.Operation != r.OperationID || old.Digest != digest {
				return ErrDetectiveConflict
			}
			id = old.ItemID
			replay = true
		}
		correlated := false
		if correlationKey != "" {
			cr, cd, e := readDetectiveDocument(ctx, tx, r.SpaceID, r.ProjectID, workWatchReceiptsCollection, "create-"+correlationKey)
			if e != nil {
				return e
			}
			if cr.Exists() {
				var old workWatchCorrelation
				if json.Unmarshal(cd.Payload, &old) != nil || old.Key != correlationKey {
					return ErrDetectiveUnavailable
				}
				id = old.ItemID
				correlated = true
			}
		}
		at := dal.NormalizeTime(s.project.now().UTC())
		u := &workUnit{tx: tx, space: r.SpaceID, project: r.ProjectID, at: at}
		u.persistReferences, e = prepareUnprojectedProjectWrite(ctx, tx, datatug.ProjectLifecycleScope{ActorID: actor, Storage: m.FirestoreStoreID, SpaceID: r.SpaceID, Project: r.ProjectID}, at)
		if e != nil {
			return e
		}
		var item m.WorkItem
		create := r.Action == "create" && !correlated && !replay
		if create {
			if e = u.admitCanonicalCreate(ctx, actor); e != nil {
				return e
			}
			if e = u.reserveItems(ctx, 1); e != nil {
				return e
			}
			item = m.WorkItem{ID: id, SpaceID: r.SpaceID, ProjectID: r.ProjectID, Version: 1, CreatedBy: actor, CreatedAt: at, UpdatedAt: at, ContextSessionID: "ws_" + id, AssigneeIDs: []string{}}
			if e = applyWorkDraft(&item, *r.Draft, actor, a, true); e != nil {
				return e
			}
			if item.Incident != nil {
				detected := remote.events[0].OccurredAt
				item.Incident.DetectedAt = &detected
			}
			item.Status = "open"
			if item.Type == "case" {
				item.Status = "active"
			}
			item.Lifecycle = m.WorkLifecycle(item.Type, item.Status)
			scope := previews[r.EventID].Scope
			if item.Incident != nil && item.Incident.Environment != scope.EnvironmentID {
				return ErrDetectiveUnauthorized
			}
		} else {
			item, e = readWork(ctx, tx, r.SpaceID, r.ProjectID, id)
			if e != nil {
				return e
			}
			if !a.capabilities(actor, &item).CanEdit && !correlated && !replay {
				return ErrDetectiveUnauthorized
			}
			if item.Lifecycle == "archived" {
				return ErrDetectiveConflict
			}
			for _, mapping := range mappings {
				if item.Incident != nil && item.Incident.Environment != mapping.Scope.EnvironmentID {
					return ErrDetectiveUnauthorized
				}
			}
			if replay {
				return nil
			}
			if correlated {
				return u.putAndFlushWatchReceipt(ctx, receiptID, workWatchReceipt{actor, r.OperationID, digest, id})
			}
			if item.Version != r.ExpectedVersion {
				return ErrDetectiveConflict
			}
		}
		if r.Action == "sync" {
			linked, e := watchItemLinkedForBinding(ctx, tx, item, r.WatchID, remote.binding)
			if e != nil {
				return e
			}
			if !linked {
				return ErrDetectiveUnauthorized
			}
		}
		// Read every evidence existence before flushing. IDs deduplicate imports
		// independently of user command IDs and event arrival order.
		pending := []workWatchNativeEvent{}
		for _, event := range remote.events {
			evidenceID := workHash([]string{remote.binding.ID, item.ID, event.ID})
			er, _, e := readDetectiveDocument(ctx, tx, item.SpaceID, item.ProjectID, workWatchEvidenceCollection, evidenceID)
			if e != nil {
				return e
			}
			if !er.Exists() {
				pending = append(pending, event)
			}
		}
		existing, e := readWorkWatchEvidence(ctx, tx, item.SpaceID, item.ProjectID, item.ID)
		if e != nil {
			return e
		}
		if len(existing)+len(pending) > 200 {
			return ErrDetectiveCapacity
		}
		if len(pending) == 0 && !create {
			return u.putAndFlushWatchReceipt(ctx, receiptID, workWatchReceipt{actor, r.OperationID, digest, id})
		}
		if !create {
			item.Version++
			item.UpdatedAt = at
		}
		var buffer *sessioncontext.BufferedRepository
		if create {
			scope := previews[r.EventID].Scope
			buffer, e = s.contextMutation(ctx, u, actor, a, &item, m.WorkAction{Action: "create", OperationID: r.OperationID, ContextScope: &scope}, envs, &out)
			if e != nil {
				return e
			}
			if e = s.specializedMutation(ctx, u, actor, &item, m.WorkAction{Action: "create", OperationID: r.OperationID}); e != nil {
				return e
			}
		}
		contextIDs := []string{}
		if r.Action != "sync" && len(remote.events) == 1 {
			if buffer == nil {
				repo, e := s.guardedContextRepository(actor, item.SpaceID, item.ProjectID)
				if e == nil {
					buffer, e = repo.BufferInTransaction(tx)
				}
				if e != nil {
					return e
				}
			}
			contextIDs, e = s.importWatchContext(ctx, buffer, actor, item, envs, remote.events[0], previews[r.EventID], r.OperationID, create)
			if e != nil {
				return e
			}
		}
		if r.Action != "sync" {
			mapping := mappings[r.EventID]
			// A Watch reference keeps the trusted native Watch environment that
			// forms its canonical identity; the Check reference and imported
			// context stay in the mapped local Work environment.
			watchTarget := m.WorkTarget{Kind: "watch", ID: r.WatchID, StoreID: m.FirestoreStoreID, ProjectID: item.ProjectID, Environment: remote.binding.Environment}
			checkTarget := m.WorkTarget{Kind: "check", ID: mapping.WorkCheckID, StoreID: m.FirestoreStoreID, ProjectID: item.ProjectID, Environment: mapping.Scope.EnvironmentID}
			if e = u.reserveWatchReferences(ctx, item, []m.WorkTarget{watchTarget, checkTarget}); e != nil {
				return e
			}
			if e = u.addWatchReference(ctx, actor, item, watchTarget); e != nil {
				return e
			}
			if e = u.addWatchReference(ctx, actor, item, checkTarget); e != nil {
				return e
			}
		}
		for _, event := range pending {
			evidence := m.WorkWatchEvidence{ID: workHash([]string{remote.binding.ID, item.ID, event.ID}), ItemID: item.ID, WatchID: r.WatchID, Event: event.WorkWatchEvent, ImportedAt: at, ImportedBy: actor, ContextEntryIDs: []string{}}
			if definition.Visibility == "personal" || event.Visibility == "personal" {
				evidence.SharedBy = actor
			}
			if event.ID == r.EventID {
				evidence.ContextEntryIDs = contextIDs
			}
			if e = u.reserveRelated(ctx, workWatchEvidenceCollection, item.ID); e != nil {
				return e
			}
			if e = u.put(ctx, workWatchEvidenceCollection, evidence.ID, 1, evidence); e != nil {
				return e
			}
		}
		if e = u.put(ctx, m.WorkItemsCollection, item.ID, item.Version, item); e != nil {
			return e
		}
		fields := []string{"watchEvidence"}
		if r.Action != "sync" {
			fields = append(fields, "links", "context")
		}
		event := m.WorkActivity{ID: receiptID, ItemID: item.ID, Version: item.Version, ActorID: actor, Action: "watch-" + r.Action, Fields: fields, Summary: fmt.Sprintf("%d Watch event(s) attached", len(pending)), At: at}
		if e = u.put(ctx, m.WorkActivityCollection, receiptID, 1, event); e != nil {
			return e
		}
		if create {
			if e = u.put(ctx, workWatchReceiptsCollection, "create-"+correlationKey, 1, workWatchCorrelation{item.ID, correlationKey}); e != nil {
				return e
			}
		}
		if e = u.put(ctx, workWatchReceiptsCollection, receiptID, 1, workWatchReceipt{actor, r.OperationID, digest, id}); e != nil {
			return e
		}
		if buffer != nil {
			if e = buffer.PrepareFlush(ctx); e != nil {
				return e
			}
		}
		if e = u.flush(ctx); e != nil {
			return e
		}
		if buffer != nil {
			return buffer.Flush(ctx)
		}
		return nil
	})
	if e != nil {
		return out, e
	}
	return s.Get(ctx, actor, r.SpaceID, r.ProjectID, id)
}
func (u *workUnit) putAndFlushWatchReceipt(ctx context.Context, id string, value workWatchReceipt) error {
	if e := u.put(ctx, workWatchReceiptsCollection, id, 1, value); e != nil {
		return e
	}
	return u.flush(ctx)
}

// A committed command is locally authoritative. Lost-response recovery must
// not depend on a coordinator remaining online, while current local rights and
// archive policy still apply. Payload mismatch is rejected before any network.
func (s *WorkService) watchOperationReplay(ctx context.Context, actor string, r m.WorkWatchAction) (string, bool, error) {
	id := ""
	found := false
	e := s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		_, e := s.access(ctx, tx, actor, r.SpaceID, r.ProjectID)
		if e != nil {
			return e
		}
		rr, rd, e := readDetectiveDocument(ctx, tx, r.SpaceID, r.ProjectID, workWatchReceiptsCollection, "watch-op-"+workHash([]string{actor, r.OperationID}))
		if e != nil {
			return e
		}
		if !rr.Exists() {
			return nil
		}
		var receipt workWatchReceipt
		if json.Unmarshal(rd.Payload, &receipt) != nil || receipt.Actor != actor || receipt.Operation != r.OperationID || receipt.Digest != workHash(r) {
			return ErrDetectiveConflict
		}
		item, e := readWork(ctx, tx, r.SpaceID, r.ProjectID, receipt.ItemID)
		if e != nil {
			return e
		}
		if item.Lifecycle == "archived" {
			return ErrDetectiveConflict
		}
		id, found = item.ID, true
		return nil
	})
	return id, found, e
}

// watchItemLinked matches a Watch by its native identity, so the trusted
// remote binding environment is part of the comparison target. The variadic
// form keeps helper-level callers that only exercise the link collection.
func watchItemLinked(ctx context.Context, tx dal.ReadTransaction, item m.WorkItem, watchID string, environment ...string) (bool, error) {
	native := ""
	if len(environment) > 0 {
		native = environment[0]
	}
	target := m.WorkTarget{Kind: "watch", ID: watchID, StoreID: m.FirestoreStoreID, ProjectID: item.ProjectID, Environment: native}
	linked := false
	e := listWorkRelated(ctx, tx, item.SpaceID, item.ProjectID, m.WorkLinksCollection, item.ID, 201, func(raw []byte) error {
		var l m.WorkLink
		if json.Unmarshal(raw, &l) != nil {
			return ErrDetectiveUnavailable
		}
		if !l.Deleted && l.SourceID == item.ID && workArtifactSubject(l.Target) == workArtifactSubject(target) {
			linked = true
		}
		return nil
	})
	return linked, e
}

// collectWatchLinkedItems appends the items linked to one Watch through the
// native-environment identity, then through bounded read-only compatibility for
// links persisted before 5f87. This adds one indexed lookup per Watch and, only
// for a deduplicated legacy candidate, one bounded evidence read; a legacy link
// is accepted only when retained WorkWatchEvidence proves the exact item, Watch
// and native namespace/project/environment against the current trusted binding.
// The fallback is permanent while pre-5f87 links exist; it is never a rewrite.
func collectWatchLinkedItems(ctx context.Context, tx dal.ReadTransaction, space, project, watchID string, binding WorkWatchBinding, seen map[string]bool, out *[]m.WorkItem) error {
	target := m.WorkTarget{Kind: "watch", ID: watchID, StoreID: m.FirestoreStoreID, ProjectID: project, Environment: binding.Environment}
	nativeSubject := workArtifactSubject(target)
	appendLink := func(link m.WorkLink) error {
		if link.Deleted || link.Target.Kind != "watch" || link.Target.ID != watchID {
			return ErrDetectiveUnavailable
		}
		if seen[link.SourceID] {
			return nil
		}
		item, e := readWork(ctx, tx, space, project, link.SourceID)
		if e != nil {
			return e
		}
		*out = append(*out, item)
		seen[item.ID] = true
		return nil
	}
	if e := listWorkRelated(ctx, tx, space, project, m.WorkLinksCollection, nativeSubject, 201, func(raw []byte) error {
		var link m.WorkLink
		if json.Unmarshal(raw, &link) != nil {
			return ErrDetectiveUnavailable
		}
		return appendLink(link)
	}); e != nil {
		return e
	}
	legacySubject := legacyWatchArtifactSubject(target)
	if legacySubject == nativeSubject {
		return nil
	}
	return listWorkRelated(ctx, tx, space, project, m.WorkLinksCollection, legacySubject, 201, func(raw []byte) error {
		var link m.WorkLink
		if json.Unmarshal(raw, &link) != nil {
			return ErrDetectiveUnavailable
		}
		if link.Deleted || link.Target.Kind != "watch" || link.Target.ID != watchID {
			return ErrDetectiveUnavailable
		}
		// Only the exact pre-native environment-free identity is compatible.
		if legacyWatchArtifactSubject(link.Target) != legacySubject || seen[link.SourceID] {
			return nil
		}
		item, e := readWork(ctx, tx, space, project, link.SourceID)
		if e != nil {
			return e
		}
		proven, e := legacyWatchEvidenceProves(ctx, tx, item, watchID, binding)
		if e != nil {
			return e
		}
		if !proven {
			return nil
		}
		*out = append(*out, item)
		seen[item.ID] = true
		return nil
	})
}

// watchItemLinkedForBinding extends watchItemLinked with the bounded legacy
// compatibility lookup for links persisted before the native environment was
// part of the Watch identity. The native-environment match always wins; the
// legacy form is considered only when the item-scoped link list contains no
// native match and retained evidence proves the current trusted binding.
func watchItemLinkedForBinding(ctx context.Context, tx dal.ReadTransaction, item m.WorkItem, watchID string, binding WorkWatchBinding) (bool, error) {
	linked, e := watchItemLinked(ctx, tx, item, watchID, binding.Environment)
	if e != nil || linked {
		return linked, e
	}
	target := m.WorkTarget{Kind: "watch", ID: watchID, StoreID: m.FirestoreStoreID, ProjectID: item.ProjectID}
	legacySubject := legacyWatchArtifactSubject(target)
	if legacySubject == workArtifactSubject(m.WorkTarget{Kind: "watch", ID: watchID, StoreID: m.FirestoreStoreID, ProjectID: item.ProjectID, Environment: binding.Environment}) {
		return false, nil
	}
	proven := false
	// Query the environment-free subject index, exactly like discovery, so only a
	// link actually persisted by 795 and earlier is considered. A current-format
	// link for the same Watch in another environment is indexed under that
	// environment and must not authorize this one.
	e = listWorkRelated(ctx, tx, item.SpaceID, item.ProjectID, m.WorkLinksCollection, legacySubject, 201, func(raw []byte) error {
		var link m.WorkLink
		if json.Unmarshal(raw, &link) != nil {
			return ErrDetectiveUnavailable
		}
		if link.Deleted || link.SourceID != item.ID || link.Target.Kind != "watch" || link.Target.ID != watchID {
			return nil
		}
		if legacyWatchArtifactSubject(link.Target) != legacySubject {
			return nil
		}
		ok, e := legacyWatchEvidenceProves(ctx, tx, item, watchID, binding)
		if e != nil {
			return e
		}
		if ok {
			proven = true
		}
		return nil
	})
	return proven, e
}

// legacyWatchArtifactSubject is the environment-free Watch reference identity
// written by 795 and earlier. It is read-only compatibility: every new link is
// indexed by the native-environment identity.
func legacyWatchArtifactSubject(target m.WorkTarget) string {
	target.Environment = ""
	return "artifact-" + workHash(target)
}

// legacyWatchEvidenceProves reports whether retained Watch evidence for the
// exact item proves the same Watch and native namespace/project/environment as
// the current trusted binding. Missing, incomplete or mismatched evidence fails
// closed, so a stale or foreign link is never upgraded into an authorized one.
func legacyWatchEvidenceProves(ctx context.Context, tx dal.ReadTransaction, item m.WorkItem, watchID string, binding WorkWatchBinding) (bool, error) {
	if binding.Namespace == "" || binding.CoordinatorProject == "" || binding.Environment == "" {
		return false, nil
	}
	evidences, e := readWorkWatchEvidence(ctx, tx, item.SpaceID, item.ProjectID, item.ID)
	if e != nil {
		return false, e
	}
	for _, evidence := range evidences {
		if evidence.ItemID != item.ID || evidence.WatchID != watchID || evidence.Event.WatchID != watchID {
			continue
		}
		if evidence.Event.Namespace == binding.Namespace && evidence.Event.Project == binding.CoordinatorProject && evidence.Event.Environment == binding.Environment {
			return true, nil
		}
	}
	return false, nil
}
func (u *workUnit) addWatchReference(ctx context.Context, actor string, item m.WorkItem, target m.WorkTarget) error {
	if target.Kind == "check" {
		r, _, e := readDetectiveDocument(ctx, u.tx, u.space, u.project, m.DetectiveChecksCollection, target.ID)
		if e != nil {
			return e
		}
		if !r.Exists() {
			return ErrWorkNotFound
		}
	}
	link := m.WorkLink{SourceID: item.ID, Relation: "reference", Target: target, CreatedBy: actor, CreatedAt: u.at}
	link.ID = m.WorkLinkID(link.SourceID, link.Relation, link.Target)
	r, d, e := readDetectiveDocument(ctx, u.tx, u.space, u.project, m.WorkLinksCollection, link.ID)
	if e != nil {
		return e
	}
	version := int64(1)
	if r.Exists() {
		var old m.WorkLink
		if json.Unmarshal(d.Payload, &old) != nil {
			return ErrDetectiveUnavailable
		}
		if !old.Deleted {
			return nil
		}
		version = d.Revision + 1
	}
	if e = u.reserveRelated(ctx, m.WorkLinksCollection, item.ID, workArtifactSubject(target)); e != nil {
		return e
	}
	return u.put(ctx, m.WorkLinksCollection, link.ID, version, link)
}

func (u *workUnit) reserveWatchReferences(ctx context.Context, item m.WorkItem, targets []m.WorkTarget) error {
	ids := map[string]bool{}
	count := 0
	e := listWorkRelated(ctx, u.tx, u.space, u.project, m.WorkLinksCollection, item.ID, 201, func(raw []byte) error {
		var link m.WorkLink
		if json.Unmarshal(raw, &link) != nil {
			return ErrDetectiveUnavailable
		}
		if !link.Deleted {
			ids[link.ID] = true
			count++
		}
		return nil
	})
	if e != nil {
		return e
	}
	for _, target := range targets {
		id := m.WorkLinkID(item.ID, "reference", target)
		if !ids[id] {
			count++
			ids[id] = true
		}
	}
	if count > 200 {
		return ErrDetectiveCapacity
	}
	return nil
}

func (s *WorkService) importWatchContext(ctx context.Context, buffer *sessioncontext.BufferedRepository, actor string, item m.WorkItem, envs []m.WorkEnvironment, event workWatchNativeEvent, preview m.WorkWatchContextPreview, op string, create bool) ([]string, error) {
	ids := []string{}
	if len(preview.Entries) == 0 {
		return ids, nil
	}
	service, p, e := s.workContext(buffer, actor, item, envs, true)
	if e != nil {
		return nil, e
	}
	snapshot, e := service.GetSnapshot(ctx, p, item.ContextSessionID)
	if e != nil {
		return nil, e
	}
	bag := snapshot.Bags[0]
	if !create {
		bagID := "wwb_" + workHash([]string{item.ID, event.ID})[:32]
		_, e = service.Execute(ctx, p, sessioncontext.Command{Action: "createBag", OpID: "wb_" + workHash(op)[:32], SessionID: item.ContextSessionID, ExpectedVersion: snapshot.Session.Version, BagID: bagID, Title: "Watch event context", Scope: &preview.Scope})
		if e == nil {
			snapshot, e = service.GetSnapshot(ctx, p, item.ContextSessionID)
		}
		if e != nil {
			return nil, e
		}
		for _, candidate := range snapshot.Bags {
			if candidate.ID == bagID {
				bag = candidate
			}
		}
	}
	for i, entry := range preview.Entries {
		id := "we_" + workHash([]string{item.ID, event.ID, entry.Name})[:32]
		revisionID := "wr_" + workHash([]string{id, event.ID})[:32]
		_, e = service.Execute(ctx, p, sessioncontext.Command{Action: "putEntry", OpID: fmt.Sprintf("wi_%s_%d", workHash(op)[:24], i), SessionID: item.ContextSessionID, ExpectedVersion: snapshot.Session.Version, BagID: bag.ID, ExpectedBagVersion: bag.Version, EntryID: id, RevisionID: revisionID, Alias: entry.Name, Subject: &entry.Subject, Value: &entry.Value})
		// Stamp provenance while the new immutable revision is still uncommitted.
		// No observer can see an intermediate revision without its source metadata.
		if e == nil {
			e = buffer.Transact(ctx, func(tx sessioncontext.Transaction) error {
				var rev sessioncontext.EntryRevision
				version, e := tx.Load(ctx, sessioncontext.Revisions, revisionID, &rev)
				if e == nil {
					rev.Provenance = "watch-event"
					rev.LegacySourceID = event.Namespace + "/" + event.Project + "/" + event.Environment + "/" + event.WatchID + "/" + event.ID
					rev.SourceDigest = workHash(event.WorkWatchEvent)
					e = tx.Save(ctx, sessioncontext.Revisions, revisionID, rev, version, item.CreatedBy, item.ContextSessionID)
				}
				return e
			})
		}
		if e == nil {
			snapshot, e = service.GetSnapshot(ctx, p, item.ContextSessionID)
		}
		if e != nil {
			return nil, e
		}
		ids = append(ids, id)
		for _, candidate := range snapshot.Bags {
			if candidate.ID == bag.ID {
				bag = candidate
			}
		}
	}
	return ids, nil
}

func readWorkWatchEvidence(ctx context.Context, tx dal.ReadTransaction, space, project, item string) ([]m.WorkWatchEvidence, error) {
	out := []m.WorkWatchEvidence{}
	e := listWorkRelated(ctx, tx, space, project, workWatchEvidenceCollection, item, 201, func(raw []byte) error {
		var evidence m.WorkWatchEvidence
		if json.Unmarshal(raw, &evidence) != nil || evidence.ItemID != item {
			return ErrDetectiveUnavailable
		}
		out = append(out, evidence)
		return nil
	})
	sort.Slice(out, func(i, j int) bool {
		if out[i].Event.OccurredAt.Equal(out[j].Event.OccurredAt) {
			return out[i].Event.ID < out[j].Event.ID
		}
		return out[i].Event.OccurredAt.Before(out[j].Event.OccurredAt)
	})
	return out, e
}
