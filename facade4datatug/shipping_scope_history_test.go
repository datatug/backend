package facade4datatug

import (
	"context"
	"errors"
	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"testing"
)

type shippingScopeQueryFaultDB struct {
	dal.DB
	reader          dal.RecordsReader
	queryErr        error
	revisionFailure bool
	seen            *int
}

func (db shippingScopeQueryFaultDB) RunReadonlyTransaction(ctx context.Context, worker dal.ROTxWorker, options ...dal.TransactionOption) error {
	return db.DB.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		current := tx
		if db.revisionFailure {
			current = shippingReadFaultTx{ReadTransaction: tx, fault: shippingReadFaultDB{collection: "shippingRevisions", nth: 2, seen: db.seen}}
		}
		return worker(ctx, mockListTx{ReadTransaction: current, reader: db.reader, execErr: db.queryErr})
	}, options...)
}

func TestShippingRetainedScopeUsesBoundedCurrentAuthorizedGenerationReader(t *testing.T) {
	for _, mode := range []string{"query-open", "query-next", "invalid-id", "orphan", "revision-read", "over-budget"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			s, a, request, _, _ := shippingEvidenceFixtureWithCase(t, false)
			meta, _, err := s.ReadShippingRevision(ctx, "actor", a.SpaceID, a.ProjectID, a.SourceID, nil)
			assetAssert.NoError(t, err)
			scope := request.Evidence.Context.Scope
			scope.IdentityDomain = "not-current"
			failure := errors.New("generation reader unavailable")
			seen := 0
			fault := shippingScopeQueryFaultDB{DB: s.project.db, seen: &seen}
			parent := shippingKey(a.SpaceID, a.ProjectID, "shippingSources", a.SourceID)
			row := func(id any) record.Record {
				return record.NewRecordWithData(record.NewKeyWithParentAndID(parent, "shippingGenerations", id), &shippingGeneration{})
			}
			switch mode {
			case "query-open":
				fault.queryErr = failure
			case "query-next":
				fault.reader = failReader{err: failure}
			case "invalid-id":
				fault.reader = dal.NewRecordsReader([]record.Record{row(1)})
			case "orphan":
				fault.reader = dal.NewRecordsReader([]record.Record{row("orphan-generation")})
			case "revision-read":
				fault.revisionFailure = true
			case "over-budget":
				fault.reader = dal.NewRecordsReader([]record.Record{row(meta.Generation), row(meta.Generation), row(meta.Generation), row(meta.Generation), row(meta.Generation)})
			}
			s.project.db = fault
			err = s.AuthorizeShippingSessionScope(ctx, "actor", a.SpaceID, a.ProjectID, scope)
			assetAssert.Error(t, err)
			if mode == "over-budget" {
				assetAssert.ErrorIs(t, err, ErrDetectiveCapacity)
			}
			if mode == "query-open" || mode == "query-next" {
				assetAssert.ErrorIs(t, err, failure)
			}
		})
	}
}
func TestShippingRetainedNativeScopeSurvivesResetButNotGrantRevocation(t *testing.T) {
	ctx := context.Background()
	s, a, request, _, _ := shippingEvidenceFixtureWithCase(t, false)
	meta, _, err := s.ReadShippingRevision(ctx, "actor", a.SpaceID, a.ProjectID, a.SourceID, nil)
	assetAssert.NoError(t, err)
	reset := a
	reset.Action = "reset"
	reset.OperationID = "scope-reset"
	reset.Expected = &meta.ShippingPointer
	_, err = s.ShippingAction(ctx, "actor", reset)
	assetAssert.NoError(t, err)
	assetAssert.NoError(t, s.AuthorizeShippingSessionScope(ctx, "actor", a.SpaceID, a.ProjectID, request.Evidence.Context.Scope))
	_, err = s.PublishShippingSource(ctx, "actor", models4datatug.ShippingPublicationRequest{SpaceID: a.SpaceID, ProjectID: a.ProjectID, SourceID: a.SourceID, Environment: "demo", OperationID: "scope-revoke", ExpectedRevision: 1, Enabled: false})
	assetAssert.NoError(t, err)
	assetAssert.Error(t, s.AuthorizeShippingSessionScope(ctx, "actor", a.SpaceID, a.ProjectID, request.Evidence.Context.Scope))
}
