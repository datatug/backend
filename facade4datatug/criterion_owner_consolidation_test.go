package facade4datatug

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/incidents"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
)

func TestCriterionOwnerDisjointDispatchPreservesOrdinaryDelegation(t *testing.T) {
	for _, raw := range []string{`null`, `{}`, `{"type":null}`, `{"type":"append-message","message":{"body":"ordinary"}}`} {
		var out HostedIncidentAction
		handled, err := DecodeIncidentCriterionAction([]byte(raw), &out)
		if handled || err != nil || !reflect.DeepEqual(out, HostedIncidentAction{}) {
			t.Fatalf("ordinary delegation changed: %s %v %v", raw, handled, err)
		}
	}
	for _, field := range []string{"criterion", "criterionVersion", "evidence", "run", "recovery", "humanNote"} {
		for _, value := range []string{`null`, `{}`} {
			raw := []byte(`{"type":"append-message","` + field + `":` + value + `}`)
			var out HostedIncidentAction
			handled, err := DecodeIncidentCriterionAction(raw, &out)
			if !handled || err == nil || !reflect.DeepEqual(out, HostedIncidentAction{}) {
				t.Fatalf("mixed ordinary arm admitted: %s", raw)
			}
		}
	}
	for _, raw := range []string{`{"type":1}`, `{"type":"append-message","type":"append-message"}`, `{"type":"append-message","message":{"body":"a","body":"b"}}`, `{} {}`, `"text"`} {
		var out HostedIncidentAction
		handled, err := DecodeIncidentCriterionAction([]byte(raw), &out)
		if !handled || err == nil {
			t.Fatalf("malformed/duplicate action delegated: %s", raw)
		}
	}
}

func TestCriterionOwnerRootDetachmentPreservesWireAndCallerIsolation(t *testing.T) {
	scalar := apicontract.NewIntegerValue("11045")
	set := apicontract.TypedValueSet{Values: []apicontract.TypedValue{apicontract.NewStringValue("a"), apicontract.NewStringValue("b")}}
	interval := detective.ValueRange{Type: "range", Start: apicontract.NewIntegerValue("1"), End: apicontract.NewIntegerValue("9")}
	inputs := map[string]detective.InputValue{"scalar": {Scalar: &scalar}, "set": {Set: &set}, "range": {Range: &interval}}
	pin := &models4datatug.ShippingSourcePin{Revision: models4datatug.ShippingRevision{Artifacts: []models4datatug.ShippingArtifact{{ID: "logs/base.jsonl"}}}}
	original := models4datatug.DetectiveRootAcceptance{Inputs: inputs, Source: pin}
	raw, err := json.Marshal(original)
	assetAssert.NoError(t, err)
	var roundtrip models4datatug.DetectiveRootAcceptance
	assetAssert.NoError(t, strictAssetDecode(raw, &roundtrip))
	owned := original
	owned.Inputs = detachRootInputs(inputs)
	owned.Source = detachRootSource(pin)
	detached, err := json.Marshal(owned)
	assetAssert.NoError(t, err)
	if !bytes.Equal(raw, detached) || !reflect.DeepEqual(roundtrip, owned) {
		t.Fatal("explicit ownership changed retained wire")
	}
	scalar = apicontract.NewIntegerValue("11062")
	set.Values[0] = apicontract.NewStringValue("changed")
	interval.Start = apicontract.NewIntegerValue("2")
	delete(inputs, "range")
	pin.Revision.Artifacts[0].ID = "other"
	pin.SourceID = "changed"
	unchanged, err := json.Marshal(owned)
	assetAssert.NoError(t, err)
	if !bytes.Equal(detached, unchanged) {
		t.Fatal("caller mutation changed owned acceptance")
	}
	if detachRootSource(nil) != nil || detachRootInputs(nil) != nil || detachRootInputs(map[string]detective.InputValue{}) == nil {
		t.Fatal("nil/empty ownership semantics changed")
	}
}

func TestCriterionOwnerRealRootRetainsCanonicalWireAndEncodingRefusal(t *testing.T) {
	ctx := context.Background()
	s, a, run, draft := criterionFixture(t)
	first, err := s.IncidentAction(ctx, "actor", draft)
	assetAssert.NoError(t, err)
	_, err = s.IncidentAction(ctx, "actor", criterionFinalizeRequest(draft, first.Event.Seq))
	assetAssert.NoError(t, err)
	_, err = s.Action(ctx, "actor", run)
	assetAssert.NoError(t, err)
	accepted := readCriterionAcceptance(t, s, a, run)
	assetAssert.NoError(t, s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		catalog, e := detective.LoadCatalog(ctx, run.CheckID, "", detectiveCatalogReader{tx: tx, space: a.SpaceID, project: a.ProjectID})
		if e != nil {
			return e
		}
		inputs := criterionCoverageClone(t, accepted.Root.Inputs)
		pin := criterionCoverageClone(t, *accepted.Root.Source)
		root, _, e := s.prepareRootAcceptance(ctx, tx, "actor", run, catalog, accepted.AcceptedQueries, inputs, &pin, accepted.Manifest, nil, accepted.Root.ServerStartedAt)
		assetAssert.NoError(t, e)
		expected, e := json.Marshal(accepted.Root)
		assetAssert.NoError(t, e)
		actual, e := json.Marshal(root)
		assetAssert.NoError(t, e)
		var storedJSON, preparedJSON any
		assetAssert.NoError(t, strictAssetDecode(expected, &storedJSON))
		assetAssert.NoError(t, strictAssetDecode(actual, &preparedJSON))
		if !reflect.DeepEqual(storedJSON, preparedJSON) {
			t.Fatal("actual admitted root wire changed")
		}
		expected = append([]byte(nil), actual...)
		*inputs["order_id"].Scalar = apicontract.NewIntegerValue("11062")
		pin.Revision.Artifacts[0].ID = "mutated"
		actual, e = json.Marshal(root)
		assetAssert.NoError(t, e)
		if !bytes.Equal(expected, actual) {
			t.Fatal("prepared root retains caller references")
		}
		bad := criterionCoverageClone(t, accepted.Root.Inputs)
		bad["order_id"] = detective.InputValue{}
		denied, writes, e := s.prepareRootAcceptance(ctx, tx, "actor", run, catalog, accepted.AcceptedQueries, bad, accepted.Root.Source, accepted.Manifest, nil, accepted.Root.ServerStartedAt)
		if e == nil || denied != nil || writes != nil {
			t.Fatal("invalid input encoded or staged")
		}
		return nil
	}))
}

func TestResolveOwnerRealSQLiteProtocolErrorsReturnNoPartialRow(t *testing.T) {
	ctx := context.Background()
	s, a, _, request, _, _ := resolveJourneyFixture(t)
	var capture resolveCapture
	var before, after []byte
	assetAssert.NoError(t, s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		var e error
		capture, before, after, e = s.captureResolve(ctx, tx, hostedIncidentScope{"actor", a.SpaceID, a.ProjectID, "demo"}, request)
		return e
	}))
	// These are real immutable source bytes from the red -> correction -> replay
	// journey. Only the database/sql driver protocol fails; no source proof is
	// fabricated, and every refused read must discard even its earlier cells.
	queries := []string{"SELECT request_id,message_id", "SELECT current_config", "SELECT count(*) FROM receipts", "SELECT count(*) FROM assignments", "SELECT count(*) FROM attempts", "SELECT attempt_id,attempt_no", "SELECT assignment_id,partner_id", "SELECT count(*) FROM current_routes", "SELECT partner_id FROM current_routes", "SELECT enabled FROM partners", "SELECT count(*) FROM events"}
	invoke := func(t *testing.T, blob []byte, meta models4datatug.ShippingRevision, after bool, fault *shippingSQLFault) (resolveRecoveryRow, error) {
		t.Helper()
		path := filepath.Join(t.TempDir(), "actual.sqlite")
		assetAssert.NoError(t, os.WriteFile(path, blob, 0600))
		db := openShippingSQLite(path)
		defer func() { assetAssert.NoError(t, db.Close()) }()
		native, e := db.Conn(ctx)
		assetAssert.NoError(t, e)
		defer func() { assetAssert.NoError(t, native.Close()) }()
		assetAssert.NoError(t, configureShippingSQLConnection(ctx, native))
		var row resolveRecoveryRow
		var readErr error
		assetAssert.NoError(t, native.Raw(func(raw any) error {
			borrowed := sql.OpenDB(criterionOwnerBorrowedConnector{conn: raw.(driver.Conn), fault: fault})
			defer func() { assetAssert.NoError(t, borrowed.Close()) }()
			conn, e := borrowed.Conn(ctx)
			assetAssert.NoError(t, e)
			defer func() { assetAssert.NoError(t, conn.Close()) }()
			row, readErr = readResolveRecoveryConnection(ctx, conn, meta, 11045, after)
			return nil
		}))
		return row, readErr
	}
	for _, profile := range []struct {
		blob  []byte
		meta  models4datatug.ShippingRevision
		after bool
	}{{before, capture.Predecessor, false}, {after, capture.Recovery.Receipt.Revision, true}} {
		expected, e := readResolveRecovery(ctx, profile.blob, profile.meta, 11045, profile.after)
		assetAssert.NoError(t, e)
		actual, e := invoke(t, profile.blob, profile.meta, profile.after, &shippingSQLFault{})
		assetAssert.NoError(t, e)
		if !reflect.DeepEqual(actual, expected) {
			t.Fatal("extraction changed actual recovery observation")
		}
	}
	for _, query := range queries {
		for _, mode := range []string{"query", "scan", "next"} {
			t.Run(query+"/"+mode, func(t *testing.T) {
				row, e := invoke(t, after, capture.Recovery.Receipt.Revision, true, &shippingSQLFault{match: query, mode: mode})
				if e == nil || !reflect.DeepEqual(row, resolveRecoveryRow{}) {
					t.Fatal("failed protocol leaked partial observation", e)
				}
			})
		}
	}
}

// A synchronous borrow inside native.Raw preserves the actual configured
// driver's ownership. Only query protocol responses are decorated; Close must
// leave the original connection to its owning database/sql handle.
type criterionOwnerBorrowedConnector struct {
	conn  driver.Conn
	fault *shippingSQLFault
}

func (c criterionOwnerBorrowedConnector) Driver() driver.Driver {
	return (shippingConnector{}).Driver()
}
func (c criterionOwnerBorrowedConnector) Connect(context.Context) (driver.Conn, error) {
	return criterionOwnerBorrowedConn{&shippingSQLConn{Conn: c.conn, fault: c.fault}}, nil
}

type criterionOwnerBorrowedConn struct{ *shippingSQLConn }

func (criterionOwnerBorrowedConn) Close() error { return nil }

func TestResolveOwnerCurrentProjectionCannotMoveAcrossProofRead(t *testing.T) {
	for _, mode := range []string{"initial-different", "late-removed", "late-different"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			s, a, _, request, _, _ := resolveJourneyFixture(t)
			scope := hostedIncidentScope{"actor", a.SpaceID, a.ProjectID, "demo"}
			ref, e := incidents.ParseIncidentRef(request.IncidentRef)
			assetAssert.NoError(t, e)
			base := s.project.db
			change := func() {
				assetAssert.NoError(t, base.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
					current, e := s.incidentStore.(*HostedIncidentStore).readProjection(ctx, tx, scope, ref)
					if e != nil {
						return e
					}
					if mode == "late-removed" {
						current.ResolutionCriterion = nil
					} else {
						current.ResolutionCriterion.MaxAgeSeconds++
					}
					r, doc, e := readDetectiveDocument(ctx, tx, a.SpaceID, a.ProjectID, models4datatug.DetectiveIncidentRecordsCollection, ref.IncidentID)
					if e != nil {
						return e
					}
					return writeDetectiveDocument(ctx, tx, r, doc, a.SpaceID, a.ProjectID, models4datatug.DetectiveIncidentRecordsCollection, ref.IncidentID, doc.Revision+1, current, s.now())
				}))
			}
			moving := &sourceOperationMovingDB{DB: base, change: change}
			if mode == "initial-different" {
				change()
			} else {
				s.project.db = moving
			}
			out, e := s.IncidentAction(ctx, "actor", request)
			s.project.db = base
			if e == nil || !reflect.DeepEqual(out, HostedIncidentResponse{}) || (mode != "initial-different" && !moving.fired) {
				t.Fatal("changed current projection admitted Resolve", e)
			}
			current, e := s.ProjectIncident(ctx, "actor", a.SpaceID, a.ProjectID, "demo", request.IncidentRef)
			assetAssert.NoError(t, e)
			if current.Incident.LastSeq != *request.ExpectedSeq || current.Incident.Resolution != nil {
				t.Fatal("refused Resolve appended status/proof")
			}
		})
	}
}

type criterionOwnerReceiptRead struct {
	dal.ReadTransaction
	count   *int
	fail    int
	corrupt bool
}

func (tx criterionOwnerReceiptRead) Get(ctx context.Context, r record.Record) error {
	if e := tx.ReadTransaction.Get(ctx, r); e != nil {
		return e
	}
	if _, ok := r.Data().(*models4datatug.DetectiveReceipt); ok && r.Exists() {
		*tx.count++
		if *tx.count == tx.fail {
			if tx.corrupt {
				r.Data().(*models4datatug.DetectiveReceipt).RequestDigest = "changed-after-owning-open"
				return nil
			}
			return errors.New("retained receipt changed/unavailable")
		}
	}
	return nil
}
func TestResolveOwnerFinalReceiptReadAndExecutedClosureRemainIndependent(t *testing.T) {
	ctx := context.Background()
	s, a, _, request, _, _ := resolveJourneyFixture(t)
	scope := hostedIncidentScope{"actor", a.SpaceID, a.ProjectID, "demo"}
	assetAssert.NoError(t, s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		state, found, e := readCriterionState(ctx, tx, scope, criterionStateID(request.IncidentRef))
		assetAssert.NoError(t, e)
		if !found {
			t.Fatal("missing actual state")
		}
		count := 0
		_, _, _, e = s.resolveRetainedRun(ctx, criterionOwnerReceiptRead{ReadTransaction: tx, count: &count}, scope, state, *request.Run)
		assetAssert.NoError(t, e)
		if count < 2 {
			t.Fatal("expected independent retained opener and final receipt reads")
		}
		finalRead := count
		count = 0
		_, _, _, e = s.resolveRetainedRun(ctx, criterionOwnerReceiptRead{tx, &count, finalRead, false}, scope, state, *request.Run)
		if e == nil || count != finalRead {
			t.Fatal("final receipt inconsistency swallowed", e)
		}
		count = 0
		_, _, _, e = s.resolveRetainedRun(ctx, criterionOwnerReceiptRead{tx, &count, finalRead, true}, scope, state, *request.Run)
		if e == nil || count != finalRead {
			t.Fatal("final receipt digest substitution swallowed", e)
		}
		changed := 0
		_, _, _, e = s.resolveRetainedRun(ctx, resolveCoverageChangingRead{tx, &changed, func(a *models4datatug.DetectiveRunAcceptance) {
			a.Root.Definition.Check.Title = "Another admitted definition"
			canonical, digest, e := sessioncontext.CanonicalDetectiveDefinition(ctx, a.Root.Definition)
			assetAssert.NoError(t, e)
			a.Root.Definition = canonical
			a.Root.DefinitionDigest = digest
		}}, scope, state, *request.Run)
		if changed < 2 || e == nil {
			t.Fatal("valid different admitted closure replaced executed definition", e)
		}
		return nil
	}))
}
