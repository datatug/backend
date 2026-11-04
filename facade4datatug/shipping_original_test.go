package facade4datatug

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"os"
	"reflect"
	"strconv"
	"testing"
	"time"
)

func shippingOriginalFixture(t *testing.T) (*DetectiveService, models4datatug.ShippingAction, ShippingEvidenceOpenRequest, shippingOriginalFence, []byte) {
	t.Helper()
	ctx := context.Background()
	s, a, request, _, _ := shippingEvidenceFixtureWithCase(t, false)
	bundle, err := loadShippingComponent()
	assetAssert.NoError(t, err)
	for _, q := range bundle.queries {
		if q.ID == "events" {
			shippingSaveTestQuery(t, s, a, q)
		}
	}
	request.QueryID = "shipping/events"
	run, err := s.RunSavedQuery(ctx, "actor", request)
	assetAssert.NoError(t, err)
	e := run.Result.RowEvidence
	if e == nil || len(e.Rows) == 0 {
		t.Fatal("no retained real event")
	}
	selector := apicontract.RowEvidenceSelector{Execution: e.Execution, RecordsetFingerprint: e.RecordsetFingerprint, Scope: e.Scope, Source: e.Source, RowKeyColumn: e.RowKeyColumn, RowKey: e.Rows[0].RowKey, SlotColumn: "evidence_ref"}
	open := ShippingEvidenceOpenRequest{SpaceID: a.SpaceID, ProjectID: a.ProjectID, Environment: "demo", Selector: selector}
	var fence shippingOriginalFence
	var blob []byte
	err = s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		var err error
		fence, blob, err = s.captureShippingOriginalFence(ctx, tx, "actor", open)
		return err
	})
	assetAssert.NoError(t, err)
	return s, a, open, fence, blob
}
func TestShippingOriginalActualChainAndIdentity(t *testing.T) {
	_, _, open, fence, blob := shippingOriginalFixture(t)
	selected, reason, err := shippingOriginalProfile(fence.Snapshot, open.Selector)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, "", reason)
	records, lookup, err := shippingOriginalReadRecords(context.Background(), fence.Snapshot.Pinned.SourcePin, blob, selected, *fence.Snapshot.Inputs["order_id"].Scalar)
	assetAssert.NoError(t, err)
	if len(records) < 4 {
		t.Fatal("missing actual chain")
	}
	assetAssert.Equal(t, "events", records[0].Collection)
	assetAssert.Equal(t, "attempts", records[1].Collection)
	assetAssert.Equal(t, "requests", records[2].Collection)
	assetAssert.Equal(t, "configurations", records[3].Collection)
	artifact, err := shippingOriginalArtifact(fence.Snapshot.Pinned.SourcePin, lookup)
	assetAssert.NoError(t, err)
	raw, err := shippingFixture.ReadFile(shippingFixturePath + artifact.ID)
	assetAssert.NoError(t, err)
	raw = raw[lookup.start:lookup.end]
	assetAssert.NoError(t, shippingOriginalIdentity(raw, lookup))
	var object map[string]any
	assetAssert.NoError(t, json.Unmarshal(raw, &object))
	for _, body := range []string{`[]`, `null`, string(raw) + `{}`, `{"event_id":"wrong","attempt_id":"x","kind":"x","order_id":11045}`, `{"event_id":"x","event_id":"x"}`} {
		if shippingOriginalIdentity([]byte(body), lookup) == nil {
			t.Fatalf("accepted invalid raw %s", body)
		}
	}
	for name, value := range map[string]any{"event_id": "wrong", "attempt_id": "wrong", "kind": "wrong", "order_id": "11045"} {
		prior := object[name]
		object[name] = value
		body, _ := json.Marshal(object)
		if shippingOriginalIdentity(body, lookup) == nil {
			t.Fatal("identity mismatch accepted", name)
		}
		object[name] = prior
	}
	without := fence.Snapshot.Pinned.SourcePin
	without.Revision.Artifacts = nil
	_, err = shippingOriginalArtifact(without, lookup)
	assetAssert.ErrorIs(t, err, errOriginalNotObserved)
	bad := lookup
	bad.end++
	_, err = shippingOriginalArtifact(fence.Snapshot.Pinned.SourcePin, bad)
	assetAssert.ErrorIs(t, err, errOriginalInvalid)
	selected["order_id"] = apicontract.NewIntegerValue("11062")
	records, _, err = shippingOriginalReadRecords(context.Background(), fence.Snapshot.Pinned.SourcePin, blob, selected, *fence.Snapshot.Inputs["order_id"].Scalar)
	if err == nil || records != nil {
		t.Fatal("cross-order proof returned")
	}
}
func TestShippingOriginalCurrentFenceRetainsHistoricalPin(t *testing.T) {
	s, a, open, before, _ := shippingOriginalFixture(t)
	reset := a
	reset.Action = "reset"
	reset.OperationID = "original-reset"
	reset.Expected = &before.Current.Revision.ShippingPointer
	_, err := s.ShippingAction(context.Background(), "actor", reset)
	assetAssert.NoError(t, err)
	var after shippingOriginalFence
	err = s.project.db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
		var err error
		after, _, err = s.captureShippingOriginalFence(ctx, tx, "actor", open)
		return err
	})
	assetAssert.NoError(t, err)
	prepared := ShippingEvidenceOpenResponse{ActorID: "protected-original"}
	returned, err := s.finishShippingOriginalOpen(context.Background(), "actor", open, before, prepared)
	assetAssert.ErrorIs(t, err, ErrDetectiveConflict)
	assetAssert.Equal(t, ShippingEvidenceOpenResponse{}, returned)
	returned, err = s.finishShippingOriginalOpen(context.Background(), "actor", open, after, prepared)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, prepared, returned)
	if reflect.DeepEqual(before.Current, after.Current) {
		t.Fatal("current movement invisible")
	}
	if !reflect.DeepEqual(before.Snapshot, after.Snapshot) {
		t.Fatal("historical proof rewritten by reset")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	selected, _, _ := shippingOriginalProfile(after.Snapshot, open.Selector)
	_, _, err = shippingOriginalReadRecords(ctx, after.Snapshot.Pinned.SourcePin, []byte("invalid"), selected, *after.Snapshot.Inputs["order_id"].Scalar)
	if err == nil {
		t.Fatal("canceled read returned proof")
	}
}

func TestShippingOriginalRejectsProjectedLineageForgery(t *testing.T) {
	_, _, open, fence, blob := shippingOriginalFixture(t)
	selected, _, err := shippingOriginalProfile(fence.Snapshot, open.Selector)
	assetAssert.NoError(t, err)
	for _, field := range []string{"attempt_id", "order_id", "config_revision", "kind", "occurred_at", "clock_domain", "precision_ms", "sequence", "artifact", "artifact_sha256", "byte_start", "byte_end"} {
		t.Run(field, func(t *testing.T) {
			forged := map[string]apicontract.TypedValue{}
			for k, v := range selected {
				forged[k] = v
			}
			value := forged[field]
			if value.Type == apicontract.ValueTypeInteger {
				value.Str = "999999"
			} else {
				value.Str = "foreign"
			}
			forged[field] = value
			records, _, err := shippingOriginalReadRecords(context.Background(), fence.Snapshot.Pinned.SourcePin, blob, forged, *fence.Snapshot.Inputs["order_id"].Scalar)
			if err == nil || records != nil {
				t.Fatal("forged original returned", field)
			}
		})
	}
}
func TestShippingOriginalRawIdentityUsesExactNumbersAndUniqueMembers(t *testing.T) {
	lookup := shippingOriginalLookup{event: "e", attempt: "a", kind: "k", order: "9007199254740993"}
	good := `{"event_id":"e","attempt_id":"a","kind":"k","order_id":9007199254740993,"extra":{"value":1}}` + "\r\n"
	assetAssert.NoError(t, shippingOriginalIdentity([]byte(good), lookup))
	for _, raw := range []string{
		`{"event_id":"e","attempt_id":"a","kind":"k","order_id":9007199254740992}`,
		`{"event_id":"e","attempt_id":"a","kind":"k","order_id":9007199254740993.0}`,
		`{"event_id":"e","attempt_id":"a","kind":"k","order_id":9.007199254740993e15}`,
		`{"event_id":"e","attempt_id":"a","kind":"k","order_id":9007199254740993,"extra":{"value":1,"value":2}}`,
		`{"event_id":"e","attempt_id":"a","kind":"k","order_id":9007199254740993,"extra":[{"x":0,"x":1}]}`,
	} {
		if shippingOriginalIdentity([]byte(raw), lookup) == nil {
			t.Fatal("accepted ambiguous/lossy identity", raw)
		}
	}
}

func TestShippingOriginalFinalFenceRechecksRevocationAndReceipt(t *testing.T) {
	for _, mode := range []string{"publication", "receipt"} {
		t.Run(mode, func(t *testing.T) {
			s, a, open, before, _ := shippingOriginalFixture(t)
			if mode == "publication" {
				_, err := s.PublishShippingSource(context.Background(), "actor", models4datatug.ShippingPublicationRequest{SpaceID: a.SpaceID, ProjectID: a.ProjectID, SourceID: a.SourceID, Environment: "demo", OperationID: "original-revoke", ExpectedRevision: 1, Enabled: false})
				assetAssert.NoError(t, err)
			} else {
				err := s.project.db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
					r, receipt := models4datatug.NewDetectiveReceiptRecord(a.SpaceID, a.ProjectID, before.Snapshot.ActorID, before.Snapshot.Pinned.OperationID)
					if err := tx.Get(ctx, r); err != nil {
						return err
					}
					receipt.CreatedAt = receipt.CreatedAt.Add(time.Second)
					return tx.Set(ctx, r)
				})
				assetAssert.NoError(t, err)
			}
			out, err := s.finishShippingOriginalOpen(context.Background(), "actor", open, before, ShippingEvidenceOpenResponse{ActorID: "protected"})
			if err == nil || !reflect.DeepEqual(out, ShippingEvidenceOpenResponse{}) {
				t.Fatal("prepared payload survived changed admission", err, out)
			}
			if mode == "publication" {
				assetAssert.ErrorIs(t, err, ErrDetectiveUnauthorized)
			} else {
				assetAssert.ErrorIs(t, err, ErrDetectiveConflict)
			}
		})
	}
}

func TestShippingOriginalPublishedReaderPOSTAndColdHistory(t *testing.T) {
	s, a, request, before, _ := shippingOriginalFixture(t)
	attempts := 0
	base := s.project.db
	s.project.db = shippingReaderNoWriteDB{DB: base, attempts: &attempts}
	available, err := s.OpenShippingEvidence(context.Background(), "actor", request)
	assetAssert.NoError(t, err)
	if available.OriginalEvidence == nil || available.OriginalEvidence.Status != "available" || available.OriginalEvidence.Log == nil {
		t.Fatalf("not real available original: %+v", available.OriginalEvidence)
	}
	blockedRequest := request
	kindColumn, keyColumn := -1, -1
	for i, column := range available.Result.Recordset.Columns {
		if column.Name == "kind" {
			kindColumn = i
		}
		if column.Name == "row_key" {
			keyColumn = i
		}
	}
	foundBlocked := false
	for _, row := range available.Result.Recordset.Rows {
		if row[kindColumn] == apicontract.NewStringValue("routing-blocked") {
			blockedRequest.Selector.RowKey = row[keyColumn]
			foundBlocked = true
		}
	}
	if !foundBlocked {
		t.Fatal("no actual blocked event")
	}
	blocked, err := s.OpenShippingEvidence(context.Background(), "actor", blockedRequest)
	assetAssert.NoError(t, err)
	if blocked.OriginalEvidence == nil || blocked.OriginalEvidence.Status != "available" || blocked.OriginalEvidence.Records[0].Fields["kind"] != apicontract.NewStringValue("routing-blocked") {
		t.Fatal("blocked milestone proof missing")
	}
	original := available.OriginalEvidence
	assetAssert.Equal(t, request.Selector, *original.Selection)
	raw, err := base64.StdEncoding.DecodeString(original.Log.RawBase64)
	assetAssert.NoError(t, err)
	file, err := shippingFixture.ReadFile(shippingFixturePath + original.Log.Artifact)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, string(file[original.Log.ByteStart:original.Log.ByteEnd]), string(raw))
	if original.Log.ParseStatus != "parsed" || original.Log.Parser != "jsonl" {
		t.Fatal("reader state", original.Log)
	}
	if attempts != 0 {
		t.Fatal("open attempted mutation")
	}
	s.project.db = base
	reset := a
	reset.Action = "reset"
	reset.OperationID = "original-cold-reset"
	reset.Expected = &before.Current.Revision.ShippingPointer
	_, err = s.ShippingAction(context.Background(), "actor", reset)
	assetAssert.NoError(t, err)
	cold, err := NewDetectiveService(s.project, nil)
	assetAssert.NoError(t, err)
	cold.now = s.now
	assetAssert.NoError(t, cold.ConfigureShippingSQL())
	assetAssert.NoError(t, cold.ConfigureShippingOriginalLogs(testOriginalLogOpener))
	assetAssert.NoError(t, cold.ConfigureIncidents(s.incidentStore, s.incidentStoreID))
	options := s.shippingSessions.options
	options.Detective = cold
	host, err := NewHostedSessionDetectiveService(options)
	assetAssert.NoError(t, err)
	assetAssert.NoError(t, cold.ConfigureShippingSessionContext(host))
	again, err := cold.OpenShippingEvidence(context.Background(), "actor", request)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, original, again.OriginalEvidence)
	assetAssert.Equal(t, available.SourcePin, again.SourcePin)
	// Existing independently admitted held rows remain readable for a profile
	// that cannot establish original lineage; no empty 'available' claim.
	ordinary, _, queryRequest, _, _ := shippingEvidenceFixtureWithCase(t, false)
	run, err := ordinary.RunSavedQuery(context.Background(), "actor", queryRequest)
	assetAssert.NoError(t, err)
	e := run.Result.RowEvidence
	unavailableRequest := ShippingEvidenceOpenRequest{SpaceID: queryRequest.SpaceID, ProjectID: queryRequest.Project, Environment: queryRequest.Environment, Selector: apicontract.RowEvidenceSelector{Execution: e.Execution, RecordsetFingerprint: e.RecordsetFingerprint, Scope: e.Scope, Source: e.Source, RowKeyColumn: e.RowKeyColumn, RowKey: e.Rows[0].RowKey, SlotColumn: "evidence_ref"}}
	unavailable, err := ordinary.OpenShippingEvidence(context.Background(), "actor", unavailableRequest)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, shippingOriginalUnavailable("not-admitted"), unavailable.OriginalEvidence)
	denied, err := s.OpenShippingEvidence(context.Background(), "foreign", request)
	if err == nil || !reflect.DeepEqual(denied, ShippingEvidenceOpenResponse{}) {
		t.Fatal("denied original leaked")
	}
	if output := os.Getenv("DATATUG_ORIGINAL_EVIDENCE_FIXTURES"); output != "" {
		fixture := map[string]any{"availableRequest": request, "availableResponse": available, "blockedRequest": blockedRequest, "blockedResponse": blocked, "unavailableRequest": unavailableRequest, "unavailableResponse": unavailable}
		bytes, err := json.MarshalIndent(fixture, "", "  ")
		assetAssert.NoError(t, err)
		assetAssert.NoError(t, os.WriteFile(output, bytes, 0600))
	}
}

func TestShippingOriginalRecoveryRequiresActualAcceptedReplay(t *testing.T) {
	ctx := context.Background()
	s, a, query, _, _ := shippingEvidenceFixtureWithCase(t, false)
	bundle, err := loadShippingComponent()
	assetAssert.NoError(t, err)
	for _, q := range bundle.queries {
		if q.ID == "events" {
			shippingSaveTestQuery(t, s, a, q)
		}
	}
	query.QueryID = "shipping/events"
	meta, _, err := s.ReadShippingRevision(ctx, "actor", a.SpaceID, a.ProjectID, a.SourceID, nil)
	assetAssert.NoError(t, err)
	correction := a
	correction.Action = "correct"
	correction.OperationID = "original-correct"
	correction.Expected = &meta.ShippingPointer
	corrected, err := s.ShippingAction(ctx, "actor", correction)
	assetAssert.NoError(t, err)
	replay := correction
	replay.Action = "replay"
	replay.OperationID = "original-replay"
	replay.OrderID = 11045
	replay.Expected = &corrected.Current
	recovered, err := s.ShippingAction(ctx, "actor", replay)
	assetAssert.NoError(t, err)
	query.OperationID = "original-recovery-events"
	run, err := s.RunSavedQuery(ctx, "actor", query)
	assetAssert.NoError(t, err)
	e := run.Result.RowEvidence
	found := false
	request := ShippingEvidenceOpenRequest{SpaceID: a.SpaceID, ProjectID: a.ProjectID, Environment: "demo", Selector: apicontract.RowEvidenceSelector{Execution: e.Execution, RecordsetFingerprint: e.RecordsetFingerprint, Scope: e.Scope, Source: e.Source, RowKeyColumn: e.RowKeyColumn, SlotColumn: "evidence_ref"}}
	for _, row := range e.Rows {
		if row.RowKey == apicontract.NewStringValue("attempt-11045-2-e3") {
			request.Selector.RowKey = row.RowKey
			found = true
		}
	}
	if !found {
		t.Fatal("accepted recovery event absent")
	}
	response, err := s.OpenShippingEvidence(ctx, "actor", request)
	assetAssert.NoError(t, err)
	if response.OriginalEvidence == nil || response.OriginalEvidence.Status != "available" || response.OriginalEvidence.Log.Artifact != "logs/recovery-11045.jsonl" {
		t.Fatal("recovery original unavailable", response.OriginalEvidence)
	}
	assetAssert.Equal(t, recovered.Current, response.SourcePin.Revision.ShippingPointer)
	for _, artifact := range response.SourcePin.Revision.Artifacts {
		if artifact.ID == "logs/recovery-11062.jsonl" {
			t.Fatal("unobserved other order artifact admitted")
		}
	}
	// Test the same packaged recovery proof against the actual pre-replay pin:
	// its presence in the binary does not imply retained admission.
	selected := map[string]apicontract.TypedValue{}
	for _, r := range response.OriginalEvidence.Records {
		if r.Collection == "events" {
			selected = r.Fields
		}
	}
	start, _ := strconv.ParseInt(selected["byte_start"].Str, 10, 64)
	end, _ := strconv.ParseInt(selected["byte_end"].Str, 10, 64)
	lookup := shippingOriginalLookup{artifact: models4datatug.ShippingArtifact{ID: selected["artifact"].Str, SHA256: selected["artifact_sha256"].Str}, start: start, end: end, event: selected["event_id"].Str}
	before := response.SourcePin
	before.Revision = corrected.Receipt.Revision
	_, err = shippingOriginalArtifact(before, lookup)
	assetAssert.ErrorIs(t, err, errOriginalNotObserved)
	if output := os.Getenv("DATATUG_ORIGINAL_EVIDENCE_RECOVERY_FIXTURE"); output != "" {
		body, err := json.MarshalIndent(map[string]any{"recoveryRequest": request, "recoveryResponse": response}, "", "  ")
		assetAssert.NoError(t, err)
		assetAssert.NoError(t, os.WriteFile(output, body, 0600))
	}
}
