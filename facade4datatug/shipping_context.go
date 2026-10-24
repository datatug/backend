package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/dal-go/record"
	"io"
	"reflect"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/incidents"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
)

// ConfigureShippingSessionContext binds the existing native session owner, not
// a browser-defined namespace or replacement context store.
func (s *DetectiveService) ConfigureShippingSessionContext(service *HostedSessionDetectiveService) error {
	if s == nil || service == nil || service.options.Detective != s || !service.Enabled() || s.project == nil || !sameNativePort(service.options.Mounted.DB(), s.project.db) {
		return ErrDetectiveUnavailable
	}
	// Bind the actual owned DB port, not its public ID or a later value from a
	// mutable MountedDatabase. Project ownership is immutable in product code;
	// a wrapper used by the host must be the SAME port at this binding seam.
	s.shippingAccountDB = s.project.db
	s.shippingSessions = service
	return nil
}
func shippingContextIdentity(space, project, environment string, pin models4datatug.ShippingSourcePin) (sessioncontext.Scope, sessioncontext.Subject) {
	identity := shippingHash([]byte(space + "\x00" + project + "\x00" + environment + "\x00" + models4datatug.ShippingSourceID + "\x00" + pin.Revision.Generation + "\x00" + pin.Revision.FixtureCommit))
	scope := sessioncontext.Scope{EnvironmentID: environment, IdentityDomain: "shipping-" + identity[:32]}
	subject := sessioncontext.Subject{ConceptID: "shipping-order", FieldID: "order_id", FieldMappingRef: "datatug-shipping:///" + pin.Revision.Generation + "/requests/order_id?fixture=" + pin.Revision.FixtureCommit, ModelRef: "datatug-shipping:///requests", ModelRevision: pin.Revision.SchemaSHA256, Record: "requests", Fields: []string{"order_id"}}
	return scope, subject
}

// ShippingContextScope exposes current admitted source identity for native Bag
// authoring. It is metadata only and confers no execution/content authority.
func (s *DetectiveService) ShippingContextScope(ctx context.Context, actor, space, project, environment string) (sessioncontext.Scope, sessioncontext.Subject, error) {
	var scope sessioncontext.Scope
	var subject sessioncontext.Subject
	if shippingScope(s, actor, space, project, models4datatug.ShippingSourceID) != nil {
		return scope, subject, ErrDetectiveInvalid
	}
	err := s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		access, e := s.detectiveExecutionAccess(ctx, tx, actor, space, project)
		if e != nil {
			return e
		}
		pin, e := s.shippingSourceInTx(ctx, tx, space, project, environment, access, nil)
		if e != nil {
			return e
		}
		scope, subject = shippingContextIdentity(space, project, environment, *pin)
		return nil
	})
	if err != nil {
		return sessioncontext.Scope{}, sessioncontext.Subject{}, err
	}
	return scope, subject, nil
}

type shippingContextAuthority struct {
	repo     *sessioncontext.DALRepository
	snapshot sessioncontext.Snapshot
}

func (s *DetectiveService) prepareShippingContext(ctx context.Context, actor, space, project string, evidence *models4datatug.ShippingEvidenceRequest) (*shippingContextAuthority, error) {
	if evidence == nil {
		return nil, nil
	}
	if evidence.Retention != "project-pinned" || evidence.IncidentRef == "" || (evidence.CaseID != "" && !detectiveID(evidence.CaseID)) || evidence.Context.SessionID == "" || evidence.Context.ExpectedSessionVersion < 1 || evidence.Context.ExpectedContextSetID == "" || len(evidence.Context.Bindings) != 1 || s.shippingSessions == nil {
		return nil, ErrDetectiveInvalid
	}
	host := s.shippingSessions
	scope, err := SessionOperationScopeFor(host.options.Mounted, "firestore", project, space, project)
	if err != nil {
		return nil, err
	}
	repo, service, _, principal, err := host.owner(ctx, actor, scope)
	if err != nil {
		return nil, err
	}
	snapshot, err := service.GetSnapshot(ctx, principal, evidence.Context.SessionID)
	if err != nil {
		return nil, err
	}
	return &shippingContextAuthority{repo: repo, snapshot: snapshot}, nil
}
func (s *DetectiveService) captureShippingManifest(ctx context.Context, tx dal.ReadTransaction, actor, space, project, environment string, evidence *models4datatug.ShippingEvidenceRequest, authority *shippingContextAuthority, pin *models4datatug.ShippingSourcePin, inputs map[string]apicontract.TypedValueOrSet) (*models4datatug.ShippingAppliedManifest, error) {
	if evidence == nil {
		return nil, nil
	}
	if authority == nil || pin == nil {
		return nil, ErrDetectiveInvalid
	}
	scope, subject := shippingContextIdentity(space, project, environment, *pin)
	if evidence.Context.Scope != scope {
		return nil, ErrDetectiveUnauthorized
	}
	reader, err := authority.repo.ReaderInTransaction(tx)
	if err != nil {
		return nil, err
	}
	var session sessioncontext.Session
	_, err = reader.Load(ctx, sessioncontext.Sessions, evidence.Context.SessionID, &session)
	if err != nil {
		return nil, err
	}
	namespace := authority.repo.NativeNamespace()
	if session.ID != evidence.Context.SessionID || session.Owner != actor || session.DatabaseID != namespace.DatabaseID || session.ProjectID != namespace.ProjectID || session.State != "active" || session.Version != evidence.Context.ExpectedSessionVersion || session.ContextSetID != evidence.Context.ExpectedContextSetID || !reflect.DeepEqual(session, authority.snapshot.Session) {
		return nil, ErrDetectiveConflict
	}
	var set sessioncontext.AppliedContextSet
	_, err = reader.Load(ctx, sessioncontext.ContextSets, session.ContextSetID, &set)
	if err != nil {
		return nil, err
	}
	if set.ID != session.ContextSetID || set.SessionID != session.ID || !set.Enabled || !reflect.DeepEqual(set, authority.snapshot.ContextSet) {
		return nil, ErrDetectiveConflict
	}
	binding := evidence.Context.Bindings[0]
	if binding.InputName != "order_id" {
		return nil, ErrDetectiveInvalid
	}
	var entry sessioncontext.Entry
	_, err = reader.Load(ctx, sessioncontext.Entries, binding.EntryID, &entry)
	if err != nil {
		return nil, err
	}
	var revision sessioncontext.EntryRevision
	_, err = reader.Load(ctx, sessioncontext.Revisions, binding.RevisionID, &revision)
	if err != nil {
		return nil, err
	}
	var bag sessioncontext.Bag
	_, err = reader.Load(ctx, sessioncontext.Bags, entry.BagID, &bag)
	if err != nil {
		return nil, err
	}
	if entry.ID != binding.EntryID || entry.SessionID != session.ID || revision.ID != binding.RevisionID || revision.EntryID != entry.ID || revision.BagID != bag.ID || bag.SessionID != session.ID || bag.Scope != scope || !reflect.DeepEqual(entry.Subject, subject) || !reflect.DeepEqual(revision.Subject, subject) || revision.Value.Kind != "scalar" || revision.Value.Scalar == nil || revision.Value.Scalar.Type != apicontract.ValueTypeInteger || revision.Value.SchemaVersion != 1 || revision.Value.Scalar.Validate() != nil || len(revision.Value.Values) != 0 || len(revision.Value.Keys) != 0 || len(revision.Value.KeyFields) != 0 {
		return nil, ErrDetectiveInvalid
	}
	// Only a currently applied exact revision can become project evidence.
	ref := sessioncontext.EntryRef{EntryID: entry.ID, RevisionID: revision.ID}
	found := false
	for _, slot := range set.Slots {
		if slot.Scope == scope && slot.BagID == bag.ID && slot.BagVersion == bag.Version {
			for _, r := range slot.Entries {
				if r == ref {
					found = true
				}
			}
		}
	}
	if !found {
		return nil, ErrDetectiveConflict
	}
	values := map[string]apicontract.TypedValueOrSet{"order_id": apicontract.ScalarValue(*revision.Value.Scalar)}
	if !reflect.DeepEqual(values, inputs) {
		return nil, ErrDetectiveInvalid
	}
	var c detective.Case
	if evidence.CaseID != "" {
		if err = readDetectiveTyped(ctx, tx, space, project, models4datatug.DetectiveCasesCollection, evidence.CaseID, &c); err != nil {
			return nil, err
		}
	}
	incidentRef, err := incidents.ParseIncidentRef(evidence.IncidentRef)
	if err != nil {
		return nil, ErrDetectiveInvalid
	}
	store, ok := s.incidentStore.(*HostedIncidentStore)
	if !ok {
		return nil, ErrDetectiveUnavailable
	}
	incident, err := store.readProjection(ctx, tx, hostedIncidentScope{actor: actor, space: space, project: project, environment: environment}, incidentRef)
	if err != nil {
		return nil, err
	}
	var workSelections []models4datatug.ShippingWorkContextSelection
	incidentWork, err := workLegacyAuthority(ctx, tx, space, project, "incident", incidentRef.IncidentID)
	if err != nil {
		return nil, err
	}
	if incidentWork != nil {
		if incidentWork.Type != "incident" || incidentWork.Incident == nil || incidentWork.Incident.LegacyRef == nil || *incidentWork.Incident.LegacyRef != incidentRef || incident.WorkItemID != incidentWork.ID {
			return nil, ErrDetectiveUnauthorized
		}
		selected, e := s.shippingWorkContextSelection(ctx, tx, actor, authority, reader, *incidentWork, scope, subject, revision, false)
		if e != nil {
			return nil, e
		}
		workSelections = append(workSelections, selected)
	} else {
		incidentInputs, e := incidentCaseContext(incident, hostedIncidentProject(space, project, environment))
		if e != nil {
			return nil, e
		}
		if value, ok := incidentInputs["order_id"]; !ok || value.Scalar == nil || !reflect.DeepEqual(value.Scalar, revision.Value.Scalar) {
			return nil, ErrDetectiveInvalid
		}
	}
	if evidence.CaseID != "" {
		linked := false
		for _, ref := range c.IncidentRefs {
			if ref == evidence.IncidentRef {
				linked = true
			}
		}
		if !linked || c.ID != evidence.CaseID || c.Status != "active" {
			return nil, ErrDetectiveUnauthorized
		}
		caseWork, e := workLegacyAuthority(ctx, tx, space, project, "case", c.ID)
		if e != nil {
			return nil, e
		}
		if caseWork != nil {
			if caseWork.Type != "case" || caseWork.Status != "active" || caseWork.Case == nil || caseWork.Case.LegacyCaseID != c.ID || c.WorkItemID != caseWork.ID {
				return nil, ErrDetectiveUnauthorized
			}
			selected, e := s.shippingWorkContextSelection(ctx, tx, actor, authority, reader, *caseWork, scope, subject, revision, true)
			if e != nil {
				return nil, e
			}
			workSelections = append(workSelections, selected)
		} else if value, ok := c.Context["order_id"]; !ok || value.Scalar == nil || !reflect.DeepEqual(value.Scalar, revision.Value.Scalar) {
			return nil, ErrDetectiveInvalid
		}
	}
	// These are explicit selected provenance projections, not truncated native
	// snapshots. Unrelated private titles, defaults, bags and run counts stay private.
	selectedBag := models4datatug.ShippingSelectedBagAudit{ID: bag.ID, SessionID: bag.SessionID, Scope: bag.Scope, Version: bag.Version, ClearVersion: bag.ClearVersion, Entries: []sessioncontext.EntryRef{ref}}
	selectedSession := models4datatug.ShippingSelectedSessionAudit{ID: session.ID, DatabaseID: session.DatabaseID, ProjectID: session.ProjectID, Owner: session.Owner, State: session.State, Version: session.Version, ContextSetID: session.ContextSetID, NativeFenceGeneration: session.NativeFenceGeneration}
	selectedSet := models4datatug.ShippingSelectedContextAudit{ID: set.ID, SessionID: set.SessionID, Enabled: set.Enabled, Slots: []models4datatug.ShippingSelectedSlotAudit{}}
	for _, slot := range set.Slots {
		if slot.Scope == scope && slot.BagID == bag.ID {
			selectedSet.Slots = append(selectedSet.Slots, models4datatug.ShippingSelectedSlotAudit{Scope: slot.Scope, BagID: slot.BagID, BagVersion: slot.BagVersion, Version: slot.Version, Entries: []sessioncontext.EntryRef{ref}})
		}
	}
	manifest := &models4datatug.ShippingAppliedManifest{WorkContext: workSelections, Version: 1, ActorID: actor, IncidentRef: evidence.IncidentRef, CaseID: c.ID, CaseVersion: c.Version, Session: selectedSession, ContextSet: selectedSet, Scope: scope, Bag: selectedBag, Entries: []sessioncontext.EntryRef{ref}, Inputs: values}
	return sealShippingManifest(manifest)
}

// AuthorizeShippingSessionScope is the host's native content-authorizer seam.
// It admits a current or retained generation only after current project/source
// rights. Reset must not make an original authorized evidence Bag unreadable.
func (s *DetectiveService) AuthorizeShippingSessionScope(ctx context.Context, actor, space, project string, scope sessioncontext.Scope) error {
	if shippingScope(s, actor, space, project, models4datatug.ShippingSourceID) != nil || scope.EnvironmentID == "" || scope.IdentityDomain == "" {
		return ErrDetectiveInvalid
	}
	return s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		access, err := s.detectiveExecutionAccess(ctx, tx, actor, space, project)
		if err != nil {
			return err
		}
		pin, err := s.shippingSourceInTx(ctx, tx, space, project, scope.EnvironmentID, access, nil)
		if err != nil {
			return err
		}
		current, _ := shippingContextIdentity(space, project, scope.EnvironmentID, *pin)
		if current == scope {
			return nil
		}
		parent := shippingKey(space, project, "shippingSources", models4datatug.ShippingSourceID)
		query := dal.From(dal.NewCollectionRef("shippingGenerations", "", parent)).NewQuery().OrderBy(dal.Ascending(dal.DocumentID())).Limit(models4datatug.ShippingMaxGenerations + 1).SelectIntoRecord(func() record.Record {
			return record.NewRecordWithIncompleteKey("shippingGenerations", reflect.String, new(shippingGeneration))
		})
		reader, err := tx.ExecuteQueryToRecordsReader(ctx, query)
		if err != nil {
			return err
		}
		defer func() { _ = reader.Close() }()
		found := false
		count := 0
		for {
			row, err := reader.Next()
			if errors.Is(err, dal.ErrNoMoreRecords) || errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				return err
			}
			count++
			if count > models4datatug.ShippingMaxGenerations {
				return ErrDetectiveCapacity
			}
			generation, ok := row.Key().ID.(string)
			if !ok || !detectiveID(generation) {
				return ErrDetectiveUnavailable
			}
			var meta models4datatug.ShippingRevision
			r, err := shippingGet(ctx, tx, shippingRevisionKey(space, project, generation, "shippingRevisions", 1), &meta)
			if err != nil {
				return err
			}
			if !r.Exists() || !shippingValidRevision(meta) || meta.Generation != generation || meta.Revision != 1 {
				return ErrDetectiveUnavailable
			}
			candidate, _ := shippingContextIdentity(space, project, scope.EnvironmentID, models4datatug.ShippingSourcePin{SpaceID: space, ProjectID: project, SourceID: models4datatug.ShippingSourceID, Environment: scope.EnvironmentID, BindingRevision: pin.BindingRevision, Revision: meta})
			found = found || candidate == scope
		}
		if !found {
			return ErrDetectiveUnauthorized
		}
		return nil
	})
}

// sealShippingManifest separates the stable native selection identity from
// per-execution audit facts. Case/session bookkeeping cannot rebind a fixed
// resolution criterion; capture still verifies every current native fence.
func sealShippingManifest(manifest *models4datatug.ShippingAppliedManifest) (*models4datatug.ShippingAppliedManifest, error) {
	if len(manifest.ContextSet.Slots) != 1 || len(manifest.Entries) != 1 {
		return nil, ErrDetectiveSnapshot
	}
	slot := manifest.ContextSet.Slots[0]
	if slot.Scope != manifest.Scope || slot.BagID != manifest.Bag.ID || slot.BagVersion != manifest.Bag.Version || len(slot.Entries) != 1 || slot.Entries[0] != manifest.Entries[0] || !reflect.DeepEqual(manifest.Bag.Entries, manifest.Entries) {
		return nil, ErrDetectiveSnapshot
	}
	identity := struct {
		DatabaseID   string                                   `json:"databaseId"`
		ProjectID    string                                   `json:"projectId"`
		SessionID    string                                   `json:"sessionId"`
		IncidentRef  string                                   `json:"incidentRef"`
		Scope        sessioncontext.Scope                     `json:"scope"`
		BagID        string                                   `json:"bagId"`
		BagVersion   int64                                    `json:"bagVersion"`
		ClearVersion int64                                    `json:"clearVersion"`
		Slot         models4datatug.ShippingSelectedSlotAudit `json:"slot"`
		Inputs       map[string]apicontract.TypedValueOrSet   `json:"inputs"`
	}{manifest.Session.DatabaseID, manifest.Session.ProjectID, manifest.Session.ID, manifest.IncidentRef, manifest.Scope, manifest.Bag.ID, manifest.Bag.Version, manifest.Bag.ClearVersion, slot, manifest.Inputs}
	manifest.Ref = ""
	manifest.AuditSHA256 = ""
	selected, selectedErr := json.Marshal(identity)
	audit, auditErr := json.Marshal(manifest)
	if errors.Join(selectedErr, auditErr) != nil {
		return nil, ErrDetectiveSnapshot
	}
	manifest.Ref = "applied-" + shippingHash(append([]byte("datatug.shipping-selected-applied-context/v1\x00"), selected...))
	manifest.AuditSHA256 = shippingHash(append([]byte("datatug.shipping-applied-context-audit/v1\x00"), audit...))
	return manifest, nil
}
