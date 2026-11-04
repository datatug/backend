package facade4datatug

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path"
	"sort"
	"strings"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/backend/template4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/sneat-co/sneat-core-modules/spaceus/contract4spaceus"
	"github.com/sneat-co/sneat-go-core/coretypes"
	"github.com/sneat-co/sneat-go-core/facade"
)

type DetectiveDemoProjectRequest struct {
	SpaceID     string `json:"spaceID,omitempty"`
	OperationID string `json:"operationId"`
}

func (s *DetectiveService) CreateOrResumeDemo(ctx context.Context, actor string, request DetectiveDemoProjectRequest) (models4datatug.SharedProjectRef, error) {
	var zero models4datatug.SharedProjectRef
	if s == nil || s.demoSpace == nil || s.demoAuthority == nil && s.demoActivation == nil || actor == "" || !detectiveID(request.OperationID) || request.SpaceID != "" && models4datatug.ValidateSharedProjectIdentifier(request.SpaceID) != nil {
		return zero, ErrDetectiveInvalid
	}
	personal, err := s.demoSpace.EnsurePersonalSpace(ctx, actor)
	if err != nil || personal.ID == "" || models4datatug.ValidateSharedProjectIdentifier(personal.ID) != nil {
		return zero, ErrDetectiveUnauthorized
	}
	if request.SpaceID != "" && request.SpaceID != personal.ID {
		return zero, ErrDetectiveUnauthorized
	}
	space := personal.ID
	h := sha256.Sum256([]byte("detective-demo/1\x00" + space + "\x00" + actor))
	projectID := "detective-demo-" + hex.EncodeToString(h[:12])
	seed, err := loadAdmittedDemoQueries()
	if err != nil {
		return zero, err
	}
	title := "Detective demo"
	digest := models4datatug.SharedProjectCreateDigest(actor, space, request.OperationID, title)
	binding := SharedProjectCreateBinding{ActorID: actor, SpaceID: space, CommandID: request.OperationID, RequestDigest: digest}
	var prepared PreparedSharedProjectCreate
	var caller facade.ContextWithUser
	if s.demoActivation == nil {
		prepared, err = s.demoAuthority.PrepareSharedProjectCreate(ctx, binding)
		if err != nil || prepared.Binding != binding || prepared.IssuedAt.IsZero() || sharedProjectPortAbsent(prepared.Validator) {
			return zero, ErrDetectiveUnauthorized
		}
	} else {
		var ok bool
		caller, ok = ctx.(facade.ContextWithUser)
		if !ok || sharedProjectPortAbsent(caller.User()) || caller.User().GetUserID() != actor {
			return zero, ErrDetectiveUnauthorized
		}
	}
	observedAt := dal.NormalizeTime(s.now().UTC())
	if observedAt.IsZero() || s.demoActivation == nil && observedAt.Before(dal.NormalizeTime(prepared.IssuedAt)) {
		return zero, ErrDetectiveUnavailable
	}
	result := models4datatug.SharedProjectRef{StoreID: models4datatug.FirestoreStoreID, SpaceID: space, ProjectID: projectID}
	err = s.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		if s.demoActivation == nil {
			if err := prepared.Validator.ValidateSharedProjectCreateInTransaction(txCtx, tx, binding, observedAt); err != nil {
				return keepTxAbort(ErrDetectiveUnauthorized, err)
			}
		} else if err := s.demoOwner.VerifyPersonalOwner(txCtx, sharedProjectReadTransaction{tx}, actor, space); err != nil {
			return keepTxAbort(ErrDetectiveUnauthorized, err)
		}
		receiptRecord, receipt := models4datatug.NewDetectiveDemoCreateReceiptRecord(space, projectID, actor, request.OperationID)
		if err := tx.Get(txCtx, receiptRecord); err != nil && !record.IsNotFound(err) {
			return err
		}
		projectRecord, linked := models4datatug.NewSharedLinkedProjectRecord(space, projectID)
		if err := tx.Get(txCtx, projectRecord); err != nil && !record.IsNotFound(err) {
			return err
		}
		admissionRecord, admission := models4datatug.NewDetectiveDemoAdmissionRecord(space, projectID)
		if err := tx.Get(txCtx, admissionRecord); err != nil && !record.IsNotFound(err) {
			return err
		}
		// A demo seeded from an older template pin is refreshed in place, in this
		// transaction. The refresh writes, so it runs after every read below
		// (Firestore forbids reads after writes); every other gate still requires
		// the stored pin to equal the current template.
		stale := ownedStaleDemo(projectRecord, linked, admissionRecord, admission, actor, space, projectID)
		pinned := stale || admission.TemplateCommit == template4datatug.DemoProjectCommit
		refresh := func() error {
			if !stale {
				return nil
			}
			return refreshDemoTemplate(txCtx, tx, admissionRecord, admission, seed, space, projectID, actor)
		}
		if receiptRecord.Exists() {
			if receipt.Version != 1 || receipt.ActorID != actor || receipt.SpaceID != space || receipt.ProjectID != projectID || receipt.OperationID != request.OperationID || receipt.RequestDigest != digest || !projectRecord.Exists() || !admissionRecord.Exists() || admission.ActorID != actor || !pinned {
				return ErrDetectiveConflict
			}
			if s.demoActivation != nil {
				if _, found, err := s.project.readDemoProjectAccess(txCtx, tx, actor, space, projectID, true); err != nil || !found {
					return keepTxAbort(ErrDetectiveUnauthorized, err)
				}
			}
			return refresh()
		}
		if projectRecord.Exists() {
			if !admissionRecord.Exists() || admission.Version != 1 || admission.ActorID != actor || admission.SpaceID != space || admission.ProjectID != projectID || !pinned || linked.Created == nil || !linked.Created.At.Equal(admission.CreatedAt) {
				return ErrDetectiveConflict
			}
			if s.demoActivation != nil {
				if _, found, err := s.project.readDemoProjectAccess(txCtx, tx, actor, space, projectID, true); err != nil || !found {
					return keepTxAbort(ErrDetectiveUnauthorized, err)
				}
			}
			if err := refresh(); err != nil {
				return err
			}
		} else {
			if admissionRecord.Exists() {
				return ErrDetectiveConflict
			}
			ownerPlan, err := s.project.prepareProjectOwnerLink(txCtx, tx, binding, projectID, observedAt)
			if err != nil {
				return err
			}
			persistBirth, err := s.project.prepareHostedLifecycleBirth(txCtx, tx, space, projectID, observedAt, false)
			if err != nil {
				return err
			}
			if s.demoActivation != nil {
				command := sha256.Sum256([]byte("datatug.detective-demo-activation.v1:" + digest))
				activation := contract4spaceus.ReserveCapabilityRequest{
					SpaceID: coretypes.SpaceID(space), Capability: "datatug", Purpose: "detective-demo-create", Stage: "enable-datatug", CommandID: hex.EncodeToString(command[:]),
				}
				planned, planErr := s.demoActivation.activator.PlanPersonalCapabilityActivationInTransaction(caller, tx, activation, observedAt)
				if planErr != nil || sharedProjectPortAbsent(planned) {
					return keepTxAbort(ErrDetectiveUnauthorized, planErr)
				}
				if err := planned.Apply(txCtx, tx); err != nil {
					return keepTxAbort(ErrDetectiveUnauthorized, err)
				}
			}
			linked.Title, linked.Access, linked.Created = title, models4datatug.AccessProtected, &models4datatug.Created{At: observedAt}
			linked.Storage = models4datatug.FirestoreStoreID
			linked.WithRelatedAndIDs = ownerPlan.graph
			*admission = models4datatug.DetectiveDemoAdmission{Version: 1, SpaceID: space, ProjectID: projectID, ActorID: actor, TemplateCommit: template4datatug.DemoProjectCommit, Environments: []string{"demo"}, CreatedAt: observedAt}
			if err := tx.Insert(txCtx, projectRecord); err != nil {
				return err
			}
			if persistBirth != nil {
				if err := persistBirth(); err != nil {
					return err
				}
			}
			if err := tx.Insert(txCtx, admissionRecord); err != nil {
				return err
			}
			for _, query := range seed {
				query.CreatedAt = observedAt.UTC().Format(time.RFC3339Nano)
				r, item := models4datatug.NewSharedProjectQueryRecord(space, projectID, query.FolderPath, query.ID)
				*item = models4datatug.SharedProjectQuery{Version: 1, SpaceID: space, ProjectID: projectID, FolderPath: query.FolderPath, QueryID: query.ID, Query: query, Revision: models4datatug.SharedProjectQueryRevision(query), UpdatedAt: observedAt}
				if err := tx.Insert(txCtx, r); err != nil {
					return err
				}
			}
			if err := writeDemoDetectiveDefinitions(txCtx, tx, space, projectID, actor, observedAt); err != nil {
				return err
			}
			if err := ownerPlan.writeContact(txCtx, tx); err != nil {
				return err
			}
		}
		*receipt = models4datatug.DetectiveDemoCreateReceipt{Version: 1, ActorID: actor, SpaceID: space, ProjectID: projectID, OperationID: request.OperationID, RequestDigest: digest, CreatedAt: observedAt}
		return tx.Insert(txCtx, receiptRecord)
	})
	if err != nil {
		return zero, err
	}
	return result, nil
}

var demoProjectFiles = template4datatug.DemoProjectFiles

// Only query definitions whose metadata names the pinned public DemoDB OVDB
// origin are admitted. Metadata controls neither the destination URL nor the
// browser's execution authority; the hosted executor pins that separately.
func loadAdmittedDemoQueries() ([]datatug.QueryDefWithFolderPath, error) {
	files, err := demoProjectFiles("datatug")
	if err != nil {
		return nil, ErrDetectiveUnavailable
	}
	var names []string
	for name := range files {
		if strings.HasPrefix(name, "datatug/queries/") && strings.HasSuffix(name, ".query.json") {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	var queries []datatug.QueryDefWithFolderPath
	for _, name := range names {
		var def datatug.QueryDef
		if err := json.Unmarshal(files[name], &def); err != nil {
			return nil, ErrDetectiveUnavailable
		}
		if def.Federation == nil || def.Federation.OVDBBaseURL != "https://demodb.dev/ovdb" || len(def.Targets) != 0 {
			continue
		}
		ext := strings.ToLower(string(def.Type))
		body := strings.TrimSuffix(name, ".json") + "." + ext
		if def.Type == datatug.QueryTypeTugQL {
			_, textExists := files[body]
			_, structuredExists := files[body+".yaml"]
			if textExists && structuredExists {
				return nil, ErrDetectiveUnavailable
			}
			def.StructuredBody = structuredExists
			if structuredExists {
				body += ".yaml"
			}
		}
		content := files[body]
		if len(content) == 0 || len(content) > models4datatug.MaxSharedProjectQueryBytes {
			return nil, ErrDetectiveUnavailable
		}
		def.Text = string(content)
		folder := strings.TrimPrefix(path.Dir(name), "datatug/queries/")
		if folder == "." || folder == "datatug/queries" {
			folder = "~"
		}
		query := datatug.QueryDefWithFolderPath{FolderPath: folder, QueryDef: def}
		if query.Validate() != nil {
			return nil, ErrDetectiveUnavailable
		}
		queries = append(queries, query)
	}
	queries = append(queries, embeddedDemoQueries()...)
	if len(queries) > detectiveCatalogLimit {
		return nil, fmt.Errorf("%w: pinned template has too many admitted public queries", ErrDetectiveUnavailable)
	}
	return queries, nil
}
