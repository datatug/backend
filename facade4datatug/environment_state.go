package facade4datatug

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/dal-go/record/update"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/backend/template4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/dto"
	"github.com/datatug/datatug-core/pkg/storage/dalgostore"
)

var (
	ErrEnvironmentInvalid           = errors.New("INVALID_REQUEST")
	ErrEnvironmentConflict          = errors.New("ENVIRONMENT_REVISION_CONFLICT")
	ErrEnvironmentOperationConflict = errors.New("OPERATION_CONFLICT")
	ErrEnvironmentExpired           = errors.New("OPERATION_EXPIRED")
	ErrEnvironmentDuplicate         = errors.New("DUPLICATE_NAME")
	ErrEnvironmentUncertain         = errors.New("OUTCOME_UNCERTAIN")
)
var environmentOperationID = regexp.MustCompile(`^[0-9a-f]{64}\.[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

func environmentDigest(value any) string {
	b, _ := json.Marshal(value)
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}
func EnvironmentScopeBinding(actor string, scope dto.EnvironmentScope) string {
	return environmentDigest([]any{"environment-scope/1", actor, scope.StoreID, scope.ProjectID, scope.SpaceID, scope.ProjectAPI, scope.Branch, scope.AuthorityID, scope.ResolvedBranch, scope.RepositoryID, scope.Owner, scope.Repository, scope.Folder})
}
func resolveHostedEnvironmentScope(scope dto.EnvironmentScope) (dto.EnvironmentScope, error) {
	if scope.StoreID != models4datatug.FirestoreStoreID || scope.SpaceID == nil || models4datatug.ValidateSharedProjectIdentifier(*scope.SpaceID) != nil || models4datatug.ValidateSharedProjectIdentifier(scope.ProjectID) != nil || scope.Branch != nil || scope.ResolvedBranch != nil || scope.RepositoryID != nil || scope.Owner != nil || scope.Repository != nil || scope.Folder != nil {
		return scope, ErrEnvironmentInvalid
	}
	const authority = "datatug-cloud:spaces/1"
	if scope.AuthorityID != "" && scope.AuthorityID != authority {
		return scope, ErrEnvironmentInvalid
	}
	scope.AuthorityID = authority
	return scope, nil
}
func readHostedEnvironments(ctx context.Context, tx dal.ReadTransaction, scope dto.EnvironmentScope, order []string) ([]dto.EnvironmentBrief, error) {
	out, _, err := readHostedEnvironmentsWithStored(ctx, tx, scope, order)
	return out, err
}

// readHostedEnvironmentsWithStored also returns the stored environments alone,
// without the virtual demo environment: the project record's environments
// summary is built from them, as a project file's is from its folder.
func readHostedEnvironmentsWithStored(ctx context.Context, tx dal.ReadTransaction, scope dto.EnvironmentScope, order []string) ([]dto.EnvironmentBrief, datatug.Environments, error) {
	root, _ := models4datatug.NewSharedProjectRecord(*scope.SpaceID, scope.ProjectID)
	store, err := dalgostore.NewProjectItemsStore(tx, scope.ProjectID, root.Key(), dalgostore.WithEnvironmentOrder(order))
	if err != nil {
		return nil, nil, err
	}
	envs, err := store.LoadEnvironments(ctx)
	if err != nil {
		return nil, nil, err
	}
	out, err := hostedEnvironmentBriefs(ctx, tx, scope, envs)
	return out, envs, err
}

func hostedEnvironmentBriefs(ctx context.Context, tx dal.ReadTransaction, scope dto.EnvironmentScope, envs datatug.Environments) ([]dto.EnvironmentBrief, error) {
	out := make([]dto.EnvironmentBrief, len(envs))
	for i, env := range envs {
		data, err := json.Marshal(env)
		if err == nil && json.Unmarshal(data, &out[i]) != nil {
			err = ErrEnvironmentInvalid
		}
		if err != nil {
			return nil, err
		}
	}
	// The pinned training environment is an existing virtual environment admitted
	// by a private demo grant. Keep it visible alongside real metadata children;
	// its admission is read in this same transaction and therefore in the fence.
	demoRecord, demo := models4datatug.NewDetectiveDemoAdmissionRecord(*scope.SpaceID, scope.ProjectID)
	if err := tx.Get(ctx, demoRecord); err != nil && !record.IsNotFound(err) {
		return nil, err
	}
	if demoRecord.Exists() {
		if demo.Version != 1 || demo.SpaceID != *scope.SpaceID || demo.ProjectID != scope.ProjectID || demo.TemplateCommit != template4datatug.DemoProjectCommit || demo.ActorID == "" || demo.CreatedAt.IsZero() {
			return nil, ErrEnvironmentInvalid
		}
		projectRecord, linked := models4datatug.NewSharedLinkedProjectRecord(*scope.SpaceID, scope.ProjectID)
		if err := tx.Get(ctx, projectRecord); err != nil {
			return nil, err
		}
		if linked.Access != models4datatug.AccessProtected || linked.Storage == models4datatug.GithubStoreID || len(linked.UserIDs) != 0 || linked.GitHub != nil || linked.Created == nil || !linked.Created.At.Equal(demo.CreatedAt) {
			return nil, ErrEnvironmentInvalid
		}
		for _, id := range demo.Environments {
			if models4datatug.ValidateSharedProjectIdentifier(id) != nil {
				return nil, ErrEnvironmentInvalid
			}
			found := false
			for _, e := range out {
				found = found || e.ID == id
			}
			if !found {
				out = append(out, dto.EnvironmentBrief{ID: id, Title: id})
			}
		}
	}
	return out, nil
}

func hostedEnvironmentState(actor string, scope dto.EnvironmentScope, metadata *models4datatug.SharedEnvironmentMetadata, envs []dto.EnvironmentBrief, write bool) (*dto.EnvironmentState, error) {
	envs = append([]dto.EnvironmentBrief{}, envs...)
	sort.Slice(envs, func(i, j int) bool { cmp, _ := datatug.CompareEnvironmentIDs(envs[i].ID, envs[j].ID); return cmp < 0 })
	ids := make([]string, len(envs))
	for i, e := range envs {
		ids[i] = e.ID
	}
	order, repair, err := datatug.ResolveEnvironmentOrder(ids, metadata.EnvironmentOrder)
	if err != nil {
		return nil, err
	}
	caps := dto.EnvironmentCapabilities{CanReadOrder: true, CanWriteOrder: write, CanCreateEnvironment: write}
	if !write {
		caps.Reasons = map[string]string{"canWriteOrder": "Current project role or paid write service does not permit project metadata changes.", "canCreateEnvironment": "Current project role or paid write service does not permit project metadata changes."}
	}
	return &dto.EnvironmentState{Contract: "environment-state/1", Scope: scope, ScopeBinding: EnvironmentScopeBinding(actor, scope), Environments: envs, SavedOrder: metadata.EnvironmentOrder, Order: order, NeedsRepair: repair, Revision: "environment-revision/1:" + environmentDigest([]any{scope, metadata.EnvironmentGeneration, metadata.EnvironmentOrder, envs}), Capabilities: caps}, nil
}
func (s *SharedProjectService) ReadEnvironmentState(ctx context.Context, actor string, scope dto.EnvironmentScope) (*dto.EnvironmentState, error) {
	scope, err := resolveHostedEnvironmentScope(scope)
	if err != nil || s == nil || s.now == nil || actor == "" {
		return nil, ErrEnvironmentInvalid
	}
	var state *dto.EnvironmentState
	err = s.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		access, err := s.readProjectAccessAdmittingPrivateOwner(ctx, tx, actor, *scope.SpaceID, scope.ProjectID, false)
		if err != nil {
			return err
		}
		root, metadata := models4datatug.NewSharedEnvironmentMetadataRecord(*scope.SpaceID, scope.ProjectID)
		if err = tx.Get(ctx, root); err != nil {
			return err
		}
		envs, err := readHostedEnvironments(ctx, tx, scope, metadata.EnvironmentOrder)
		if err != nil {
			return err
		}
		write := access.CanSave
		if write {
			err = s.verifyQueryProjectWriteService(ctx, tx, access, s.now().UTC())
			if err != nil {
				if !errors.Is(err, ErrBusinessServiceEnded) && !errors.Is(err, ErrBusinessServiceUnproved) && !errors.Is(err, ErrPlanEffectUnproved) && !errors.Is(err, ErrSharedProjectUnauthorized) {
					return err
				}
				write = false
			}
		}
		state, err = hostedEnvironmentState(actor, scope, metadata, envs, write)
		return err
	})
	return state, err
}
func environmentNewID(name string, envs []dto.EnvironmentBrief) string {
	var b strings.Builder
	for _, r := range name {
		if r >= 'A' && r <= 'Z' {
			r += 'a' - 'A'
		}
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			b.WriteRune(r)
		} else if b.Len() > 0 && !strings.HasSuffix(b.String(), "-") {
			b.WriteByte('-')
		}
	}
	id := strings.Trim(b.String(), "-")
	if len(id) > 80 {
		id = strings.Trim(id[:80], "-")
	}
	collision := id == ""
	for _, e := range envs {
		collision = collision || e.ID == id
	}
	if collision {
		var raw [16]byte
		// Go 1.24+ guarantees crypto/rand.Read fills the buffer and never returns an error.
		_, _ = rand.Read(raw[:])
		if id == "" {
			id = "environment"
		}
		id += "-" + hex.EncodeToString(raw[:])
	}
	return id
}
func (s *SharedProjectService) CreateEnvironment(ctx context.Context, actor string, request dto.CreateEnvironmentRequest) (*dto.EnvironmentOperationResult, error) {
	name := strings.TrimSpace(request.Name)
	if models4datatug.ValidateSharedProjectTitle(name) != nil {
		return nil, ErrEnvironmentInvalid
	}
	return s.mutateHostedEnvironment(ctx, actor, request.EnvironmentMutation, "create-environment", name, nil)
}
func (s *SharedProjectService) SaveEnvironmentOrder(ctx context.Context, actor string, request dto.SaveEnvironmentOrderRequest) (*dto.EnvironmentOperationResult, error) {
	return s.mutateHostedEnvironment(ctx, actor, request.EnvironmentMutation, "save-environment-order", "", request.EnvironmentOrder)
}
func (s *SharedProjectService) mutateHostedEnvironment(ctx context.Context, actor string, request dto.EnvironmentMutation, kind, name string, order []string) (*dto.EnvironmentOperationResult, error) {
	scope, err := resolveHostedEnvironmentScope(request.Scope)
	if err != nil || s == nil || s.now == nil || actor == "" || request.IfRevision == "" {
		return nil, ErrEnvironmentInvalid
	}
	binding := EnvironmentScopeBinding(actor, scope)
	if !environmentOperationID.MatchString(request.OperationID) || !strings.HasPrefix(request.OperationID, binding+".") {
		return nil, ErrEnvironmentOperationConflict
	}
	digest := environmentDigest([]any{kind, scope, request.IfRevision, name, order, request.OperationID})
	var result dto.EnvironmentOperationResult
	err = s.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		access, err := s.readProjectAccessAdmittingPrivateOwner(ctx, tx, actor, *scope.SpaceID, scope.ProjectID, true)
		if err != nil {
			return err
		}
		if err = s.verifyQueryProjectWriteService(ctx, tx, access, s.now().UTC()); err != nil {
			return err
		}
		receiptRecord, receipt := models4datatug.NewEnvironmentOperationRecord(actor, request.OperationID)
		if err = tx.Get(ctx, receiptRecord); err != nil && !record.IsNotFound(err) {
			return err
		}
		if receiptRecord.Exists() {
			if receipt.ActorID != actor || receipt.Binding != binding || receipt.Result.PayloadDigest != digest || !reflect.DeepEqual(receipt.Scope, scope) {
				return ErrEnvironmentOperationConflict
			}
			until, err := time.Parse(time.RFC3339Nano, receipt.Result.ReplayUntil)
			if err != nil {
				return ErrEnvironmentUncertain
			}
			result = receipt.Result
			if !s.now().Before(until) {
				result.Status = "expired"
				return ErrEnvironmentExpired
			}
			return nil
		}
		root, metadata := models4datatug.NewSharedEnvironmentMetadataRecord(*scope.SpaceID, scope.ProjectID)
		if err = tx.Get(ctx, root); err != nil {
			return err
		}
		envs, stored, err := readHostedEnvironmentsWithStored(ctx, tx, scope, metadata.EnvironmentOrder)
		var before *dto.EnvironmentState
		if err == nil {
			before, err = hostedEnvironmentState(actor, scope, metadata, envs, true)
		}
		if err != nil {
			return err
		}
		if before.Revision != request.IfRevision {
			return ErrEnvironmentConflict
		}
		var create *datatug.Environment
		if kind == "create-environment" {
			for _, e := range envs {
				if e.Title == name {
					return ErrEnvironmentDuplicate
				}
			}
			id := environmentNewID(name, envs)
			newEnv := new(datatug.Environment)
			newEnv.ID = id
			newEnv.Title = name
			create = newEnv
			stored = append(stored, newEnv)
			envs = append(envs, dto.EnvironmentBrief{ID: id, Title: name})
			result.EnvironmentID = id
		} else {
			ids := make([]string, len(envs))
			for i, e := range envs {
				ids[i] = e.ID
			}
			if datatug.ValidateEnvironmentPermutation(ids, order) != nil {
				return ErrEnvironmentInvalid
			}
			metadata.EnvironmentOrder = append([]string{}, order...)
			result.EnvironmentOrder = append([]string{}, order...)
		}
		metadata.EnvironmentGeneration++
		metadata.EnvironmentIndex = envs
		after, err := hostedEnvironmentState(actor, scope, metadata, envs, true)
		var at time.Time
		if err == nil {
			at = s.now().UTC()
			err = s.verifyQueryProjectWriteService(ctx, tx, access, at)
		}
		if err != nil {
			return err
		}
		result.OperationID = request.OperationID
		result.Kind = kind
		result.PayloadDigest = digest
		result.AcceptedAt = at.Format(time.RFC3339Nano)
		result.ReplayUntil = at.Add(7 * 24 * time.Hour).Format(time.RFC3339Nano)
		result.AfterStateDigest = environmentDigest([]any{after.Environments, after.SavedOrder, after.Order})
		result.Status = "committed"
		*receipt = models4datatug.EnvironmentOperation{Version: 1, ActorID: actor, Scope: scope, Binding: binding, Result: result}
		lifecycleScope := datatug.ProjectLifecycleScope{ActorID: actor, Storage: models4datatug.FirestoreStoreID, SpaceID: *scope.SpaceID, Project: scope.ProjectID}
		// The order is a permutation of already-owned membership metadata.
		// Creation introduces an empty environment, with no source references.
		var persistReferences func() error
		if create != nil {
			persistReferences, err = PrepareProjectReferenceWrite(ctx, tx, lifecycleScope, datatug.ProjectObjectRef{Kind: "environment", ID: create.ID}, nil, at)
		} else {
			persistReferences, err = prepareReferencePreservingProjectWrite(ctx, tx, lifecycleScope, at)
		}
		if err != nil {
			return err
		}
		if create != nil {
			store, storeErr := dalgostore.NewProjectItemsStore(tx, scope.ProjectID, root.Key(), dalgostore.WithEnvironmentOrder(metadata.EnvironmentOrder))
			if storeErr == nil {
				storeErr = store.SaveEnvironment(ctx, create)
			}
			if storeErr != nil {
				return storeErr
			}
		}
		fields := []update.Update{update.ByFieldName("environmentGeneration", metadata.EnvironmentGeneration), update.ByFieldName("environmentIndex", metadata.EnvironmentIndex), environmentsSummaryUpdate(stored, metadata.EnvironmentOrder)}
		if kind == "save-environment-order" {
			fields = append(fields, update.ByFieldName("environmentOrder", metadata.EnvironmentOrder))
		}
		if err = tx.Update(ctx, root.Key(), fields); err != nil {
			return err
		}
		if err = persistReferences(); err != nil {
			return err
		}
		return tx.Insert(ctx, receiptRecord)
	})
	if err != nil {
		return nil, err
	}
	return &result, nil
}

// hostedEnvironmentsSummary is the project record's environments summary
// (datatug/datatug-cli#659): datatug.EnvironmentsSummary of the stored
// environments in the project's saved order, nil when there are none.
func hostedEnvironmentsSummary(stored datatug.Environments, order []string) []*datatug.ProjEnvBrief {
	// Callers have already resolved the order of these IDs (a superset of them
	// in hostedEnvironmentState), the only way EnvironmentsSummary can fail.
	summary, _ := datatug.EnvironmentsSummary(stored, order)
	return summary
}

// environmentsSummaryUpdate sets the project record's environments summary in
// the same transaction as the environment write, removing the member when the
// project has no stored environments rather than storing null or [].
func environmentsSummaryUpdate(stored datatug.Environments, order []string) update.Update {
	summary := hostedEnvironmentsSummary(stored, order)
	if summary == nil {
		return update.DeleteByFieldName("environments")
	}
	return update.ByFieldName("environments", summary)
}
func (s *SharedProjectService) EnvironmentOperationStatus(ctx context.Context, actor string, request dto.EnvironmentOperationStatusRequest) (*dto.EnvironmentOperationResult, error) {
	scope, err := resolveHostedEnvironmentScope(request.Scope)
	if err != nil {
		return nil, err
	}
	binding := EnvironmentScopeBinding(actor, scope)
	if !environmentOperationID.MatchString(request.OperationID) || !strings.HasPrefix(request.OperationID, binding+".") {
		return nil, ErrEnvironmentOperationConflict
	}
	var result dto.EnvironmentOperationResult
	err = s.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		if _, err := s.readProjectAccessAdmittingPrivateOwner(ctx, tx, actor, *scope.SpaceID, scope.ProjectID, false); err != nil {
			return err
		}
		r, op := models4datatug.NewEnvironmentOperationRecord(actor, request.OperationID)
		if err := tx.Get(ctx, r); err != nil {
			return err
		}
		if op.ActorID != actor || op.Binding != binding || !reflect.DeepEqual(op.Scope, scope) {
			return ErrEnvironmentOperationConflict
		}
		result = op.Result
		until, err := time.Parse(time.RFC3339Nano, result.ReplayUntil)
		if err != nil {
			return fmt.Errorf("invalid environment receipt: %w", err)
		}
		if !s.now().Before(until) {
			result.Status = "expired"
		}
		return nil
	})
	return &result, err
}
func EnvironmentStateDigest(state *dto.EnvironmentState) string {
	return environmentDigest([]any{state.Environments, state.SavedOrder, state.Order})
}
func EnvironmentMarkerID(operationID string) string { return environmentDigest(operationID) }

// orderedProjectEnvironmentsInTx resolves an authorized enumeration against the
// same project metadata snapshot while keeping selection and IDs unchanged.
func orderedProjectEnvironmentsInTx(ctx context.Context, tx dal.ReadTransaction, space, project string, ids []string) ([]string, error) {
	r, metadata := models4datatug.NewSharedEnvironmentMetadataRecord(space, project)
	if err := tx.Get(ctx, r); err != nil {
		return nil, err
	}
	order, _, err := datatug.ResolveEnvironmentOrder(ids, metadata.EnvironmentOrder)
	return order, err
}
