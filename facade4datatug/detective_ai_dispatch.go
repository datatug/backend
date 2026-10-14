package facade4datatug

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/dalgo/dtql"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/detectiveai"
)

func (p hostedAIPorts) Dispatch(ctx context.Context, command detectiveai.Command) (detectiveai.Receipt, error) {
	var result detectiveai.Receipt
	if command.Scope != p.scope || command.Proposal.Scope != p.scope || command.Binding.Project != p.scope.Key || command.Binding.Actor != p.scope.Actor || command.Binding.ResourceID != command.Proposal.ID || command.OperationID == "" {
		return result, detectiveai.ErrUnauthorized
	}
	if command.Proposal.Draft.Kind == detectiveai.KindRun {
		return p.dispatchRun(ctx, command)
	}
	err := p.s.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		access, err := p.s.detectiveAccess(txCtx, tx, p.scope.Actor, p.space, p.scope.Project, true)
		if err != nil || !access.CanSave {
			return detectiveai.ErrUnauthorized
		}
		r, stored := models4datatug.NewDetectiveReceiptRecord(p.space, p.scope.Project, p.scope.Actor, command.OperationID)
		if err := tx.Get(txCtx, r); err != nil && !record.IsNotFound(err) {
			return err
		}
		if r.Exists() {
			if !stored.MatchesReplay(p.space, p.scope.Project, p.scope.Actor, command.OperationID, command.Binding.Action, command.Binding.PayloadDigest) || json.Unmarshal(stored.Response, &result) != nil {
				return detective.ErrConflict
			}
			return nil
		}
		var proposal detectiveai.Proposal
		if err := p.getInTx(txCtx, tx, command.Proposal.ID, &proposal); err != nil {
			return err
		}
		if proposal.Digest != command.Proposal.Digest {
			return detectiveai.ErrInvalid
		}
		if err := p.authorizeSourcesInTx(txCtx, tx, proposal.Sources); err != nil {
			return err
		}
		current, err := p.s.aiSnapshotInTx(txCtx, tx, p.scope.Actor, p.space, p.scope.Project)
		if err != nil {
			return err
		}
		if current.CatalogRevision != proposal.Basis.CatalogRevision {
			return detectiveai.ErrStale
		}
		at := p.s.now().UTC()
		resourceID, audit, err := p.applyConfirmedInTx(txCtx, tx, command, access)
		if err != nil {
			return err
		}
		result = detectiveai.Receipt{OperationID: command.OperationID, ScopeKey: p.scope.Key, Project: p.scope.Project, Actor: p.scope.Actor, ProposalID: proposal.ID, PayloadDigest: command.Binding.PayloadDigest, ResourceID: resourceID, At: at}
		audit.ID, audit.At, audit.Actor, audit.Project, audit.Action = command.OperationID, at, p.scope.Actor, p.scope.Project, command.Binding.Action
		if err := writeDetectiveAudit(txCtx, tx, p.space, p.scope.Project, p.scope.Actor, command.OperationID, audit); err != nil {
			return err
		}
		encoded, err := detectiveJSON(result)
		if err != nil {
			return err
		}
		*stored = models4datatug.DetectiveReceipt{Version: 1, SpaceID: p.space, ProjectID: p.scope.Project, ActorID: p.scope.Actor, OperationID: command.OperationID, Action: command.Binding.Action, RequestDigest: command.Binding.PayloadDigest, Response: encoded, CreatedAt: at}
		return tx.Insert(txCtx, r)
	})
	return result, err
}

func (p hostedAIPorts) applyConfirmedInTx(ctx context.Context, tx dal.ReadwriteTransaction, command detectiveai.Command, access sharedProjectQueryAccess) (string, detective.AuditEvent, error) {
	var audit detective.AuditEvent
	draft := command.Proposal.Draft
	request := HostedDetectiveAction{Storage: models4datatug.FirestoreStoreID, SpaceID: p.space, OperationID: command.OperationID}
	request.Project = p.scope.Project
	switch draft.Kind {
	case detectiveai.KindCheck:
		if draft.Check == nil {
			return "", audit, detectiveai.ErrInvalid
		}
		candidate := *draft.Check
		candidate.Version = 0
		request.Type, request.Check = "save-check", &candidate
		request.IfMatch = p.aiExistingVersion(ctx, tx, models4datatug.DetectiveChecksCollection, candidate.ID)
		if request.IfMatch < 0 {
			return "", audit, detectiveai.ErrStale
		}
		response, event, err := p.s.applyActionInTransaction(ctx, tx, p.scope.Actor, request, p.s.now().UTC())
		if err != nil || response.Check == nil {
			return "", audit, detectorError(err)
		}
		return candidate.ID, event, nil
	case detectiveai.KindValidator:
		if draft.Validator == nil {
			return "", audit, detectiveai.ErrInvalid
		}
		candidate := *draft.Validator
		candidate.Version = 0
		request.Type, request.Validator = "save-validator", &candidate
		request.IfMatch = p.aiExistingVersion(ctx, tx, models4datatug.DetectiveValidatorsCollection, candidate.ID)
		if request.IfMatch < 0 {
			return "", audit, detectiveai.ErrStale
		}
		response, event, err := p.s.applyActionInTransaction(ctx, tx, p.scope.Actor, request, p.s.now().UTC())
		if err != nil || response.Validator == nil {
			return "", audit, detectorError(err)
		}
		return candidate.ID, event, nil
	case detectiveai.KindScenario:
		if draft.Scenario == nil {
			return "", audit, detectiveai.ErrInvalid
		}
		candidate := *draft.Scenario
		candidate.Version = 0
		request.Type, request.Scenario = "save-scenario", &candidate
		request.IfMatch = p.aiExistingVersion(ctx, tx, models4datatug.DetectiveScenariosCollection, candidate.ID)
		if request.IfMatch < 0 {
			return "", audit, detectiveai.ErrStale
		}
		response, event, err := p.s.applyActionInTransaction(ctx, tx, p.scope.Actor, request, p.s.now().UTC())
		if err != nil || response.Scenario == nil {
			return "", audit, detectorError(err)
		}
		return candidate.ID, event, nil
	case detectiveai.KindCase:
		if draft.Case == nil {
			return "", audit, detectiveai.ErrInvalid
		}
		edit := draft.Case
		var current detective.Case
		if err := readDetectiveTyped(ctx, tx, p.space, p.scope.Project, models4datatug.DetectiveCasesCollection, edit.CaseID, &current); err != nil {
			return "", audit, err
		}
		if current.Version != edit.ExpectedVersion {
			return "", audit, detectiveai.ErrStale
		}
		candidate := current
		if edit.Title != "" {
			candidate.Title = edit.Title
		}
		if edit.Context != nil {
			candidate.Context = make(map[string]detective.InputValue, len(current.Context)+len(edit.Context))
			for name, value := range current.Context {
				candidate.Context[name] = value
			}
			for name, value := range edit.Context {
				candidate.Context[name] = value
			}
		}
		if edit.Findings != nil {
			candidate.Findings = edit.Findings
		}
		if edit.Status != "" {
			candidate.Status = edit.Status
		}
		if edit.ClosureReason != "" {
			candidate.ClosureReason = edit.ClosureReason
		}
		request.Type, request.Case, request.IfMatch = "update-case", &candidate, edit.ExpectedVersion
		response, event, err := p.s.applyActionInTransaction(ctx, tx, p.scope.Actor, request, p.s.now().UTC())
		if err != nil || response.Case == nil {
			return "", audit, detectorError(err)
		}
		return edit.CaseID, event, nil
	case detectiveai.KindQuery:
		return p.saveConfirmedQueryInTx(ctx, tx, command, access)
	default:
		return "", audit, detectiveai.ErrUnsupported
	}
}

func (p hostedAIPorts) aiExistingVersion(ctx context.Context, tx dal.ReadTransaction, collection, id string) int64 {
	r, doc, err := readDetectiveDocument(ctx, tx, p.space, p.scope.Project, collection, id)
	if err != nil {
		return -1
	}
	if !r.Exists() {
		return 0
	}
	return doc.Revision
}

// Query drafts carry no physical source authority. Existing queries retain
// their admitted mapping; a new draft may inherit only an unambiguous mapping
// from a saved query with the same server-recognized connection identifier.
func (p hostedAIPorts) saveConfirmedQueryInTx(ctx context.Context, tx dal.ReadwriteTransaction, command detectiveai.Command, access sharedProjectQueryAccess) (string, detective.AuditEvent, error) {
	var audit detective.AuditEvent
	draft := command.Proposal.Draft.Query
	if draft == nil {
		return "", audit, detectiveai.ErrInvalid
	}
	folder, id, err := splitDetectiveQueryID(draft.ID)
	if err != nil {
		return "", audit, err
	}
	r, stored := models4datatug.NewSharedProjectQueryRecord(p.space, p.scope.Project, folder, id)
	if err := tx.Get(ctx, r); err != nil && !record.IsNotFound(err) {
		return "", audit, err
	}
	var candidate datatug.QueryDefWithFolderPath
	if r.Exists() {
		if stored.Validate() != nil || stored.Revision != draft.ExpectedRevision {
			return "", audit, detectiveai.ErrStale
		}
		candidate = stored.Query
		if draft.ConnectionID != candidate.ConnectionID {
			return "", audit, detectiveai.ErrUnauthorized
		}
	} else {
		if draft.ExpectedRevision != "" {
			return "", audit, detectiveai.ErrStale
		}
		// The model's connection ID is only a selector. This service resolves
		// actual routing from an existing admitted saved query in this project.
		candidate, err = p.aiQueryTemplateInTx(ctx, tx, draft.ConnectionID, datatug.QueryType(draft.Type), access)
		if err != nil {
			return "", audit, err
		}
		candidate.FolderPath = folder
	}
	candidate.ID, candidate.Title, candidate.Type, candidate.Text = id, draft.Title, datatug.QueryType(draft.Type), draft.Text
	candidate.Parameters = make(datatug.Parameters, len(draft.Inputs))
	for i, input := range draft.Inputs {
		candidate.Parameters[i] = datatug.ParameterDef{ID: input.Name, Type: string(input.Type), IsRequired: input.Required, IsMultiValue: input.Cardinality == "set"}
	}
	if candidate.Validate() != nil {
		return "", audit, detectiveai.ErrInvalid
	}
	if err := validateAIQuerySource(candidate); err != nil {
		return "", audit, err
	}
	encoded, err := detectiveJSON(candidate)
	if err != nil || len(encoded) > models4datatug.MaxSharedProjectQueryBytes {
		return "", audit, detectiveai.ErrInvalid
	}
	admitted := false
	for _, environment := range access.Environments {
		if admittedHostedQuerySource(access, environment, encoded) == nil {
			admitted = true
			break
		}
	}
	if !admitted {
		return "", audit, detectiveai.ErrUnauthorized
	}
	if err := p.s.project.verifyQueryProjectWriteService(ctx, tx, access, p.s.now().UTC()); err != nil {
		return "", audit, err
	}
	revision := models4datatug.SharedProjectQueryRevision(candidate)
	if revision == "" {
		return "", audit, detectiveai.ErrInvalid
	}
	*stored = models4datatug.SharedProjectQuery{Version: 1, SpaceID: p.space, ProjectID: p.scope.Project, FolderPath: folder, QueryID: id, Query: candidate, Revision: revision, UpdatedAt: p.s.now().UTC()}
	if stored.Validate() != nil {
		return "", audit, detectiveai.ErrInvalid
	}
	if r.Exists() {
		err = tx.Set(ctx, r)
	} else {
		err = tx.Insert(ctx, r)
	}
	return draft.ID, detective.AuditEvent{QueryID: draft.ID}, err
}

func (p hostedAIPorts) aiQueryTemplateInTx(ctx context.Context, tx dal.ReadTransaction, selector string, queryType datatug.QueryType, access sharedProjectQueryAccess) (datatug.QueryDefWithFolderPath, error) {
	var selected datatug.QueryDefWithFolderPath
	if selector == "" || len(selector) > 128 {
		return selected, detectiveai.ErrInvalid
	}
	projectRecord, _ := models4datatug.NewSharedProjectRecord(p.space, p.scope.Project)
	query := dal.From(dal.NewCollectionRef(models4datatug.SharedProjectQueriesCollection, "", projectRecord.Key())).NewQuery().OrderBy(dal.Ascending(dal.DocumentID())).Limit(201).SelectIntoRecord(func() record.Record {
		return record.NewRecordWithIncompleteKey(models4datatug.SharedProjectQueriesCollection, reflect.String, new(models4datatug.SharedProjectQuery))
	})
	reader, err := tx.ExecuteQueryToRecordsReader(ctx, query)
	if err != nil {
		return selected, err
	}
	defer func() { _ = reader.Close() }()
	var found bool
	count := 0
	for {
		row, err := reader.Next()
		if errors.Is(err, dal.ErrNoMoreRecords) || errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return selected, err
		}
		count++
		if count > 200 {
			return selected, ErrDetectiveCapacity
		}
		stored, ok := row.Data().(*models4datatug.SharedProjectQuery)
		if !ok || stored.Validate() != nil || stored.SpaceID != p.space || stored.ProjectID != p.scope.Project {
			return selected, ErrDetectiveUnavailable
		}
		template := stored.Query
		if template.Type != queryType || template.Federation == nil || len(template.Federation.Tables) != 1 || len(template.Federation.Lookups) != 0 {
			continue
		}
		table := template.Federation.Tables[0]
		queryRef := template.FolderPath + "/" + template.ID
		if selector != queryRef && selector != template.ConnectionID && selector != table.Database+"."+table.Name {
			continue
		}
		encoded, err := detectiveJSON(template)
		if err != nil {
			return selected, err
		}
		admitted := false
		for _, environment := range access.Environments {
			if admittedHostedQuerySource(access, environment, encoded) == nil {
				admitted = true
				break
			}
		}
		if !admitted {
			continue
		}
		if found {
			return selected, detectiveai.ErrInvalid
		}
		selected, found = template, true
	}
	if !found {
		return selected, detectiveai.ErrUnauthorized
	}
	// A new query inherits only an already admitted source and its typed
	// result shape. The executor still parses the edited text and requires its
	// physical From sources to match that declaration exactly.
	selected.Parameters = nil
	selected.Capture = nil
	return selected, nil
}

// A source-template selector never grants authority to write a query against
// a different physical collection. The protected executor repeats these
// checks and validates actual field names against the current source schema.
func validateAIQuerySource(query datatug.QueryDefWithFolderPath) error {
	if query.Type != datatug.QueryTypeDTQL || query.Federation == nil || len(query.Federation.Tables) != 1 || len(query.Federation.Lookups) != 0 || len(query.Targets) != 0 || len(query.Recordsets) != 1 || len(query.Recordsets[0].Columns) == 0 {
		return detectiveai.ErrInvalid
	}
	parsed, err := dtql.Deserialize([]byte(query.Text))
	if err != nil || parsed.Limit() < 1 || parsed.Limit() > maxHostedRows || dal.HasSubquery(parsed) || dal.ValidateQueryScope(parsed) != nil {
		return detectiveai.ErrInvalid
	}
	table := query.Federation.Tables[0]
	declared := map[string]bool{table.Database + "/" + table.Name: true}
	seen := make(map[string]bool, 1)
	if err := admittedOVDBFrom(parsed.From(), declared, seen); err != nil || len(seen) != 1 {
		return detectiveai.ErrUnauthorized
	}
	return nil
}

func (p hostedAIPorts) dispatchRun(ctx context.Context, command detectiveai.Command) (detectiveai.Receipt, error) {
	draft := command.Proposal.Draft.Run
	if draft == nil {
		return detectiveai.Receipt{}, detectiveai.ErrInvalid
	}
	h := sha256.Sum256([]byte(p.scope.Key + ":" + p.scope.Actor + ":" + command.OperationID))
	internalID := "ai-run-" + hex.EncodeToString(h[:16])
	request := HostedDetectiveAction{Storage: models4datatug.FirestoreStoreID, SpaceID: p.space, OperationID: internalID,
		ActionRequest:  detective.ActionRequest{Project: p.scope.Project, Type: "run-check", CheckID: draft.CheckID, CaseID: draft.CaseID, Environment: draft.Environment, Inputs: draft.Inputs},
		aiConfirmation: &aiRunConfirmation{ports: p, command: command},
	}
	if _, err := p.s.runAction(ctx, p.scope.Actor, request); err != nil {
		return detectiveai.Receipt{}, err
	}
	result, found, err := p.PriorReceipt(ctx, p.scope, command.OperationID)
	if err != nil {
		return detectiveai.Receipt{}, err
	}
	if !found {
		return detectiveai.Receipt{}, ErrDetectiveUnavailable
	}
	return result, nil
}

type aiRunConfirmation struct {
	ports   hostedAIPorts
	command detectiveai.Command
}

func (c aiRunConfirmation) accept(ctx context.Context, tx dal.ReadwriteTransaction, at time.Time, runID string) error {
	p, command := c.ports, c.command
	r, stored := models4datatug.NewDetectiveReceiptRecord(p.space, p.scope.Project, p.scope.Actor, command.OperationID)
	if err := tx.Get(ctx, r); err != nil && !record.IsNotFound(err) {
		return err
	}
	if r.Exists() {
		return detective.ErrConflict
	}
	var proposal detectiveai.Proposal
	if err := p.getInTx(ctx, tx, command.Proposal.ID, &proposal); err != nil {
		return err
	}
	if proposal.Digest != command.Proposal.Digest {
		return detectiveai.ErrInvalid
	}
	if err := p.authorizeSourcesInTx(ctx, tx, proposal.Sources); err != nil {
		return err
	}
	current, err := p.s.aiSnapshotInTx(ctx, tx, p.scope.Actor, p.space, p.scope.Project)
	if err != nil {
		return err
	}
	if current.CatalogRevision != proposal.Basis.CatalogRevision {
		return detectiveai.ErrStale
	}
	result := detectiveai.Receipt{OperationID: command.OperationID, ScopeKey: p.scope.Key, Project: p.scope.Project, Actor: p.scope.Actor, ProposalID: proposal.ID, PayloadDigest: command.Binding.PayloadDigest, ResourceID: runID, At: at}
	if err := writeDetectiveAudit(ctx, tx, p.space, p.scope.Project, p.scope.Actor, command.OperationID, detective.AuditEvent{ID: command.OperationID, At: at, Actor: p.scope.Actor, Project: p.scope.Project, Action: command.Binding.Action, CaseID: proposal.Draft.Run.CaseID, CheckID: proposal.Draft.Run.CheckID, RunID: runID, Environment: proposal.Draft.Run.Environment}); err != nil {
		return err
	}
	encoded, err := detectiveJSON(result)
	if err != nil {
		return err
	}
	*stored = models4datatug.DetectiveReceipt{Version: 1, SpaceID: p.space, ProjectID: p.scope.Project, ActorID: p.scope.Actor, OperationID: command.OperationID, Action: command.Binding.Action, RequestDigest: command.Binding.PayloadDigest, Response: encoded, CreatedAt: at}
	return tx.Insert(ctx, r)
}
