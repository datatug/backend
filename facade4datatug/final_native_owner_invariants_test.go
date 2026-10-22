package facade4datatug

import (
	"context"
	"database/sql"
	"encoding/json"
	"testing"
	"unicode/utf8"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
)

func TestFinalNativeOwnerMappingDigestPreservesExactJSON(t *testing.T) {
	s, a, request := nativeSemanticMappingFixture(t)
	ctx := context.Background()
	_, err := s.AddNativeSemanticMapping(ctx, "actor", request)
	assetAssert.NoError(t, err)
	projection := struct {
		Actor   string
		Request models4datatug.NativeSemanticMappingRequest
	}{"actor", request}
	body, err := json.Marshal(projection)
	assetAssert.NoError(t, err)
	assetAssert.NoError(t, s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		_, doc, e := readDetectiveDocument(ctx, tx, a.SpaceID, a.ProjectID, nativeSemanticReceipts, models4datatug.DetectiveProjectScopeKey("semantic-mapping", "actor", request.OperationID))
		if e != nil {
			return e
		}
		var receipt nativeSemanticReceipt
		if e = strictAssetDecode(doc.Payload, &receipt); e != nil {
			return e
		}
		assetAssert.Equal(t, shippingHash(body), receipt.Digest)
		return nil
	}))
	// These are encoding-contract inputs, not admitted native requests. Preserve
	// Unicode/invalid-UTF8 JSON repair and binding order in the operation intent.
	projection.Actor = "雪/é" + string([]byte{0xff})
	projection.Request.Evidence.Context.Bindings = []models4datatug.ShippingEvidenceBinding{{InputName: "雪", EntryID: "001", RevisionID: "é"}, {InputName: "other", EntryID: "2", RevisionID: "v2"}}
	body, err = json.Marshal(projection)
	assetAssert.NoError(t, err)
	digest, err := semanticDigest(projection)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, shippingHash(body), digest)
	projection.Request.Evidence.Context.Bindings[0], projection.Request.Evidence.Context.Bindings[1] = projection.Request.Evidence.Context.Bindings[1], projection.Request.Evidence.Context.Bindings[0]
	changed, err := semanticDigest(projection)
	assetAssert.NoError(t, err)
	if digest == changed {
		t.Fatal("ordered binding intent collapsed")
	}
}

func TestFinalNativeOwnerSQLiteUTF8NormalizationPrecedesComparisonProof(t *testing.T) {
	ctx := context.Background()
	s, a, request, q := comparisonFixture(t)
	// Direct actual SQLite reader boundary, not a newly admitted query: raw
	// invalid text must serialize to JSON's replacement representation.
	db := openShippingSQLite(":memory:")
	defer func() { _ = db.Close() }()
	var rawText string
	assetAssert.NoError(t, db.QueryRowContext(ctx, "SELECT CAST(X'ff' AS TEXT)").Scan(&rawText))
	if utf8.ValidString(rawText) {
		t.Fatal("SQLite did not return invalid UTF8")
	}
	rows, err := db.QueryContext(ctx, "SELECT CAST(X'ff' AS TEXT) AS n")
	assetAssert.NoError(t, err)
	textQuery := shippingSQLDefinition("SELECT CAST(X'ff' AS TEXT) AS n")
	textQuery.Recordsets[0].Columns[0].Type = "string"
	encoded, err := readShippingSQLRows(rows, models4datatug.ShippingRevision{}, textQuery, HostedSavedQueryExecution{QueryID: "shipping/text"}, s.now())
	assetAssert.NoError(t, err)
	assetAssert.NoError(t, rows.Close())
	var normalized apicontract.Result
	assetAssert.NoError(t, apicontract.DecodeStrict(encoded.ResultJSON, &normalized))
	assetAssert.Equal(t, apicontract.NewStringValue("�"), normalized.Recordset.Rows[0][0])
	assetAssert.Equal(t, shippingHash(encoded.ResultJSON), encoded.Fingerprint)

	run, err := s.RunSavedQuery(ctx, "actor", request)
	assetAssert.NoError(t, err)
	selector := comparisonSelector(t, run.Result, "11045")
	var fence shippingOriginalFence
	var blob []byte
	assetAssert.NoError(t, s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		var e error
		fence, blob, e = s.captureShippingOriginalFence(ctx, tx, "actor", ShippingEvidenceOpenRequest{SpaceID: a.SpaceID, ProjectID: a.ProjectID, Environment: "demo", Selector: selector})
		return e
	}))
	// Negative-only physical corruption at the configured-connection boundary:
	// a raw SQLite identity containing invalid UTF8 must not be granted after its
	// wire identity is normalized. This is not a new retained/public execution.
	pin, changed := originalMutatedSQLite(t, fence.Snapshot.Pinned.SourcePin, blob, "UPDATE events SET event_id=CAST(X'ff' AS TEXT) WHERE event_id=(SELECT event_id FROM events LIMIT 1)")
	args, err := shippingSQLArguments(q.QueryDef, request.Inputs)
	assetAssert.NoError(t, err)
	execution := HostedSavedQueryExecution{QueryID: request.QueryID, Revision: run.QueryRevision, Inputs: request.Inputs, comparison: run.Comparison, shippingManifest: &fence.Snapshot.Pinned.Manifest}
	err = withSemanticSQLite(ctx, changed, pin, func(conn *sql.Conn) error {
		var raw string
		if e := conn.QueryRowContext(ctx, "SELECT event_id FROM events WHERE hex(event_id)='FF'").Scan(&raw); e != nil {
			return e
		}
		if utf8.ValidString(raw) {
			t.Fatal("fixture did not preserve actual invalid SQLite identity")
		}
		out, e := executeShippingSQLConnection(ctx, conn, pin.Revision, q, execution, args, s.now())
		assetAssert.ErrorIs(t, e, ErrDetectiveUnavailable)
		if len(out.ResultJSON) != 0 {
			t.Fatal("wire-normalized identity acquired physical source proof")
		}
		return nil
	})
	assetAssert.NoError(t, err)
}
