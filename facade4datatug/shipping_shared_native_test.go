package facade4datatug

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/dto"
)

func TestShippingNativePaidProjectContactsShareOnlyAdmittedEvidence(t *testing.T) {
	ctx := context.Background()
	db, project := sharedProjectQueryServiceFixture(t)
	created, err := project.Create(ctx, sharedCommand())
	assetAssert.NoError(t, err)
	s, err := NewDetectiveService(project, nil)
	assetAssert.NoError(t, err)
	binding := HostedProjectEnvironmentBinding{SpaceID: created.SpaceID, ProjectID: created.ProjectID, Name: "training", NativeSources: []string{models4datatug.ShippingSourceID}}
	assetAssert.NoError(t, s.ConfigurePaidEnvironments(paidEnvironmentFixture{[]HostedProjectEnvironmentBinding{binding}}))
	a := models4datatug.ShippingAction{SpaceID: created.SpaceID, ProjectID: created.ProjectID, SourceID: models4datatug.ShippingSourceID, OperationID: "native-initialize", Action: "initialize"}
	_, err = s.ShippingAction(ctx, "actor", a)
	assetAssert.NoError(t, err)
	publication := models4datatug.ShippingPublicationRequest{SpaceID: a.SpaceID, ProjectID: a.ProjectID, SourceID: a.SourceID, Environment: "training", OperationID: "native-publish", Enabled: true}
	_, err = s.PublishShippingSource(ctx, "actor", publication)
	assetAssert.Error(t, err) // declaration alone cannot enable a disabled adapter
	assetAssert.NoError(t, s.ConfigureShippingSQL())
	_, _, err = s.ShippingContextScope(ctx, "actor", a.SpaceID, a.ProjectID, "training")
	assetAssert.Error(t, err) // no publication yet
	_, err = s.PublishShippingSource(ctx, "actor", publication)
	assetAssert.NoError(t, err)
	store, err := NewHostedIncidentStore(project, "detective-incidents")
	assetAssert.NoError(t, err)
	assetAssert.NoError(t, s.ConfigureIncidents(store, "detective-incidents"))
	order := apicontract.NewIntegerValue("11045")
	_, err = s.IncidentAction(ctx, "actor", HostedIncidentAction{Storage: "firestore", SpaceID: a.SpaceID, Project: a.ProjectID, Environment: "training", OperationID: "native-incident", Type: "create", Title: "Native shared shipping incident", Context: map[string]detective.InputValue{"order_id": {Scalar: &order}}})
	assetAssert.NoError(t, err)
	_, _, request, core, principal := shippingEvidenceContextForEnvironment(t, s, a, false, "training")
	// Author the actual query through the existing authenticated native project store.
	q := shippingSQLDefinition("SELECT r.request_id AS row_key,r.order_id AS n,w.generation AS source_generation,NULL AS evidence_ref FROM requests r CROSS JOIN workspace_state w WHERE r.order_id=@order_id")
	q.Recordsets[0].Columns = datatug.RecordsetColumnDefs{{Name: "row_key", Type: "string"}, {Name: "n", Type: "integer"}, {Name: "source_generation", Type: "string"}, {Name: "evidence_ref", Type: "string"}}
	save := dto.SaveQueryRequest{ProjectRef: dto.ProjectRef{StoreID: "firestore", ProjectID: a.ProjectID}, OperationID: "native-author-query", Query: q, IfMatch: models4datatug.SharedProjectQueryRevision(q)}
	// The setup helper's equivalent definition already exists; save a new revision.
	old, err := project.ReadSharedProjectQuery(ctx, "actor", a.SpaceID, a.ProjectID, "shipping", "receipt")
	assetAssert.NoError(t, err)
	save.IfMatch = old.Revision
	_, err = project.SaveSharedProjectQuery(ctx, "actor", a.SpaceID, save)
	assetAssert.NoError(t, err)
	first, err := s.RunSavedQuery(ctx, "actor", request)
	assetAssert.NoError(t, err)
	contact := contactFixtureRef(a.SpaceID, "shipping-collaborator")
	seedProjectContact(t, db, contact, "collaborator", true)
	linkActivityContact(t, db, projectFixtureRef(a.SpaceID, a.ProjectID), contact, string(models4datatug.ProjectRoleContributor))
	opened, err := s.ReadShippingExecution(ctx, "collaborator", a.SpaceID, a.ProjectID, "training", *first.Result.Execution)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, "actor", opened.ActorID)
	assetAssert.Equal(t, "actor", opened.Manifest.ActorID)
	assetAssert.Equal(t, first.Result, opened.Result)
	audit, err := json.Marshal(opened.Manifest)
	assetAssert.NoError(t, err)
	for _, private := range []string{"Private title must not be shared", "private alias", "defaultBagId", "pendingRunCount", "bagIds"} {
		if bytes.Contains(audit, []byte(private)) {
			t.Fatalf("unrelated private metadata leaked: %s", private)
		}
	}
	assetAssert.Len(t, opened.Manifest.Entries, 1)
	assetAssert.Len(t, opened.Manifest.Inputs, 1)
	scope, err := SessionOperationScopeFor(s.shippingSessions.options.Mounted, "firestore", a.ProjectID, a.SpaceID, a.ProjectID)
	assetAssert.NoError(t, err)
	_, privateCore, _, otherPrincipal, err := s.shippingSessions.owner(ctx, "collaborator", scope)
	assetAssert.NoError(t, err)
	_, err = privateCore.GetSnapshot(ctx, otherPrincipal, request.Evidence.Context.SessionID)
	assetAssert.Error(t, err) // project evidence does not grant private session access
	_, err = core.GetSnapshot(ctx, principal, request.Evidence.Context.SessionID)
	assetAssert.NoError(t, err)
	// Revocation is read from current native reciprocal contact records, even on retries.
	assetAssert.NoError(t, db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		original, _ := models4datatug.NewProjectContactLinkageRecord(contact)
		state := new(projectContactFixture)
		r := record.NewRecordWithData(original.Key(), state)
		if err := tx.Get(ctx, r); err != nil {
			return err
		}
		state.Active = false
		return tx.Set(ctx, r)
	}))
	_, err = s.ReadShippingExecution(ctx, "collaborator", a.SpaceID, a.ProjectID, "training", *first.Result.Execution)
	assetAssert.Error(t, err)
	denied := request
	denied.OperationID = "collaborator-denied"
	_, err = s.RunSavedQuery(ctx, "collaborator", denied)
	assetAssert.Error(t, err)
	binding.NativeSources = nil
	binding.Sources = nil
	assetAssert.NoError(t, s.ConfigurePaidEnvironments(paidEnvironmentFixture{[]HostedProjectEnvironmentBinding{binding}}))
	_, err = s.ReadShippingExecution(ctx, "actor", a.SpaceID, a.ProjectID, "training", *first.Result.Execution)
	assetAssert.Error(t, err)
	_, err = s.RunSavedQuery(ctx, "actor", request)
	assetAssert.Error(t, err)
}
