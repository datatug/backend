package facade4datatug

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"strconv"

	core "github.com/datatug/datatug-core/pkg/detective"
	"strings"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-cli/pkg/watch"
	"github.com/datatug/datatug-cli/pkg/watchdaemon"
	"github.com/datatug/datatug-core/pkg/datatug"
)

// WatchRunnerEnrollment is private deployment authority. Public responses omit
// TokenHash and never contain a Telegram bot secret or monitored credential.
type WatchRunnerEnrollment struct {
	ID            string      `json:"id" firestore:"id"`
	Scope         watch.Scope `json:"scope" firestore:"scope"`
	OwnerID       string      `json:"ownerId" firestore:"ownerId"`
	SourceIDs     []string    `json:"sourceIDs" firestore:"sourceIDs"`
	Environment   string      `json:"-" firestore:"environment"`
	Capabilities  []string    `json:"capabilities" firestore:"capabilities"`
	TelegramBotID string      `json:"telegramBotId,omitempty" firestore:"telegramBotId,omitempty"`
	TokenHash     string      `json:"-" firestore:"tokenHash"`
	RequestHash   string      `json:"-" firestore:"requestHash"`
	Revision      int64       `json:"revision" firestore:"revision"`
	Revoked       bool        `json:"revoked" firestore:"revoked"`
	CreatedAt     time.Time   `json:"createdAt" firestore:"createdAt"`
	UpdatedAt     time.Time   `json:"updatedAt" firestore:"updatedAt"`
	ExpiresAt     time.Time   `json:"expiresAt" firestore:"expiresAt"`
}
type WatchEnrollmentRequest struct {
	OperationID   string   `json:"operationId"`
	SourceIDs     []string `json:"sourceIDs" firestore:"sourceIDs"`
	Capabilities  []string `json:"capabilities"`
	TelegramBotID string   `json:"telegramBotId,omitempty"`
}
type WatchEnrollmentResult struct {
	Enrollment WatchRunnerEnrollment `json:"enrollment"`
	// Token is returned once. A lost response requires explicit rotation; a
	// replay does not persist or reproduce the original secret.
	Token string `json:"token,omitempty"`
}
type WatchEnrollmentMutation struct {
	ID               string `json:"id"`
	ExpectedRevision int64  `json:"expectedRevision"`
}

func watchHash(value any) string {
	b, _ := json.Marshal(value)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
func recordForWatchEnrollment(scope WatchCloudScope, id string, value *WatchRunnerEnrollment) record.Record {
	return record.NewRecordWithData(watchEnrollmentKey(scope, id), value)
}
func watchEnrollmentKey(scope WatchCloudScope, id string) *record.Key {
	return record.NewKeyWithParentAndID(watchStorageRoot(scope), "watchRunnerEnrollments", id)
}
func validEnrollmentRequest(r WatchEnrollmentRequest) bool {
	if !detectiveID(r.OperationID) || len(r.Capabilities) > 32 || !watchSourceIDsValid(r.SourceIDs) {
		return false
	}
	seen := map[string]bool{}
	for _, c := range r.Capabilities {
		if !detectiveID(c) || seen[c] {
			return false
		}
		seen[c] = true
	}
	if len(r.TelegramBotID) > 20 {
		return false
	}
	for _, c := range r.TelegramBotID {
		if c < '0' || c > '9' {
			return false
		}
	}
	return r.TelegramBotID == "" || r.TelegramBotID[0] != '0'
}
func newWatchRunnerToken(id string) (string, string) {
	var raw [32]byte
	_, _ = rand.Read(raw[:])
	token := id + "." + base64.RawURLEncoding.EncodeToString(raw[:])
	return token, watchHash(token)
}
func (s *CloudWatchService) enrollmentManager(ctx context.Context, tx dal.ReadTransaction, user string, scope WatchCloudScope) error {
	_, access, err := s.currentUser(ctx, tx, user, scope, true)
	if err != nil {
		return err
	}
	if !access.CanManageAssignments {
		return watch.ErrForbidden
	}
	return nil
}
func (s *CloudWatchService) EnrollRunner(ctx context.Context, user string, scope WatchCloudScope, request WatchEnrollmentRequest) (WatchEnrollmentResult, error) {
	var result WatchEnrollmentResult
	if s == nil || scope.Validate() != nil || !validEnrollmentRequest(request) {
		return result, watch.ErrInvalid
	}
	id := watchHash([]string{scope.SpaceID, scope.ProjectID, scope.Environment, user, request.OperationID})[:32]
	token, hash := newWatchRunnerToken(id)
	digest := watchHash(request)
	err := s.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		result = WatchEnrollmentResult{}
		if err := s.enrollmentManager(ctx, tx, user, scope); err != nil {
			return err
		}
		descriptors, err := s.authorizedEnrollmentSourceDescriptors(ctx, tx, user, scope, request.SourceIDs)
		if err != nil {
			return err
		}
		projectKey, coordinationPatch, err := s.prepareEnrollmentCoordination(ctx, tx, scope)
		if err != nil {
			return err
		}
		key := watchEnrollmentKey(scope, id)
		var stored WatchRunnerEnrollment
		err = tx.Get(ctx, record.NewRecordWithData(key, &stored))
		if err == nil {
			if stored.ID != id || stored.Environment != scope.Environment || stored.Scope != scope.Scope() || stored.OwnerID != user || stored.RequestHash != digest || stored.Revision < 1 {
				return watch.ErrConflict
			}
			if _, err = s.telegramIssuer(ctx, tx, scope, stored.TelegramBotID, user, false); err != nil {
				return err
			}
			if len(coordinationPatch) != 0 {
				// Current manager/source admission above proves the exact current
				// environment. Repair still introduces an active coordination edge,
				// even when the retained enrollment is expired or revoked.
				persistReferences, err := PrepareProjectReferenceWrite(ctx, tx, datatug.ProjectLifecycleScope{ActorID: user, Storage: models4datatug.FirestoreStoreID, SpaceID: scope.SpaceID, Project: scope.ProjectID, Environment: scope.Environment}, datatug.ProjectObjectRef{Kind: "snapshot", ID: "watch-coordination/" + projectLifecycleHash(scope)}, []datatug.ProjectObjectRef{{Kind: "environment", ID: scope.Environment}}, s.now().UTC())
				if err != nil {
					return err
				}
				if err = tx.Update(ctx, projectKey, coordinationPatch); err != nil {
					return err
				}
				if err = persistReferences(); err != nil {
					return err
				}
			}
			result.Enrollment = stored
			return nil
		}
		if !record.IsNotFound(err) {
			return err
		}
		issuer, err := s.telegramIssuer(ctx, tx, scope, request.TelegramBotID, user, true)
		if err != nil {
			return err
		}
		capacity, err := s.runnerCapacity(ctx, tx, scope, true)
		if err != nil {
			return err
		}
		at := dal.NormalizeTime(s.now().UTC()) // Kept in the manifest payload and the stored grant.
		stored = WatchRunnerEnrollment{ID: id, Scope: scope.Scope(), Environment: scope.Environment, OwnerID: user, Capabilities: append([]string{}, request.Capabilities...), SourceIDs: append([]string{}, request.SourceIDs...), TelegramBotID: request.TelegramBotID, TokenHash: hash, RequestHash: digest, Revision: 1, CreatedAt: at, UpdatedAt: at, ExpiresAt: at.Add(30 * 24 * time.Hour)}
		persistSources, err := prepareWatchEnrollmentSources(ctx, tx, scope, stored, descriptors, at)
		if err != nil {
			return err
		}
		persistReferences, err := prepareUnprojectedProjectWrite(ctx, tx, datatug.ProjectLifecycleScope{ActorID: user, Storage: models4datatug.FirestoreStoreID, SpaceID: scope.SpaceID, Project: scope.ProjectID, Environment: scope.Environment}, at)
		if err != nil {
			return err
		}
		if len(coordinationPatch) != 0 {
			if err = tx.Update(ctx, projectKey, coordinationPatch); err != nil {
				return err
			}
		}
		if issuer != nil {
			if err = tx.Insert(ctx, issuer); err != nil {
				return err
			}
		}
		if err = tx.Set(ctx, capacity); err != nil {
			return err
		}
		if err = tx.Insert(ctx, record.NewRecordWithData(key, &stored)); err != nil {
			return err
		}
		if err = persistSources(); err != nil {
			return err
		}
		if err = s.auditEnrollment(ctx, tx, user, stored, "enroll"); err != nil {
			return err
		}
		if err = persistReferences(); err != nil {
			return err
		}
		result = WatchEnrollmentResult{Enrollment: stored, Token: token}
		return nil
	})
	if err != nil {
		return WatchEnrollmentResult{}, err
	}
	return result, nil
}
func (s *CloudWatchService) ChangeEnrollment(ctx context.Context, user string, scope WatchCloudScope, request WatchEnrollmentMutation, revoke bool) (WatchEnrollmentResult, error) {
	var result WatchEnrollmentResult
	if s == nil || scope.Validate() != nil || !detectiveID(request.ID) || request.ExpectedRevision < 1 {
		return result, watch.ErrInvalid
	}
	token, hash := newWatchRunnerToken(request.ID)
	err := s.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		result = WatchEnrollmentResult{}
		if err := s.enrollmentManager(ctx, tx, user, scope); err != nil {
			return err
		}
		var stored WatchRunnerEnrollment
		key := watchEnrollmentKey(scope, request.ID)
		if err := tx.Get(ctx, record.NewRecordWithData(key, &stored)); err != nil {
			if record.IsNotFound(err) {
				return watch.ErrNotFound
			}
			return err
		}
		if stored.ID != request.ID || stored.Environment != scope.Environment || stored.Scope != scope.Scope() || stored.Revision != request.ExpectedRevision || stored.Revision == int64(^uint64(0)>>1) {
			return watch.ErrConflict
		}
		if !revoke {
			if stored.OwnerID != user {
				return watch.ErrForbidden
			}
			if err := s.requireEnrollmentCoordination(ctx, tx, scope); err != nil {
				return err
			}
			if err := s.authorizeEnrollmentSources(ctx, tx, user, scope, stored.SourceIDs); err != nil {
				return err
			}
			if _, err := s.telegramIssuer(ctx, tx, scope, stored.TelegramBotID, user, false); err != nil {
				return err
			}
		}
		capacity, err := s.runnerCapacity(ctx, tx, scope, !revoke && (stored.Revoked || !s.now().Before(stored.ExpiresAt)))
		if err != nil {
			return err
		}
		lifecycleScope := datatug.ProjectLifecycleScope{ActorID: user, Storage: models4datatug.FirestoreStoreID, SpaceID: scope.SpaceID, Project: scope.ProjectID, Environment: scope.Environment}
		var persistReferences func() error
		if revoke {
			// Revocation retains every source identity and only removes authority.
			// Archives must not prevent credential revocation.
			persistReferences, err = prepareReferencePreservingProjectWrite(ctx, tx, lifecycleScope, s.now().UTC())
		} else {
			persistReferences, err = prepareUnprojectedProjectWrite(ctx, tx, lifecycleScope, s.now().UTC())
		}
		if err != nil {
			return err
		}
		stored.Revision++
		stored.UpdatedAt = dal.NormalizeTime(s.now().UTC())
		stored.Revoked = revoke
		stored.TokenHash = ""
		if !revoke {
			stored.TokenHash = hash
			stored.ExpiresAt = dal.NormalizeTime(s.now().UTC().Add(30 * 24 * time.Hour))
		}
		if err := tx.Set(ctx, capacity); err != nil {
			return err
		}
		if err := tx.Set(ctx, record.NewRecordWithData(key, &stored)); err != nil {
			return err
		}
		action := "rotate"
		if revoke {
			action = "revoke"
		}
		if err := s.auditEnrollment(ctx, tx, user, stored, action); err != nil {
			return err
		}
		if err = persistReferences(); err != nil {
			return err
		}
		result.Enrollment = stored
		if !revoke {
			result.Token = token
		}
		return nil
	})
	if err != nil {
		return WatchEnrollmentResult{}, err
	}
	return result, nil
}
func (s *CloudWatchService) runnerInTx(ctx context.Context, tx dal.ReadTransaction, scope WatchCloudScope, token string) (WatchRunnerEnrollment, error) {
	var grant WatchRunnerEnrollment
	id, secret, ok := strings.Cut(token, ".")
	raw, err := base64.RawURLEncoding.DecodeString(secret)
	if !ok || !detectiveID(id) || err != nil || len(raw) != 32 || base64.RawURLEncoding.EncodeToString(raw) != secret {
		return grant, watch.ErrForbidden
	}
	if err = tx.Get(ctx, record.NewRecordWithData(watchEnrollmentKey(scope, id), &grant)); err != nil {
		if record.IsNotFound(err) {
			return grant, watch.ErrForbidden
		}
		return grant, err
	}
	expected := watchHash(token)
	if grant.ID != id || grant.Environment != scope.Environment || grant.Scope != scope.Scope() || grant.Revoked || !s.now().Before(grant.ExpiresAt) || grant.Revision < 1 || len(grant.TokenHash) != 64 || subtle.ConstantTimeCompare([]byte(expected), []byte(grant.TokenHash)) != 1 {
		return WatchRunnerEnrollment{}, watch.ErrForbidden
	}
	if err = s.enrollmentManager(ctx, tx, grant.OwnerID, scope); err != nil {
		return WatchRunnerEnrollment{}, err
	}
	if err = s.requireEnrollmentCoordination(ctx, tx, scope); err != nil {
		return WatchRunnerEnrollment{}, err
	}
	if _, err = s.telegramIssuer(ctx, tx, scope, grant.TelegramBotID, grant.OwnerID, false); err != nil {
		return WatchRunnerEnrollment{}, err
	}
	return grant, nil
}
func (s *CloudWatchService) ForRunner(ctx context.Context, token string, scope WatchCloudScope) (*watchdaemon.Server, watch.RunnerIdentity, error) {
	var zero watch.RunnerIdentity
	if s == nil || sharedProjectPortAbsent(ctx) || scope.Validate() != nil {
		return nil, zero, watch.ErrInvalid
	}
	var grant WatchRunnerEnrollment
	var protected bool
	err := s.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		grant, protected = WatchRunnerEnrollment{}, false
		var err error
		grant, err = s.runnerInTx(ctx, tx, scope, token)
		if err == nil {
			protected, err = s.watchRunnerProtected(ctx, tx, scope, grant)
		}
		return err
	})
	if err != nil {
		return nil, zero, err
	}
	grant.Capabilities = append([]string(nil), grant.Capabilities...)
	id := grant.ID
	admitRunner := s.admittedRunner
	if protected {
		id = watchStoreRunnerID(scope, grant)
		admitRunner = s.watchProtectedRunnerAdmission(scope, token, grant, id)
	}
	store, err := s.storeWithRunnerAdmission(scope, func(ctx context.Context, tx dal.ReadTransaction) error {
		return s.watchRunnerAdmission(ctx, tx, scope, token, grant, protected)
	}, nil, admitRunner)
	if err != nil {
		return nil, zero, err
	}
	if ctx.Err() != nil || !s.now().Before(grant.ExpiresAt) {
		return nil, zero, watch.ErrForbidden
	}
	credential := watchdaemon.Credential{Kind: "runner", ID: id, Namespace: scope.SpaceID, Project: scope.ProjectID, Environment: scope.Environment, Capabilities: grant.Capabilities, TelegramBotID: grant.TelegramBotID}
	runner := watch.RunnerIdentity{ID: id, Scope: scope.Scope(), Capabilities: append([]string(nil), grant.Capabilities...), TelegramBotID: grant.TelegramBotID}
	return s.server(store, scope, credential), runner, nil
}

type WatchBundleRequest struct {
	ClaimID     string                          `json:"claimId"`
	Fence       int64                           `json:"fence"`
	ServiceRead *watchdaemon.ServiceReadRequest `json:"serviceRead,omitempty"`
}

// RunnerBundle preserves the legacy API. Protected sources require the closed
// additive envelope through RunnerBundleEnvelope; an old worker never receives
// a protected query as an executable legacy bundle.
func (s *CloudWatchService) RunnerBundle(ctx context.Context, scope WatchCloudScope, token string, request WatchBundleRequest) (WatchExecutionBundle, error) {
	if request.ServiceRead != nil {
		return WatchExecutionBundle{}, watch.ErrInvalid
	}
	envelope, err := s.RunnerBundleEnvelope(ctx, scope, token, request)
	if err != nil {
		return WatchExecutionBundle{}, err
	}
	// Without a ServiceRead request a successful envelope always carries Bundle
	// (TestWatchServiceReadEnvelopeWithoutServiceReadAlwaysCarriesBundle).
	return *envelope.Bundle, nil
}

func (s *CloudWatchService) watchBundleForClaim(ctx context.Context, tx dal.ReadTransaction, claim watch.Claim) (WatchExecutionBundle, error) {
	bundle, err := s.bundleInTx(ctx, tx, claim.Definition)
	if err != nil {
		return WatchExecutionBundle{}, err
	}
	if bundle.SourceRevision != claim.Definition.SourceRevision {
		return WatchExecutionBundle{}, watch.ErrConflict
	}
	if err = s.attachWatchArtifacts(ctx, tx, &bundle); err != nil {
		return WatchExecutionBundle{}, err
	}
	return bundle, nil
}

// Active runner capacity is independent of retained revoked/expired history.
func (s *CloudWatchService) runnerCapacity(ctx context.Context, tx dal.ReadTransaction, scope WatchCloudScope, check bool) (record.Record, error) {
	// A common revision row serializes distinct enrollment inserts. Query phantom
	// behavior alone is not the authority for the active-runner cap.
	value := struct {
		Revision int64 `firestore:"revision"`
	}{}
	row := record.NewRecordWithData(record.NewKeyWithParentAndID(watchStorageRoot(scope), "watchRunnerCapacity", scope.Environment), &value)
	if err := tx.Get(ctx, row); err != nil && !record.IsNotFound(err) {
		return nil, err
	}
	if value.Revision == int64(^uint64(0)>>1) {
		return nil, watch.ErrCapacity
	}
	value.Revision++
	if !check {
		return row, nil
	}
	q := dal.From(dal.NewCollectionRef("watchRunnerEnrollments", "", watchStorageRoot(scope))).NewQuery().Where(dal.NewGroupCondition(dal.And, dal.WhereField("environment", dal.Equal, scope.Environment), dal.WhereField("revoked", dal.Equal, false), dal.WhereField("expiresAt", dal.GreaterThen, s.now().UTC()))).OrderBy(dal.Ascending(dal.Field("expiresAt"))).Limit(21).SelectIntoRecord(func() record.Record {
		return record.NewRecordWithIncompleteKey("watchRunnerEnrollments", reflect.String, new(WatchRunnerEnrollment))
	})
	reader, err := tx.ExecuteQueryToRecordsReader(ctx, q)
	if err != nil {
		return nil, err
	}
	defer func() { _ = reader.Close() }()
	count := 0
	for {
		_, err := reader.Next()
		if errors.Is(err, dal.ErrNoMoreRecords) || errors.Is(err, io.EOF) {
			return row, nil
		}
		if err != nil {
			return nil, err
		}
		count++
		if count >= 20 {
			return nil, watch.ErrCapacity
		}
	}
}

type WatchEnrollmentPage struct {
	Enrollments []WatchRunnerEnrollment `json:"enrollments"`
	Next        string                  `json:"next,omitempty"`
}

func (s *CloudWatchService) ListEnrollments(ctx context.Context, user string, scope WatchCloudScope, after string) (WatchEnrollmentPage, error) {
	var result WatchEnrollmentPage
	if s == nil || scope.Validate() != nil || after != "" && !detectiveID(after) {
		return result, watch.ErrInvalid
	}
	err := s.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		result = WatchEnrollmentPage{Enrollments: []WatchRunnerEnrollment{}}
		if err := s.enrollmentManager(ctx, tx, user, scope); err != nil {
			return err
		}
		q := dal.From(dal.NewCollectionRef("watchRunnerEnrollments", "", watchStorageRoot(scope))).NewQuery().Where(dal.WhereField("environment", dal.Equal, scope.Environment)).OrderBy(dal.Ascending(dal.DocumentID())).Limit(21)
		if after != "" {
			q = q.Where(dal.NewGroupCondition(dal.And, dal.WhereField("environment", dal.Equal, scope.Environment), dal.Comparison{Left: dal.DocumentID(), Operator: dal.GreaterThen, Right: dal.Constant{Value: after}}))
		}
		reader, err := tx.ExecuteQueryToRecordsReader(ctx, q.SelectIntoRecord(func() record.Record {
			return record.NewRecordWithIncompleteKey("watchRunnerEnrollments", reflect.String, new(WatchRunnerEnrollment))
		}))
		if err != nil {
			return err
		}
		defer func() { _ = reader.Close() }()
		for {
			row, err := reader.Next()
			if errors.Is(err, dal.ErrNoMoreRecords) || errors.Is(err, io.EOF) {
				return nil
			}
			if err != nil {
				return err
			}
			value, ok := row.Data().(*WatchRunnerEnrollment)
			if !ok || value.Scope != scope.Scope() || value.ID != row.Key().ID {
				return watch.ErrInvalid
			}
			if len(result.Enrollments) == 20 {
				result.Next = result.Enrollments[19].ID
				return nil
			}
			result.Enrollments = append(result.Enrollments, *value)
		}
	})
	return result, err
}

func (s *CloudWatchService) auditEnrollment(ctx context.Context, tx dal.ReadwriteTransaction, actor string, grant WatchRunnerEnrollment, action string) error {
	operation := "watch-runner-" + grant.ID + "-" + strconv.FormatInt(grant.Revision, 10)
	return writeDetectiveAudit(ctx, tx, grant.Scope.Namespace, grant.Scope.Project, actor, operation, core.AuditEvent{ID: operation, At: s.now().UTC(), Actor: actor, Action: "watch.runner." + action})
}
