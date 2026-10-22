package facade4datatug

import (
	"bytes"
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
)

// These tests decorate only real, previously admitted provider reads. A late
// representation/owner inconsistency is a negative case, never a new grant.
func TestCriterionOriginalResidualLateReceiptEncodingReturnsNoFence(t *testing.T) {
	for _, kind := range []string{"query-acceptance", "check-acceptance", "receipt"} {
		t.Run(kind, func(t *testing.T) {
			ctx := context.Background()
			var s *DetectiveService
			var request ShippingEvidenceOpenRequest
			if kind == "check-acceptance" {
				s, _, _, request = shippingOriginalCheckFixture(t)
			} else {
				s, _, request, _, _ = shippingOriginalFixture(t)
			}
			matches := func(r record.Record) bool {
				switch kind {
				case "query-acceptance":
					_, ok := r.Data().(*models4datatug.DetectiveQueryAcceptance)
					return ok
				case "check-acceptance":
					_, ok := r.Data().(*models4datatug.DetectiveRunAcceptance)
					return ok
				default:
					_, ok := r.Data().(*models4datatug.DetectiveReceipt)
					return ok
				}
			}
			total := 0
			assetAssert.NoError(t, s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
				_, _, e := s.captureShippingOriginalFence(ctx, criterionResidualReadTx{tx, func(r record.Record) error {
					if matches(r) {
						total++
					}
					return nil
				}}, "actor", request)
				return e
			}))
			if total < 2 {
				t.Fatal("fixture did not independently reread admitted private proof", kind, total)
			}
			seen, changed := 0, false
			assetAssert.NoError(t, s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
				wrapped := criterionResidualReadTx{tx, func(r record.Record) error {
					if !matches(r) {
						return nil
					}
					seen++
					if seen != total {
						return nil
					}
					invalidClock := time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)
					switch v := r.Data().(type) {
					case *models4datatug.DetectiveQueryAcceptance:
						v.AcceptedAt = invalidClock
					case *models4datatug.DetectiveRunAcceptance:
						v.LeaseUntil = invalidClock
					case *models4datatug.DetectiveReceipt:
						v.CreatedAt = invalidClock
					}
					changed = true
					return nil
				}}
				out, blob, e := s.captureShippingOriginalFence(ctx, wrapped, "actor", request)
				if !changed || e == nil || blob != nil || !reflect.DeepEqual(out, shippingOriginalFence{}) {
					t.Fatal("late unencodable private proof exposed fence/content", kind, changed, e)
				}
				return nil
			}))
			// The provider fault never changed durable data. A fresh real open still
			// succeeds through all ordinary current-rights and historical proof guards.
			opened, e := s.OpenShippingEvidence(ctx, "actor", request)
			assetAssert.NoError(t, e)
			if opened.OriginalEvidence == nil || opened.OriginalEvidence.Status != "available" {
				t.Fatal("negative read fixture damaged original admission")
			}
		})
	}
}

func TestCriterionOriginalResidualLateNativeOwnerRebindReturnsNoFence(t *testing.T) {
	for _, mode := range []string{"missing", "reconstructed-port-missing"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			s, _, request, _, _ := shippingOriginalFixture(t)
			mount := s.shippingSessions.options.Mounted
			defer func() { s.shippingSessions.options.Mounted = mount }()
			total := 0
			assetAssert.NoError(t, s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
				_, _, e := s.captureShippingOriginalFence(ctx, criterionResidualReadTx{tx, func(r record.Record) error {
					if _, ok := r.Data().(*models4datatug.SharedProjectQuery); ok {
						total++
					}
					return nil
				}}, "actor", request)
				return e
			}))
			if total < 2 {
				t.Fatal("fixture omitted independent current query read", total)
			}
			seen, changed := 0, false
			assetAssert.NoError(t, s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
				wrapped := criterionResidualReadTx{tx, func(r record.Record) error {
					if _, ok := r.Data().(*models4datatug.SharedProjectQuery); !ok {
						return nil
					}
					seen++
					if seen != total {
						return nil
					}
					if mode == "missing" {
						s.shippingSessions.options.Mounted = nil
					} else {
						s.shippingSessions.options.Mounted = &criterionResidualMount{MountedDatabase: mount}
					}
					changed = true
					return nil
				}}
				out, blob, e := s.captureShippingOriginalFence(ctx, wrapped, "actor", request)
				if !changed || e == nil || blob != nil || !reflect.DeepEqual(out, shippingOriginalFence{}) {
					t.Fatal("late missing/rebound native owner exposed fence", mode, changed, e)
				}
				return nil
			}))
		})
	}
}

func TestCriterionOriginalResidualTruncatedActualEntryAndNestedArrayRefuse(t *testing.T) {
	_, _, request, fence, blob := shippingOriginalFixture(t)
	selected, reason, e := shippingOriginalProfile(fence.Snapshot, request.Selector)
	assetAssert.NoError(t, e)
	if reason != "" {
		t.Fatal("actual event profile unavailable", reason)
	}
	_, lookup, e := shippingOriginalReadRecords(context.Background(), fence.Snapshot.Pinned.SourcePin, blob, selected, *fence.Snapshot.Inputs["order_id"].Scalar)
	assetAssert.NoError(t, e)
	artifact, e := shippingOriginalArtifact(fence.Snapshot.Pinned.SourcePin, lookup)
	assetAssert.NoError(t, e)
	raw, e := shippingFixture.ReadFile(shippingFixturePath + artifact.ID)
	assetAssert.NoError(t, e)
	entry := bytes.TrimSpace(raw[lookup.start:lookup.end])
	if len(entry) < 2 || entry[len(entry)-1] != '}' {
		t.Fatal("actual entry is not a complete object")
	}
	// Preserve all actual identity fields and remove only JSON closure. The
	// duplicate-member/identity verifier must refuse truncated framing too.
	objectEOF := append([]byte(nil), entry[:len(entry)-1]...)
	arrayEOF := append(append([]byte(nil), objectEOF...), []byte(`,"unexpected_nested_array":[1`)...)
	for _, raw := range [][]byte{objectEOF, arrayEOF, []byte(`{`), []byte(`[`), []byte(`{"nested":[1]`), []byte(`{"nested":[1`), []byte(`{"nested":[1]]`), []byte(`{"nested":[1}`)} {
		if !errors.Is(shippingOriginalIdentity(raw, lookup), errOriginalInvalid) {
			t.Fatal("truncated actual entry admitted")
		}
	}
}
