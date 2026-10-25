package facade4datatug

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/detective"
)

// Summary records deliberately do not use retained execution receipts or runs.
type checkSummaryReceipt struct {
	SummaryID string    `json:"summaryId" firestore:"summaryId"`
	Digest    string    `json:"digest" firestore:"digest"`
	CreatedAt time.Time `json:"createdAt" firestore:"createdAt"`
	ExpiresAt time.Time `json:"expiresAt" firestore:"expiresAt"`
}

type checkSummaryQuota struct {
	Count     int       `json:"count" firestore:"count"`
	ExpiresAt time.Time `json:"expiresAt" firestore:"expiresAt"`
}

func checkSummaryReceiptID(actor, operation string) string {
	return models4datatug.DetectiveProjectScopeKey("check-summary/v1", actor, operation)
}

func (s *DetectiveService) checkSummaryAccess(ctx context.Context, tx dal.ReadTransaction, actor, space, project, environment string, checks []models4datatug.ReportedCheckResult, write bool) error {
	access, err := s.detectiveAccess(ctx, tx, actor, space, project, write)
	if err != nil {
		// Missing and inaccessible scopes have the same public denial. A raw
		// storage not-found must not disclose project existence through status.
		if record.IsNotFound(err) {
			return ErrDetectiveUnauthorized
		}
		return err
	}
	if !shippingEnvironment(access, environment) {
		return ErrDetectiveUnauthorized
	}
	seen := make(map[string]bool, len(checks))
	for _, entry := range checks {
		if seen[entry.CheckID] {
			continue
		}
		seen[entry.CheckID] = true
		var check detective.Check
		if err = readDetectiveTyped(ctx, tx, space, project, models4datatug.DetectiveChecksCollection, entry.CheckID, &check); err != nil || check.ID != entry.CheckID || check.Version < 1 || write && int64(check.Version) != entry.CheckVersion {
			return ErrDetectiveUnauthorized
		}
	}
	return nil
}

func (s *DetectiveService) readCheckSummary(ctx context.Context, tx dal.ReadTransaction, space, project, environment, id string, now time.Time) (models4datatug.CheckSummary, error) {
	var out models4datatug.CheckSummary
	r, err := shippingGet(ctx, tx, models4datatug.NewDetectiveDocumentKey(space, project, models4datatug.CheckSummariesCollection, id), &out)
	if err != nil {
		return models4datatug.CheckSummary{}, err
	}
	if !r.Exists() || out.Validate(space, project, environment, id, now) != nil {
		return models4datatug.CheckSummary{}, ErrDetectiveUnauthorized
	}
	return out, nil
}

func (s *DetectiveService) ReportCheckSummary(ctx context.Context, actor string, request models4datatug.CheckSummaryRequest) (models4datatug.CheckSummary, error) {
	var out models4datatug.CheckSummary
	if err := shippingScope(s, actor, request.SpaceID, request.Project, models4datatug.ShippingSourceID); err != nil {
		return out, err
	}
	now := s.now().UTC()
	if request.Validate(now) != nil {
		return out, ErrDetectiveInvalid
	}
	request.ExecutedAt = request.ExecutedAt.UTC()
	body, _ := json.Marshal(request) // Validated times and a closed, scalar DTO.
	digestBytes := sha256.Sum256(body)
	digest := hex.EncodeToString(digestBytes[:])
	// Generate before entering a transaction, whose callback may be retried.
	random := make([]byte, 32)
	if _, err := io.ReadFull(rand.Reader, random); err != nil {
		return out, ErrDetectiveUnavailable
	}
	id := base64.RawURLEncoding.EncodeToString(random)
	err := s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		space, project := request.SpaceID, request.Project
		if err := s.checkSummaryAccess(ctx, tx, actor, space, project, request.Environment, request.Checks, true); err != nil {
			return err
		}
		var receipt checkSummaryReceipt
		rr, err := shippingGet(ctx, tx, models4datatug.NewDetectiveDocumentKey(space, project, models4datatug.CheckSummaryReceiptsCollection, checkSummaryReceiptID(actor, request.OperationID)), &receipt)
		if err != nil {
			return err
		}
		if rr.Exists() {
			if receipt.Digest != digest {
				return ErrDetectiveConflict
			}
			if !now.Before(receipt.ExpiresAt) || !receipt.ExpiresAt.Equal(receipt.CreatedAt.Add(models4datatug.CheckSummaryRetention)) {
				return ErrDetectiveUnauthorized
			}
			out, err = s.readCheckSummary(ctx, tx, space, project, request.Environment, receipt.SummaryID, now)
			if err == nil && !out.CreatedAt.Equal(receipt.CreatedAt) {
				return ErrDetectiveUnavailable
			}
			return err
		}
		var quota checkSummaryQuota
		qr, err := shippingGet(ctx, tx, models4datatug.NewDetectiveDocumentKey(space, project, models4datatug.CheckSummaryQuotaCollection, now.Format("2006-01-02")), &quota)
		if err != nil {
			return err
		}
		if qr.Exists() && (quota.Count < 1 || quota.Count > 100 || !quota.ExpiresAt.Equal(now.Truncate(24*time.Hour).Add(models4datatug.CheckSummaryRetention))) {
			return ErrDetectiveUnavailable
		}
		if quota.Count >= 100 {
			return ErrDetectiveCapacity
		}
		candidate := models4datatug.CheckSummary{SchemaVersion: request.SchemaVersion, SummaryID: id, SpaceID: space, Project: project, Environment: request.Environment, ExecutedAt: request.ExecutedAt.UTC(), CreatedAt: now, ExpiresAt: now.Add(models4datatug.CheckSummaryRetention), Provenance: "client-reported", Checks: append([]models4datatug.ReportedCheckResult(nil), request.Checks...)}
		receipt = checkSummaryReceipt{SummaryID: id, Digest: digest, CreatedAt: now, ExpiresAt: candidate.ExpiresAt}
		quota.Count++
		quota.ExpiresAt = now.Truncate(24 * time.Hour).Add(models4datatug.CheckSummaryRetention)
		// No read is permitted after this first write (Firestore transaction rule).
		if err = tx.Insert(ctx, record.NewRecordWithData(models4datatug.NewDetectiveDocumentKey(space, project, models4datatug.CheckSummariesCollection, id), &candidate)); err != nil {
			return err
		}
		if err = tx.Insert(ctx, rr); err != nil {
			return err
		}
		if err = tx.Set(ctx, qr); err != nil {
			return err
		}
		out = candidate
		return nil
	})
	if err != nil {
		return models4datatug.CheckSummary{}, err
	}
	return out, nil
}

func (s *DetectiveService) ReadCheckSummary(ctx context.Context, actor, space, project, environment, id string) (models4datatug.CheckSummary, error) {
	var out models4datatug.CheckSummary
	if err := shippingScope(s, actor, space, project, models4datatug.ShippingSourceID); err != nil {
		return out, err
	}
	if !detectiveID(environment) || !models4datatug.ValidCheckSummaryID(id) {
		return out, ErrDetectiveInvalid
	}
	err := s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		// Project/environment revocation is checked before any summary metadata.
		if err := s.checkSummaryAccess(ctx, tx, actor, space, project, environment, nil, false); err != nil {
			return err
		}
		current, err := s.readCheckSummary(ctx, tx, space, project, environment, id, s.now().UTC())
		if err != nil {
			return err
		}
		if err = s.checkSummaryAccess(ctx, tx, actor, space, project, environment, current.Checks, false); err != nil {
			return err
		}
		out = current
		return nil
	})
	if err != nil {
		return models4datatug.CheckSummary{}, err
	}
	return out, nil
}

// DeleteExpiredCheckSummaries is an explicit, bounded project-scoped cleanup
// operation. Hosts must verify private rules and configure approved cleanup/TTL
// before enabling uploads; this method installs no job or cloud policy.
func (s *DetectiveService) DeleteExpiredCheckSummaries(ctx context.Context, actor, space, project string, limit int) (int, error) {
	if err := shippingScope(s, actor, space, project, models4datatug.ShippingSourceID); err != nil {
		return 0, err
	}
	if limit < 1 || limit > 100 {
		return 0, ErrDetectiveInvalid
	}
	deleted := 0
	err := s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		if _, err := s.detectiveAccess(ctx, tx, actor, space, project, true); err != nil {
			return err
		}
		keys := make([]*record.Key, 0, limit)
		for _, collection := range []string{models4datatug.CheckSummariesCollection, models4datatug.CheckSummaryReceiptsCollection, models4datatug.CheckSummaryQuotaCollection} {
			if len(keys) == limit {
				break
			}
			parent := models4datatug.NewDetectiveDocumentKey(space, project, collection, "anchor").Parent()
			q := dal.From(dal.NewCollectionRef(collection, "", parent)).NewQuery().Where(dal.WhereField("expiresAt", dal.LessOrEqual, s.now().UTC())).Limit(limit - len(keys)).SelectIntoRecord(func() record.Record {
				return record.NewRecordWithIncompleteKey(collection, reflect.String, new(checkSummaryQuota))
			})
			rows, err := tx.ExecuteQueryToRecordsReader(ctx, q)
			if err != nil {
				return err
			}
			for {
				r, nextErr := rows.Next()
				if errors.Is(nextErr, dal.ErrNoMoreRecords) || errors.Is(nextErr, io.EOF) {
					break
				}
				if nextErr != nil {
					_ = rows.Close()
					return nextErr
				}
				// Validate the adapter's scope and expiry before any delete.
				v, ok := r.Data().(*checkSummaryQuota)
				if !ok || r.Key().Collection() != collection || r.Key().Parent().String() != parent.String() || v.ExpiresAt.IsZero() || v.ExpiresAt.After(s.now().UTC()) || len(keys) >= limit {
					_ = rows.Close()
					return ErrDetectiveUnavailable
				}
				keys = append(keys, r.Key())
			}
			if err = rows.Close(); err != nil {
				return err
			}
		}
		for _, key := range keys {
			if err := tx.Delete(ctx, key); err != nil {
				return err
			}
		}
		deleted = len(keys)
		return nil
	})
	if err != nil {
		return 0, err
	}
	return deleted, nil
}
