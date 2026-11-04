package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"strings"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/backend/template4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/incidents"
	"github.com/sneat-co/sneat-core-modules/linkage/contract4linkage"
	"github.com/sneat-co/sneat-core-modules/spaceus/contract4spaceus"
	"github.com/sneat-co/sneat-go-core/coretypes"
)

var (
	ErrDetectiveUnavailable  = errors.New("hosted Detective unavailable")
	ErrDetectiveUnauthorized = errors.New("hosted Detective access denied")
	ErrDetectiveInvalid      = errors.New("invalid hosted Detective request")
	ErrDetectiveConflict     = errors.New("hosted Detective operation conflict")
	ErrDetectiveCapacity     = errors.New("hosted Detective capacity reached")
	ErrDetectiveSnapshot     = errors.New("hosted execution snapshot unavailable")
	ErrDetectiveInterrupted  = errors.New("hosted execution interrupted; start a new authorized operation")
)

const detectiveCatalogLimit = 200
const detectiveRunPageSize = 50

// HostedDetectiveAction is the cloud envelope around Core's shared action
// contract. The actor is always supplied by verified HTTP identity, never here.
type HostedDetectiveAction struct {
	Evidence    *models4datatug.ShippingEvidenceRequest `json:"evidence,omitempty"`
	Storage     string                                  `json:"storage"`
	SpaceID     string                                  `json:"spaceID"`
	OperationID string                                  `json:"operationId"`
	IfMatch     int64                                   `json:"ifMatch,omitempty"`
	detective.ActionRequest
	aiConfirmation *aiRunConfirmation
	sessionNative  *sessionNativeExecution
}

type HostedDetectiveResponse struct {
	detective.ActionResponse
	Revision       int64  `json:"revision,omitempty"`
	Receipt        string `json:"receipt,omitempty"`
	CaseLinkStatus string `json:"caseLinkStatus,omitempty"`
}

type DetectiveService struct {
	project                 *SharedProjectService
	now                     func() time.Time
	newProposalID           func() (string, error)
	execute                 HostedDetectiveQueryExecutor
	demoSpace               DemoPersonalSpaceProvisioner
	demoAuthority           SharedProjectCreateAuthority
	demoOwner               PersonalPlanOwnerPort
	demoActivation          *detectivePersonalActivation
	incidentStore           incidents.APIStore
	incidentStoreID         string
	paidEnvironments        HostedProjectEnvironmentProvider
	builtinDemoEnvironments bool
	componentCodec          *shippingComponentRecordCodec
	shippingSQL             bool
	shippingSessions        *HostedSessionDetectiveService
	shippingAccountDB       dal.DB
	originalLogs            OriginalLogOpener
}

// The owning host supplies admitted logical environments and physical source
// mappings for paid Space projects. A missing, foreign, or ambiguous mapping
// never becomes a runnable environment. The executor separately enforces its
// operator-owned origin and collection allowlist.
type HostedProjectSourceBinding struct {
	Origin     string
	Database   string
	Collection string
}

type HostedProjectEnvironmentBinding struct {
	// NativeSources is an explicit host declaration, not a client grant.
	// Only the configured fixed shipping profile is supported.
	NativeSources []string
	SpaceID       string
	ProjectID     string
	Name          string
	Sources       []HostedProjectSourceBinding
}

type HostedProjectEnvironmentProvider interface {
	ReadProjectEnvironments(context.Context, dal.ReadTransaction, string, string) ([]HostedProjectEnvironmentBinding, error)
}

func (s *DetectiveService) ConfigurePaidEnvironments(provider HostedProjectEnvironmentProvider) error {
	if s == nil || sharedProjectPortAbsent(provider) {
		return ErrDetectiveUnavailable
	}
	s.paidEnvironments = provider
	s.builtinDemoEnvironments = false
	return nil
}

// ConfigureBuiltinDemoAndPaidEnvironments explicitly composes the actor-proven
// immutable Demo catalogue with the host's paid environment provider. It must
// be called during service construction. Provider failure never selects Demo;
// only readDemoProjectAccess in the serving transaction can grant that route.
func (s *DetectiveService) ConfigureBuiltinDemoAndPaidEnvironments(paid HostedProjectEnvironmentProvider) error {
	if err := s.ConfigurePaidEnvironments(paid); err != nil {
		return err
	}
	s.builtinDemoEnvironments = true
	return nil
}

// ConfigureIncidents binds a dedicated Incidentius APIStore. Its durable
// Create/Append/Projection implementation belongs to the host's Incidentius
// provider; Detective only owns verified Case linkage and current-policy views.
func (s *DetectiveService) ConfigureIncidents(store incidents.APIStore, storeID string) error {
	if s == nil || sharedProjectPortAbsent(store) || !detectiveID(storeID) {
		return ErrDetectiveUnavailable
	}
	if hosted, ok := store.(*HostedIncidentStore); ok {
		if hosted.project != s.project || hosted.storeID != storeID {
			return ErrDetectiveInvalid
		}
		hosted.service = s
	}
	s.incidentStore, s.incidentStoreID = store, storeID
	return nil
}

// DemoPersonalSpaceProvisioner is an owning-Core host port. It resolves or
// provisions the verified caller's Personal Space before any demo mutation.
// A browser-provided space ID is only a hint and must equal this proof.
type DemoPersonalSpaceProvisioner interface {
	EnsurePersonalSpace(context.Context, string) (PersonalAccount, error)
}

// The host supplies an admitted read-only execution adapter. This service
// resolves the saved query and revision in the authorized project before the
// adapter sees it; the adapter must enforce its own source and row limits.
type HostedDetectiveQueryExecutor interface {
	ExecuteSavedQuery(context.Context, HostedSavedQueryExecution) (HostedSavedQueryResult, error)
}

type HostedSavedQueryExecution struct {
	comparison                                                  *models4datatug.ShippingComparisonAdmission
	shippingEvidence                                            *models4datatug.ShippingEvidenceRequest
	shippingManifest                                            *models4datatug.ShippingAppliedManifest
	dispatch                                                    *spaceSourceDispatch
	ActorID, SpaceID, ProjectID, QueryID, Revision, Environment string
	SourcePin                                                   *models4datatug.ShippingSourcePin
	QueryJSON                                                   []byte
	Inputs                                                      map[string]apicontract.TypedValueOrSet
}

type HostedSavedQueryResult struct {
	ResultJSON  []byte
	Revision    string
	Fingerprint string
}

func NewDetectiveService(project *SharedProjectService, executor HostedDetectiveQueryExecutor) (*DetectiveService, error) {
	if project == nil || sharedProjectPortAbsent(project.db) || project.ownerLinks == nil || project.now == nil {
		return nil, ErrDetectiveUnavailable
	}
	return &DetectiveService{project: project, now: project.now, execute: executor}, nil
}

func (s *DetectiveService) ConfigureDemo(space DemoPersonalSpaceProvisioner, authority SharedProjectCreateAuthority) error {
	if s == nil || sharedProjectPortAbsent(space) || sharedProjectPortAbsent(authority) {
		return ErrDetectiveUnavailable
	}
	s.demoSpace, s.demoAuthority = space, authority
	return nil
}

// ConfigureDemoWithActivation lets the owning host enable DataTug on a newly
// resolved Personal Space inside the same transaction as demo creation. It
// does not configure any paid project grant.
type DetectivePersonalActivationOptions struct {
	Activator contract4spaceus.TransactionalPersonalCapabilityActivator
}

type detectivePersonalActivation struct {
	activator contract4spaceus.TransactionalPersonalCapabilityActivator
}

func (s *DetectiveService) ConfigureDemoWithActivation(space DemoPersonalSpaceProvisioner, owner PersonalPlanOwnerPort, activation DetectivePersonalActivationOptions) error {
	if s == nil || sharedProjectPortAbsent(space) || sharedProjectPortAbsent(owner) || sharedProjectPortAbsent(activation.Activator) {
		return ErrDetectiveUnavailable
	}
	s.demoSpace, s.demoOwner, s.demoActivation = space, owner, &detectivePersonalActivation{activator: activation.Activator}
	s.demoAuthority = nil
	return nil
}

func detectiveScope(actor, space, project string) error {
	if actor == "" || len(actor) > 128 || models4datatug.ValidateSharedProjectIdentifier(space) != nil || models4datatug.ValidateSharedProjectIdentifier(project) != nil {
		return ErrDetectiveInvalid
	}
	return nil
}

// detectiveAccess uses the existing current project-contact proof. Paid
// projects retain the paid admission gate. A demo has a separate immutable
// grant bound to its creator and pinned template; it never acts as a paid grant.
func (s *DetectiveService) detectiveAccess(ctx context.Context, tx dal.ReadTransaction, actor, space, project string, write bool) (sharedProjectQueryAccess, error) {
	var zero sharedProjectQueryAccess
	if err := detectiveScope(actor, space, project); err != nil {
		return zero, err
	}
	access, found, err := s.project.readDemoProjectAccess(ctx, tx, actor, space, project, write)
	if err != nil {
		return access, err
	}
	if found {
		if s.builtinDemoEnvironments {
			if !access.Demo || access.TemplateCommit != template4datatug.DemoProjectCommit {
				return zero, ErrDetectiveUnauthorized
			}
			// This marker is private and is issued only after current actor,
			// linkage and rights checks above, in this caller's transaction.
			access.builtinDemoCatalogue = true
		}
		access.Environments, err = orderedProjectEnvironmentsInTx(ctx, tx, space, project, access.Environments)
		return access, err
	}
	access, err = s.project.readSharedProjectQueryAccess(ctx, tx, actor, space, project, write)
	if errors.Is(err, ErrSharedProjectUnauthorized) {
		return zero, ErrDetectiveUnauthorized
	}
	if err == nil && write {
		if err = s.project.verifyQueryProjectWriteService(ctx, tx, access, s.now().UTC()); err != nil {
			return zero, err
		}
	}
	if err == nil && s.paidEnvironments != nil {
		bindings, loadErr := s.paidEnvironments.ReadProjectEnvironments(ctx, tx, space, project)
		if loadErr != nil {
			return zero, keepTxAbort(ErrDetectiveUnavailable, loadErr)
		}
		access.EnvironmentSources = make(map[string][]HostedProjectSourceBinding, len(bindings))
		access.NativeSources = make(map[string][]string, len(bindings))
		for _, binding := range bindings {
			if binding.SpaceID != space || binding.ProjectID != project {
				return zero, ErrDetectiveUnauthorized
			}
			if !detectiveID(binding.Name) || len(binding.Sources)+len(binding.NativeSources) == 0 || len(binding.Sources) > 100 || len(binding.NativeSources) > 1 {
				return zero, ErrDetectiveUnavailable
			}
			if _, duplicated := access.EnvironmentSources[binding.Name]; duplicated {
				return zero, ErrDetectiveUnavailable
			}
			if err := validateHostedSourceBindings(binding.Sources); err != nil {
				return zero, err
			}
			for _, id := range binding.NativeSources {
				if id != models4datatug.ShippingSourceID {
					return zero, ErrDetectiveUnavailable
				}
			}
			access.NativeSources[binding.Name] = append([]string(nil), binding.NativeSources...)
			access.Environments = append(access.Environments, binding.Name)
			access.EnvironmentSources[binding.Name] = append([]HostedProjectSourceBinding(nil), binding.Sources...)
		}
	}
	if err == nil {
		access.Environments, err = orderedProjectEnvironmentsInTx(ctx, tx, space, project, access.Environments)
	}
	return access, err
}

func admittedHostedQuerySource(access sharedProjectQueryAccess, environment string, body []byte) error {
	if access.Demo {
		return nil // Separate pinned demo grant and executor policy.
	}
	bindings := access.EnvironmentSources[environment]
	if len(bindings) == 0 {
		return ErrDetectiveUnauthorized
	}
	var query datatug.QueryDefWithFolderPath
	if json.Unmarshal(body, &query) != nil || query.Federation == nil || len(query.Federation.Tables) == 0 || len(query.Federation.Lookups) != 0 || len(query.Targets) != 0 {
		return ErrDetectiveInvalid
	}
	for _, table := range query.Federation.Tables {
		matched := false
		for _, source := range bindings {
			matched = matched || source.Origin == query.Federation.OVDBBaseURL && source.Database == table.Database && source.Collection == table.Name
		}
		if !matched {
			return ErrDetectiveUnauthorized
		}
	}
	return nil
}

// Query execution needs current paid service without requiring permission to
// edit definitions. The demo's separately proved grant remains sufficient.
func (s *DetectiveService) detectiveExecutionAccess(ctx context.Context, tx dal.ReadTransaction, actor, space, project string) (sharedProjectQueryAccess, error) {
	if err := refusePrivateProjectExecution(ctx, tx, actor, space, project); err != nil {
		return sharedProjectQueryAccess{}, err
	}
	access, err := s.detectiveAccess(ctx, tx, actor, space, project, false)
	if err != nil {
		return access, err
	}
	if !access.Demo {
		if err := s.project.verifyQueryProjectWriteService(ctx, tx, access, s.now().UTC()); err != nil {
			return sharedProjectQueryAccess{}, err
		}
	}
	return access, nil
}

func (s *SharedProjectService) readDemoProjectAccess(ctx context.Context, tx dal.ReadTransaction, actor, space, project string, write bool) (sharedProjectQueryAccess, bool, error) {
	var zero sharedProjectQueryAccess
	demoRecord, demo := models4datatug.NewDetectiveDemoAdmissionRecord(space, project)
	if err := tx.Get(ctx, demoRecord); err != nil && !record.IsNotFound(err) {
		return zero, false, err
	}
	if !demoRecord.Exists() {
		return zero, false, nil
	}
	if demo.Version != 1 || demo.SpaceID != space || demo.ProjectID != project || demo.ActorID != actor || demo.TemplateCommit == "" || demo.CreatedAt.IsZero() {
		return zero, true, ErrDetectiveUnauthorized
	}
	projectRecord, linked := models4datatug.NewSharedLinkedProjectRecord(space, project)
	if err := tx.Get(ctx, projectRecord); err != nil {
		return zero, true, err
	}
	if linked.Access != models4datatug.AccessProtected || linked.Storage == models4datatug.GithubStoreID || len(linked.UserIDs) != 0 || linked.GitHub != nil || linked.Created == nil || !linked.Created.At.Equal(demo.CreatedAt) {
		return zero, true, ErrDetectiveUnauthorized
	}
	ref := contract4linkage.RelationshipEntityRef{SpaceID: coretypes.SpaceID(space), ItemRef: coretypes.ItemRef{ExtID: "datatug", Collection: "projects", ItemID: project}}
	roles, err := readProjectContactRoles(ref.SpaceID, linked.WithRelatedAndIDs, s.ownerLinks.catalog)
	if err != nil {
		return zero, true, ErrDetectiveUnavailable
	}
	var access *sharedProjectQueryAccess
	for contactRef, assigned := range roles {
		if contactRef.SpaceID != ref.SpaceID || len(assigned) == 0 {
			continue
		}
		state, err := s.ownerLinks.contacts.ReadCurrentProjectContact(ctx, sharedProjectReadTransaction{tx}, contactRef)
		if err != nil {
			return zero, true, keepTxAbort(ErrDetectiveUnavailable, err)
		}
		if state.Ref != contactRef || !state.Exists || !state.Active || state.UserID != actor {
			continue
		}
		contactRecord, graph := models4datatug.NewProjectContactLinkageRecord(contactRef)
		if err := tx.Get(ctx, contactRecord); err != nil || graph.Validate() != nil {
			return zero, true, keepTxAbort(ErrDetectiveUnavailable, err)
		}
		edge, err := graphItem(*graph, contactRef.SpaceID, ref)
		if err != nil || !reflect.DeepEqual(rolesOf(edge, false), assigned) {
			return zero, true, ErrDetectiveUnauthorized
		}
		current := sharedProjectQueryAccess{CoordinationByEnvironment: linked.CoordinationByEnvironment, Demo: true, TemplateCommit: demo.TemplateCommit, Environments: append([]string(nil), demo.Environments...)}
		for _, role := range assigned {
			for _, definition := range models4datatug.ProjectRoleCatalog().Roles {
				if string(definition.ID) == role {
					current.CanRun = current.CanRun || definition.CanRunQueries
					current.CanSave = current.CanSave || definition.CanSaveShared
					current.CanManageAssignments = current.CanManageAssignments || definition.CanManageAssignments
				}
			}
		}
		if access != nil {
			return zero, true, ErrDetectiveUnauthorized
		}
		access = &current
	}
	if access == nil || !access.CanRun || write && !access.CanSave {
		return zero, true, ErrDetectiveUnauthorized
	}
	return *access, true, nil
}

func (s *DetectiveService) State(ctx context.Context, actor, space, project, runsBefore string) (detective.State, error) {
	state := detective.State{
		Checks:          []detective.Check{},
		Validators:      []detective.PublishedValidator{},
		QueryValidators: []detective.QueryValidators{},
		Cases:           []detective.Case{},
		Runs:            []detective.CheckRun{},
		Scenarios:       []detective.Scenario{},
	}
	if s == nil || detectiveScope(actor, space, project) != nil || runsBefore != "" && models4datatug.ValidateSharedProjectIdentifier(runsBefore) != nil {
		return state, ErrDetectiveInvalid
	}
	err := s.project.db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		access, err := s.definitionMetadataAccess(txCtx, tx, actor, space, project, false)
		if err != nil {
			return err
		}
		state.Environments = append([]string(nil), access.Environments...)
		serviceCurrent := access.Demo
		if !access.Demo {
			serviceCurrent = s.project.verifyQueryProjectWriteService(txCtx, tx, access, s.now().UTC()) == nil
		}
		state.Capabilities = detective.Capabilities{CanRead: access.CanRun, CanWrite: access.CanSave && serviceCurrent, CanRun: !access.PrivateOwner && access.cloud == nil && access.CanRun && serviceCurrent && (s.execute != nil || s.shippingSQL) && len(access.Environments) > 0, MaxRows: 1000, MaxFanout: 100}
		for _, spec := range []struct {
			collection string
			decode     func([]byte) error
		}{
			{models4datatug.DetectiveChecksCollection, func(b []byte) error {
				var x detective.Check
				if err := json.Unmarshal(b, &x); err != nil {
					return err
				}
				if x.Inputs == nil {
					x.Inputs = []detective.Input{}
				}
				if x.Steps == nil {
					x.Steps = []detective.Step{}
				}
				state.Checks = append(state.Checks, x)
				return nil
			}},
			{models4datatug.DetectiveValidatorsCollection, func(b []byte) error {
				var x detective.PublishedValidator
				if err := json.Unmarshal(b, &x); err != nil {
					return err
				}
				state.Validators = append(state.Validators, x)
				return nil
			}},
			{models4datatug.DetectiveQueryValidatorsCollection, func(b []byte) error {
				var x detective.QueryValidators
				if err := json.Unmarshal(b, &x); err != nil {
					return err
				}
				state.QueryValidators = append(state.QueryValidators, x)
				return nil
			}},
			{models4datatug.DetectiveCasesCollection, func(b []byte) error {
				var x detective.Case
				if err := json.Unmarshal(b, &x); err != nil {
					return err
				}
				state.Cases = append(state.Cases, x)
				return nil
			}},
			{models4datatug.DetectiveScenariosCollection, func(b []byte) error {
				var x detective.Scenario
				if err := json.Unmarshal(b, &x); err != nil {
					return err
				}
				if x.Inputs == nil {
					x.Inputs = []detective.Input{}
				}
				if x.Steps == nil {
					x.Steps = []detective.ScenarioStep{}
				}
				state.Scenarios = append(state.Scenarios, x)
				return nil
			}},
		} {
			if (access.PrivateOwner || access.cloud != nil) && spec.collection == models4datatug.DetectiveCasesCollection {
				continue
			}
			if err := listDetectiveDocuments(txCtx, tx, space, project, spec.collection, "", detectiveCatalogLimit, spec.decode); err != nil {
				return err
			}
		}
		if access.PrivateOwner || access.cloud != nil {
			return nil
		}
		var last string
		n := 0
		err = listDetectiveDocuments(txCtx, tx, space, project, models4datatug.DetectiveRunsCollection, runsBefore, detectiveRunPageSize+1, func(b []byte) error {
			if n >= detectiveRunPageSize {
				state.RunsHasMore = true
				return nil
			}
			var run detective.CheckRun
			if err := json.Unmarshal(b, &run); err != nil {
				return err
			}
			if run.ExecutionStatus == "pending" && !s.now().UTC().Before(run.StartedAt.Add(detectiveRunLease)) {
				run.ExecutionStatus, run.Outcome = "error", "unknown"
				run.Steps = []detective.StepResult{{StepID: "execution", Kind: "check", ExecutionStatus: "error", Outcome: "unknown", EvidenceOutcome: "unknown", ErrorCode: "EXECUTION_INTERRUPTED", Message: "The accepted execution did not complete before its lease ended. Start a new run to retry."}}
			}
			state.Runs = append(state.Runs, run)
			last = run.ID
			n++
			return nil
		})
		if err == nil && state.RunsHasMore {
			state.RunsNextCursor = last
		}
		return err
	})
	return state, err
}

func listDetectiveDocuments(ctx context.Context, tx dal.ReadTransaction, space, project, collection, after string, limit int, decode func([]byte) error) error {
	return listDetectiveDocumentsWithID(ctx, tx, space, project, collection, after, limit, func(_ string, raw []byte) error {
		if err := decode(raw); err != nil {
			return ErrDetectiveUnavailable
		}
		return nil
	})
}

func listDetectiveDocumentsWithID(ctx context.Context, tx dal.ReadTransaction, space, project, collection, after string, limit int, decode func(string, []byte) error) error {
	parent := models4datatug.NewDetectiveDocumentKey(space, project, collection, "anchor").Parent()
	builder := dal.From(dal.NewCollectionRef(collection, "", parent)).NewQuery().OrderBy(dal.Ascending(dal.DocumentID())).Limit(limit)
	if after != "" {
		builder.StartAfter(dal.Cursor(after))
	}
	query := builder.SelectIntoRecord(func() record.Record {
		return record.NewRecordWithIncompleteKey(collection, reflect.String, new(models4datatug.DetectiveDocument))
	})
	reader, err := tx.ExecuteQueryToRecordsReader(ctx, query)
	if err != nil {
		return err
	}
	defer func() { _ = reader.Close() }()
	count := 0
	for {
		row, err := reader.Next()
		if errors.Is(err, dal.ErrNoMoreRecords) || errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		count++
		if count > limit {
			return ErrDetectiveCapacity
		}
		doc, ok := row.Data().(*models4datatug.DetectiveDocument)
		id, idOK := row.Key().ID.(string)
		if !ok || !idOK || doc.Validate(space, project, collection, id) != nil {
			return ErrDetectiveUnavailable
		}
		if err := hydrateWorkDocument(ctx, tx, doc); err != nil {
			return err
		}
		if err := decode(id, doc.Payload); err != nil {
			return err
		}
	}
}

func detectiveJSON(v any) ([]byte, error) {
	b, err := json.Marshal(v)
	if err != nil || len(b) == 0 || len(b) > models4datatug.MaxDetectiveRecordBytes {
		return nil, ErrDetectiveInvalid
	}
	return b, nil
}

func detectiveID(id string) bool {
	return models4datatug.ValidateSharedProjectIdentifier(id) == nil && !strings.HasPrefix(id, "-")
}

func readDetectiveDocument(ctx context.Context, tx dal.ReadTransaction, space, project, collection, id string) (record.Record, *models4datatug.DetectiveDocument, error) {
	if !detectiveID(id) {
		return nil, nil, ErrDetectiveInvalid
	}
	r, doc := models4datatug.NewDetectiveDocumentRecord(space, project, collection, id)
	if err := tx.Get(ctx, r); err != nil && !record.IsNotFound(err) {
		return nil, nil, err
	}
	if r.Exists() && doc.Validate(space, project, collection, id) != nil {
		return nil, nil, ErrDetectiveUnavailable
	}
	if r.Exists() {
		if err := hydrateWorkDocument(ctx, tx, doc); err != nil {
			return nil, nil, err
		}
	}
	return r, doc, nil
}

func writeDetectiveDocument(ctx context.Context, tx dal.ReadwriteTransaction, r record.Record, doc *models4datatug.DetectiveDocument, space, project, collection, id string, revision int64, payload any, at time.Time) error {
	return writeDetectiveDocumentWithExpiry(ctx, tx, r, doc, space, project, collection, id, revision, payload, at, time.Time{})
}

func writeDetectiveDocumentWithExpiry(ctx context.Context, tx dal.ReadwriteTransaction, r record.Record, doc *models4datatug.DetectiveDocument, space, project, collection, id string, revision int64, payload any, at, expiresAt time.Time) error {
	if err := prepareDetectiveDocument(doc, space, project, collection, id, revision, payload, at, expiresAt); err != nil {
		return err
	}
	if r.Exists() {
		return tx.Set(ctx, r)
	}
	return tx.Insert(ctx, r)
}

// prepareDetectiveDocument owns encoding and structural validation before either
// ordinary document writes or transaction-local Incident staging.
func prepareDetectiveDocument(doc *models4datatug.DetectiveDocument, space, project, collection, id string, revision int64, payload any, at, expiresAt time.Time) error {
	workID := doc.WorkItemID
	b, err := detectiveJSON(payload)
	if err != nil {
		return err
	}
	if workID != "" {
		b, err = stripWorkMetadata(collection, b)
		if err != nil {
			return err
		}
	}
	*doc = models4datatug.DetectiveDocument{WorkItemID: workID, Version: 1, SpaceID: space, ProjectID: project, Kind: collection, ID: id, Revision: revision, Payload: b, UpdatedAt: at, ExpiresAt: expiresAt}
	if doc.Validate(space, project, collection, id) != nil {
		return ErrDetectiveInvalid
	}
	return nil
}

func detectorError(err error) error {
	if errors.Is(err, detective.ErrInvalid) || errors.Is(err, detective.ErrNotFound) {
		return ErrDetectiveInvalid
	}
	if errors.Is(err, detective.ErrConflict) {
		return ErrDetectiveConflict
	}
	if errors.Is(err, detective.ErrCapacity) {
		return ErrDetectiveCapacity
	}
	return err
}
