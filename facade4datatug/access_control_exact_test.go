package facade4datatug

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/dal-go/dalgo/access"
	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/dalgo/recordset"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/dataaccess"
	"github.com/stretchr/testify/require"
)

func exactHostedBinding(f *accessUnitFixture) AccessExactReadBinding {
	return AccessExactReadBinding{Scope: f.scope, Connection: dataaccess.ConnectionRef{Space: f.scope.SpaceID, ID: models4datatug.AccessProtectionID(f.scope.ProjectID, f.scope.ConnectionID), Fingerprint: f.connections.fingerprint}, NativeNamespace: "main", Objects: []dataaccess.ObjectRef{{Namespace: "main", Name: "A"}, {Namespace: "main", Name: "B"}, {Namespace: "main", Name: "C"}}, WriterRevision: 1}
}
func enableHostedExact(t *testing.T, f *accessUnitFixture) {
	t.Helper()
	options := f.service.options
	options.ExactReadBindings = []AccessExactReadBinding{exactHostedBinding(f)}
	var err error
	f.service, err = NewAccessControlService(options)
	require.NoError(t, err)
}
func exactHostedCommand(f *accessUnitFixture, revision int64) AccessProtectionCommand {
	return AccessProtectionCommand{AccessConnectionScope: f.scope, ExpectedRevision: revision, ReadPosture: dataaccess.ReadExact, MaxReadSeconds: 60, Delegations: []models4datatug.AccessDelegation{{RoleID: "owner", Permissions: []dataaccess.Permission{dataaccess.DataRead}, MaxReadSeconds: 60}}}
}
func exactHostedJSON(t *testing.T, f *accessUnitFixture, generation int64, denied string) string {
	t.Helper()
	binding := exactHostedBinding(f)
	denials := []any{}
	if denied != "" {
		denials = append(denials, map[string]any{"object": dataaccess.ObjectRef{Namespace: "main", Name: denied}})
	}
	body, err := json.Marshal(map[string]any{"version": 1, "connection": binding.Connection, "generation": generation, "nativeNamespace": "main", "objects": binding.Objects, "standing": []any{map[string]any{"subject": f.sam.Subject, "objects": []dataaccess.ObjectRef{{Namespace: "main", Name: "A"}}}}, "requestable": []dataaccess.ObjectRef{{Namespace: "main", Name: "B"}}, "denials": denials})
	require.NoError(t, err)
	return string(body)
}
func installHostedExact(t *testing.T, f *accessUnitFixture) {
	t.Helper()
	f.protect(t, 0)
	enableHostedExact(t, f)
	_, err := f.service.SetExactAccessProtection(context.Background(), f.owner, exactHostedCommand(f, 1), 0, exactHostedJSON(t, f, 1, "C"))
	require.NoError(t, err)
}
func storedHostedExact(t *testing.T, f *accessUnitFixture) *models4datatug.AccessProtection {
	t.Helper()
	r, p := models4datatug.NewAccessProtectionRecord(f.scope.SpaceID, exactHostedBinding(f).Connection.ID)
	require.NoError(t, f.db.Get(context.Background(), r))
	return p
}
func writeHostedExact(t *testing.T, f *accessUnitFixture, p *models4datatug.AccessProtection) {
	t.Helper()
	r, value := models4datatug.NewAccessProtectionRecord(f.scope.SpaceID, exactHostedBinding(f).Connection.ID)
	*value = *p
	require.NoError(t, f.db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Set(ctx, r) }))
}

func TestHostedExactDefaultOffAtomicEntryAndCoarseDowngradeFence(t *testing.T) {
	f := newAccessUnitFixture(t)
	f.protect(t, 0)
	command := exactHostedCommand(f, 1)
	_, err := f.service.SetExactAccessProtection(context.Background(), f.owner, command, 0, exactHostedJSON(t, f, 1, "C"))
	require.ErrorIs(t, err, ErrAccessControlDenied)
	r, s, g, e := f.service.ResolveAccessWithExactSnapshot(context.Background(), f.sam, f.scope)
	require.NoError(t, e)
	require.Nil(t, s)
	require.Zero(t, g)
	require.Nil(t, r.ExactRead)
	enableHostedExact(t, f)
	_, err = f.service.SetAccessProtection(context.Background(), f.owner, command)
	require.ErrorIs(t, err, ErrAccessControlInvalid)
	_, err = f.service.SetExactAccessProtection(context.Background(), f.sam, command, 0, exactHostedJSON(t, f, 1, "C"))
	require.ErrorIs(t, err, ErrAccessControlDenied)
	_, err = f.service.SetExactAccessProtection(context.Background(), f.owner, command, 0, exactHostedJSON(t, f, 1, "C"))
	require.NoError(t, err)
	stored := storedHostedExact(t, f)
	require.Equal(t, int64(2), stored.Protection.Revision)
	require.Equal(t, int64(1), stored.ExactRead.Generation)
	command.ExpectedRevision = 2
	command.ReadPosture = dataaccess.ReadAll
	_, err = f.service.SetAccessProtection(context.Background(), f.owner, command)
	require.ErrorIs(t, err, ErrAccessControlDenied)
	require.Equal(t, dataaccess.ReadExact, storedHostedExact(t, f).Protection.ReadPosture)
	_, err = f.service.SetExactAccessProtection(context.Background(), f.owner, command, 0, "")
	require.ErrorIs(t, err, ErrAccessControlConflict)
	_, err = f.service.SetExactAccessProtection(context.Background(), f.owner, command, 1, "nonempty")
	require.ErrorIs(t, err, ErrAccessControlInvalid)
	_, err = f.service.SetExactAccessProtection(context.Background(), f.owner, command, 1, "")
	require.NoError(t, err)
	require.Nil(t, storedHostedExact(t, f).ExactRead)
	require.Equal(t, dataaccess.ReadAll, storedHostedExact(t, f).Protection.ReadPosture)
}

func TestHostedExactFreshPairProjectionPrivacyAgentAndRequestableCatalog(t *testing.T) {
	f := newAccessUnitFixture(t)
	installHostedExact(t, f)
	r, s, g, err := f.service.ResolveAccessWithExactSnapshot(context.Background(), f.sam, f.scope)
	require.NoError(t, err)
	require.Equal(t, int64(1), g)
	require.NotNil(t, s)
	require.Equal(t, []dataaccess.ObjectRef{{Namespace: "main", Name: "A"}}, r.ExactRead.Baseline)
	public, err := f.service.ResolveAccess(context.Background(), f.sam, f.scope)
	require.NoError(t, err)
	require.Equal(t, r.ExactRead, public.ExactRead)
	body, err := json.Marshal(r)
	require.NoError(t, err)
	for _, private := range []string{"generation", "writerRevision", "denials", "\"C\""} {
		require.NotContains(t, string(body), private)
	}
	view, err := f.service.ReadAccessProtection(context.Background(), f.sam, f.scope)
	require.NoError(t, err)
	require.Len(t, view.ObjectScopes, 1)
	require.Equal(t, "B", view.ObjectScopes[0].Objects[0].Name)
	agent := f.sam.Subject
	agent.Kind = dataaccess.Agent
	projected, err := dataaccess.ProjectAgentExactRead(context.Background(), r, agent, s)
	require.NoError(t, err)
	require.Empty(t, projected.Grants)
	require.Equal(t, r.ExactRead.Baseline, projected.ExactRead.Baseline)
	ctx, err := s.BindContext(context.Background(), agent)
	require.NoError(t, err)
	require.NotNil(t, ctx)
}

func TestHostedExactMalformedAndPartialRecordsNeverResolve(t *testing.T) {
	cases := map[string]func(*models4datatug.AccessProtection){
		"unknown posture": func(p *models4datatug.AccessProtection) {
			p.Protection.ReadPosture = "future-profile"
			p.ExactRead = nil
		},
		"missing": func(p *models4datatug.AccessProtection) { p.ExactRead = nil }, "partial legacy": func(p *models4datatug.AccessProtection) { p.Protection.ReadPosture = dataaccess.ReadNone }, "version": func(p *models4datatug.AccessProtection) { p.ExactRead.Version++ }, "generation": func(p *models4datatug.AccessProtection) { p.ExactRead.Generation++ }, "coarse": func(p *models4datatug.AccessProtection) { p.ExactRead.CoarseRevision++ }, "writer": func(p *models4datatug.AccessProtection) { p.ExactRead.WriterRevision++ }, "nil payload": func(p *models4datatug.AccessProtection) { p.ExactRead.SnapshotJSON = nil }, "malformed": func(p *models4datatug.AccessProtection) { bad := "{"; p.ExactRead.SnapshotJSON = &bad }, "inventory": func(p *models4datatug.AccessProtection) {
			bad := strings.ReplaceAll(*p.ExactRead.SnapshotJSON, "\"B\"", "\"X\"")
			p.ExactRead.SnapshotJSON = &bad
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			f := newAccessUnitFixture(t)
			installHostedExact(t, f)
			p := storedHostedExact(t, f)
			mutate(p)
			writeHostedExact(t, f, p)
			r, s, g, err := f.service.ResolveAccessWithExactSnapshot(context.Background(), f.sam, f.scope)
			require.ErrorIs(t, err, ErrAccessControlDenied)
			require.Zero(t, r.Subject)
			require.Nil(t, s)
			require.Zero(t, g)
			command := exactHostedCommand(f, 2)
			command.ReadPosture = dataaccess.ReadNone
			_, err = f.service.SetAccessProtection(context.Background(), f.owner, command)
			require.ErrorIs(t, err, ErrAccessControlDenied)
		})
	}
}

func TestHostedExactAtomicStorageFaultsNeverPublishPartialCapsule(t *testing.T) {
	for failAt := 1; failAt <= 35; failAt++ {
		f := newAccessUnitFixture(t)
		f.protect(t, 0)
		enableHostedExact(t, f)
		fault := &cloudFaultDB{DB: f.db, failAt: failAt, err: errors.New("controlled fault")}
		f.service.options.Project.db = fault
		_, err := f.service.SetExactAccessProtection(context.Background(), f.owner, exactHostedCommand(f, 1), 0, exactHostedJSON(t, f, 1, "C"))
		if fault.seen < failAt {
			require.NoError(t, err)
			return
		}
		require.Error(t, err)
		stored := storedHostedExact(t, f)
		require.Equal(t, dataaccess.ReadNone, stored.Protection.ReadPosture)
		require.Equal(t, int64(1), stored.Protection.Revision)
		require.Nil(t, stored.ExactRead)
	}
	t.Fatal("fault sweep did not terminate")
}

func TestHostedExactLivePrivateGenerationAndEffectiveExpiry(t *testing.T) {
	f := newAccessUnitFixture(t)
	installHostedExact(t, f)
	requested, err := f.service.RequestAccess(context.Background(), f.sam, AccessRequestCommand{AccessProjectScope: f.scope.AccessProjectScope, Request: dataaccess.AccessRequest{Permissions: []dataaccess.Permission{dataaccess.DataRead}, Scope: dataaccess.GrantScope{Connection: exactHostedBinding(f).Connection.ID, Objects: []dataaccess.ObjectRef{{Namespace: "main", Name: "B"}}, Requires: []string{dataaccess.ObjectsExact}}, Reason: "controlled", ExpiresAt: f.at.Add(30 * time.Second)}})
	require.NoError(t, err)
	f.decide(t, f.owner, requested, dataaccess.Approved)
	command := exactHostedCommand(f, 2)
	command.MaxReadSeconds = 5
	command.Delegations[0].MaxReadSeconds = 5
	_, err = f.service.SetExactAccessProtection(context.Background(), f.owner, command, 1, exactHostedJSON(t, f, 2, "C"))
	require.NoError(t, err)
	r, _, generation, err := f.service.ResolveAccessWithExactSnapshot(context.Background(), f.sam, f.scope)
	require.NoError(t, err)
	require.Len(t, r.Grants, 1)
	require.Equal(t, dal.NormalizeTime(f.at.Add(5*time.Second)), r.Grants[0].ExpiresAt)
	require.Equal(t, f.at.Add(time.Minute), r.ValidUntil)
	originalCoarse := r.Protection.Revision
	command.ExpectedRevision = originalCoarse
	_, err = f.service.SetExactAccessProtection(context.Background(), f.owner, command, generation, exactHostedJSON(t, f, generation+1, "B"))
	require.NoError(t, err)
	current, _, next, err := f.service.ResolveAccessWithExactSnapshot(context.Background(), f.sam, f.scope)
	require.NoError(t, err)
	require.Equal(t, originalCoarse, current.Protection.Revision)
	require.Equal(t, generation+1, next)
	require.Empty(t, current.Grants)
	f.at = f.at.Add(6 * time.Second)
	current, _, _, err = f.service.ResolveAccessWithExactSnapshot(context.Background(), f.sam, f.scope)
	require.NoError(t, err)
	require.Len(t, current.ExactRead.Baseline, 1)
	require.Empty(t, current.Grants)
}

// Native recording test: shared Core constructs and enforces the qualified
// query. It is not native SQLite attestation; Cloud owns that provider proof.
type hostedExactNative struct {
	dal.ReadSession
	calls int
	rs    recordset.Recordset
}

func (s *hostedExactNative) ExecuteQueryToRecordsetReader(context.Context, dal.Query, ...recordset.Option) (dal.RecordsetReader, error) {
	s.calls++
	return &hostedExactRows{rs: s.rs}, nil
}

type hostedExactRows struct {
	rs    recordset.Recordset
	index int
}

func (r *hostedExactRows) Recordset() recordset.Recordset { return r.rs }
func (r *hostedExactRows) Cursor() (string, error)        { return "", nil }
func (r *hostedExactRows) Close() error                   { return nil }
func (r *hostedExactRows) Next() (recordset.Row, recordset.Recordset, error) {
	if r.index == r.rs.RowsCount() {
		return nil, nil, dal.ErrNoMoreRecords
	}
	row := r.rs.GetRow(r.index)
	r.index++
	return row, r.rs, nil
}

type hostedExactSource struct {
	native     *hostedExactNative
	connection dataaccess.ConnectionRef
	opens      int
}

func (s *hostedExactSource) OpenTableRead(context.Context, dataaccess.TableIdentityRequest) (dataaccess.TableReadSpan, error) {
	s.opens++
	return s, nil
}
func (s *hostedExactSource) Session() dal.ReadSession { return s.native }
func (s *hostedExactSource) Close() error             { return nil }
func (s *hostedExactSource) Verify(context.Context, dataaccess.TableIdentityRequest) (dataaccess.TableIdentityFacts, error) {
	return dataaccess.TableIdentityFacts{Connection: s.connection, Table: access.TableName{Schema: "main", Name: "A"}}, nil
}

func TestHostedExactHeldTableResultRejectsChangedPrivateGeneration(t *testing.T) {
	f := newAccessUnitFixture(t)
	installHostedExact(t, f)
	initial, snapshot, generation, err := f.service.ResolveAccessWithExactSnapshot(context.Background(), f.sam, f.scope)
	require.NoError(t, err)
	ctx, err := snapshot.BindContext(context.Background(), f.sam.Subject)
	require.NoError(t, err)
	makeAuthority := func(latched dataaccess.Resolution, generation int64) (*dataaccess.Authority, error) {
		return dataaccess.NewAuthority(f.sam.Subject, latched.Connection, func(ctx context.Context, _ dataaccess.ResolveRequest) (dataaccess.Resolution, error) {
			current, _, g, e := f.service.ResolveAccessWithExactSnapshot(ctx, f.sam, f.scope)
			if e == nil && (g != generation || current.Protection.Revision != latched.Protection.Revision || current.Connection != latched.Connection) {
				return dataaccess.Resolution{}, ErrAccessControlDenied
			}
			return current, e
		})
	}
	a, err := makeAuthority(initial, generation)
	require.NoError(t, err)
	rs := recordset.NewColumnarRecordset("owned", recordset.NewTypedColumn[any]("id", nil))
	require.NoError(t, rs.NewRow().SetValueByIndex(0, int64(1), rs))
	source := &hostedExactSource{connection: initial.Connection, native: &hostedExactNative{rs: rs}}
	request := dataaccess.ResultRequest{Nonce: strings.Repeat("1", 32), RequestSHA256: strings.Repeat("2", 64)}
	operation := dataaccess.TableRead{Object: dataaccess.ObjectRef{Namespace: "main", Name: "A"}, MaxRows: 2, MaxBytes: 4096}
	started := time.Now()
	result, err := a.ReadTableResult(ctx, request, operation, source)
	require.NoError(t, err)
	defer result.Close()
	require.Equal(t, 1, source.native.calls)
	var output bytes.Buffer
	require.NoError(t, result.WritePayload(ctx, &output))
	require.Contains(t, output.String(), "[[1]]")
	output.Reset()
	require.NoError(t, result.WriteEnvelope(ctx, &output))
	envelope, e := dataaccess.DecodeTableResultEnvelope(output.Bytes())
	require.NoError(t, e)
	imported, e := a.ImportTableResult(ctx, request, started, operation, envelope)
	require.NoError(t, e)
	defer imported.Close()
	// Only C changes to B. Public A authority and coarse revision remain equal,
	// so private generation continuity must independently invalidate the lease.
	_, err = f.service.SetExactAccessProtection(context.Background(), f.owner, exactHostedCommand(f, 2), 1, exactHostedJSON(t, f, 2, "B"))
	require.NoError(t, err)
	current, _, next, e := f.service.ResolveAccessWithExactSnapshot(context.Background(), f.sam, f.scope)
	require.NoError(t, e)
	require.Equal(t, initial.ExactRead, current.ExactRead)
	require.Equal(t, initial.Protection, current.Protection)
	require.NotEqual(t, generation, next)
	output.Reset()
	require.Error(t, result.WritePayload(ctx, &output))
	require.Zero(t, output.Len())
	require.Error(t, imported.WritePayload(ctx, &output))
	require.Zero(t, output.Len())
	operation.Object.Name = "B"
	_, err = a.ReadTableResult(ctx, request, operation, source)
	require.Error(t, err)
	require.Equal(t, 1, source.native.calls)
	current, freshSnapshot, next, e := f.service.ResolveAccessWithExactSnapshot(context.Background(), f.sam, f.scope)
	require.NoError(t, e)
	freshContext, e := freshSnapshot.BindContext(context.Background(), f.sam.Subject)
	require.NoError(t, e)
	freshAuthority, e := makeAuthority(current, next)
	require.NoError(t, e)
	operation.Object.Name = "A"
	fresh, e := freshAuthority.ReadTableResult(freshContext, request, operation, source)
	require.NoError(t, e)
	defer fresh.Close()
	output.Reset()
	require.NoError(t, fresh.WritePayload(freshContext, &output))
	require.Contains(t, output.String(), "[[1]]")
	require.Equal(t, 2, source.native.calls)
}

func TestHostedExactBindingsAreScopedClosedAndDetached(t *testing.T) {
	f := newAccessUnitFixture(t)
	binding := exactHostedBinding(f)
	for name, mutate := range map[string]func(*AccessExactReadBinding){
		"scope": func(b *AccessExactReadBinding) { b.Scope.SpaceID = "" }, "writer": func(b *AccessExactReadBinding) { b.WriterRevision = 0 }, "local": func(b *AccessExactReadBinding) { b.Connection.LocalAuthorityID = "local" }, "space": func(b *AccessExactReadBinding) { b.Connection.Space = "other" }, "id": func(b *AccessExactReadBinding) { b.Connection.ID = "other" }, "inventory nil": func(b *AccessExactReadBinding) { b.Objects = nil }, "inventory aliases": func(b *AccessExactReadBinding) {
			b.Objects = append(b.Objects, dataaccess.ObjectRef{Namespace: "MAIN", Name: "a"})
		},
	} {
		t.Run(name, func(t *testing.T) {
			copy := binding
			copy.Objects = append([]dataaccess.ObjectRef{}, binding.Objects...)
			mutate(&copy)
			options := f.service.options
			options.ExactReadBindings = []AccessExactReadBinding{copy}
			_, err := NewAccessControlService(options)
			require.ErrorIs(t, err, ErrAccessControlInvalid)
		})
	}
	options := f.service.options
	options.ExactReadBindings = []AccessExactReadBinding{binding, binding}
	_, err := NewAccessControlService(options)
	require.ErrorIs(t, err, ErrAccessControlInvalid)
	options.ExactReadBindings = []AccessExactReadBinding{binding}
	service, err := NewAccessControlService(options)
	require.NoError(t, err)
	binding.Objects[0].Name = "MUTATED"
	options.ExactReadBindings[0].WriterRevision = 999
	require.Equal(t, "A", service.exactBindings[f.scope].Objects[0].Name)
	require.Equal(t, int64(1), service.exactBindings[f.scope].WriterRevision)
	command := exactHostedCommand(f, int64(^uint64(0)>>1))
	_, err = service.SetExactAccessProtection(context.Background(), f.owner, command, 0, "")
	require.ErrorIs(t, err, ErrAccessControlInvalid)
}

func TestHostedExactApprovalPolicyEditsAdvancePublicRevision(t *testing.T) {
	for _, selfApproval := range []bool{false, true} {
		f := newAccessUnitFixture(t)
		installHostedExact(t, f)
		command := exactHostedCommand(f, 2)
		if selfApproval {
			f.service.options.AllowSelfApproval = true
			command.AllowSelfApproval = true
		} else {
			command.Delegations[0].MaxReadSeconds = 30
		}
		_, err := f.service.SetExactAccessProtection(context.Background(), f.owner, command, 1, exactHostedJSON(t, f, 2, "C"))
		require.NoError(t, err)
		stored := storedHostedExact(t, f)
		require.Equal(t, int64(3), stored.Protection.Revision)
		require.Equal(t, int64(2), stored.ExactRead.Generation)
		require.Equal(t, int64(3), stored.ExactRead.CoarseRevision)
	}
}

func TestHostedExactBindingRotationFailsClosedWithoutRecoveryBypass(t *testing.T) {
	f := newAccessUnitFixture(t)
	installHostedExact(t, f)
	options := f.service.options
	binding := exactHostedBinding(f)
	binding.WriterRevision++
	options.ExactReadBindings = []AccessExactReadBinding{binding}
	var err error
	f.service, err = NewAccessControlService(options)
	require.NoError(t, err)
	_, _, _, err = f.service.ResolveAccessWithExactSnapshot(context.Background(), f.sam, f.scope)
	require.ErrorIs(t, err, ErrAccessControlDenied)
	command := exactHostedCommand(f, 2)
	command.ReadPosture = dataaccess.ReadNone
	_, err = f.service.SetExactAccessProtection(context.Background(), f.owner, command, 1, "")
	require.ErrorIs(t, err, ErrAccessControlDenied)
	require.Equal(t, dataaccess.ReadExact, storedHostedExact(t, f).Protection.ReadPosture)
}

func TestHostedExactLegacyUnqualifiedGrantCannotRetargetAndGenerationCannotWrap(t *testing.T) {
	f := newAccessUnitFixture(t)
	installHostedExact(t, f)
	// Simulate a pre-exact stored grant; the new request path refuses it.
	grant := dataaccess.Grant{ID: "legacy-unqualified", Subject: f.sam.Subject, RequestedBy: f.sam.Subject, Permissions: []dataaccess.Permission{dataaccess.DataRead}, Scope: dataaccess.GrantScope{Connection: exactHostedBinding(f).Connection.ID, Objects: []dataaccess.ObjectRef{{Name: "B"}}, Requires: []string{dataaccess.ObjectsExact}}, Reason: "legacy exact object", ExpiresAt: f.at.Add(20 * time.Second), State: dataaccess.Approved, Revision: 2, Decision: &dataaccess.Decision{By: f.owner.Subject, At: f.at}}
	record, value := models4datatug.NewAccessGrantRecord(f.scope.SpaceID, grant.ID)
	*value = models4datatug.AccessGrant{ProjectID: f.scope.ProjectID, CatalogConnectionID: f.scope.ConnectionID, SubjectRealm: f.sam.Subject.Realm, SubjectID: f.sam.Subject.ID, Fingerprint: f.connections.fingerprint, Grant: grant, CreatedAt: f.at}
	require.NoError(t, value.EncodeGrant())
	require.NoError(t, f.db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Set(ctx, record) }))
	r, s, g, err := f.service.ResolveAccessWithExactSnapshot(context.Background(), f.sam, f.scope)
	require.ErrorIs(t, err, ErrAccessControlDenied)
	require.Zero(t, r.Subject)
	require.Nil(t, s)
	require.Zero(t, g)
	maximum := int64(^uint64(0) >> 1)
	stored := storedHostedExact(t, f)
	stored.ExactRead.Generation = maximum
	raw := exactHostedJSON(t, f, maximum, "C")
	stored.ExactRead.SnapshotJSON = &raw
	// The JSON-backed memory adapter rounds maximum int64 through an untyped
	// number before hydration; exercise this typed guard directly, as Firestore
	// stores int64 natively. This is not claimed as a real SDK integration test.
	next := *stored
	err = f.service.transitionExactRead(exactHostedCommand(f, 2), exactHostedBinding(f).Connection, stored, &next, &accessExactTransition{expectedGeneration: maximum})
	require.ErrorIs(t, err, ErrAccessControlDenied)
	require.Equal(t, maximum, stored.ExactRead.Generation)
	objects := []dataaccess.ObjectRef{{Namespace: "z", Name: "Z"}, {Namespace: "a", Name: "A"}, {Namespace: "a", Name: "B"}}
	sorted := exactObjectsCopy(objects)
	require.Equal(t, []dataaccess.ObjectRef{{Namespace: "a", Name: "A"}, {Namespace: "a", Name: "B"}, {Namespace: "z", Name: "Z"}}, sorted)
	require.Equal(t, "z", objects[0].Namespace)
}

func hostedExactRequest(f *accessUnitFixture, objects []dataaccess.ObjectRef) AccessRequestCommand {
	requires := []string{dataaccess.ObjectsExact}
	if objects == nil {
		requires = []string{}
	}
	return AccessRequestCommand{AccessProjectScope: f.scope.AccessProjectScope, Request: dataaccess.AccessRequest{Permissions: []dataaccess.Permission{dataaccess.DataRead}, Scope: dataaccess.GrantScope{Connection: exactHostedBinding(f).Connection.ID, Objects: objects, Requires: requires}, Reason: "controlled requestable scope", ExpiresAt: f.at.Add(30 * time.Second)}}
}
func setHostedRequestable(t *testing.T, f *accessUnitFixture, generation int64, objects []dataaccess.ObjectRef) {
	t.Helper()
	var document map[string]any
	require.NoError(t, json.Unmarshal([]byte(exactHostedJSON(t, f, generation, "C")), &document))
	document["requestable"] = objects
	encoded, err := json.Marshal(document)
	require.NoError(t, err)
	_, err = f.service.SetExactAccessProtection(context.Background(), f.owner, exactHostedCommand(f, 2), generation-1, string(encoded))
	require.NoError(t, err)
}
func TestHostedExactRequestsRequireEveryQualifiedRequestableObject(t *testing.T) {
	f := newAccessUnitFixture(t)
	installHostedExact(t, f)
	for name, objects := range map[string][]dataaccess.ObjectRef{
		"connection wide": nil, "unqualified": {{Name: "B"}}, "unknown": {{Namespace: "main", Name: "Unknown"}}, "not requestable": {{Namespace: "main", Name: "C"}}, "mixed requestable": {{Namespace: "main", Name: "B"}, {Namespace: "main", Name: "C"}},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := f.service.RequestAccess(context.Background(), f.sam, hostedExactRequest(f, objects))
			require.ErrorIs(t, err, ErrAccessControlDenied)
		})
	}
	rejected, err := f.service.ListAccessRequests(context.Background(), f.sam, f.scope)
	require.NoError(t, err)
	require.Empty(t, rejected.Grants, "ineligible requests must leave no pending grant")
	single, err := f.service.RequestAccess(context.Background(), f.sam, hostedExactRequest(f, []dataaccess.ObjectRef{{Namespace: "main", Name: "B"}}))
	require.NoError(t, err)
	approved := f.decide(t, f.owner, single, dataaccess.Approved)
	require.Equal(t, dataaccess.Approved, approved.Grant.State)
	setHostedRequestable(t, f, 2, []dataaccess.ObjectRef{{Namespace: "main", Name: "A"}, {Namespace: "main", Name: "B"}})
	multiple := []dataaccess.ObjectRef{{Namespace: "main", Name: "A"}, {Namespace: "main", Name: "B"}}
	pending, err := f.service.RequestAccess(context.Background(), f.sam, hostedExactRequest(f, multiple))
	require.NoError(t, err)
	approved = f.decide(t, f.owner, pending, dataaccess.Approved)
	require.Equal(t, multiple, approved.Grant.Scope.Objects)
}
func TestHostedExactApprovalRechecksCurrentCatalogWithoutBlockingCleanup(t *testing.T) {
	f := newAccessUnitFixture(t)
	installHostedExact(t, f)
	request := hostedExactRequest(f, []dataaccess.ObjectRef{{Namespace: "main", Name: "B"}})
	approved, err := f.service.RequestAccess(context.Background(), f.sam, request)
	require.NoError(t, err)
	approved = f.decide(t, f.owner, approved, dataaccess.Approved)
	pending, err := f.service.RequestAccess(context.Background(), f.sam, request)
	require.NoError(t, err)
	withdraw, err := f.service.RequestAccess(context.Background(), f.sam, request)
	require.NoError(t, err)
	setHostedRequestable(t, f, 2, []dataaccess.ObjectRef{})
	_, err = f.service.DecideAccess(context.Background(), f.owner, AccessDecisionCommand{AccessProjectScope: f.scope.AccessProjectScope, GrantID: pending.Grant.ID, ExpectedRevision: pending.Grant.Revision}, dataaccess.Approved)
	require.ErrorIs(t, err, ErrAccessControlDenied)
	storedRecord, stored := models4datatug.NewAccessGrantRecord(f.scope.SpaceID, pending.Grant.ID)
	require.NoError(t, f.db.Get(context.Background(), storedRecord))
	require.NoError(t, stored.DecodeGrant())
	require.Equal(t, dataaccess.Requested, stored.Grant.State)
	require.Equal(t, int64(1), stored.Grant.Revision)
	refused := f.decide(t, f.owner, pending, dataaccess.Refused)
	require.Equal(t, dataaccess.Refused, refused.Grant.State)
	revoked := f.decide(t, f.sam, approved, dataaccess.Revoked)
	require.Equal(t, dataaccess.Revoked, revoked.Grant.State)
	withdrawn := f.decide(t, f.sam, withdraw, dataaccess.Revoked)
	require.Equal(t, dataaccess.Withdrawn, withdrawn.Grant.State)
}
func TestHostedExactApprovalRejectsLegacyPendingConnectionScope(t *testing.T) {
	f := newAccessUnitFixture(t)
	f.protect(t, 0)
	pending := f.request(t, "")
	enableHostedExact(t, f)
	_, err := f.service.SetExactAccessProtection(context.Background(), f.owner, exactHostedCommand(f, 1), 0, exactHostedJSON(t, f, 1, "C"))
	require.NoError(t, err)
	_, err = f.service.DecideAccess(context.Background(), f.owner, AccessDecisionCommand{AccessProjectScope: f.scope.AccessProjectScope, GrantID: pending.Grant.ID, ExpectedRevision: pending.Grant.Revision}, dataaccess.Approved)
	require.ErrorIs(t, err, ErrAccessControlDenied)
	refused := f.decide(t, f.owner, pending, dataaccess.Refused)
	require.Equal(t, dataaccess.Refused, refused.Grant.State)
}
func TestHostedExactRequestableEligibilityNeverOverridesCoreMandatoryDenial(t *testing.T) {
	f := newAccessUnitFixture(t)
	installHostedExact(t, f)
	_, err := f.service.SetExactAccessProtection(context.Background(), f.owner, exactHostedCommand(f, 2), 1, exactHostedJSON(t, f, 2, "B"))
	require.NoError(t, err)
	pending, err := f.service.RequestAccess(context.Background(), f.sam, hostedExactRequest(f, []dataaccess.ObjectRef{{Namespace: "main", Name: "B"}}))
	require.NoError(t, err)
	approved := f.decide(t, f.owner, pending, dataaccess.Approved)
	require.Equal(t, dataaccess.Approved, approved.Grant.State)
	resolution, err := f.service.ResolveAccess(context.Background(), f.sam, f.scope)
	require.NoError(t, err)
	require.Empty(t, resolution.Grants)
	require.Equal(t, []dataaccess.ObjectRef{{Namespace: "main", Name: "A"}}, resolution.ExactRead.Baseline)
}
