package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/backend/template4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/incidents"
	"github.com/datatug/datatug-core/pkg/investigation"
)

const hostedIncidentMessageMaxBytes = 4000
const hostedIncidentMessageMaxRefs = 20
const hostedIncidentHistoryPageMax = 100

// HostedIncidentMessagePresentation is an advertisement, never write authority.
type HostedIncidentMessagePresentation struct {
	Status       string   `json:"status"`
	Kind         string   `json:"kind,omitempty"`
	CharacterIDs []string `json:"characterIds,omitempty"`
}

type HostedIncidentEvents struct {
	Events              []incidents.Event                  `json:"events"`
	NextAfterSeq        uint64                             `json:"nextAfterSeq"`
	HasMore             bool                               `json:"hasMore"`
	MessagePresentation *HostedIncidentMessagePresentation `json:"messagePresentation,omitempty"`
}

type hostedIncidentMessageIntent struct {
	Version  int                `json:"v"`
	Digest   string             `json:"digest"`
	Mutation incidents.Mutation `json:"mutation"`
}

func validIncidentPresentation(p *incidents.NotePresentation) bool {
	if p == nil {
		return true
	}
	if p.Kind != "demo-character" {
		return false
	}
	switch p.CharacterID {
	case "sarah", "maya", "daniel":
		return true
	default:
		return false
	}
}

func validIncidentMessage(m HostedIncidentMessage) bool {
	if !validIncidentPresentation(m.Presentation) {
		return false
	}
	if strings.TrimSpace(m.Body) == "" || len(m.Body) > hostedIncidentMessageMaxBytes || len(m.Refs) > hostedIncidentMessageMaxRefs {
		return false
	}
	switch m.Assertion {
	case "", incidents.AssertionClaim, incidents.AssertionQuestion, incidents.AssertionHypothesis, incidents.AssertionObservation, incidents.AssertionInference:
	default:
		return false
	}
	for _, ref := range m.Refs {
		if ref.Validate() != nil {
			return false
		}
	}
	return true
}

// appendIncidentMessage never accepts actor, interface, event type or time from
// the caller. A durable intent freezes server attribution before the event-store
// append, so a lost reply or process restart cannot duplicate the message.
func (s *DetectiveService) appendIncidentMessage(ctx context.Context, actor string, request HostedIncidentAction) (HostedIncidentResponse, error) {
	var result HostedIncidentResponse
	ref, err := incidents.ParseIncidentRef(request.IncidentRef)
	if err != nil {
		return result, ErrDetectiveInvalid
	}
	if ref.StoreID != hostedIncidentStoreID(s.incidentStoreID, request.SpaceID, request.Project) {
		return result, ErrDetectiveUnauthorized
	}
	// The validated message envelope contains only JSON-safe concrete DTOs.
	digest, _ := models4datatug.DetectiveRequestDigest(request.SpaceID, request.Project, actor, "incident:append-message", request)
	scope := hostedIncidentProject(request.SpaceID, request.Project, request.Environment)
	scoped := withHostedIncidentScope(ctx, actor, request.SpaceID, request.Project, request.Environment)
	current, err := s.incidentStore.Projection(scoped, ref, nil)
	if err != nil {
		return result, err
	}
	if !incidentBelongsToProject(current, scope) {
		return result, ErrDetectiveUnauthorized
	}
	var mutation incidents.Mutation
	err = s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		access, err := s.detectiveAccess(ctx, tx, actor, request.SpaceID, request.Project, true)
		if err != nil {
			return err
		}
		allowed := false
		for _, environment := range access.Environments {
			allowed = allowed || environment == request.Environment
		}
		if !allowed {
			return ErrDetectiveUnauthorized
		}
		// This runs even for a previously accepted operation. A receipt never grants
		// continuing access to a deleted definition or revoked/expired execution.
		if err := s.authorizeIncidentRefs(ctx, tx, actor, request.SpaceID, request.Project, request.Environment, request.Message.Refs); err != nil {
			return err
		}
		if err := s.authorizeIncidentPresentation(ctx, tx, actor, request.SpaceID, request.Project, request.Environment, request.Message.Presentation); err != nil {
			return err
		}
		id := models4datatug.DetectiveProjectScopeKey("incident-message", actor, request.OperationID)
		r, doc, err := readDetectiveDocument(ctx, tx, request.SpaceID, request.Project, models4datatug.DetectiveIncidentIntentsCollection, id)
		if err != nil {
			return err
		}
		if r.Exists() {
			var intent hostedIncidentMessageIntent
			if json.Unmarshal(doc.Payload, &intent) != nil || intent.Version != 1 || intent.Digest != digest {
				return ErrDetectiveConflict
			}
			mutation = intent.Mutation
			if mutation.Incident != ref || mutation.Event.Actor.ID != actor || mutation.Validate() != nil {
				return ErrDetectiveConflict
			}
			return nil
		}
		message := *request.Message
		if message.Assertion == "" {
			message.Assertion = incidents.AssertionClaim
		}
		body, _ := json.Marshal(incidents.NoteAddedPayload{Body: message.Body, Presentation: message.Presentation})
		mutation = incidents.Mutation{MutationID: "message-" + detectiveRunID(actor, request.OperationID), Incident: ref, ExpectedSeq: request.ExpectedSeq, Event: incidents.EventDraft{At: s.now().UTC(), Actor: incidents.Actor{Kind: incidents.ActorHuman, ID: actor, Via: incidents.ActorViaWeb}, Type: incidents.EventNoteAdded, Assertion: incidents.Assertion{Kind: message.Assertion}, Refs: message.Refs, Payload: body}}
		if mutation.Validate() != nil {
			return ErrDetectiveInvalid
		}
		persistReferences, err := prepareUnprojectedProjectWrite(ctx, tx, datatug.ProjectLifecycleScope{ActorID: actor, Storage: models4datatug.FirestoreStoreID, SpaceID: request.SpaceID, Project: request.Project}, mutation.Event.At)
		if err != nil {
			return err
		}
		if err := persistReferences(); err != nil {
			return err
		}
		return writeDetectiveDocument(ctx, tx, r, doc, request.SpaceID, request.Project, models4datatug.DetectiveIncidentIntentsCollection, id, 1, hostedIncidentMessageIntent{Version: 1, Digest: digest, Mutation: mutation}, mutation.Event.At)
	})
	if err != nil {
		return result, err
	}
	appended, err := s.incidentStore.Append(scoped, mutation)
	if err != nil {
		return result, err
	}
	result.Incident, err = s.currentHostedIncidentView(ctx, actor, request.SpaceID, request.Project, request.Environment, appended.Projection, appended.Event.ID)
	if err != nil {
		return result, err
	}
	result.Event, result.Replayed, result.Receipt = &appended.Event, appended.Replayed, request.OperationID
	return result, nil
}

// Fictional presentation is admitted only for the current installed private Demo.
// This check runs again in the actual append transaction, including receipt retries.
func (s *DetectiveService) authorizeIncidentPresentation(ctx context.Context, tx dal.ReadTransaction, actor, space, project, environment string, presentation *incidents.NotePresentation) error {
	if presentation == nil {
		return nil
	}
	if !validIncidentPresentation(presentation) {
		return ErrDetectiveInvalid
	}
	access, err := s.detectiveAccess(ctx, tx, actor, space, project, true)
	if err != nil {
		return err
	}
	if !access.Demo || access.TemplateCommit != template4datatug.DemoProjectCommit {
		return ErrDetectiveUnauthorized
	}
	bundle, err := loadShippingComponent()
	if err != nil {
		return err
	}
	var installed shippingComponentRecord
	r, err := shippingGet(ctx, tx, shippingKey(space, project, shippingComponentInstallations, environment), &installed)
	if err != nil {
		return err
	}
	if !r.Exists() || !validComponentRecord(installed, space, project, environment, bundle) {
		return ErrDetectiveUnauthorized
	}
	_, err = s.shippingSourceInTx(ctx, tx, space, project, environment, access, nil)
	return err
}

// incidentMessagePresentationInTx reuses the actual owning admission once per
// history transaction. Canonical value checks do not read source data.
func (s *DetectiveService) incidentMessagePresentationInTx(ctx context.Context, tx dal.ReadTransaction, actor, space, project, environment string, characters []string) *HostedIncidentMessagePresentation {
	unavailable := &HostedIncidentMessagePresentation{Status: "unavailable"}
	canonical := [...]string{"sarah", "maya", "daniel"}
	if len(characters) != len(canonical) {
		return unavailable
	}
	for i, id := range characters {
		if id != canonical[i] || !validIncidentPresentation(&incidents.NotePresentation{Kind: "demo-character", CharacterID: id}) {
			return unavailable
		}
	}
	err := s.authorizeIncidentPresentation(ctx, tx, actor, space, project, environment, &incidents.NotePresentation{Kind: "demo-character", CharacterID: characters[0]})
	if err != nil {
		if errors.Is(err, ErrDetectiveUnauthorized) || record.IsNotFound(err) {
			return &HostedIncidentMessagePresentation{Status: "not-eligible"}
		}
		return unavailable
	}
	return &HostedIncidentMessagePresentation{Status: "available", Kind: "demo-character", CharacterIDs: append([]string(nil), characters...)}
}

// authorizeIncidentRefs admits concrete resources, not merely plausible IDs.
// Definitions and executions remain different kinds. Unsupported kinds fail
// closed until their owning resource has an authenticated resolver.
func (s *DetectiveService) authorizeIncidentRefs(ctx context.Context, tx dal.ReadTransaction, actor, space, project, environment string, refs []incidents.ArtifactRef) error {
	for _, ref := range refs {
		if ref.Validate() != nil {
			return ErrDetectiveInvalid
		}
		switch ref.Kind {
		case incidents.RefQuery, incidents.RefCheck:
			a := ref.Artifact
			if a.StoreID != models4datatug.FirestoreStoreID || a.ProjectID != project || a.Environment != environment {
				return ErrDetectiveUnauthorized
			}
			if ref.Kind == incidents.RefCheck {
				var check detective.Check
				if err := readDetectiveTyped(ctx, tx, space, project, models4datatug.DetectiveChecksCollection, a.ID, &check); err != nil {
					if errors.Is(err, detective.ErrNotFound) {
						return ErrDetectiveUnauthorized
					}
					return err
				}
				if check.ID != a.ID || check.Version < 1 {
					return ErrDetectiveInvalid
				}
			} else {
				folder, id, err := splitDetectiveQueryID(a.ID)
				if err != nil {
					return ErrDetectiveInvalid
				}
				r, q := models4datatug.NewSharedProjectQueryRecord(space, project, folder, id)
				if err := tx.Get(ctx, r); err != nil {
					if record.IsNotFound(err) {
						return ErrDetectiveUnauthorized
					}
					return err
				}
				if q.Validate() != nil {
					return ErrDetectiveUnavailable
				}
				access, err := s.detectiveExecutionAccess(ctx, tx, actor, space, project)
				if err != nil {
					return err
				}
				saved, _ := json.Marshal(q.Query)
				if _, err := s.admitExecutionSource(ctx, tx, space, project, environment, saved, access, nil); err != nil {
					return keepTxAbort(ErrDetectiveUnauthorized, err)
				}
			}
		case incidents.RefExecution:
			e := ref.Execution
			if e.StoreID != models4datatug.FirestoreStoreID || e.ProjectID != project {
				return ErrDetectiveUnauthorized
			}
			r, doc, err := readDetectiveDocument(ctx, tx, space, project, models4datatug.DetectiveQuerySnapshotsCollection, e.ExecutionID)
			if err != nil {
				return err
			}
			if !r.Exists() {
				r, doc, err = readDetectiveDocument(ctx, tx, space, project, models4datatug.DetectivePinnedQuerySnapshotsCollection, e.ExecutionID)
				if err != nil {
					return err
				}
				if !r.Exists() {
					return ErrDetectiveSnapshot
				}
			}
			var snapshot models4datatug.DetectiveQuerySnapshot
			if json.Unmarshal(doc.Payload, &snapshot) != nil {
				return ErrDetectiveUnavailable
			}
			_, _, _, _, err = s.readAuthorizedSnapshotInTx(ctx, tx, actor, space, project, snapshot.QueryID, environment, apicontract.ExecutionRef{StoreID: e.StoreID, ProjectID: e.ProjectID, ExecutionID: e.ExecutionID})
			if err != nil {
				return err
			}
		case incidents.RefSourceOperation:
			if _, _, err := s.readShippingSourceOperation(ctx, tx, actor, space, project, environment, *ref.SourceOperation); err != nil {
				return err
			}
		case incidents.RefCheckRun:
			if _, err := s.readShippingCheckRun(ctx, tx, actor, space, project, environment, *ref.CheckRun); err != nil {
				return err
			}
		default:
			return ErrDetectiveInvalid
		}
	}
	return nil
}

// IncidentEvents returns ascending immutable events. The cursor tracks scanned
// events, including withheld ones, so revocation cannot trap pagination.
func (s *DetectiveService) IncidentEvents(ctx context.Context, actor, space, project, environment, incidentRef string, after uint64, limit int) (HostedIncidentEvents, error) {
	page := HostedIncidentEvents{Events: []incidents.Event{}, NextAfterSeq: after}
	if s == nil || s.incidentStore == nil {
		return page, ErrDetectiveUnavailable
	}
	if detectiveScope(actor, space, project) != nil || !detectiveID(environment) || limit < 0 || limit > hostedIncidentHistoryPageMax {
		return page, ErrDetectiveInvalid
	}
	if limit == 0 {
		limit = 50
	}
	ref, err := incidents.ParseIncidentRef(incidentRef)
	if err != nil {
		return page, ErrDetectiveInvalid
	}
	if ref.StoreID != hostedIncidentStoreID(s.incidentStoreID, space, project) {
		return page, ErrDetectiveUnauthorized
	}
	if err := s.authorizeIncidentRead(ctx, actor, space, project, environment); err != nil {
		return page, err
	}
	scoped := withHostedIncidentScope(ctx, actor, space, project, environment)
	item, err := s.incidentStore.Projection(scoped, ref, nil)
	if err != nil {
		return page, err
	}
	scope := hostedIncidentProject(space, project, environment)
	if !incidentBelongsToProject(item, scope) {
		return page, ErrDetectiveUnauthorized
	}
	events, err := s.incidentStore.Events(scoped, ref, after)
	if err != nil {
		return page, err
	}
	if len(events) > limit {
		events = events[:limit]
		page.HasMore = true
	}
	policy := incidents.ViewPolicy{Facts: map[investigation.FactKey]incidents.FactVisibility{}}
	for _, fact := range item.CanonicalContext.Facts {
		if fact.Scope != nil && *fact.Scope == scope {
			policy.Facts[fact.Key()] = incidents.FactVisible
		}
	}
	err = s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		if _, err := s.detectiveAccess(ctx, tx, actor, space, project, false); err != nil {
			return err
		}
		for _, event := range events {
			page.NextAfterSeq = event.Seq
			if err := s.authorizeIncidentRefs(ctx, tx, actor, space, project, environment, event.Refs); err != nil {
				if errors.Is(err, ErrDetectiveUnauthorized) || errors.Is(err, ErrDetectiveSnapshot) || errors.Is(err, ErrDetectiveInvalid) || record.IsNotFound(err) {
					continue
				}
				return err
			}
			view, visible, err := incidents.ApplyEventView(event, policy)
			if err != nil {
				return ErrDetectiveUnavailable
			}
			if visible {
				page.Events = append(page.Events, view)
			}
		}
		page.MessagePresentation = s.incidentMessagePresentationInTx(ctx, tx, actor, space, project, environment, []string{"sarah", "maya", "daniel"})
		return nil
	})
	if err != nil {
		return HostedIncidentEvents{}, err
	}
	return page, nil
}

// currentHostedIncidentView applies the same event visibility to compatibility
// summary fields as to conversation history. A note cannot leak through Notes
// or AssetRefs after its referenced resource becomes unavailable.
func (s *DetectiveService) currentHostedIncidentView(ctx context.Context, actor, space, project, environment string, item incidents.Incident, requireVisible ...string) (incidents.IncidentView, error) {
	scope := hostedIncidentProject(space, project, environment)
	policy := incidents.ViewPolicy{Facts: map[investigation.FactKey]incidents.FactVisibility{}, WithheldEvents: map[string]bool{}}
	for _, fact := range item.CanonicalContext.Facts {
		if fact.Scope != nil && *fact.Scope == scope {
			policy.Facts[fact.Key()] = incidents.FactVisible
		}
	}
	if len(item.Notes) == 0 && len(item.AssetRefs) == 0 {
		return incidents.ApplyIncidentView(item, policy), nil
	}
	events, err := s.incidentStore.Events(withHostedIncidentScope(ctx, actor, space, project, environment), item.Ref, 0)
	if err != nil {
		return incidents.IncidentView{}, err
	}
	err = s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		if _, err := s.detectiveAccess(ctx, tx, actor, space, project, false); err != nil {
			return err
		}
		// Repeated attachments in a conversation share one current-policy lookup.
		decisions := map[string]error{}
		for _, event := range events {
			for _, ref := range event.Refs {
				keyBytes, _ := json.Marshal(ref)
				key := string(keyBytes)
				denied, seen := decisions[key]
				if !seen {
					denied = s.authorizeIncidentRefs(ctx, tx, actor, space, project, environment, []incidents.ArtifactRef{ref})
					decisions[key] = denied
				}
				if denied != nil {
					if errors.Is(denied, ErrDetectiveUnauthorized) || errors.Is(denied, ErrDetectiveSnapshot) || errors.Is(denied, ErrDetectiveInvalid) || record.IsNotFound(denied) {
						policy.WithheldEvents[event.ID] = true
						break
					}
					return denied
				}
			}
		}
		return nil
	})
	if err != nil {
		return incidents.IncidentView{}, err
	}
	for _, id := range requireVisible {
		if policy.WithheldEvents[id] {
			return incidents.IncidentView{}, ErrDetectiveUnauthorized
		}
	}
	return incidents.ApplyIncidentView(item, policy), nil
}
