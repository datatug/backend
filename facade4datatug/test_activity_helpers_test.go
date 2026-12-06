package facade4datatug

import (
	"context"
	"errors"
	"io"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/sneat-core-modules/linkage/contract4linkage"
	"github.com/sneat-co/sneat-go-core/coretypes"
)

type activityActorVerifierFunc func(context.Context, dal.ReadTransaction, string) error

func (f activityActorVerifierFunc) VerifyBusinessActivityActor(ctx context.Context, tx dal.ReadTransaction, actor string) error {
	return f(ctx, tx, actor)
}

type businessActivityContactReaderFunc func(context.Context, dal.ReadTransaction, contract4linkage.RelationshipEntityRef) (ProjectContactState, error)

func (f businessActivityContactReaderFunc) ReadCurrentProjectContact(ctx context.Context, tx dal.ReadTransaction, ref contract4linkage.RelationshipEntityRef) (ProjectContactState, error) {
	return f(ctx, tx, ref)
}

func linkActivityContact(t *testing.T, db dal.DB, projectRef, contactRef contract4linkage.RelationshipEntityRef, role string) {
	t.Helper()
	projectRecord, project := models4datatug.NewSharedLinkedProjectRecord(string(projectRef.SpaceID), projectRef.ItemRef.ItemID)
	contactKeyRecord, _ := models4datatug.NewProjectContactLinkageRecord(contactRef)
	contactValue := new(projectContactFixture)
	contactRecord := record.NewRecordWithData(contactKeyRecord.Key(), contactValue)
	if err := db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		if err := tx.Get(ctx, projectRecord); err != nil {
			return err
		}
		if err := tx.Get(ctx, contactRecord); err != nil {
			return err
		}
		projectCommand := contract4linkage.RelationshipItemRolesCommand{
			ItemRef: contactRef.ItemRef, Add: &contract4linkage.RolesCommand{RolesOfItem: []string{role}},
		}
		contactCommand := contract4linkage.RelationshipItemRolesCommand{
			ItemRef: projectRef.ItemRef, Add: &contract4linkage.RolesCommand{RolesToItem: []string{role}},
		}
		if _, err := project.ApplyDirectedRelationshipAndID(sharedTestTime, "linker", projectRef.SpaceID, projectCommand); err != nil {
			return err
		}
		if _, err := contactValue.ApplyDirectedRelationshipAndID(sharedTestTime, "linker", contactRef.SpaceID, contactCommand); err != nil {
			return err
		}
		if err := tx.Set(ctx, projectRecord); err != nil {
			return err
		}
		return tx.Set(ctx, contactRecord)
	}); err != nil {
		t.Fatal(err)
	}
}

type lifecycleScriptedRecordsReader struct {
	rows     []record.Record
	nextErr  error
	closeErr error
	closed   bool
}

func (r *lifecycleScriptedRecordsReader) Cursor() (string, error) { return "", nil }
func (r *lifecycleScriptedRecordsReader) Close() error {
	r.closed = true
	return r.closeErr
}
func (r *lifecycleScriptedRecordsReader) Next() (record.Record, error) {
	if r.nextErr != nil {
		return nil, r.nextErr
	}
	if len(r.rows) == 0 {
		return nil, io.EOF
	}
	row := r.rows[0]
	r.rows = r.rows[1:]
	return row, nil
}

func TestReadLinkedProjectAdmissionForModeGetError(t *testing.T) {
	boom := errors.New("admission get boom")
	tx := &otherGuardFaultTx{onGet: func(*record.Key) error { return boom }}
	ref := contract4linkage.RelationshipEntityRef{
		SpaceID: coretypes.SpaceID("space-1"),
		ItemRef: coretypes.ItemRef{ExtID: "datatug", Collection: "projects", ItemID: "proj-1"},
	}
	if _, err := readLinkedProjectAdmissionForMode(context.Background(), tx, ref, &models4datatug.SharedLinkedProject{}, "live"); !errors.Is(err, boom) {
		t.Fatalf("readLinkedProjectAdmissionForMode err = %v, want %v", err, boom)
	}
}
