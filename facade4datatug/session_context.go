package facade4datatug

import (
	"context"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/backend/template4datatug"
)

// AuthorizeSessionContextProject applies the existing assigned-contact admission
// to private working context. Ending a paid term does not destroy read access.
// Every transport request, including operation recovery, must call this anew.
func (s *SharedProjectService) AuthorizeSessionContextProject(ctx context.Context, actor, spaceID, projectID string) error {
	if s == nil || !validSharedProjectQueryRequest(ctx, actor, spaceID, projectID) || sharedProjectPortAbsent(s.db) {
		return ErrSharedProjectUnauthorized
	}
	return s.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		access, err := s.readSharedProjectQueryAccess(ctx, tx, actor, spaceID, projectID, false)
		if err != nil {
			return err
		}
		if !access.CanRun {
			return ErrSharedProjectUnauthorized
		}
		return nil
	})
}

// SessionContextDemoEnvironments admits only the pinned private demo and its
// currently assigned actor. Ordinary shared projects still require host catalog
// configuration. This fresh transaction is required for every transport request.
func (s *SharedProjectService) SessionContextDemoEnvironments(ctx context.Context, actor, spaceID, projectID string) ([]string, error) {
	if s == nil || !validSharedProjectQueryRequest(ctx, actor, spaceID, projectID) || sharedProjectPortAbsent(s.db) || s.ownerLinks == nil || sharedProjectPortAbsent(s.ownerLinks.contacts) {
		return nil, ErrSharedProjectUnauthorized
	}
	var environments []string
	err := s.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		access, found, err := s.readDemoProjectAccess(ctx, tx, actor, spaceID, projectID, false)
		if err != nil {
			return err
		}
		if !found {
			return nil
		}
		admissionRecord, admission := models4datatug.NewDetectiveDemoAdmissionRecord(spaceID, projectID)
		if err := tx.Get(ctx, admissionRecord); err != nil {
			return err
		}
		if !access.CanRun || admission.TemplateCommit != template4datatug.DemoProjectCommit || len(access.Environments) == 0 {
			return ErrSharedProjectUnauthorized
		}
		seen := make(map[string]bool, len(access.Environments))
		for _, environment := range access.Environments {
			if models4datatug.ValidateSharedProjectIdentifier(environment) != nil || seen[environment] {
				return ErrSharedProjectUnauthorized
			}
			seen[environment] = true
		}
		environments = append([]string(nil), access.Environments...)
		return nil
	})
	return environments, err
}
