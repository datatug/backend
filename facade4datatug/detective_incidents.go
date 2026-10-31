package facade4datatug

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/incidents"
	"github.com/datatug/datatug-core/pkg/investigation"
)

type HostedIncidentAction struct {
	ExpectedWorkVersion int64                                   `json:"expectedWorkVersion,omitempty"`
	CriteriaAccepted    bool                                    `json:"criteriaAccepted,omitempty"`
	Run                 *incidents.CheckRunRef                  `json:"run,omitempty"`
	Recovery            *incidents.SourceOperationRef           `json:"recovery,omitempty"`
	HumanNote           string                                  `json:"humanNote,omitempty"`
	Criterion           *HostedCriterionDraft                   `json:"criterion,omitempty"`
	CriterionVersion    uint64                                  `json:"criterionVersion,omitempty"`
	Evidence            *models4datatug.ShippingEvidenceRequest `json:"evidence,omitempty"`
	Storage             string                                  `json:"storage"`
	SpaceID             string                                  `json:"spaceID"`
	Project             string                                  `json:"project"`
	OperationID         string                                  `json:"operationId"`
	IfMatch             int64                                   `json:"ifMatch,omitempty"`
	ExpectedSeq         *uint64                                 `json:"expectedSeq,omitempty"`
	Message             *HostedIncidentMessage                  `json:"message,omitempty"`
	Type                string                                  `json:"type"` // create | link | start-case | append-message
	CaseID              string                                  `json:"caseId,omitempty"`
	IncidentRef         string                                  `json:"incidentRef,omitempty"`
	Environment         string                                  `json:"environment"`
	Title               string                                  `json:"title,omitempty"`
	Description         string                                  `json:"description,omitempty"`
	Context             map[string]detective.InputValue         `json:"context,omitempty"`
	Case                *detective.Case                         `json:"case,omitempty"`
}

type HostedIncidentMessage struct {
	Body         string                      `json:"body"`
	Assertion    incidents.AssertionKind     `json:"assertion,omitempty"`
	Refs         []incidents.ArtifactRef     `json:"refs,omitempty"`
	Presentation *incidents.NotePresentation `json:"presentation,omitempty"`
}

type HostedIncidentResponse struct {
	Event             *incidents.Event       `json:"event,omitempty"`
	Replayed          bool                   `json:"replayed,omitempty"`
	Incident          incidents.IncidentView `json:"incident"`
	Case              *detective.Case        `json:"case,omitempty"`
	Receipt           string                 `json:"receipt"`
	CaseLinkStatus    string                 `json:"caseLinkStatus,omitempty"` // linked | already-linked | link-pending
	LinkPendingReason string                 `json:"linkPendingReason,omitempty"`
}

type HostedIncidentLinks struct {
	CaseID    string                   `json:"caseId"`
	Incidents []incidents.IncidentView `json:"incidents"`
}

type HostedProjectIncidents struct {
	Incidents []incidents.IncidentView `json:"incidents"`
}

type HostedProjectIncident struct {
	Incident incidents.IncidentView `json:"incident"`
}

// ProjectIncidents lists only the current actor's authorized project and
// environment. The provider rejects catalogs beyond its fixed 5,000-record
// bound rather than returning a misleading partial list.
func (s *DetectiveService) ProjectIncidents(ctx context.Context, actor, space, project, environment string) (HostedProjectIncidents, error) {
	result := HostedProjectIncidents{Incidents: []incidents.IncidentView{}}
	if s == nil || s.incidentStore == nil {
		return result, ErrDetectiveUnavailable
	}
	if detectiveScope(actor, space, project) != nil || !detectiveID(environment) {
		return result, ErrDetectiveInvalid
	}
	if err := s.authorizeIncidentRead(ctx, actor, space, project, environment); err != nil {
		return result, err
	}
	scope := hostedIncidentProject(space, project, environment)
	items, err := s.incidentStore.List(withHostedIncidentScope(ctx, actor, space, project, environment), incidents.CandidateListQuery{ProjectStoreID: scope.StoreID, ProjectID: scope.ProjectID, Environment: scope.Environment})
	if err != nil {
		return result, err
	}
	if len(items) > hostedIncidentListMaxIncidents {
		return HostedProjectIncidents{}, ErrDetectiveCapacity
	}
	for _, item := range items {
		if !incidentBelongsToProject(item, scope) || item.Ref.StoreID != hostedIncidentStoreID(s.incidentStoreID, space, project) {
			return HostedProjectIncidents{}, ErrDetectiveUnauthorized
		}
		view, err := s.currentHostedIncidentView(ctx, actor, space, project, environment, item)
		if err != nil {
			return HostedProjectIncidents{}, err
		}
		result.Incidents = append(result.Incidents, view)
	}
	var visibilityErr error
	result.Incidents, visibilityErr = s.project.activeProjectIncidentViews(ctx, actor, space, project, result.Incidents)
	return result, visibilityErr
}

// ProjectIncident resolves one ref in the actor's current project scope.
func (s *DetectiveService) ProjectIncident(ctx context.Context, actor, space, project, environment, incidentRef string) (HostedProjectIncident, error) {
	var result HostedProjectIncident
	if s == nil || s.incidentStore == nil {
		return result, ErrDetectiveUnavailable
	}
	if detectiveScope(actor, space, project) != nil || !detectiveID(environment) {
		return result, ErrDetectiveInvalid
	}
	if err := s.authorizeIncidentRead(ctx, actor, space, project, environment); err != nil {
		return result, err
	}
	ref, err := incidents.ParseIncidentRef(incidentRef)
	if err != nil || ref.StoreID != hostedIncidentStoreID(s.incidentStoreID, space, project) {
		return result, ErrDetectiveUnauthorized
	}
	item, err := s.incidentStore.Projection(withHostedIncidentScope(ctx, actor, space, project, environment), ref, nil)
	if err != nil {
		return result, err
	}
	scope := hostedIncidentProject(space, project, environment)
	if !incidentBelongsToProject(item, scope) {
		return result, ErrDetectiveUnauthorized
	}
	result.Incident, err = s.currentHostedIncidentView(ctx, actor, space, project, environment, item)
	if err != nil {
		return HostedProjectIncident{}, err
	}
	return result, nil
}

func (s *DetectiveService) authorizeIncidentRead(ctx context.Context, actor, space, project, environment string) error {
	return s.project.db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		access, err := s.detectiveAccess(txCtx, tx, actor, space, project, false)
		if err != nil {
			if record.IsNotFound(err) {
				return ErrDetectiveUnauthorized
			}
			return err
		}
		for _, allowed := range access.Environments {
			if allowed == environment {
				return nil
			}
		}
		return ErrDetectiveUnauthorized
	})
}

type hostedIncidentIntent struct {
	Version       int                      `json:"v"`
	ActorID       string                   `json:"actorId"`
	RequestDigest string                   `json:"requestDigest"`
	Mutation      incidents.CreateMutation `json:"mutation"`
	AcceptedAt    time.Time                `json:"acceptedAt"`
}

func hostedIncidentProject(space, project, environment string) incidents.ProjectRef {
	return incidents.ProjectRef{StoreID: models4datatug.FirestoreStoreID, ProjectID: hostedIncidentProjectScope(space, project), Environment: environment}
}

func hostedIncidentProjectScope(space, project string) string {
	components, _ := json.Marshal([2]string{space, project})
	return models4datatug.DetectiveProjectScopeKey(models4datatug.FirestoreStoreID, string(components), "")
}

// Incidentius's storeID is part of globally unambiguous IncidentRef identity.
// A counter may restart at INC-1 in another private project only when the
// project has a distinct server-derived storeID.
func hostedIncidentStoreID(base, space, project string) string {
	return base + "-" + hostedIncidentProjectScope(space, project)[:16]
}

func incidentBelongsToProject(item incidents.Incident, project incidents.ProjectRef) bool {
	if item.Validate() != nil || len(item.Projects) != 1 || item.Projects[0] != project {
		return false
	}
	return true
}

// LinkedIncidents independently checks current project authorization, Case
// ownership, and each Incidentius projection before exposing a policy view.
func (s *DetectiveService) LinkedIncidents(ctx context.Context, actor, space, project, caseID string) (HostedIncidentLinks, error) {
	result := HostedIncidentLinks{CaseID: caseID, Incidents: []incidents.IncidentView{}}
	if s == nil || s.incidentStore == nil || detectiveScope(actor, space, project) != nil || !detectiveID(caseID) {
		return result, ErrDetectiveUnavailable
	}
	var c detective.Case
	var environments []string
	err := s.project.db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		access, err := s.detectiveAccess(txCtx, tx, actor, space, project, false)
		if err != nil {
			return err
		}
		environments = access.Environments
		return readDetectiveTyped(txCtx, tx, space, project, models4datatug.DetectiveCasesCollection, caseID, &c)
	})
	if err != nil {
		return result, err
	}
	limit := 20
	if c.WorkItemID != "" {
		limit = 200
	}
	if len(c.IncidentRefs) > limit {
		return result, ErrDetectiveCapacity
	}
	for _, value := range c.IncidentRefs {
		ref, err := incidents.ParseIncidentRef(value)
		if err != nil || ref.StoreID != hostedIncidentStoreID(s.incidentStoreID, space, project) {
			return HostedIncidentLinks{}, ErrDetectiveUnauthorized
		}
		matched := false
		for _, environment := range environments {
			item, err := s.incidentStore.Projection(withHostedIncidentScope(ctx, actor, space, project, environment), ref, nil)
			if err == nil && incidentBelongsToProject(item, hostedIncidentProject(space, project, environment)) {
				view, viewErr := s.currentHostedIncidentView(ctx, actor, space, project, environment, item)
				if viewErr != nil {
					return result, viewErr
				}
				result.Incidents = append(result.Incidents, view)
				matched = true
				break
			}
		}
		if !matched {
			return HostedIncidentLinks{}, ErrDetectiveUnauthorized
		}
	}
	return result, nil
}

// IncidentAction uses Incidentius's durable mutation ID for a cross-store
// create; a retry after a crash replays Create, then safely retries the Case
// linkage. A private Detective operation receipt is committed with the Case.
func (s *DetectiveService) IncidentAction(ctx context.Context, actor string, request HostedIncidentAction) (HostedIncidentResponse, error) {
	var result HostedIncidentResponse
	if s == nil || s.incidentStore == nil {
		return result, ErrDetectiveUnavailable
	}
	if request.Storage != models4datatug.FirestoreStoreID || detectiveScope(actor, request.SpaceID, request.Project) != nil || !detectiveID(request.OperationID) || request.Environment == "" || request.IfMatch < 0 || !incidentActionShape(request) {
		return result, ErrDetectiveInvalid
	}
	if request.Type == "resolve" {
		return s.resolveIncident(ctx, actor, request)
	}
	if request.Type == "criterion-draft" || request.Type == "criterion-finalize" {
		return s.criterionAction(ctx, actor, request)
	}
	if request.Type == "append-message" {
		return s.appendIncidentMessage(ctx, actor, request)
	}
	digest, _ := models4datatug.DetectiveRequestDigest(request.SpaceID, request.Project, actor, "incident:"+request.Type, request)
	var existing bool
	var err error
	err = s.project.db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		access, err := s.detectiveAccess(txCtx, tx, actor, request.SpaceID, request.Project, true)
		if err != nil {
			return err
		}
		allowed := false
		for _, env := range access.Environments {
			allowed = allowed || env == request.Environment
		}
		if !allowed {
			return ErrDetectiveUnauthorized
		}
		r, receipt := models4datatug.NewDetectiveReceiptRecord(request.SpaceID, request.Project, actor, request.OperationID)
		if err := tx.Get(txCtx, r); err != nil && !record.IsNotFound(err) {
			return err
		}
		if r.Exists() {
			if !receipt.MatchesReplay(request.SpaceID, request.Project, actor, request.OperationID, "incident:"+request.Type, digest) || json.Unmarshal(receipt.Response, &result) != nil {
				return ErrDetectiveConflict
			}
			existing = true
		}
		return nil
	})
	if err != nil || existing {
		return result, err
	}
	scope := hostedIncidentProject(request.SpaceID, request.Project, request.Environment)
	storeID := hostedIncidentStoreID(s.incidentStoreID, request.SpaceID, request.Project)
	incidentContext := withHostedIncidentScope(ctx, actor, request.SpaceID, request.Project, request.Environment)
	var item incidents.Incident
	if request.Type == "create" {
		mutation, err := s.acceptIncidentCreate(ctx, actor, request, digest, scope)
		if err != nil {
			return result, err
		}
		created, err := s.incidentStore.Create(incidentContext, mutation)
		if err != nil {
			return result, ErrDetectiveUnavailable
		}
		item = created.Projection
	} else {
		ref, err := incidents.ParseIncidentRef(request.IncidentRef)
		if err != nil || ref.StoreID != storeID {
			return result, ErrDetectiveUnauthorized
		}
		item, err = s.incidentStore.Projection(incidentContext, ref, nil)
		if err != nil {
			return result, ErrDetectiveUnavailable
		}
	}
	if !incidentBelongsToProject(item, scope) {
		return result, ErrDetectiveUnauthorized
	}
	result.Incident, err = s.currentHostedIncidentView(ctx, actor, request.SpaceID, request.Project, request.Environment, item)
	if err != nil {
		return result, err
	}
	err = s.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		// Transaction implementations may replay this callback after a
		// concurrent write. A previous attempt's Case projection must never
		// turn a later link-pending receipt into an apparent successful link.
		result.Case, result.Receipt, result.CaseLinkStatus, result.LinkPendingReason = nil, "", "", ""
		if _, err := s.detectiveAccess(txCtx, tx, actor, request.SpaceID, request.Project, true); err != nil {
			return err
		}
		rr, receipt := models4datatug.NewDetectiveReceiptRecord(request.SpaceID, request.Project, actor, request.OperationID)
		if err := tx.Get(txCtx, rr); err != nil && !record.IsNotFound(err) {
			return err
		}
		if rr.Exists() {
			if !receipt.MatchesReplay(request.SpaceID, request.Project, actor, request.OperationID, "incident:"+request.Type, digest) || json.Unmarshal(receipt.Response, &result) != nil {
				return ErrDetectiveConflict
			}
			return nil
		}
		admittedAt := s.now().UTC()
		if admittedAt.IsZero() {
			return ErrDetectiveInvalid
		}
		persistReferences, err := prepareUnprojectedProjectWrite(txCtx, tx, datatug.ProjectLifecycleScope{ActorID: actor, Storage: models4datatug.FirestoreStoreID, SpaceID: request.SpaceID, Project: request.Project}, admittedAt)
		if err != nil {
			return err
		}
		if request.Type == "create" && request.CaseID == "" {
			at := s.now().UTC()
			result.Receipt = request.OperationID
			audit := detective.AuditEvent{ID: request.OperationID, At: at, Actor: actor, Action: "incident:create", Project: request.Project}
			if err := writeDetectiveAudit(txCtx, tx, request.SpaceID, request.Project, actor, request.OperationID, audit); err != nil {
				return err
			}
			encoded, _ := detectiveJSON(result)
			*receipt = models4datatug.DetectiveReceipt{Version: 1, SpaceID: request.SpaceID, ProjectID: request.Project, ActorID: actor, OperationID: request.OperationID, Action: "incident:create", RequestDigest: digest, Response: encoded, CreatedAt: at}
			if err := tx.Insert(txCtx, rr); err != nil {
				return err
			}
			return persistReferences()
		}
		caseID := request.CaseID
		if request.Type == "start-case" {
			caseID = request.Case.ID
		}
		caseRecord, caseDoc, err := readDetectiveDocument(txCtx, tx, request.SpaceID, request.Project, models4datatug.DetectiveCasesCollection, caseID)
		if err != nil {
			return err
		}
		canonical, gateErr := workLegacyAuthority(txCtx, tx, request.SpaceID, request.Project, "case", caseID)
		if gateErr != nil {
			return gateErr
		}
		if canonical != nil {
			return ErrDetectiveConflict
		} // relationships belong to Work
		at := s.now().UTC()
		var next detective.Case
		var audit detective.AuditEvent
		writeCase := true
		if request.Type == "start-case" {
			if caseRecord.Exists() || request.IfMatch != 0 {
				return ErrDetectiveConflict
			}
			if err := ensureDetectiveCatalogCapacity(txCtx, tx, request.SpaceID, request.Project, models4datatug.DetectiveCasesCollection, false); err != nil {
				return err
			}
			candidate := *request.Case
			candidate.Context, err = incidentCaseContext(item, scope)
			if err != nil {
				return err
			}
			candidate.IncidentRefs = []string{item.Ref.String()}
			next, audit, err = detective.CreateCase(candidate, actor, at)
			if err == nil {
				err = writeNewCaseEvents(txCtx, tx, request.SpaceID, request.Project, detective.Case{}, &next)
			}
		} else if !caseRecord.Exists() {
			if request.Type == "link" {
				return ErrDetectiveConflict
			}
			writeCase, result.CaseLinkStatus, result.LinkPendingReason = false, "link-pending", "case-unavailable"
		} else {
			var old detective.Case
			if json.Unmarshal(caseDoc.Payload, &old) != nil {
				return ErrDetectiveUnavailable
			}
			if request.Type == "link" && caseDoc.Revision != request.IfMatch {
				return ErrDetectiveConflict
			}
			for _, ref := range old.IncidentRefs {
				if ref == item.Ref.String() {
					if request.Type == "link" {
						return ErrDetectiveConflict
					}
					writeCase, result.CaseLinkStatus = false, "already-linked"
					result.Case = &old
					break
				}
			}
			if request.Type == "create" && writeCase && old.Status == "archived" {
				writeCase, result.CaseLinkStatus, result.LinkPendingReason = false, "link-pending", "case-archived"
			}
			if writeCase && len(old.IncidentRefs) >= 20 {
				if request.Type != "create" {
					return ErrDetectiveCapacity
				}
				writeCase, result.CaseLinkStatus, result.LinkPendingReason = false, "link-pending", "case-capacity"
			}
			if request.Type == "create" && writeCase && caseDoc.Revision != request.IfMatch {
				writeCase, result.CaseLinkStatus, result.LinkPendingReason = false, "link-pending", "case-changed"
			}
			if writeCase {
				candidate := old
				candidate.IncidentRefs = append(append([]string(nil), old.IncidentRefs...), item.Ref.String())
				next, audit, err = detective.UpdateCase(old, candidate, actor, at)
				if err == nil {
					err = writeNewCaseEvents(txCtx, tx, request.SpaceID, request.Project, old, &next)
				}
			}
		}
		if err != nil {
			return detectorError(err)
		}
		if writeCase {
			if err := writeDetectiveDocument(txCtx, tx, caseRecord, caseDoc, request.SpaceID, request.Project, models4datatug.DetectiveCasesCollection, caseID, next.Version, next, at); err != nil {
				return err
			}
			result.Case, result.CaseLinkStatus = &next, "linked"
		}
		result.Receipt = request.OperationID
		audit.ID, audit.At, audit.Actor = request.OperationID, at, actor
		audit.Action, audit.Project, audit.CaseID, audit.ErrorCode = "incident:"+request.Type, request.Project, caseID, result.LinkPendingReason
		if err := writeDetectiveAudit(txCtx, tx, request.SpaceID, request.Project, actor, request.OperationID, audit); err != nil {
			return err
		}
		encoded, _ := detectiveJSON(result)
		*receipt = models4datatug.DetectiveReceipt{Version: 1, SpaceID: request.SpaceID, ProjectID: request.Project, ActorID: actor, OperationID: request.OperationID, Action: "incident:" + request.Type, RequestDigest: digest, Response: encoded, CreatedAt: at}
		if err := tx.Insert(txCtx, rr); err != nil {
			return err
		}
		return persistReferences()
	})
	return result, err
}

func (s *DetectiveService) acceptIncidentCreate(ctx context.Context, actor string, request HostedIncidentAction, digest string, scope incidents.ProjectRef) (incidents.CreateMutation, error) {
	var mutation incidents.CreateMutation
	err := s.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		if _, err := s.detectiveAccess(txCtx, tx, actor, request.SpaceID, request.Project, true); err != nil {
			return err
		}
		id := models4datatug.DetectiveProjectScopeKey("incident-intent", actor, request.OperationID)
		r, doc, err := readDetectiveDocument(txCtx, tx, request.SpaceID, request.Project, models4datatug.DetectiveIncidentIntentsCollection, id)
		if err != nil {
			return err
		}
		if r.Exists() {
			var intent hostedIncidentIntent
			if json.Unmarshal(doc.Payload, &intent) != nil || intent.Version != 1 || intent.ActorID != actor || intent.RequestDigest != digest || intent.Mutation.MutationID != request.OperationID || intent.Mutation.PrimaryProject != scope {
				return ErrDetectiveConflict
			}
			mutation = intent.Mutation
			return nil
		}
		c := detective.Case{Context: request.Context}
		if request.CaseID != "" {
			if err := readDetectiveTyped(txCtx, tx, request.SpaceID, request.Project, models4datatug.DetectiveCasesCollection, request.CaseID, &c); err != nil {
				return err
			}
			if c.Version != request.IfMatch {
				return ErrDetectiveConflict
			}
			if len(c.IncidentRefs) >= 20 {
				return ErrDetectiveCapacity
			}
		}
		facts, err := caseIncidentFacts(c, scope)
		if err != nil {
			return err
		}
		at := s.now().UTC()
		mutation = incidents.CreateMutation{MutationID: request.OperationID, StoreID: hostedIncidentStoreID(s.incidentStoreID, request.SpaceID, request.Project), UID: "Detective-" + request.OperationID, Title: request.Title, Description: request.Description, At: at, Reporter: incidents.Actor{Kind: incidents.ActorHuman, ID: actor, Via: incidents.ActorViaWeb}, PrimaryProject: scope, CanonicalContext: investigation.Context{Facts: facts}}
		if mutation.Validate() != nil {
			return ErrDetectiveInvalid
		}
		persistReferences, err := prepareUnprojectedProjectWrite(txCtx, tx, datatug.ProjectLifecycleScope{ActorID: actor, Storage: models4datatug.FirestoreStoreID, SpaceID: request.SpaceID, Project: request.Project}, at)
		if err != nil {
			return err
		}
		intent := hostedIncidentIntent{Version: 1, ActorID: actor, RequestDigest: digest, Mutation: mutation, AcceptedAt: at}
		if err := writeDetectiveDocument(txCtx, tx, r, doc, request.SpaceID, request.Project, models4datatug.DetectiveIncidentIntentsCollection, id, 1, intent, at); err != nil {
			return err
		}
		if err := writeDetectiveAudit(txCtx, tx, request.SpaceID, request.Project, actor, request.OperationID+"-accepted", detective.AuditEvent{ID: request.OperationID + "-accepted", At: at, Actor: actor, Project: request.Project, Action: "incident:create-accepted", CaseID: request.CaseID}); err != nil {
			return err
		}
		return persistReferences()
	})
	return mutation, err
}

func incidentActionShape(r HostedIncidentAction) bool {
	if len(r.Description) > 4000 || len(r.Title) > 200 || strings.TrimSpace(r.Environment) != r.Environment {
		return false
	}
	if r.Type == "resolve" {
		return resolveActionShape(r)
	}
	if r.Run != nil || r.Recovery != nil || r.HumanNote != "" || r.CriteriaAccepted || r.ExpectedWorkVersion != 0 {
		return false
	}
	if r.Type == "criterion-draft" || r.Type == "criterion-finalize" {
		return criterionActionShape(r)
	}
	if r.Criterion != nil || r.CriterionVersion != 0 || r.Evidence != nil {
		return false
	}
	if r.Type != "append-message" && (r.Message != nil || r.ExpectedSeq != nil) {
		return false
	}
	switch r.Type {
	case "append-message":
		return r.Message != nil && r.ExpectedSeq != nil && *r.ExpectedSeq > 0 && r.IfMatch == 0 && r.IncidentRef != "" && r.CaseID == "" && r.Case == nil && r.Context == nil && r.Title == "" && r.Description == "" && validIncidentMessage(*r.Message)
	case "create":
		return (r.CaseID == "" && r.IfMatch == 0 || detectiveID(r.CaseID) && r.Context == nil) && r.IncidentRef == "" && r.Case == nil && strings.TrimSpace(r.Title) != ""
	case "link":
		return detectiveID(r.CaseID) && r.IncidentRef != "" && r.Case == nil && r.Context == nil && r.Title == "" && r.Description == ""
	case "start-case":
		return r.CaseID == "" && r.IncidentRef != "" && r.Case != nil && r.Context == nil && detectiveID(r.Case.ID) && len(r.Case.IncidentRefs) == 0 && r.Title == "" && r.Description == ""
	default:
		return false
	}
}

const maxHostedIncidentContextFacts = 500

const (
	caseScalarFactPrefix = "detective:scalar:"
	caseSetFactPrefix    = "detective:set:"
	caseRangeFactPrefix  = "detective:range:"
)

// Incidentius stores scalar Facts. Explicit IDs and range predicates retain
// the shape of a Detective set or range without flattening values into text.
func caseIncidentFacts(c detective.Case, scope incidents.ProjectRef) ([]investigation.Fact, error) {
	facts := make([]investigation.Fact, 0, len(c.Context))
	names := make([]string, 0, len(c.Context))
	for name := range c.Context {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		input := c.Context[name]
		if !detective.ValidParameterName(name) || input.Validate() != nil {
			return nil, ErrDetectiveInvalid
		}
		fact := func(id, condition string, value investigation.TypedValue) investigation.Fact {
			return investigation.Fact{ID: id, Entity: "case", Field: name, Value: value, Condition: condition, Origin: investigation.FactOriginContext, Scope: &scope}
		}
		switch {
		case input.Scalar != nil:
			facts = append(facts, fact(caseScalarFactPrefix+name, "", *input.Scalar))
		case input.Set != nil:
			for i, value := range input.Set.Values {
				facts = append(facts, fact(fmt.Sprintf("%s%s:%04d", caseSetFactPrefix, name, i), investigation.FactConditionEqual, value))
			}
		case input.Range != nil:
			facts = append(facts,
				fact(caseRangeFactPrefix+name+":start", investigation.FactConditionGreaterThanOrEqual, input.Range.Start),
				fact(caseRangeFactPrefix+name+":end", investigation.FactConditionLessThanOrEqual, input.Range.End))
		}
		if len(facts) > maxHostedIncidentContextFacts {
			return nil, ErrDetectiveCapacity
		}
	}
	if (investigation.Context{Facts: facts}).ValidateScoped() != nil {
		return nil, ErrDetectiveInvalid
	}
	return facts, nil
}

func incidentCaseContext(item incidents.Incident, scope incidents.ProjectRef) (map[string]detective.InputValue, error) {
	context := make(map[string]detective.InputValue)
	setFacts := make(map[string]map[int]investigation.TypedValue)
	rangeFacts := make(map[string]map[string]investigation.TypedValue)
	for _, fact := range item.CanonicalContext.Facts {
		reserved := strings.HasPrefix(fact.ID, caseScalarFactPrefix) || strings.HasPrefix(fact.ID, caseSetFactPrefix) || strings.HasPrefix(fact.ID, caseRangeFactPrefix)
		if fact.Scope == nil {
			if reserved {
				return nil, ErrDetectiveInvalid
			}
			continue
		}
		if *fact.Scope != scope {
			continue
		}
		if fact.Entity != "case" {
			if reserved {
				return nil, ErrDetectiveInvalid
			}
			continue
		}
		if !detective.ValidParameterName(fact.Field) {
			return nil, ErrDetectiveInvalid
		}
		if fact.Value.Validate() != nil {
			return nil, ErrDetectiveInvalid
		}
		name := fact.Field
		switch {
		case fact.ID == caseScalarFactPrefix+name && fact.Condition == "":
			if _, exists := context[name]; exists {
				return nil, ErrDetectiveInvalid
			}
			value := fact.Value
			context[name] = detective.InputValue{Scalar: &value}
		case strings.HasPrefix(fact.ID, caseSetFactPrefix+name+":"):
			if fact.Condition != investigation.FactConditionEqual {
				return nil, ErrDetectiveInvalid
			}
			indexText := strings.TrimPrefix(fact.ID, caseSetFactPrefix+name+":")
			index, err := strconv.Atoi(indexText)
			if err != nil || index < 0 || index >= maxHostedIncidentContextFacts || fmt.Sprintf("%04d", index) != indexText {
				return nil, ErrDetectiveInvalid
			}
			if setFacts[name] == nil {
				setFacts[name] = make(map[int]investigation.TypedValue)
			}
			if _, exists := setFacts[name][index]; exists {
				return nil, ErrDetectiveInvalid
			}
			setFacts[name][index] = fact.Value
		case strings.HasPrefix(fact.ID, caseRangeFactPrefix+name+":"):
			part := strings.TrimPrefix(fact.ID, caseRangeFactPrefix+name+":")
			if part != "start" && part != "end" || part == "start" && fact.Condition != investigation.FactConditionGreaterThanOrEqual || part == "end" && fact.Condition != investigation.FactConditionLessThanOrEqual {
				return nil, ErrDetectiveInvalid
			}
			if rangeFacts[name] == nil {
				rangeFacts[name] = make(map[string]investigation.TypedValue)
			}
			if _, exists := rangeFacts[name][part]; exists {
				return nil, ErrDetectiveInvalid
			}
			rangeFacts[name][part] = fact.Value
		default:
			// Every scoped Case fact must have a canonical scalar, set, or range
			// identity. Ignoring an unrecognized fact would silently narrow the
			// cohort reconstructed from this Incident.
			return nil, ErrDetectiveInvalid
		}
	}
	for name, indexed := range setFacts {
		if _, exists := context[name]; exists || rangeFacts[name] != nil {
			return nil, ErrDetectiveInvalid
		}
		values := make([]apicontract.TypedValue, len(indexed))
		for index, value := range indexed {
			if index >= len(values) {
				return nil, ErrDetectiveInvalid
			}
			values[index] = value
		}
		set := apicontract.TypedValueSet{Values: values}
		if set.Validate() != nil {
			return nil, ErrDetectiveInvalid
		}
		context[name] = detective.InputValue{Set: &set}
	}
	for name, bounds := range rangeFacts {
		if _, exists := context[name]; exists || len(bounds) != 2 {
			return nil, ErrDetectiveInvalid
		}
		value := detective.ValueRange{Type: "range", Start: bounds["start"], End: bounds["end"]}
		input := detective.InputValue{Range: &value}
		if input.Validate() != nil {
			return nil, ErrDetectiveInvalid
		}
		context[name] = input
	}
	if len(context) > maxHostedIncidentContextFacts {
		return nil, ErrDetectiveCapacity
	}
	return context, nil
}
