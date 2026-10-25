package facade4datatug

import (
	"context"
	"errors"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
)

type shippingCompletionFailureDB struct {
	dal.DB
	failure error
}

func (db shippingCompletionFailureDB) RunReadonlyTransaction(ctx context.Context, worker dal.ROTxWorker, opts ...dal.TransactionOption) error {
	if err := db.DB.RunReadonlyTransaction(ctx, worker, opts...); err != nil {
		return err
	}
	return db.failure
}
func (db shippingCompletionFailureDB) RunReadwriteTransaction(ctx context.Context, worker dal.RWTxWorker, opts ...dal.TransactionOption) error {
	if err := db.DB.RunReadwriteTransaction(ctx, worker, opts...); err != nil {
		return err
	}
	return db.failure
}

func TestShippingTransactionCompletionFailureReturnsNoProtectedOutput(t *testing.T) {
	ctx := context.Background()
	s, a, action := shippingCheckActionFixture(t)
	produced, err := s.Action(ctx, "actor", action)
	assetAssert.NoError(t, err)
	ref, err := shippingCheckRunRef(a.ProjectID, *produced.Run)
	assetAssert.NoError(t, err)
	control, err := s.ReadShippingCheckRun(ctx, "actor", a.SpaceID, a.ProjectID, "demo", ref)
	assetAssert.NoError(t, err)
	execution := *control.Results[0].Result.Execution
	evidence := control.Results[0].Result.RowEvidence
	if evidence == nil || len(evidence.Rows) == 0 {
		t.Fatal("actual producer lacks row evidence")
	}
	selector := apicontract.RowEvidenceSelector{Execution: execution, RecordsetFingerprint: evidence.RecordsetFingerprint, Scope: evidence.Scope, Source: evidence.Source, RowKeyColumn: evidence.RowKeyColumn, RowKey: evidence.Rows[0].RowKey, SlotColumn: "evidence_ref"}
	base := s.project.db
	failure := errors.New("transaction completion failed")
	s.project.db = shippingCompletionFailureDB{DB: base, failure: failure}
	opened, err := s.ReadShippingExecution(ctx, "actor", a.SpaceID, a.ProjectID, "demo", execution)
	assetAssert.ErrorIs(t, err, failure)
	assetAssert.Equal(t, ShippingEvidenceOpenResponse{}, opened)
	row, err := s.OpenShippingEvidence(ctx, "actor", ShippingEvidenceOpenRequest{SpaceID: a.SpaceID, ProjectID: a.ProjectID, Environment: "demo", Selector: selector})
	assetAssert.ErrorIs(t, err, failure)
	assetAssert.Equal(t, ShippingEvidenceOpenResponse{}, row)
	run, err := s.ReadShippingCheckRun(ctx, "actor", a.SpaceID, a.ProjectID, "demo", ref)
	assetAssert.ErrorIs(t, err, failure)
	assetAssert.Equal(t, ShippingCheckRunOpenResponse{}, run)
	revision, blob, err := s.ReadShippingRevision(ctx, "actor", a.SpaceID, a.ProjectID, a.SourceID, nil)
	assetAssert.ErrorIs(t, err, failure)
	assetAssert.Equal(t, models4datatug.ShippingRevision{}, revision)
	assetAssert.Nil(t, blob)
	scope, subject, err := s.ShippingContextScope(ctx, "actor", a.SpaceID, a.ProjectID, "demo")
	assetAssert.ErrorIs(t, err, failure)
	assetAssert.Equal(t, sessioncontext.Scope{}, scope)
	assetAssert.Equal(t, sessioncontext.Subject{}, subject)
	result, revisionID, fingerprint, inputs, err := s.readAuthorizedSnapshot(ctx, "actor", a.SpaceID, a.ProjectID, control.Results[0].QueryID, "demo", execution)
	assetAssert.ErrorIs(t, err, failure)
	assetAssert.Equal(t, apicontract.Result{}, result)
	assetAssert.Equal(t, "", revisionID)
	assetAssert.Equal(t, "", fingerprint)
	assetAssert.Nil(t, inputs)
	s.project.db = base
	again, err := s.ReadShippingCheckRun(ctx, "actor", a.SpaceID, a.ProjectID, "demo", ref)
	assetAssert.NoError(t, err)
	assertShippingJSONEqual(t, control, again)
	_, err = s.PublishShippingSource(ctx, "actor", models4datatug.ShippingPublicationRequest{SpaceID: a.SpaceID, ProjectID: a.ProjectID, SourceID: a.SourceID, Environment: "demo", OperationID: "revoke-after-transient-failure", ExpectedRevision: 1, Enabled: false})
	assetAssert.NoError(t, err)
	opened, err = s.ReadShippingExecution(ctx, "actor", a.SpaceID, a.ProjectID, "demo", execution)
	assetAssert.Error(t, err)
	assetAssert.Equal(t, ShippingEvidenceOpenResponse{}, opened)
	row, err = s.OpenShippingEvidence(ctx, "actor", ShippingEvidenceOpenRequest{SpaceID: a.SpaceID, ProjectID: a.ProjectID, Environment: "demo", Selector: selector})
	assetAssert.Error(t, err)
	assetAssert.Equal(t, ShippingEvidenceOpenResponse{}, row)
	run, err = s.ReadShippingCheckRun(ctx, "actor", a.SpaceID, a.ProjectID, "demo", ref)
	assetAssert.Error(t, err)
	assetAssert.Equal(t, ShippingCheckRunOpenResponse{}, run)
	result, revisionID, fingerprint, inputs, err = s.readAuthorizedSnapshot(ctx, "actor", a.SpaceID, a.ProjectID, control.Results[0].QueryID, "demo", execution)
	assetAssert.Error(t, err)
	assetAssert.Equal(t, apicontract.Result{}, result)
	assetAssert.Equal(t, "", revisionID)
	assetAssert.Equal(t, "", fingerprint)
	assetAssert.Nil(t, inputs)
	scope, subject, err = s.ShippingContextScope(ctx, "actor", a.SpaceID, a.ProjectID, "demo")
	assetAssert.Error(t, err)
	assetAssert.Equal(t, sessioncontext.Scope{}, scope)
	assetAssert.Equal(t, sessioncontext.Subject{}, subject)
	revision, blob, err = s.ReadShippingRevision(ctx, "stranger", a.SpaceID, a.ProjectID, a.SourceID, nil)
	assetAssert.Error(t, err)
	assetAssert.Equal(t, models4datatug.ShippingRevision{}, revision)
	assetAssert.Nil(t, blob)
}

func TestShippingPublicationLostSuccessHasNoOutputAndRetriesOriginalReceipt(t *testing.T) {
	ctx := context.Background()
	s, a, _ := shippingPublishedFixture(t)
	base := s.project.db
	failure := errors.New("lost successful publication response")
	s.project.db = shippingCompletionFailureDB{DB: base, failure: failure}
	request := models4datatug.ShippingPublicationRequest{SpaceID: a.SpaceID, ProjectID: a.ProjectID, SourceID: a.SourceID, Environment: "demo", OperationID: "lost-publication", ExpectedRevision: 1, Enabled: true}
	denied, err := s.PublishShippingSource(ctx, "actor", request)
	assetAssert.ErrorIs(t, err, failure)
	assetAssert.Equal(t, models4datatug.ShippingPublication{}, denied)
	s.project.db = base
	actual, err := s.PublishShippingSource(ctx, "actor", request)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, int64(2), actual.Revision)
	again, err := s.PublishShippingSource(ctx, "actor", request)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, actual, again)
}
