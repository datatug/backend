// Copyright 2026 Sneat.co
package facade4datatug

import (
	"context"
	"errors"
	"fmt"
	"math"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/dal-go/record/update"
	m "github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/contactus/backend/dal4contactus"
	"github.com/sneat-co/sneat-core-modules/linkage/contract4linkage"
	"github.com/sneat-co/sneat-core-modules/spaceus/contract4spaceus"
	"github.com/sneat-co/sneat-core-modules/spaceus/dbo4spaceus"
	"github.com/sneat-co/sneat-core-modules/userus/dbo4userus"
	"github.com/sneat-co/sneat-go-core/coretypes"
	"github.com/sneat-co/sneat-go-core/facade"
	"github.com/sneat-co/sneat-go-core/models/dbmodels"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
)

// guardNativeResidualWrite seeds records through a real RW transaction.
func guardNativeResidualWrite(t *testing.T, db dal.DB, records ...record.Record) {
	t.Helper()
	otherGuardWrite(t, db, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.SetMulti(ctx, records)
	})
}

type guardLinkageReadTx struct {
	dal.ReadTransaction
	mutate func(*map[string]any)
}

func (tx guardLinkageReadTx) Get(ctx context.Context, r record.Record) error {
	if fields, ok := r.Data().(*map[string]any); ok && tx.mutate != nil {
		tx.mutate(fields)
		return nil
	}
	return tx.ReadTransaction.Get(ctx, r)
}

func TestGuardCoverageNativeResidualAdapterAndMembers(t *testing.T) {
	linkageRef := contract4linkage.RelationshipEntityRef{SpaceID: "sales", ItemRef: coretypes.ItemRef{ExtID: "spaceus", Collection: "spaces", ItemID: "sales"}}
	linkageFields := func(fields map[string]any) otherGuardFaultDB {
		return otherGuardFaultDB{read: func(tx dal.ReadTransaction) dal.ReadTransaction {
			return otherGuardFaultTx{ReadTransaction: tx, onGet: func(*record.Key) error { return nil }}
		}}
	}
	_ = linkageFields
	t.Run("linkage_marshal_error", func(t *testing.T) {
		db := sneatcoretesting.NewMemoryDB()
		adapter := nativeProjectSpaceAdapter{spaceFields: map[string]map[string]any{}}
		fault := otherGuardFaultDB{DB: db, read: func(tx dal.ReadTransaction) dal.ReadTransaction {
			return guardLinkageReadTx{ReadTransaction: tx, mutate: func(fields *map[string]any) {
				(*fields)["related"] = math.NaN()
			}}
		}}
		otherGuardMustReadonly(t, fault, func(ctx context.Context, tx dal.ReadTransaction) error {
			if _, err := adapter.LoadProjectSpaceEndpoint(ctx, tx, linkageRef); err == nil {
				t.Fatal("NaN linkage map marshalled")
			}
			if len(adapter.spaceFields) != 0 {
				t.Fatal("failed marshal cached linkage fields")
			}
			return nil
		})
	})

	t.Run("linkage_unmarshal_error", func(t *testing.T) {
		db := sneatcoretesting.NewMemoryDB()
		adapter := nativeProjectSpaceAdapter{spaceFields: map[string]map[string]any{}}
		fault := otherGuardFaultDB{DB: db, read: func(tx dal.ReadTransaction) dal.ReadTransaction {
			return guardLinkageReadTx{ReadTransaction: tx, mutate: func(fields *map[string]any) {
				(*fields)["projectSpaceVersion"] = "not-an-int"
				(*fields)["relatedIDs"] = []string{"-"}
			}}
		}}
		otherGuardMustReadonly(t, fault, func(ctx context.Context, tx dal.ReadTransaction) error {
			if _, err := adapter.LoadProjectSpaceEndpoint(ctx, tx, linkageRef); err == nil {
				t.Fatal("non-integer projectSpaceVersion decoded")
			}
			if len(adapter.spaceFields) != 0 {
				t.Fatal("failed decode cached linkage fields")
			}
			return nil
		})
	})

	fixture := otherGuardNewManagedGrantFixture(t)
	userKey := dbo4userus.NewUserEntry(otherGuardMember).Record.Key()
	sentinel := errors.New("native guard GetMulti sentinel")

	t.Run("space_member_getmulti_sentinel", func(t *testing.T) {
		fault := otherGuardFaultDB{DB: fixture.db, read: func(tx dal.ReadTransaction) dal.ReadTransaction {
			return otherGuardFaultTx{ReadTransaction: tx, onGet: func(key *record.Key) error {
				if key.String() == userKey.String() {
					return sentinel
				}
				return nil
			}}
		}}
		err := otherGuardReadonly(t, fault, func(ctx context.Context, tx dal.ReadTransaction) error {
			_, e := nativeSpaceMember(ctx, tx, otherGuardGranteeSpace, otherGuardMember)
			return e
		})
		if !errors.Is(err, sentinel) {
			t.Fatalf("member GetMulti error = %v, want sentinel", err)
		}
	})

	t.Run("directory_member_getmulti_sentinel", func(t *testing.T) {
		fault := otherGuardFaultDB{DB: fixture.db, read: func(tx dal.ReadTransaction) dal.ReadTransaction {
			return otherGuardFaultTx{ReadTransaction: tx, onGet: func(key *record.Key) error {
				if key.String() == userKey.String() {
					return sentinel
				}
				return nil
			}}
		}}
		err := otherGuardReadonly(t, fault, func(ctx context.Context, tx dal.ReadTransaction) error {
			_, e := nativeDirectoryMember(ctx, tx, otherGuardGranteeSpace, otherGuardMember)
			return e
		})
		if !errors.Is(err, sentinel) {
			t.Fatalf("directory GetMulti error = %v, want sentinel", err)
		}
	})

	t.Run("member_missing_contact_is_not_found", func(t *testing.T) {
		contactKey := dal4contactus.NewContactEntry(coretypes.SpaceID(otherGuardGranteeSpace), otherGuardContact).Record.Key()
		fault := otherGuardFaultDB{DB: fixture.db, read: func(tx dal.ReadTransaction) dal.ReadTransaction {
			return otherGuardFaultTx{ReadTransaction: tx, onGet: func(key *record.Key) error {
				if key.String() == contactKey.String() {
					return record.ErrRecordNotFound
				}
				return nil
			}}
		}}
		err := otherGuardReadonly(t, fault, func(ctx context.Context, tx dal.ReadTransaction) error {
			_, e := nativeSpaceMember(ctx, tx, otherGuardGranteeSpace, otherGuardMember)
			return e
		})
		if !record.IsNotFound(err) {
			t.Fatalf("missing contact error = %v, want not found", err)
		}
	})

	t.Run("cohort_member_getmulti_sentinel", func(t *testing.T) {
		space := dbo4spaceus.NewSpaceEntry(coretypes.SpaceID(otherGuardGranteeSpace))
		otherGuardMustReadonly(t, fixture.db, func(ctx context.Context, tx dal.ReadTransaction) error {
			return tx.Get(ctx, space.Record)
		})
		space.Data.UserIDs = []string{otherGuardMember}
		guardNativeResidualWrite(t, fixture.db, space.Record)
		fault := otherGuardFaultDB{DB: fixture.db, read: func(tx dal.ReadTransaction) dal.ReadTransaction {
			return otherGuardFaultTx{ReadTransaction: tx, onGet: func(key *record.Key) error {
				if key.String() == userKey.String() {
					return sentinel
				}
				return nil
			}}
		}}
		err := otherGuardReadonly(t, fault, func(ctx context.Context, tx dal.ReadTransaction) error {
			_, e := nativeSpaceCohort(ctx, tx, otherGuardGranteeSpace)
			return e
		})
		if !errors.Is(err, sentinel) {
			t.Fatalf("cohort member read error = %v, want sentinel", err)
		}
	})

	t.Run("cohort_duplicate_contact_identity", func(t *testing.T) {
		// Restore the contact and duplicate the same legitimate user ID.
		fixture2 := otherGuardNewManagedGrantFixture(t)
		space := dbo4spaceus.NewSpaceEntry(coretypes.SpaceID(otherGuardGranteeSpace))
		otherGuardMustReadonly(t, fixture2.db, func(ctx context.Context, tx dal.ReadTransaction) error {
			return tx.Get(ctx, space.Record)
		})
		space.Data.UserIDs = []string{otherGuardMember, otherGuardMember}
		guardNativeResidualWrite(t, fixture2.db, space.Record)
		err := otherGuardReadonly(t, fixture2.db, func(ctx context.Context, tx dal.ReadTransaction) error {
			_, e := nativeSpaceCohort(ctx, tx, otherGuardGranteeSpace)
			return e
		})
		var access *SpaceAccessError
		if !errors.As(err, &access) || access.Code != "conflict" {
			t.Fatalf("duplicate cohort identity error = %v, want conflict", err)
		}
	})
}

// guardRootAuthorityStub is a test-only native lifecycle contract stub. Tests
// supply either an error or one prepared plan; production defaults are never
// replaced by it.
type guardRootAuthorityStub struct {
	read       contract4spaceus.RootSpaceLifecycleSnapshot
	readErr    error
	prepare    contract4spaceus.PreparedRootSpaceLegacyLifecycleEnrollment
	prepareErr error
}

func (s guardRootAuthorityStub) ReadRootSpaceLifecycleInSession(context.Context, dal.ReadSession, coretypes.SpaceID) (contract4spaceus.RootSpaceLifecycleSnapshot, error) {
	return s.read, s.readErr
}
func (s guardRootAuthorityStub) TransitionRootSpaceStatus(facade.ContextWithUser, contract4spaceus.RootSpaceStatusTransitionRequest) (contract4spaceus.RootSpaceLifecycleSnapshot, error) {
	return contract4spaceus.RootSpaceLifecycleSnapshot{}, errors.New("stub transition")
}
func (s guardRootAuthorityStub) PrepareRootSpaceLegacyLifecycleEnrollmentInTransaction(context.Context, dal.ReadwriteTransaction, contract4spaceus.RootSpaceLegacyLifecycleEnrollmentRequest) (contract4spaceus.PreparedRootSpaceLegacyLifecycleEnrollment, error) {
	return s.prepare, s.prepareErr
}

type guardRootPlanStub struct {
	snapshot contract4spaceus.RootSpaceLifecycleSnapshot
	apply    error
}

func (p guardRootPlanStub) Snapshot() contract4spaceus.RootSpaceLifecycleSnapshot { return p.snapshot }
func (p guardRootPlanStub) Apply(context.Context, dal.ReadwriteTransaction) error { return p.apply }

func TestGuardCoverageRootLifecycleResidual(t *testing.T) {
	ctx := context.Background()
	if !knownRootSpaceStatus(dbmodels.StatusActive) || !knownRootSpaceStatus(dbmodels.StatusArchived) || !knownRootSpaceStatus(dbmodels.StatusDeleted) || !knownRootSpaceStatus(dbmodels.StatusDraft) {
		t.Fatal("supported root status was rejected")
	}
	if knownRootSpaceStatus(dbmodels.Status("suspended")) {
		t.Fatal("unsupported root status was accepted")
	}

	t.Run("fallback_root_read_error", func(t *testing.T) {
		db := sneatcoretesting.NewMemoryDB()
		service := &SharedProjectService{rootLifecycle: guardRootAuthorityStub{readErr: contract4spaceus.ErrRootSpaceLifecycleUnavailable}}
		sentinel := errors.New("root fallback read sentinel")
		fault := otherGuardFaultDB{DB: db, read: func(tx dal.ReadTransaction) dal.ReadTransaction {
			return otherGuardFaultTx{ReadTransaction: tx, onGet: func(*record.Key) error { return sentinel }}
		}}
		err := otherGuardReadonly(t, fault, func(ctx context.Context, tx dal.ReadTransaction) error {
			_, e := service.readRootLifecycleProof(ctx, tx, "sales")
			return e
		})
		if !errors.Is(err, sentinel) {
			t.Fatalf("fallback read error = %v, want sentinel", err)
		}
	})

	t.Run("fallback_malformed_root", func(t *testing.T) {
		for _, mode := range []struct {
			name   string
			mutate func(*dbo4spaceus.SpaceDbo)
		}{
			{name: "unsupported_status", mutate: func(s *dbo4spaceus.SpaceDbo) { s.Status = dbmodels.Status("suspended") }},
		} {
			t.Run(mode.name, func(t *testing.T) {
				db := sneatcoretesting.NewMemoryDB()
				space := dbo4spaceus.NewSpaceEntry(coretypes.SpaceID("sales"))
				space.Data.Type = coretypes.SpaceTypeCompany
				space.Data.Status = dbmodels.StatusActive
				space.Data.Title = "Root"
				space.Data.LifecycleEpoch = ""
				mode.mutate(space.Data)
				// The memory adapter refuses to store an unsupported typed status,
				// so the bounded corrupt row is written as its raw stored shape.
				raw := map[string]any{"type": string(space.Data.Type), "status": string(space.Data.Status), "title": space.Data.Title, "lifecycleEpoch": ""}
				guardNativeResidualWrite(t, db, record.NewRecordWithData(space.Record.Key(), &raw))
				service := &SharedProjectService{rootLifecycle: guardRootAuthorityStub{readErr: contract4spaceus.ErrRootSpaceLifecycleUnavailable}}
				err := otherGuardReadonly(t, db, func(ctx context.Context, tx dal.ReadTransaction) error {
					_, e := service.readRootLifecycleProof(ctx, tx, "sales")
					return e
				})
				if !errors.Is(err, contract4spaceus.ErrRootSpaceLifecycleUnavailable) {
					t.Fatalf("malformed root error = %v, want unavailable", err)
				}
				var after dbo4spaceus.SpaceEntry
				_ = after
				otherGuardMustReadonly(t, db, func(ctx context.Context, tx dal.ReadTransaction) error {
					stored := dbo4spaceus.NewSpaceEntry(coretypes.SpaceID("sales"))
					if e := tx.Get(ctx, stored.Record); e != nil {
						t.Fatal(e)
					}
					if stored.Data.LifecycleEpoch != "" {
						t.Fatal("malformed root proof minted an epoch")
					}
					return nil
				})
			})
		}
	})

	t.Run("planner_unavailable_inputs", func(t *testing.T) {
		planner := &spaceRootLifecyclePlanner{plans: map[string]contract4spaceus.PreparedRootSpaceLegacyLifecycleEnrollment{}, snapshots: map[string]contract4spaceus.RootSpaceLifecycleSnapshot{}}
		if _, err := planner.prepare(ctx, "sales"); err == nil {
			t.Fatal("nil authority planner prepared")
		} else {
			var access *SpaceAccessError
			if !errors.As(err, &access) || access.Code != "unavailable" {
				t.Fatalf("nil authority error = %v", err)
			}
		}
		planner.authority = guardRootAuthorityStub{}
		if _, err := planner.prepare(ctx, "bad/id"); err == nil {
			t.Fatal("invalid planner Space prepared")
		}
	})

	t.Run("nil_planner_methods", func(t *testing.T) {
		var root *spaceRootLifecyclePlanner
		if err := root.apply(ctx); err != nil {
			t.Fatalf("nil root apply = %v", err)
		}
		if _, ok := root.snapshot("sales"); ok {
			t.Fatal("nil root snapshot returned ok")
		}
		var contact *spaceContactAuthorityPlanner
		if err := contact.apply(ctx); err != nil {
			t.Fatalf("nil contact apply = %v", err)
		}
		if _, ok := contact.contactSnapshot("sales", "contact"); ok {
			t.Fatal("nil contact snapshot returned ok")
		}
		var enrollment *spaceAccessEnrollment
		if err := enrollment.apply(ctx); err != nil {
			t.Fatalf("nil enrollment apply = %v", err)
		}
	})

	t.Run("contact_planner_cache_and_inputs", func(t *testing.T) {
		planner := newSpaceContactAuthorityPlanner(nil)
		planner.snapshots[contactPlanKey("sales", "contact")] = dal4contactus.MemberAuthority{SpaceID: "sales", ContactID: "contact", UserID: "member"}
		got, err := planner.prepare(ctx, "sales", "contact", "member")
		if err != nil || got.UserID != "member" {
			t.Fatalf("cache hit = %+v %v", got, err)
		}
		if _, err = planner.prepare(ctx, "sales", "contact", "other"); err == nil {
			t.Fatal("cache accepted another user")
		} else {
			var access *SpaceAccessError
			if !errors.As(err, &access) || access.Code != "conflict" {
				t.Fatalf("cache conflict = %v", err)
			}
		}
		fresh := newSpaceContactAuthorityPlanner(nil)
		if _, err = fresh.prepare(ctx, "bad/id", "contact", "member"); err == nil {
			t.Fatal("invalid Space prepared")
		} else {
			var access *SpaceAccessError
			if !errors.As(err, &access) || access.Code != "denied" {
				t.Fatalf("invalid Space error = %v", err)
			}
		}
		if _, err = fresh.prepare(ctx, "sales", "contact", ""); err == nil {
			t.Fatal("empty user prepared")
		}
	})

	t.Run("contact_prepare_nil_and_mismatch_plans", func(t *testing.T) {
		fixture := otherGuardNewManagedGrantFixture(t)
		original := prepareContactAuthorityEnrollment
		t.Cleanup(func() { prepareContactAuthorityEnrollment = original })
		planner := newSpaceContactAuthorityPlanner(nil)
		prepareContactAuthorityEnrollment = func(context.Context, dal.ReadwriteTransaction, coretypes.SpaceID, string, string) (*dal4contactus.PreparedContactAuthorityEnrollment, error) {
			return nil, nil
		}
		otherGuardWrite(t, fixture.db, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			planner.tx = tx
			if _, err := planner.prepare(ctx, "sales", "contact", "member"); err == nil {
				t.Fatal("nil prepared plan accepted")
			} else {
				var access *SpaceAccessError
				if !errors.As(err, &access) || access.Code != "conflict" {
					t.Fatalf("nil plan error = %v", err)
				}
			}
			return nil
		})
		// Return a real plan for a DIFFERENT native contact.
		prepareContactAuthorityEnrollment = func(ctx context.Context, tx dal.ReadwriteTransaction, spaceID coretypes.SpaceID, contactID, userID string) (*dal4contactus.PreparedContactAuthorityEnrollment, error) {
			return original(ctx, tx, spaceID, otherGuardContact, userID)
		}
		otherGuardWrite(t, fixture.db, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			planner.tx = tx
			if _, e := planner.prepare(ctx, otherGuardGranteeSpace, "different-contact", otherGuardMember); e == nil {
				t.Fatal("mismatched plan snapshot accepted")
			} else {
				var access *SpaceAccessError
				if !errors.As(e, &access) || access.Code != "conflict" {
					t.Fatalf("mismatched plan error = %v", e)
				}
			}
			return nil
		})
	})

	t.Run("enrollment_prepare_errors", func(t *testing.T) {
		db := sneatcoretesting.NewMemoryDB()
		sentinel := errors.New("root prepare sentinel")
		service := &SharedProjectService{rootLifecycle: guardRootAuthorityStub{prepareErr: sentinel}}
		snap := &spaceAccessSnapshot{Request: m.SpaceAccessRequest{Intent: m.SpaceAccessReadmitContact}, ReadmitMember: &spaceAccessMember{SpaceID: "sales", ContactID: "contact", UserID: "member"}}
		otherGuardWrite(t, db, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			if err := service.prepareSpaceAccessEnrollment(ctx, tx, snap); !errors.Is(err, sentinel) {
				t.Fatalf("root prepare error = %v, want sentinel", err)
			}
			return nil
		})

		snapshot := contract4spaceus.RootSpaceLifecycleSnapshot{SpaceID: "sales", SpaceType: coretypes.SpaceTypeCompany, Status: dbmodels.StatusActive, LifecycleEpoch: otherGuardEpoch("root"), Version: 1}
		service = &SharedProjectService{rootLifecycle: guardRootAuthorityStub{prepare: guardRootPlanStub{snapshot: snapshot}}}
		original := prepareContactAuthorityEnrollment
		t.Cleanup(func() { prepareContactAuthorityEnrollment = original })
		contactSentinel := errors.New("contact prepare sentinel")
		prepareContactAuthorityEnrollment = func(context.Context, dal.ReadwriteTransaction, coretypes.SpaceID, string, string) (*dal4contactus.PreparedContactAuthorityEnrollment, error) {
			return nil, contactSentinel
		}
		otherGuardWrite(t, db, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			if err := service.prepareSpaceAccessEnrollment(ctx, tx, snap); !errors.Is(err, contactSentinel) {
				t.Fatalf("contact prepare error = %v, want sentinel", err)
			}
			return nil
		})
	})
}

func TestGuardCoverageReduceResidual(t *testing.T) {
	service := &SharedProjectService{now: func() time.Time { return time.Now().UTC() }}
	ref := cloudProjectRef("space", "project")
	base := &m.SharedLinkedProject{}
	base.RelatedIDs = []string{"-"}
	base.Related = contract4linkage.RelatedModules{"spaceus": {"spaces": {
		"sales@sales": &contract4linkage.RelatedItem{Associated: true, SubPaths: map[string]*contract4linkage.RelatedItem{"nested": {}}},
	}}}
	snap := &spaceAccessSnapshot{Ref: ref, Project: base, OrphanReduction: true, Request: m.SpaceAccessRequest{GranteeSpaceID: "sales", Intent: m.SpaceAccessClearRoles}}
	err := service.applyOrphanSpaceReduction(context.Background(), nil, "actor", snap)
	var access *SpaceAccessError
	if !errors.As(err, &access) || access.Code != "conflict" {
		t.Fatalf("corrupt orphan edge error = %v, want conflict", err)
	}
}

type guardRecordsReader struct {
	records []record.Record
	nextErr error
	calls   int
	closed  int
}

func (r *guardRecordsReader) Next() (record.Record, error) {
	r.calls++
	if r.nextErr != nil {
		return nil, r.nextErr
	}
	if r.calls > len(r.records) {
		return nil, dal.ErrNoMoreRecords
	}
	return r.records[r.calls-1], nil
}
func (r *guardRecordsReader) Cursor() (string, error) { return "", nil }
func (r *guardRecordsReader) Close() error            { r.closed++; return nil }

func TestGuardCoverageEvaluateAdmissionReads(t *testing.T) {
	f := otherGuardNewManagedGrantFixture(t)
	probe := m.SpaceGrantAdmission{OwningSpaceID: otherGuardOwnerSpace, ProjectID: otherGuardProject, GranteeSpaceID: otherGuardGranteeSpace, GrantGeneration: 1, ContactSpaceID: otherGuardGranteeSpace, ContactID: otherGuardContact}
	var admission m.SpaceGrantAdmission
	otherGuardMustReadonly(t, f.db, func(ctx context.Context, tx dal.ReadTransaction) error {
		return tx.Get(ctx, m.NewSpaceAccessRecordRaw(otherGuardOwnerSpace, otherGuardProject, "spaceGrantAdmissions", probe.Key(), &admission))
	})

	t.Run("authority_read_sentinel", func(t *testing.T) {
		sentinel := errors.New("authority read sentinel")
		authorityRecord, _ := spaceAccessStateRecord(f.projectRef)
		authorityKey := authorityRecord
		fault := otherGuardFaultDB{DB: f.db, read: func(tx dal.ReadTransaction) dal.ReadTransaction {
			return otherGuardFaultTx{ReadTransaction: tx, onGet: func(key *record.Key) error {
				if key.String() == authorityKey.Key().String() {
					return sentinel
				}
				return nil
			}}
		}}
		err := otherGuardReadonly(t, fault, func(ctx context.Context, tx dal.ReadTransaction) error {
			_, e := readSpaceAdmissionsByState(ctx, tx, f.projectRef, "admitted")
			return e
		})
		if !errors.Is(err, sentinel) {
			t.Fatalf("authority read error = %v, want sentinel", err)
		}
	})

	t.Run("reader_next_sentinel", func(t *testing.T) {
		sentinel := errors.New("reader next sentinel")
		reader := &guardRecordsReader{nextErr: sentinel}
		err := otherGuardReadonly(t, guardQueryFaultDB(f.db, reader), func(ctx context.Context, tx dal.ReadTransaction) error {
			_, e := readSpaceAdmissionsByState(ctx, tx, f.projectRef, "admitted")
			return e
		})
		if !errors.Is(err, sentinel) {
			t.Fatalf("reader next error = %v, want sentinel", err)
		}
		if reader.closed != 1 {
			t.Fatalf("reader close count = %d, want 1", reader.closed)
		}
	})

	t.Run("row_key_mismatch", func(t *testing.T) {
		reader := &guardRecordsReader{records: []record.Record{record.NewRecordWithData(record.NewKeyWithID("spaceGrantAdmissions", "wrong-row-id"), &admission)}}
		err := otherGuardReadonly(t, guardQueryFaultDB(f.db, reader), func(ctx context.Context, tx dal.ReadTransaction) error {
			_, e := readSpaceAdmissionsByState(ctx, tx, f.projectRef, "admitted")
			return e
		})
		var access *SpaceAccessError
		if !errors.As(err, &access) || access.Code != "conflict" {
			t.Fatalf("row key mismatch error = %v, want conflict", err)
		}
		if reader.closed != 1 {
			t.Fatalf("reader close count = %d, want 1", reader.closed)
		}
	})

	t.Run("overfull_active_cohort", func(t *testing.T) {
		records := make([]record.Record, 0, maxSpaceGrantAdmissions+1)
		for i := 0; i <= maxSpaceGrantAdmissions; i++ {
			a := admission
			a.ContactID = fmt.Sprintf("contact_%04d", i)
			a.Seal()
			records = append(records, record.NewRecordWithData(record.NewKeyWithID("spaceGrantAdmissions", a.Key()), &a))
		}
		reader := &guardRecordsReader{records: records}
		err := otherGuardReadonly(t, guardQueryFaultDB(f.db, reader), func(ctx context.Context, tx dal.ReadTransaction) error {
			_, e := readSpaceAdmissionsByState(ctx, tx, f.projectRef, "admitted")
			return e
		})
		var access *SpaceAccessError
		if !errors.As(err, &access) || access.Code != "cohort_too_large" {
			t.Fatalf("overfull cohort error = %v, want cohort_too_large", err)
		}
		if reader.closed != 1 {
			t.Fatalf("reader close count = %d, want 1", reader.closed)
		}
	})
}

func guardQueryFaultDB(db dal.DB, reader dal.RecordsReader) dal.DB {
	return otherGuardFaultDB{DB: db, read: func(tx dal.ReadTransaction) dal.ReadTransaction {
		return otherGuardFaultTx{ReadTransaction: tx, onQuery: func() (dal.RecordsReader, error) { return reader, nil }}
	}}
}

func TestGuardCoverageEvaluateDerivedLifecycleBranches(t *testing.T) {
	ctx := context.Background()
	service := &SharedProjectService{}
	deleted := &m.SharedLinkedProject{}
	deleted.Access = m.AccessProtected
	deleted.Storage = m.FirestoreStoreID
	deleted.Status = "deleted"
	roles, bases := service.readSpaceDerivedRolesMode(ctx, nil, "actor", cloudProjectRef("space", "project"), deleted, true)
	if len(roles) != 0 || len(bases) != 0 {
		t.Fatalf("deleted lifecycle derived = %v %v", roles, bases)
	}

	f := otherGuardNewManagedGrantFixture(t)
	service = f.service()
	// A contradictory but valid provider snapshot proves the lifecycle mode
	// discards a root that is not active, without replacing native grant proof.
	service.rootLifecycle = guardRootAuthorityStub{read: contract4spaceus.RootSpaceLifecycleSnapshot{
		SpaceID: coretypes.SpaceID(otherGuardGranteeSpace), SpaceType: coretypes.SpaceTypeCompany,
		Status: dbmodels.StatusArchived, LifecycleEpoch: otherGuardEpoch("root", "archived"), Version: 1,
	}}
	err := otherGuardReadonly(t, f.db, func(ctx context.Context, tx dal.ReadTransaction) error {
		roles, bases := service.readSpaceDerivedRolesMode(ctx, tx, otherGuardMember, f.projectRef, f.project, true)
		if len(roles) != 0 || len(bases) != 0 {
			t.Fatalf("archived root granted lifecycle derived roles: %v %v", roles, bases)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func guardWriteVersion1CloudAdmission(t *testing.T, f *cloudFixture, protectedUsers int64) {
	t.Helper()
	rec, admission := m.NewProjectAdmissionRecord(cloudSpace, cloudProject)
	payer := "acct-" + cloudOwner
	*admission = m.ProjectAdmission{
		Version: 1, Mode: "live", Product: "datatug", PayerID: payer, ActorID: cloudOwner,
		SpaceID: cloudSpace, ProjectID: cloudProject, CommandID: "guard-cloud-command",
		RequestDigest: m.CloudOwnerQuotaDigest(cloudOwner, payer, cloudSpace, cloudProject, "guard-cloud-command"),
		LimitsVersion: "guard-limits", QuotaBasisDigest: "guard-basis", QuotaRevision: 1,
		ProtectedProjectsLimit: 1, ProtectedUsersLimit: protectedUsers, ProfileVersion: "guard-profile",
		SubscriptionID: "guard-subscription", OwnerGeneration: 1, CreatedAt: f.now,
	}
	if err := admission.Validate(); err != nil {
		t.Fatalf("invalid test cloud admission: %v", err)
	}
	f.set(rec)
}

func guardFundingFixture(t *testing.T) *cloudFixture {
	t.Helper()
	f := newCloudFixture(t)
	f.seedPro(cloudOwner, f.now.Add(24*time.Hour), nil)
	guardWriteVersion1CloudAdmission(t, f, 5)
	return f
}

func guardReadFunding(t *testing.T, f *cloudFixture, service *SharedProjectService, failureErr error) error {
	t.Helper()
	db := f.db
	if failureErr != nil {
		db = otherGuardFaultDB{DB: f.db, read: func(tx dal.ReadTransaction) dal.ReadTransaction {
			return otherGuardFaultTx{ReadTransaction: tx, onGet: func(key *record.Key) error {
				if key.String() == m.NewPlanApplicationKey("live", "datatug", "acct-"+cloudOwner).String() {
					return failureErr
				}
				return nil
			}}
		}}
	}
	ref := cloudProjectRef(cloudSpace, cloudProject)
	return otherGuardReadonly(t, db, func(ctx context.Context, tx dal.ReadTransaction) error {
		_, e := service.spaceAccessFunding(ctx, tx, ref, f.project(cloudSpace, cloudProject))
		return e
	})
}

func TestGuardCoverageEvaluateFundingBranches(t *testing.T) {
	f := guardFundingFixture(t)
	ref := cloudProjectRef(cloudSpace, cloudProject)
	project := f.project(cloudSpace, cloudProject)

	t.Run("version1_paid_service_absent", func(t *testing.T) {
		withoutPaid := *f.service
		withoutPaid.paid = nil
		err := guardReadFunding(t, f, &withoutPaid, nil)
		var access *SpaceAccessError
		if !errors.As(err, &access) || access.Code != "entitlement_unavailable" {
			t.Fatalf("nil paid error = %v", err)
		}
	})

	t.Run("version1_paid_proof_read_error", func(t *testing.T) {
		sentinel := errors.New("paid proof read sentinel")
		err := guardReadFunding(t, f, f.service, sentinel)
		var access *SpaceAccessError
		if !errors.As(err, &access) || access.Code != "entitlement_unavailable" {
			t.Fatalf("paid proof error = %v", err)
		}
	})

	t.Run("version1_contact_limit_not_five", func(t *testing.T) {
		f275 := newCloudFixture(t)
		f275.seedPro(cloudOwner, f275.now.Add(24*time.Hour), nil)
		guardWriteVersion1CloudAdmission(t, f275, 3)
		planRecord := record.NewRecordWithData(m.NewCurrentPlanKey("acct-"+cloudOwner), new(m.PlanRecord))
		var plan m.PlanRecord
		otherGuardMustReadonly(t, f275.db, func(ctx context.Context, tx dal.ReadTransaction) error {
			return tx.Get(ctx, record.NewRecordWithData(planRecord.Key(), &plan))
		})
		three := int64(3)
		plan.Limits.ProtectedProjectUsers = &three
		appRecord := record.NewRecordWithData(m.NewPlanApplicationKey("live", "datatug", "acct-"+cloudOwner), new(m.PlanApplication))
		var app m.PlanApplication
		otherGuardMustReadonly(t, f275.db, func(ctx context.Context, tx dal.ReadTransaction) error {
			return tx.Get(ctx, record.NewRecordWithData(appRecord.Key(), &app))
		})
		app.LastProProtectedProjectUsers = 3
		guardNativeResidualWrite(t, f275.db, record.NewRecordWithData(planRecord.Key(), &plan), record.NewRecordWithData(appRecord.Key(), &app))
		var access *SpaceAccessError
		err := otherGuardReadonly(t, f275.db, func(ctx context.Context, tx dal.ReadTransaction) error {
			_, e := f275.service.spaceAccessFunding(ctx, tx, ref, f275.project(cloudSpace, cloudProject))
			return e
		})
		if !errors.As(err, &access) || access.Code != "entitlement_unavailable" {
			t.Fatalf("non-five contact limit error = %v", err)
		}
	})

	t.Run("version2_business_absent", func(t *testing.T) {
		f2 := otherGuardNewManagedGrantFixture(t)
		withoutBusiness := *f2.service()
		withoutBusiness.business = nil
		err := otherGuardReadonly(t, f2.db, func(ctx context.Context, tx dal.ReadTransaction) error {
			_, e := withoutBusiness.spaceAccessFunding(ctx, tx, f2.projectRef, f2.project)
			return e
		})
		var access *SpaceAccessError
		if !errors.As(err, &access) || access.Code != "entitlement_unavailable" {
			t.Fatalf("nil business error = %v", err)
		}
	})

	t.Run("unknown_admission_version_rejected_before_switch", func(t *testing.T) {
		f3 := newCloudFixture(t)
		rec, _ := m.NewProjectAdmissionRecord(cloudSpace, cloudProject)
		// The typed validator refuses an unknown version, so persist the bounded
		// corrupt stored shape directly; the reader rejects it before the switch.
		raw := map[string]any{"v": 99}
		f3.set(record.NewRecordWithData(rec.Key(), &raw))
		err := otherGuardReadonly(t, f3.db, func(ctx context.Context, tx dal.ReadTransaction) error {
			_, e := f3.service.spaceAccessFunding(ctx, tx, ref, f3.project(cloudSpace, cloudProject))
			return e
		})
		var access *SpaceAccessError
		if !errors.As(err, &access) || access.Code != "entitlement_unavailable" {
			t.Fatalf("unknown version error = %v", err)
		}
	})
	_ = project
}

func TestGuardCoverageEvaluateLateCloudOwnerAdmissionRead(t *testing.T) {
	f := otherGuardNewManagedGrantFixture(t)
	f.rewriteProject(t, func(p *m.SharedLinkedProject) {
		p.ConnectionCatalog = m.ConnectionCatalogOwn
		p.Access = m.AccessProtected
		p.LinkageRevision = 1
	})
	f.project.ConnectionCatalog = m.ConnectionCatalogOwn
	f.project.Access = m.AccessProtected
	f.project.LinkageRevision = 1
	sentinel := errors.New("late cloud admission read sentinel")
	admissionRecord, _ := m.NewProjectAdmissionRecord(otherGuardOwnerSpace, otherGuardProject)
	fault := otherGuardFaultDB{DB: f.db, read: func(tx dal.ReadTransaction) dal.ReadTransaction {
		return otherGuardFaultTx{ReadTransaction: tx, onGet: func(key *record.Key) error {
			if key.String() == admissionRecord.Key().String() {
				return sentinel
			}
			return nil
		}}
	}}
	err := otherGuardReadonly(t, fault, func(ctx context.Context, tx dal.ReadTransaction) error {
		_, _, _, e := f.service().nativeSpaceProjectAccessWithBases(ctx, tx, otherGuardMember, f.projectRef, f.project, false)
		return e
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("late cloud admission error = %v, want sentinel", err)
	}
}

type guardInsertFaultDB struct {
	dal.DB
	key *record.Key
	err error
}

type guardInsertFaultTx struct {
	dal.ReadwriteTransaction
	key *record.Key
	err error
}

func (tx guardInsertFaultTx) Insert(ctx context.Context, r record.Record, options ...dal.InsertOption) error {
	if tx.key != nil && r.Key().String() == tx.key.String() {
		return tx.err
	}
	return tx.ReadwriteTransaction.Insert(ctx, r, options...)
}

func (db guardInsertFaultDB) RunReadwriteTransaction(ctx context.Context, worker dal.RWTxWorker, options ...dal.TransactionOption) error {
	return db.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return worker(ctx, guardInsertFaultTx{ReadwriteTransaction: tx, key: db.key, err: db.err})
	}, options...)
}

func guardNewContactCommitSnapshot(t *testing.T, f *otherGuardManagedGrantFixture, contactID string) *spaceAccessSnapshot {
	t.Helper()
	stateRecord, state := spaceAccessStateRecord(f.projectRef)
	state.Policy = m.SpaceAccessPolicyVersion
	state.Revision = 1
	state.Slots = map[string]spaceGrantSlot{}
	contactRef := contactFixtureRef(otherGuardOwnerSpace, contactID)
	contactRecord, graph := m.NewProjectContactLinkageRecord(contactRef)
	graph.RelatedIDs = []string{"-"}
	proposed := cloneProjectLinkage(f.project.WithRelatedAndIDs)
	return &spaceAccessSnapshot{
		Request:              m.SpaceAccessRequest{Intent: m.SpaceAccessSetContactRoles, ContactRef: &m.SpaceAccessContactRef{SpaceID: otherGuardOwnerSpace, ContactID: contactID}},
		Ref:                  f.projectRef,
		Project:              f.project,
		StateRecord:          stateRecord,
		State:                state,
		ContactRecord:        contactRecord,
		ContactRecordExists:  false,
		ContactGraph:         graph,
		ContactRef:           contactRef,
		ProposedProjectGraph: proposed,
		ProposedContactGraph: *graph,
	}
}

func guardRecordExists(t *testing.T, db dal.DB, space, project, collection, id string) bool {
	t.Helper()
	data := map[string]any{}
	err := db.Get(context.Background(), m.NewSpaceAccessRecord(space, project, collection, id, &data))
	if record.IsNotFound(err) {
		return false
	}
	if err != nil {
		t.Fatal(err)
	}
	return true
}

func TestGuardCoverageContactCommitNewRecordAndPendingFunding(t *testing.T) {
	ctx := context.Background()

	t.Run("new_contact_record_set_fault_rolls_back", func(t *testing.T) {
		f := otherGuardNewManagedGrantFixture(t)
		snap := guardNewContactCommitSnapshot(t, f, "new_direct_contact")
		beforeProject := *f.project
		beforeState := *snap.State
		sentinel := errors.New("new contact record set sentinel")
		contactKey := snap.ContactRecord.Key()
		fault := otherGuardFaultDB{DB: f.db, write: func(tx dal.ReadwriteTransaction) dal.ReadwriteTransaction {
			return otherGuardFaultWriteTx{ReadwriteTransaction: tx, onSet: func(key *record.Key) error {
				if key.String() == contactKey.String() {
					return sentinel
				}
				return nil
			}}
		}}
		err := fault.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			_, e := f.service().commitContactAccess(ctx, tx, otherGuardOwner, snap, "new_contact_set_fault")
			return e
		})
		if !errors.Is(err, sentinel) {
			t.Fatalf("new contact set error = %v, want sentinel", err)
		}
		afterProject := f.project
		if afterProject.LinkageRevision != beforeProject.LinkageRevision {
			t.Fatalf("failed contact set advanced project revision %d -> %d", beforeProject.LinkageRevision, afterProject.LinkageRevision)
		}
		contactAbsent := otherGuardReadonly(t, f.db, func(ctx context.Context, tx dal.ReadTransaction) error {
			return tx.Get(ctx, snap.ContactRecord)
		})
		if !record.IsNotFound(contactAbsent) {
			t.Fatalf("failed contact set created the new contact record: %v", contactAbsent)
		}
		_ = beforeState
		if guardRecordExists(t, f.db, otherGuardOwnerSpace, otherGuardProject, "spaceGrantAudit", "new_contact_set_fault") {
			t.Fatal("failed contact set wrote an audit receipt")
		}
	})

	t.Run("pending_funding_insert_fault_rolls_back", func(t *testing.T) {
		f := otherGuardNewManagedGrantFixture(t)
		// Remove the fixture admission so the pending insert is the first write.
		admissionRecord, _ := m.NewProjectAdmissionRecord(otherGuardOwnerSpace, otherGuardProject)
		otherGuardWrite(t, f.db, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			return tx.Delete(ctx, admissionRecord.Key())
		})
		quotaRecord, quota := m.NewProtectedProjectQuotaRecord("live", "datatug", "acct-"+otherGuardOwnerSpace)
		*quota = m.ProtectedProjectQuota{Version: 1, Mode: "live", Product: "datatug", PayerID: "acct-" + otherGuardOwnerSpace, BasisDigest: "guard", Allocated: 0, Revision: 1}
		guardNativeResidualWrite(t, f.db, quotaRecord)
		snap := guardNewContactCommitSnapshot(t, f, "pending_direct_contact")
		snap.Funding = spaceAccessFunding{PendingAdmission: f.admission, ChargeQuota: true, QuotaRecord: quotaRecord, Quota: quota}
		beforeProject := *f.project
		sentinel := errors.New("pending funding insert sentinel")
		fault := guardInsertFaultDB{DB: f.db, key: admissionRecord.Key(), err: sentinel}
		err := fault.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			_, e := f.service().commitContactAccess(ctx, tx, otherGuardOwner, snap, "pending_funding_fault")
			return e
		})
		if !errors.Is(err, sentinel) {
			t.Fatalf("pending funding error = %v, want sentinel", err)
		}
		if f.project.LinkageRevision != beforeProject.LinkageRevision {
			t.Fatalf("failed pending funding advanced project revision")
		}
		afterQuota := new(m.ProtectedProjectQuota)
		otherGuardMustReadonly(t, f.db, func(ctx context.Context, tx dal.ReadTransaction) error {
			return tx.Get(ctx, record.NewRecordWithData(quotaRecord.Key(), afterQuota))
		})
		if afterQuota.Allocated != 0 || afterQuota.Revision != 1 {
			t.Fatalf("failed pending funding charged the quota: %+v", afterQuota)
		}
		absent := new(m.ProjectAdmission)
		readErr := otherGuardReadonly(t, f.db, func(ctx context.Context, tx dal.ReadTransaction) error {
			return tx.Get(ctx, record.NewRecordWithData(admissionRecord.Key(), absent))
		})
		if !record.IsNotFound(readErr) {
			t.Fatalf("failed pending funding left an admission: %v", readErr)
		}
		if guardRecordExists(t, f.db, otherGuardOwnerSpace, otherGuardProject, "spaceGrantAudit", "pending_funding_fault") {
			t.Fatal("failed pending funding wrote an audit receipt")
		}
	})
}

func TestGuardCoverageDispatchCloudWriteVerifyFault(t *testing.T) {
	f := newCloudFixture(t)
	f.invite(cloudOwner, "viewer")
	user := guardRemainingUser(cloudOwner)
	user.SpaceIDs = []string{cloudSpace}
	user.Spaces = map[string]*dbo4userus.UserSpaceBrief{cloudSpace: {UserContactID: "owner-contact"}}
	user.Spaces[cloudSpace].Type = "personal"
	user.Spaces[cloudSpace].Roles = []string{"owner", "member"}
	guardNativeResidualWrite(t, f.db, record.NewRecordWithData(dbo4userus.NewUserEntry(cloudOwner).Record.Key(), user))
	projectRecord, project := m.NewSharedLinkedProjectRecord(cloudSpace, cloudProject)
	otherGuardMustReadonly(t, f.db, func(ctx context.Context, tx dal.ReadTransaction) error {
		return tx.Get(ctx, projectRecord)
	})
	project.Access = m.AccessProtected
	project.LinkageRevision = 1
	f.set(projectRecord)
	otherGuardWrite(t, f.db, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		if err := tx.Update(ctx, cloudTestSpaceKey(cloudSpace), []update.Update{update.ByFieldName("status", dbmodels.StatusActive)}); err != nil {
			return err
		}
		return nil
	})
	ref := cloudProjectRef(cloudSpace, cloudProject)
	stateRecord, state := spaceAccessStateRecord(ref)
	state.Policy = m.SpaceAccessPolicyVersion
	state.Revision = 1
	state.Slots = map[string]spaceGrantSlot{"list_only": {Generation: 1, Revoked: true}}
	f.set(stateRecord)

	sentinel := errors.New("cloud write verification sentinel")
	original := verifyCloudProjectWriteFn
	t.Cleanup(func() { verifyCloudProjectWriteFn = original })
	verifyCloudProjectWriteFn = func(*SharedProjectService, context.Context, dal.ReadTransaction, sharedProjectQueryAccess, time.Time) error {
		return sentinel
	}
	op := m.SpaceAccessOperation{ActorID: cloudOwner, ProjectRef: m.TeamProjectRef{StoreID: m.FirestoreStoreID, SpaceID: cloudSpace, ProjectID: cloudProject}, SourceID: "cloud-write-verify-source", OperationID: "cloud_write_verify", RequestDigest: otherGuardEpoch("cloud", "digest") + otherGuardEpoch("cloud", "digest"), RequiresWrite: true}
	_, err := f.service.IssueSpaceAccessDispatchTicket(context.Background(), op)
	if !errors.Is(err, sentinel) {
		t.Fatalf("cloud write verify fault = %v, want sentinel", err)
	}
}
