package facade4datatug

import (
	"context"
	"encoding/json"
	"reflect"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
)

// captureSessionPin reads executable definitions through their native authority.
// Clients supply references only; all values, definitions and provenance are
// reconstructed by the server and then atomically validated by Core pinning.
func (s *DetectiveService) captureSessionPin(ctx context.Context, actor string, scope SessionOperationScope, request SessionDetectiveRequest, snapshot sessioncontext.Snapshot, namespace sessioncontext.NativeNamespace) (sessioncontext.DetectiveInputPin, *detective.Case, detective.OperationBinding, error) {
	var pin sessioncontext.DetectiveInputPin
	var currentCase *detective.Case
	var binding detective.OperationBinding
	if scope.Storage != "firestore" || request.CheckID == "" || request.Scope.EnvironmentID == "" || request.Scope.IdentityDomain == "" {
		return pin, nil, binding, ErrDetectiveInvalid
	}
	err := s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		access, err := s.detectiveExecutionAccess(ctx, tx, actor, scope.SpaceID, scope.ProjectID)
		if err != nil {
			return err
		}
		allowed := false
		for _, env := range access.Environments {
			allowed = allowed || env == request.Scope.EnvironmentID
		}
		if !access.CanRun || !allowed {
			return ErrDetectiveUnauthorized
		}
		catalog, err := detective.LoadCatalog(ctx, request.CheckID, "", detectiveCatalogReader{tx: tx, space: scope.SpaceID, project: scope.ProjectID})
		if err != nil {
			return detectorError(err)
		}
		definition := sessioncontext.DetectiveCheckDefinitionPin{SchemaVersion: 1, Check: catalog.Checks[request.CheckID]}
		ids := map[string]bool{}
		for id, check := range catalog.Checks {
			if id != request.CheckID {
				definition.Dependencies = append(definition.Dependencies, check)
			}
			for _, step := range check.Steps {
				if step.Kind == "query" {
					ids[step.QueryID] = true
				}
			}
		}
		for _, validator := range catalog.Validators {
			definition.PublishedValidators = append(definition.PublishedValidators, validator)
		}
		for _, validator := range catalog.QueryValidators {
			definition.QueryValidators = append(definition.QueryValidators, validator)
		}
		for id := range ids {
			accepted, err := s.captureSessionAcceptedQuery(ctx, tx, scope, request.Scope.EnvironmentID, id, access)
			if err != nil {
				return err
			}
			definition.Queries = append(definition.Queries, accepted)
		}
		definition, digest, err := sessioncontext.CanonicalDetectiveDefinition(ctx, definition)
		if err != nil {
			return err
		}
		inputID := "input-" + sessionNativeOperationID(scope, actor, request.OpID)[8:]
		pin.Reference = apicontract.SessionInputReference{SchemaVersion: 1, StorageID: namespace.StorageID, SpaceID: namespace.SpaceID, DatabaseID: namespace.DatabaseID, ProjectID: namespace.ProjectID, NamespaceID: namespace.NamespaceID, SessionID: request.SessionID, InputSnapshotID: inputID, ContextSetID: request.ExpectedContextSetID, EnvironmentID: request.Scope.EnvironmentID, IdentityDomain: request.Scope.IdentityDomain, DefinitionDigest: digest, Bindings: []apicontract.SessionInputBindingRef{}}
		pin.Definition = definition
		embeddedScope, embeddedSubject, err := EmbeddedDemoSessionScope(scope.SpaceID, scope.ProjectID, request.Scope.EnvironmentID)
		if err != nil || embeddedScope != request.Scope {
			return sessioncontext.ErrForbidden
		}
		effective, refs, err := sessionBagInputs(snapshot, request, definition.Check.Inputs, embeddedSubject)
		if err != nil {
			return err
		}
		caseContext := map[string]detective.InputValue{}
		if request.CaseID != "" {
			var value detective.Case
			if err := readDetectiveTyped(ctx, tx, scope.SpaceID, scope.ProjectID, models4datatug.DetectiveCasesCollection, request.CaseID, &value); err != nil {
				return err
			}
			if value.Status != "active" {
				return ErrDetectiveInvalid
			}
			currentCase = &value
			caseContext = value.Context
		}
		effective, err = detective.BindCaseInputs(definition.Check.Inputs, effective, caseContext)
		if err != nil {
			return ErrDetectiveInvalid
		}
		for _, input := range definition.Check.Inputs {
			if ref, ok := refs[input.Name]; ok {
				pin.Reference.Bindings = append(pin.Reference.Bindings, ref)
			} else if _, ok := effective[input.Name]; ok && currentCase != nil {
				pin.Reference.Bindings = append(pin.Reference.Bindings, apicontract.SessionInputBindingRef{InputName: input.Name, Origin: "case", CaseID: currentCase.ID, CaseVersion: currentCase.Version})
			}
		}
		pin.EffectiveInputs = effective
		pin.Dispatch = sessioncontext.DetectiveDispatchBinding{NativeOperationID: sessionNativeOperationID(scope, actor, request.OpID), NativeStoreID: "firestore", NativeSpaceID: scope.SpaceID, NativeProjectID: scope.ProjectID, Action: "run-check", CheckID: definition.Check.ID, CheckVersion: definition.Check.Version, DefinitionDigest: digest}
		if currentCase != nil {
			pin.Dispatch.CaseID = currentCase.ID
			pin.Dispatch.CaseVersion = currentCase.Version
			pin.Dispatch.CaseContextDigest = caseContextDigest(currentCase.Context)
		}
		action := detective.ActionRequest{Type: "run-check", Project: scope.ProjectID, CheckID: request.CheckID, CaseID: request.CaseID, Environment: request.Scope.EnvironmentID, Inputs: effective, InputReference: &pin.Reference, ExpectedDefinitionDigest: digest, ExpectedCaseContextDigest: pin.Dispatch.CaseContextDigest}
		binding, err = bindSessionPinOperation(scope.ProjectID, actor, action)
		if err != nil {
			return err
		}
		pin.Dispatch.NativeRequestDigest = binding.PayloadDigest
		return nil
	})
	if err != nil {
		return sessioncontext.DetectiveInputPin{}, nil, detective.OperationBinding{}, err
	}
	return pin, currentCase, binding, err
}

func sessionBagInputs(snapshot sessioncontext.Snapshot, request SessionDetectiveRequest, inputs []detective.Input, admittedSubject sessioncontext.Subject) (map[string]detective.InputValue, map[string]apicontract.SessionInputBindingRef, error) {
	if snapshot.Session.ID != request.SessionID || snapshot.Session.Version != request.ExpectedVersion || snapshot.ContextSet.ID != request.ExpectedContextSetID {
		return nil, nil, sessioncontext.ErrConflict
	}
	if len(request.Bindings) > 100 || len(request.Inputs) > 100 || len(request.Attachments) > 400 {
		return nil, nil, sessioncontext.ErrInvalid
	}
	selected := append([]sessioncontext.EntryRef(nil), request.Attachments...)
	if snapshot.ContextSet.Enabled {
		for _, slot := range snapshot.ContextSet.Slots {
			if slot.Scope == request.Scope {
				selected = append(selected, slot.Entries...)
			}
		}
	}
	schema := map[string]bool{}
	for _, input := range inputs {
		schema[input.Name] = true
	}
	values := map[string]detective.InputValue{}
	bindings := map[string]apicontract.SessionInputBindingRef{}
	for name, value := range request.Inputs {
		if !schema[name] || value.Validate() != nil {
			return nil, nil, sessioncontext.ErrInvalid
		}
		values[name] = value
		bindings[name] = apicontract.SessionInputBindingRef{InputName: name, Origin: "manual"}
	}
	for _, mapping := range request.Bindings {
		if !schema[mapping.InputName] || bindings[mapping.InputName].InputName != "" {
			return nil, nil, sessioncontext.ErrInvalid
		}
		ref := sessioncontext.EntryRef{EntryID: mapping.EntryID, RevisionID: mapping.RevisionID}
		found := false
		for _, candidate := range selected {
			if candidate == ref {
				found = true
			}
		}
		if !found {
			return nil, nil, sessioncontext.ErrInvalid
		}
		var revision *sessioncontext.EntryRevision
		for i := range snapshot.Revisions {
			candidate := &snapshot.Revisions[i]
			if candidate.ID == ref.RevisionID && candidate.EntryID == ref.EntryID {
				revision = candidate
				break
			}
		}
		if revision == nil {
			return nil, nil, sessioncontext.ErrInvalid
		}
		name := revision.Subject.FieldID
		// Names identify only the selected input. The exact admitted server
		// subject and source identity below establish its semantic mapping.
		var bag *sessioncontext.Bag
		for i := range snapshot.Bags {
			if snapshot.Bags[i].ID == revision.BagID {
				bag = &snapshot.Bags[i]
				break
			}
		}
		if bag == nil || bag.Scope != request.Scope || !reflect.DeepEqual(revision.Subject, admittedSubject) || name != "invoice_id" || mapping.InputName != name {
			return nil, nil, sessioncontext.ErrInvalid
		}
		value := detective.InputValue{}
		if revision.Value.Kind == "scalar" && revision.Value.Scalar != nil {
			value.Scalar = revision.Value.Scalar
		} else if revision.Value.Kind == "set" && len(revision.Value.Values) > 0 && len(revision.Value.Keys) == 0 {
			set, err := apicontract.NewTypedValueSet(revision.Value.Values...)
			if err != nil {
				return nil, nil, sessioncontext.ErrInvalid
			}
			value.Set = &set
		} else {
			return nil, nil, sessioncontext.ErrInvalid
		}
		if value.Validate() != nil {
			return nil, nil, sessioncontext.ErrInvalid
		}
		version := bag.Version
		for _, slot := range snapshot.ContextSet.Slots {
			if slot.BagID == bag.ID && slot.Scope == request.Scope {
				for _, applied := range slot.Entries {
					if applied == ref {
						version = slot.BagVersion
					}
				}
			}
		}
		values[name] = value
		bindings[name] = apicontract.SessionInputBindingRef{InputName: name, Origin: "bag", Entries: []apicontract.SessionInputEntryRef{{BagID: bag.ID, BagVersion: version, EntryID: ref.EntryID, RevisionID: ref.RevisionID}}}
	}
	return values, bindings, nil
}

// The same native query codec serves saved session captures and immutable Watch
// pins. Native Firestore values still require a fallible JSON encoding boundary.
func encodeSessionAcceptedQuery(id, revision string, query datatug.QueryDefWithFolderPath) (sessioncontext.DetectiveAcceptedQueryPin, error) {
	raw, err := json.Marshal(query)
	if err != nil {
		return sessioncontext.DetectiveAcceptedQueryPin{}, ErrDetectiveUnavailable
	}
	return sessioncontext.DetectiveAcceptedQueryPin{QueryID: id, Revision: revision, DefinitionJSON: raw}, nil
}
func (s *DetectiveService) captureSessionAcceptedQuery(ctx context.Context, tx dal.ReadTransaction, scope SessionOperationScope, environment, id string, access sharedProjectQueryAccess) (sessioncontext.DetectiveAcceptedQueryPin, error) {
	folder, name, err := splitDetectiveQueryID(id)
	if err != nil {
		return sessioncontext.DetectiveAcceptedQueryPin{}, ErrDetectiveInvalid
	}
	r, query := models4datatug.NewSharedProjectQueryRecord(scope.SpaceID, scope.ProjectID, folder, name)
	if err = tx.Get(ctx, r); err != nil {
		return sessioncontext.DetectiveAcceptedQueryPin{}, err
	}
	if query.Validate() != nil || query.Query.ValidateCreationMetadata() != nil || query.SpaceID != scope.SpaceID || query.ProjectID != scope.ProjectID || query.FolderPath != folder || query.QueryID != name {
		return sessioncontext.DetectiveAcceptedQueryPin{}, ErrDetectiveUnavailable
	}
	accepted, err := encodeSessionAcceptedQuery(id, query.Revision, query.Query)
	if err != nil {
		return sessioncontext.DetectiveAcceptedQueryPin{}, err
	}
	if _, err = s.admitExecutionSource(ctx, tx, scope.SpaceID, scope.ProjectID, environment, accepted.DefinitionJSON, access, nil); err != nil {
		return sessioncontext.DetectiveAcceptedQueryPin{}, err
	}
	if folder == "~" {
		pinned := query.Query
		pinned.FolderPath = ""
		return encodeSessionAcceptedQuery(id, query.Revision, pinned)
	}
	return accepted, nil
}
func bindSessionPinOperation(project, actor string, action detective.ActionRequest) (detective.OperationBinding, error) {
	payload, err := detective.ActionOperationPayload(action)
	if err != nil {
		return detective.OperationBinding{}, err
	}
	return detective.BindOperation(project, actor, "run-check", action.CheckID, payload)
}
