// Copyright 2026 Sneat.co
package facade4datatug

import (
	"context"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	m "github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/sneat-core-modules/linkage/contract4linkage"
	"github.com/sneat-co/sneat-ext-contracts/contactus/contract4contactus"
	"github.com/sneat-co/sneat-go-core/coretypes"
)

// GuardAckAuthorityEvent invokes the private durable acknowledgement path.
func GuardAckAuthorityEvent(ctx context.Context, service *SharedProjectService, actor string, project m.TeamProjectRef, event contract4contactus.ContactAuthorityEvent, generation int64, result string) error {
	return service.ackSpaceAuthorityEvent(ctx, actor, project, spaceAuthorityDelivery{Event: event, Generation: generation}, result)
}

// GuardAckAuthorityRefusal invokes the private refusal acknowledgement path.
func GuardAckAuthorityRefusal(ctx context.Context, service *SharedProjectService, actor string, project m.TeamProjectRef, event contract4contactus.ContactAuthorityEvent, generation int64) error {
	return service.ackSpaceAuthorityRefusal(ctx, actor, project, spaceAuthorityDelivery{Event: event, Generation: generation})
}

// GuardRunWithSnapshotContactRolesFault replaces the private snapshot
// contact-role parser only for the duration of run.
func GuardRunWithSnapshotContactRolesFault(t *testing.T, sentinel error, run func() error) error {
	t.Helper()
	original := readProjectContactRolesForSnapshot
	readProjectContactRolesForSnapshot = func(coretypes.SpaceID, contract4linkage.WithRelatedAndIDs, projectRoleCatalog) (projectContactRoles, error) {
		return nil, sentinel
	}
	t.Cleanup(func() { readProjectContactRolesForSnapshot = original })
	return run()
}

type guardContactPortCounter struct {
	CurrentProjectContactPort
	failRef    contract4linkage.RelationshipEntityRef
	occurrence int
	seen       int
	err        error
}

func (c *guardContactPortCounter) ReadCurrentProjectContact(ctx context.Context, tx dal.ReadTransaction, ref contract4linkage.RelationshipEntityRef) (ProjectContactState, error) {
	if ref == c.failRef {
		c.seen++
		if c.seen == c.occurrence {
			return ProjectContactState{}, c.err
		}
	}
	return c.CurrentProjectContactPort.ReadCurrentProjectContact(ctx, tx, ref)
}

// GuardRunWithContactRefFault fails the occurrence-th read of one exact
// contact through the existing real contact port, then restores the service.
func GuardRunWithContactRefFault(t *testing.T, service *SharedProjectService, ref contract4linkage.RelationshipEntityRef, occurrence int, sentinel error, run func() error) error {
	t.Helper()
	if service == nil || service.ownerLinks == nil || service.ownerLinks.contacts == nil {
		t.Fatal("contact fault bridge requires a composed service")
	}
	original := service.ownerLinks.contacts
	counter := &guardContactPortCounter{CurrentProjectContactPort: original, failRef: ref, occurrence: occurrence, err: sentinel}
	service.ownerLinks.contacts = counter
	t.Cleanup(func() { service.ownerLinks.contacts = original })
	return run()
}

// GuardSpaceAccessContactProjection invokes the private projection reader.
func GuardSpaceAccessContactProjection(ctx context.Context, db dal.DB, service *SharedProjectService, actor string, ref contract4linkage.RelationshipEntityRef, project *m.SharedLinkedProject) ([]m.SpaceAccessContact, error) {
	var out []m.SpaceAccessContact
	err := db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		var e error
		out, e = service.spaceAccessContactProjection(ctx, tx, actor, ref, project)
		return e
	})
	return out, err
}

// GuardRunWithQueryWriteVerifyFault replaces the private unmanaged write-service
// check for the duration of run.
func GuardRunWithQueryWriteVerifyFault(t *testing.T, sentinel error, run func() error) error {
	t.Helper()
	original := verifyQueryProjectWriteServiceFn
	verifyQueryProjectWriteServiceFn = func(*SharedProjectService, context.Context, dal.ReadTransaction, sharedProjectQueryAccess, time.Time) error {
		return sentinel
	}
	t.Cleanup(func() { verifyQueryProjectWriteServiceFn = original })
	return run()
}

// GuardRunWithCloudWriteVerifyFault replaces the private cloud write-service
// check for the duration of run.
func GuardRunWithCloudWriteVerifyFault(t *testing.T, sentinel error, run func() error) error {
	t.Helper()
	original := verifyCloudProjectWriteFn
	verifyCloudProjectWriteFn = func(*SharedProjectService, context.Context, dal.ReadTransaction, sharedProjectQueryAccess, time.Time) error {
		return sentinel
	}
	t.Cleanup(func() { verifyCloudProjectWriteFn = original })
	return run()
}
