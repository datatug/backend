package facade4datatug

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/detective"
)

// Action applies one reviewed mutation with current project authorization,
// optimistic versions, immutable idempotency and metadata-only audit in the
// same retryable database transaction. Runs use a separate accept/execute/
// finalize path so external query execution is never retried by Firestore.
func (s *DetectiveService) Action(ctx context.Context, actor string, request HostedDetectiveAction) (HostedDetectiveResponse, error) {
	var result HostedDetectiveResponse
	if s == nil || request.Storage != models4datatug.FirestoreStoreID || detectiveScope(actor, request.SpaceID, request.Project) != nil ||
		!detectiveID(request.OperationID) || request.SecurityContextID != "" || request.IfMatch < 0 ||
		request.Type == "" {
		return result, ErrDetectiveInvalid
	}
	if request.Type == "run-check" || request.Type == "run-query-validators" {
		return s.runAction(ctx, actor, request)
	}
	digest, _ := models4datatug.DetectiveRequestDigest(request.SpaceID, request.Project, actor, request.Type, struct {
		IfMatch int64                   `json:"ifMatch"`
		Action  detective.ActionRequest `json:"action"`
	}{request.IfMatch, request.ActionRequest})
	err := s.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		gate := s.detectiveAccess
		switch request.Type {
		case "save-check", "save-validator", "save-query-validators", "save-scenario":
			gate = s.definitionMetadataAccess
		}
		if _, err := gate(txCtx, tx, actor, request.SpaceID, request.Project, true); err != nil {
			return err
		}
		switch request.Type {
		case "create-case", "update-case", "append-event", "apply-scenario", "record-scenario-step":
			caseID := request.CaseID
			if request.Case != nil {
				caseID = request.Case.ID
			}
			if !detectiveID(caseID) {
				return ErrDetectiveInvalid
			}
			if _, err := authorizeLegacyWorkMutation(txCtx, tx, s.project, actor, request.SpaceID, request.Project, "case", caseID, false); err != nil {
				return err
			}
		}
		rr, receipt := models4datatug.NewDetectiveReceiptRecord(request.SpaceID, request.Project, actor, request.OperationID)
		if err := tx.Get(txCtx, rr); err != nil && !record.IsNotFound(err) {
			return err
		}
		if rr.Exists() {
			if !receipt.MatchesReplay(request.SpaceID, request.Project, actor, request.OperationID, request.Type, digest) || json.Unmarshal(receipt.Response, &result) != nil {
				return ErrDetectiveConflict
			}
			return nil
		}
		if request.Type == "save-check" {
			if err := guardNativePostmortemWrite(txCtx, tx, actor, request.SpaceID, request.Project, "check", request.OperationID); err != nil {
				return err
			}
		}
		at := dal.NormalizeTime(s.now().UTC())
		if at.IsZero() {
			return ErrDetectiveUnavailable
		}
		persistReferences, err := prepareUnprojectedProjectWrite(txCtx, tx, datatug.ProjectLifecycleScope{ActorID: actor, Storage: models4datatug.FirestoreStoreID, SpaceID: request.SpaceID, Project: request.Project}, at)
		if err != nil {
			return err
		}
		var audit detective.AuditEvent
		result, audit, err = s.applyActionInTransaction(txCtx, tx, actor, request, at)
		if err != nil {
			return detectorError(err)
		}
		audit.Project = request.Project
		audit.ID = request.OperationID
		audit.At = at
		audit.Actor = actor
		if err := writeDetectiveAudit(txCtx, tx, request.SpaceID, request.Project, actor, request.OperationID, audit); err != nil {
			return err
		}
		if err := recordWatchCatalogChange(txCtx, tx, request, result, at); err != nil {
			return err
		}
		result.Receipt = request.OperationID
		encoded, _ := detectiveJSON(result)
		*receipt = models4datatug.DetectiveReceipt{Version: 1, SpaceID: request.SpaceID, ProjectID: request.Project, ActorID: actor, OperationID: request.OperationID, Action: request.Type, RequestDigest: digest, Response: encoded, CreatedAt: at}
		if err := tx.Insert(txCtx, rr); err != nil {
			return err
		}
		return persistReferences()
	})
	return result, err
}

func (s *DetectiveService) applyActionInTransaction(ctx context.Context, tx dal.ReadwriteTransaction, actor string, request HostedDetectiveAction, at time.Time) (HostedDetectiveResponse, detective.AuditEvent, error) {
	var result HostedDetectiveResponse
	var audit detective.AuditEvent
	space, project := request.SpaceID, request.Project
	switch request.Type {
	case "save-check":
		if request.Check == nil || !detectiveID(request.Check.ID) {
			return result, audit, ErrDetectiveInvalid
		}
		candidate := *request.Check
		r, doc, err := readDetectiveDocument(ctx, tx, space, project, models4datatug.DetectiveChecksCollection, candidate.ID)
		if err != nil {
			return result, audit, err
		}
		revision, err := nextDetectiveVersion(r, doc, request.IfMatch, candidate.Version)
		if err != nil {
			return result, audit, err
		}
		if err := ensureDetectiveCatalogCapacity(ctx, tx, space, project, models4datatug.DetectiveChecksCollection, r.Exists()); err != nil {
			return result, audit, err
		}
		candidate.Version, candidate.UpdatedAt, candidate.UpdatedBy = revision, at, actor
		reader := detectiveCatalogReader{tx: tx, space: space, project: project, checkOverride: &candidate}
		if _, err := detective.LoadCatalog(ctx, candidate.ID, "", reader); err != nil {
			return result, audit, err
		}
		if err := writeDetectiveDocument(ctx, tx, r, doc, space, project, models4datatug.DetectiveChecksCollection, candidate.ID, revision, candidate, at); err != nil {
			return result, audit, err
		}
		result.Check, result.Revision = &candidate, revision
		audit = detective.AuditEvent{ID: request.OperationID, At: at, Actor: actor, Action: request.Type, CheckID: candidate.ID}
	case "save-validator":
		if request.Validator == nil || !detectiveID(request.Validator.ID) {
			return result, audit, ErrDetectiveInvalid
		}
		candidate := *request.Validator
		r, doc, err := readDetectiveDocument(ctx, tx, space, project, models4datatug.DetectiveValidatorsCollection, candidate.ID)
		if err != nil {
			return result, audit, err
		}
		revision, err := nextDetectiveVersion(r, doc, request.IfMatch, candidate.Version)
		if err != nil {
			return result, audit, err
		}
		if err := ensureDetectiveCatalogCapacity(ctx, tx, space, project, models4datatug.DetectiveValidatorsCollection, r.Exists()); err != nil {
			return result, audit, err
		}
		candidate.Version = revision
		if err := detective.ValidatePublishedValidator(candidate); err != nil {
			return result, audit, err
		}
		if candidate.Validator.Kind == "check" {
			reader := detectiveCatalogReader{tx: tx, space: space, project: project, validatorOverride: &candidate}
			if _, err := detective.LoadCatalog(ctx, candidate.Validator.CheckID, "", reader); err != nil {
				return result, audit, err
			}
		}
		if err := writeDetectiveDocument(ctx, tx, r, doc, space, project, models4datatug.DetectiveValidatorsCollection, candidate.ID, revision, candidate, at); err != nil {
			return result, audit, err
		}
		result.Validator, result.Revision = &candidate, revision
		audit = detective.AuditEvent{ID: request.OperationID, At: at, Actor: actor, Action: request.Type}
	case "save-query-validators":
		if request.QueryValidators == nil {
			return result, audit, ErrDetectiveInvalid
		}
		candidate := *request.QueryValidators
		id := queryDocumentID(candidate.QueryID)
		if id == "" {
			return result, audit, ErrDetectiveInvalid
		}
		r, doc, err := readDetectiveDocument(ctx, tx, space, project, models4datatug.DetectiveQueryValidatorsCollection, id)
		if err != nil {
			return result, audit, err
		}
		revision, err := nextDetectiveVersion(r, doc, request.IfMatch, candidate.Version)
		if err != nil {
			return result, audit, err
		}
		if err := ensureDetectiveCatalogCapacity(ctx, tx, space, project, models4datatug.DetectiveQueryValidatorsCollection, r.Exists()); err != nil {
			return result, audit, err
		}
		candidate.Version = revision
		if err := detective.ValidateQueryValidators(candidate); err != nil {
			return result, audit, err
		}
		reader := detectiveCatalogReader{tx: tx, space: space, project: project, queryOverride: &candidate}
		if _, err := detective.LoadCatalog(ctx, "", candidate.QueryID, reader); err != nil {
			return result, audit, err
		}
		if err := writeDetectiveDocument(ctx, tx, r, doc, space, project, models4datatug.DetectiveQueryValidatorsCollection, id, revision, candidate, at); err != nil {
			return result, audit, err
		}
		result.QueryValidators, result.Revision = &candidate, revision
		audit = detective.AuditEvent{ID: request.OperationID, At: at, Actor: actor, Action: request.Type, QueryID: candidate.QueryID}
	case "save-scenario":
		if request.Scenario == nil || !detectiveID(request.Scenario.ID) {
			return result, audit, ErrDetectiveInvalid
		}
		candidate := *request.Scenario
		r, doc, err := readDetectiveDocument(ctx, tx, space, project, models4datatug.DetectiveScenariosCollection, candidate.ID)
		if err != nil {
			return result, audit, err
		}
		revision, err := nextDetectiveVersion(r, doc, request.IfMatch, candidate.Version)
		if err != nil {
			return result, audit, err
		}
		if err := ensureDetectiveCatalogCapacity(ctx, tx, space, project, models4datatug.DetectiveScenariosCollection, r.Exists()); err != nil {
			return result, audit, err
		}
		candidate.Version = revision
		if err := detective.ValidateScenario(candidate); err != nil {
			return result, audit, err
		}
		reader := detectiveCatalogReader{tx: tx, space: space, project: project}
		for _, step := range candidate.Steps {
			if step.Kind == "check" {
				if _, err := detective.LoadCatalog(ctx, step.Ref, "", reader); err != nil {
					return result, audit, err
				}
			} else if ok, err := reader.QueryExists(ctx, step.Ref); err != nil || !ok {
				return result, audit, detective.ErrNotFound
			}
		}
		if err := writeDetectiveDocument(ctx, tx, r, doc, space, project, models4datatug.DetectiveScenariosCollection, candidate.ID, revision, candidate, at); err != nil {
			return result, audit, err
		}
		result.Scenario, result.Revision = &candidate, revision
		audit = detective.AuditEvent{ID: request.OperationID, At: at, Actor: actor, Action: request.Type}
	case "create-case", "update-case", "append-event", "apply-scenario", "record-scenario-step":
		return s.caseActionInTransaction(ctx, tx, actor, request, at)
	default:
		return result, audit, ErrDetectiveInvalid
	}
	return result, audit, nil
}

func nextDetectiveVersion(r record.Record, doc *models4datatug.DetectiveDocument, expected, supplied int64) (int64, error) {
	if r.Exists() {
		if expected != doc.Revision || supplied != 0 && supplied != doc.Revision && supplied != doc.Revision+1 {
			return 0, ErrDetectiveConflict
		}
		return doc.Revision + 1, nil
	}
	if expected != 0 || supplied != 0 && supplied != 1 {
		return 0, ErrDetectiveConflict
	}
	return 1, nil
}

func ensureDetectiveCatalogCapacity(ctx context.Context, tx dal.ReadTransaction, space, project, collection string, existing bool) error {
	if existing {
		return nil
	}
	count := 0
	if err := listDetectiveDocuments(ctx, tx, space, project, collection, "", detectiveCatalogLimit, func([]byte) error { count++; return nil }); err != nil {
		return err
	}
	if count >= detectiveCatalogLimit {
		return ErrDetectiveCapacity
	}
	return nil
}

func (s *DetectiveService) caseActionInTransaction(ctx context.Context, tx dal.ReadwriteTransaction, actor string, request HostedDetectiveAction, at time.Time) (HostedDetectiveResponse, detective.AuditEvent, error) {
	var result HostedDetectiveResponse
	var audit detective.AuditEvent
	space, project := request.SpaceID, request.Project
	id := request.CaseID
	if request.Case != nil {
		id = request.Case.ID
	}
	if !detectiveID(id) {
		return result, audit, ErrDetectiveInvalid
	}
	r, doc, err := readDetectiveDocument(ctx, tx, space, project, models4datatug.DetectiveCasesCollection, id)
	if err != nil {
		return result, audit, err
	}
	if _, err = authorizeLegacyWorkMutation(ctx, tx, s.project, actor, space, project, "case", id, false); err != nil {
		return result, audit, err
	}
	var old detective.Case
	if r.Exists() && json.Unmarshal(doc.Payload, &old) != nil {
		return result, audit, ErrDetectiveUnavailable
	}
	if doc.WorkItemID != "" && request.Type == "update-case" && request.Case != nil && (request.Case.Title != old.Title || request.Case.Status != old.Status || request.Case.ClosureReason != old.ClosureReason) {
		// Shared metadata is edited through the Work API with its own version.
		return result, audit, ErrDetectiveConflict
	}
	var next detective.Case
	switch request.Type {
	case "create-case":
		if r.Exists() || request.IfMatch != 0 || request.Case == nil {
			return result, audit, ErrDetectiveConflict
		}
		if len(request.Case.IncidentRefs) != 0 {
			return result, audit, ErrDetectiveInvalid
		}
		if err := ensureDetectiveCatalogCapacity(ctx, tx, space, project, models4datatug.DetectiveCasesCollection, false); err != nil {
			return result, audit, err
		}
		next, audit, err = detective.CreateCase(*request.Case, actor, at)
	case "update-case":
		if !r.Exists() || request.IfMatch != doc.Revision || request.Case == nil {
			return result, audit, ErrDetectiveConflict
		}
		if !slices.Equal(request.Case.IncidentRefs, old.IncidentRefs) {
			return result, audit, ErrDetectiveInvalid
		}
		if request.Case.Status == "archived" {
			return result, audit, datatug.ErrProjectUsageIncomplete
		}
		next, audit, err = detective.UpdateCase(old, *request.Case, actor, at)
	case "append-event":
		if !r.Exists() || request.IfMatch != doc.Revision || request.Event == nil {
			return result, audit, ErrDetectiveConflict
		}
		var run *detective.CheckRun
		if request.Event.Type == "link-evidence" {
			run, err = readDetectiveRun(ctx, tx, space, project, request.Event.Ref)
			if err != nil {
				return result, audit, err
			}
			// A completed Case-bound run is linked during finalization only
			// while its accepted Case cohort still matches. CheckRun history
			// intentionally omits input values, so a later client link cannot
			// reconstruct that proof. Standalone evidence can be attached only
			// to a Case without an asserted cohort.
			if run.ExecutionStatus != "completed" || run.CaseID != "" || len(old.Context) != 0 {
				return result, audit, ErrDetectiveInvalid
			}
		}
		next, audit, err = detective.AppendCaseEvent(old, *request.Event, request.OperationID, run, actor, at)
	case "apply-scenario":
		if !r.Exists() || request.IfMatch != doc.Revision {
			return result, audit, ErrDetectiveConflict
		}
		var scenario detective.Scenario
		if err = readDetectiveTyped(ctx, tx, space, project, models4datatug.DetectiveScenariosCollection, request.ScenarioID, &scenario); err != nil {
			return result, audit, err
		}
		next, audit, err = detective.ApplyScenario(old, scenario, request.ApplicationID, actor, at)
	case "record-scenario-step":
		if !r.Exists() || request.IfMatch != doc.Revision {
			return result, audit, ErrDetectiveConflict
		}
		if request.Execution != nil {
			if request.StepStatus != "completed" || request.RunID != "" || request.QueryID == "" || request.Environment == "" || len(request.Inputs) != 0 {
				return result, audit, ErrDetectiveInvalid
			}
			_, _, _, snapshotInputs, snapshotErr := s.readAuthorizedSnapshotInTx(ctx, tx, actor, space, project, request.QueryID, request.Environment, *request.Execution)
			if snapshotErr != nil {
				return result, audit, snapshotErr
			}
			step, stepErr := appliedScenarioQueryStep(old, request.ApplicationID, request.StepID, request.QueryID)
			if stepErr != nil {
				return result, audit, stepErr
			}
			if err := detective.MatchScenarioQueryCohort(step, old.Context, snapshotInputs); err != nil {
				return result, audit, err
			}
			proof := detective.ScenarioQueryProof{Execution: *request.Execution, QueryID: request.QueryID, Environment: request.Environment, ExecutionStatus: "completed"}
			next, audit, err = detective.RecordScenarioQueryStep(old, request.ApplicationID, request.StepID, proof, actor, at)
			break
		}
		var run *detective.CheckRun
		var runLinked bool
		if request.StepStatus == "completed" {
			run, err = readDetectiveRun(ctx, tx, space, project, request.RunID)
			if err != nil {
				return result, audit, err
			}
			runLinked, err = hasDetectiveCaseRunLink(ctx, tx, space, project, id, request.RunID)
			if err != nil {
				return result, audit, err
			}
		}
		next, audit, err = detective.RecordScenarioStep(old, request.ApplicationID, request.StepID, request.StepStatus, request.RunID, run, runLinked, actor, at)
	}
	if err != nil {
		return result, audit, err
	}
	if request.Type == "append-event" && request.Event.Type == "link-evidence" {
		if err := writeDetectiveCaseRunLink(ctx, tx, space, project, id, request.Event.Ref, actor, at); err != nil {
			return result, audit, err
		}
	}
	if err := writeNewCaseEvents(ctx, tx, space, project, old, &next); err != nil {
		return result, audit, err
	}
	trimDetectiveCaseRunProjection(&next)
	if err := writeDetectiveDocument(ctx, tx, r, doc, space, project, models4datatug.DetectiveCasesCollection, id, next.Version, next, at); err != nil {
		return result, audit, err
	}
	result.Case, result.Revision = &next, next.Version
	return result, audit, nil
}

// Use the applied snapshot, never a subsequently edited Scenario definition.
// Match the receipt position too, because Core records progress at that index.
func appliedScenarioQueryStep(c detective.Case, applicationID, stepID, queryID string) (detective.ScenarioStep, error) {
	for _, application := range c.ScenarioApplications {
		if application.ID != applicationID {
			continue
		}
		if len(application.Steps) != len(application.Snapshot.Steps) {
			return detective.ScenarioStep{}, ErrDetectiveInvalid
		}
		for i, receipt := range application.Steps {
			if receipt.StepID != stepID {
				continue
			}
			step := application.Snapshot.Steps[i]
			if step.ID != stepID || step.Kind != "query" || step.Ref != queryID {
				return detective.ScenarioStep{}, ErrDetectiveInvalid
			}
			return step, nil
		}
		break
	}
	return detective.ScenarioStep{}, ErrDetectiveInvalid
}

func readDetectiveTyped(ctx context.Context, tx dal.ReadTransaction, space, project, collection, id string, out any) error {
	r, doc, err := readDetectiveDocument(ctx, tx, space, project, collection, id)
	if err != nil {
		return err
	}
	if !r.Exists() {
		return detective.ErrNotFound
	}
	if json.Unmarshal(doc.Payload, out) != nil {
		return ErrDetectiveUnavailable
	}
	return nil
}

func readDetectiveRun(ctx context.Context, tx dal.ReadTransaction, space, project, id string) (*detective.CheckRun, error) {
	var run detective.CheckRun
	if err := readDetectiveTyped(ctx, tx, space, project, models4datatug.DetectiveRunsCollection, id, &run); err != nil {
		return nil, err
	}
	return &run, nil
}

func detectiveCaseRunLinkID(caseID, runID string) string {
	h := sha256.Sum256([]byte(caseID + "\x00" + runID))
	return hex.EncodeToString(h[:])
}

func hasDetectiveCaseRunLink(ctx context.Context, tx dal.ReadTransaction, space, project, caseID, runID string) (bool, error) {
	r, doc, err := readDetectiveDocument(ctx, tx, space, project, models4datatug.DetectiveCaseRunLinksCollection, detectiveCaseRunLinkID(caseID, runID))
	if err != nil || !r.Exists() {
		return false, err
	}
	var link detective.CaseRunLink
	if json.Unmarshal(doc.Payload, &link) != nil || link.CaseID != caseID || link.RunID != runID || link.Actor == "" || link.At.IsZero() {
		return false, ErrDetectiveUnavailable
	}
	return true, nil
}

func writeDetectiveCaseRunLink(ctx context.Context, tx dal.ReadwriteTransaction, space, project, caseID, runID, actor string, at time.Time) error {
	id := detectiveCaseRunLinkID(caseID, runID)
	r, doc, err := readDetectiveDocument(ctx, tx, space, project, models4datatug.DetectiveCaseRunLinksCollection, id)
	if err != nil {
		return err
	}
	if r.Exists() {
		return ErrDetectiveConflict
	}
	return writeDetectiveDocument(ctx, tx, r, doc, space, project, models4datatug.DetectiveCaseRunLinksCollection, id, 1, detective.CaseRunLink{CaseID: caseID, RunID: runID, At: at, Actor: actor}, at)
}

// The Case document keeps only a small recent window. Every event, including
// those trimmed from the window, has an ordinal direct-read record.
func writeNewCaseEvents(ctx context.Context, tx dal.ReadwriteTransaction, space, project string, old detective.Case, next *detective.Case) error {
	start := old.TimelineOffset + len(old.Timeline)
	if old.ID == "" {
		start = 0
	}
	if len(next.Timeline) < len(old.Timeline) {
		return ErrDetectiveConflict
	}
	newEvents := next.Timeline[len(old.Timeline):]
	for i, event := range newEvents {
		id := fmt.Sprintf("%s-%012d", next.ID, start+i)
		r, doc := models4datatug.NewDetectiveDocumentRecord(space, project, models4datatug.DetectiveCaseEventsCollection, id)
		if err := writeDetectiveDocument(ctx, tx, r, doc, space, project, models4datatug.DetectiveCaseEventsCollection, id, 1, event, event.At); err != nil {
			return err
		}
	}
	if len(next.Timeline) > 40 {
		trim := len(next.Timeline) - 40
		next.Timeline = append([]detective.CaseEvent(nil), next.Timeline[trim:]...)
		next.TimelineOffset += trim
	}
	return nil
}

// Run links and full history live in direct records. The Case document is a
// bounded recent projection so years of executions do not exceed Firestore's
// document limit or make routine Case edits impossible.
func trimDetectiveCaseRunProjection(next *detective.Case) {
	const recentRunLimit = 40
	if len(next.RunRefs) > recentRunLimit {
		next.RunRefs = append([]string(nil), next.RunRefs[len(next.RunRefs)-recentRunLimit:]...)
	}
	userEvidence := make([]detective.EvidenceRef, 0, len(next.Evidence))
	runEvidence := make([]detective.EvidenceRef, 0, len(next.Evidence))
	for _, evidence := range next.Evidence {
		if evidence.Kind == "check-run" {
			runEvidence = append(runEvidence, evidence)
		} else {
			userEvidence = append(userEvidence, evidence)
		}
	}
	if len(runEvidence) > recentRunLimit {
		pinned := make(map[string]bool)
		for _, finding := range next.Findings {
			for _, ref := range finding.EvidenceRefs {
				pinned[ref] = true
			}
		}
		retained := make([]detective.EvidenceRef, 0, len(runEvidence))
		for i, evidence := range runEvidence {
			if i >= len(runEvidence)-recentRunLimit || pinned[evidence.ID] {
				retained = append(retained, evidence)
			}
		}
		runEvidence = retained
	}
	next.Evidence = append(userEvidence, runEvidence...)
}

func writeDetectiveAudit(ctx context.Context, tx dal.ReadwriteTransaction, space, project, actor, operation string, audit detective.AuditEvent) error {
	h := sha256.Sum256([]byte(actor + "\x00" + operation))
	id := hex.EncodeToString(h[:])
	r, item := models4datatug.NewDetectiveAuditRecord(space, project, id)
	*item = models4datatug.DetectiveAudit{Version: 1, SpaceID: space, ProjectID: project, Event: audit}
	return tx.Insert(ctx, r)
}

func queryDocumentID(id string) string {
	if id == "" || strings.HasPrefix(id, "/") || strings.HasSuffix(id, "/") || strings.ContainsAny(id, "\\") {
		return ""
	}
	for _, part := range strings.Split(id, "/") {
		if !validSharedQueryPathSegment(part) {
			return ""
		}
	}
	h := sha256.Sum256([]byte(id))
	return hex.EncodeToString(h[:])
}

type detectiveCatalogReader struct {
	tx                dal.ReadTransaction
	space, project    string
	checkOverride     *detective.Check
	validatorOverride *detective.PublishedValidator
	queryOverride     *detective.QueryValidators
}

func (r detectiveCatalogReader) GetCheck(ctx context.Context, id string) (detective.Check, error) {
	if r.checkOverride != nil && r.checkOverride.ID == id {
		return *r.checkOverride, nil
	}
	var value detective.Check
	err := readDetectiveTyped(ctx, r.tx, r.space, r.project, models4datatug.DetectiveChecksCollection, id, &value)
	return value, err
}
func (r detectiveCatalogReader) GetPublishedValidator(ctx context.Context, id string) (detective.PublishedValidator, error) {
	if r.validatorOverride != nil && r.validatorOverride.ID == id {
		return *r.validatorOverride, nil
	}
	var value detective.PublishedValidator
	err := readDetectiveTyped(ctx, r.tx, r.space, r.project, models4datatug.DetectiveValidatorsCollection, id, &value)
	return value, err
}
func (r detectiveCatalogReader) GetQueryValidators(ctx context.Context, id string) (detective.QueryValidators, bool, error) {
	if r.queryOverride != nil && r.queryOverride.QueryID == id {
		return *r.queryOverride, true, nil
	}
	var value detective.QueryValidators
	key := queryDocumentID(id)
	if key == "" {
		return value, false, detective.ErrInvalid
	}
	rec, doc, err := readDetectiveDocument(ctx, r.tx, r.space, r.project, models4datatug.DetectiveQueryValidatorsCollection, key)
	if err != nil || !rec.Exists() {
		return value, false, err
	}
	if json.Unmarshal(doc.Payload, &value) != nil || value.QueryID != id {
		return value, false, ErrDetectiveUnavailable
	}
	return value, true, nil
}
func (r detectiveCatalogReader) QueryExists(ctx context.Context, id string) (bool, error) {
	folder, queryID, err := splitDetectiveQueryID(id)
	if err != nil {
		return false, err
	}
	rec, item := models4datatug.NewSharedProjectQueryRecord(r.space, r.project, folder, queryID)
	if err := r.tx.Get(ctx, rec); err != nil && !record.IsNotFound(err) {
		return false, err
	}
	return rec.Exists() && item.Validate() == nil, nil
}

func splitDetectiveQueryID(id string) (string, string, error) {
	if queryDocumentID(id) == "" {
		return "", "", detective.ErrInvalid
	}
	parts := strings.Split(id, "/")
	if len(parts) == 1 {
		return "~", parts[0], nil
	}
	return strings.Join(parts[:len(parts)-1], "/"), parts[len(parts)-1], nil
}
