package facade4datatug

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/incidents"
)

func TestResolveCoverageActualRecoveryBytesRejectBrokenObservationChain(t *testing.T) {
	ctx := context.Background()
	s, a, _, request, _, _ := resolveJourneyFixture(t)
	scope := hostedIncidentScope{"actor", a.SpaceID, a.ProjectID, "demo"}
	var capture resolveCapture
	var before, after []byte
	assetAssert.NoError(t, s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		var e error
		capture, before, after, e = s.captureResolve(ctx, tx, scope, request)
		return e
	}))
	for name, statement := range map[string]string{
		"empty workspace":           "DELETE FROM workspace_state",
		"missing latest attempt":    "DELETE FROM attempts WHERE request_id=(SELECT request_id FROM requests WHERE order_id=11045)",
		"null assignment identity":  "UPDATE assignments SET assignment_id=NULL WHERE attempt_id=(SELECT attempt_id FROM latest_attempts WHERE request_id=(SELECT request_id FROM requests WHERE order_id=11045))",
		"unavailable route partner": "UPDATE routes SET partner_id='missing-partner';UPDATE assignments SET partner_id='missing-partner'",
		"missing selected request":  "DELETE FROM requests WHERE order_id=11045",
		"configuration mismatch":    "UPDATE workspace_state SET current_config=99",
		"missing exact receipt":     "DELETE FROM receipts WHERE request_id=(SELECT request_id FROM requests WHERE order_id=11045)",
		"attempt not accepted":      "UPDATE attempts SET state='blocked' WHERE attempt_id=(SELECT attempt_id FROM latest_attempts WHERE request_id=(SELECT request_id FROM requests WHERE order_id=11045))",
		"assignment absent":         "DELETE FROM assignments",
		"wrong partner":             "UPDATE assignments SET partner_id='other'",
		"deduplication mismatch":    "UPDATE assignments SET deduplication_key=assignment_id || ':other'",
		"route absent":              "DELETE FROM routes",
		"disabled partner":          "UPDATE partners SET enabled=0",
		"missing milestones":        "DELETE FROM events WHERE sequence=3",
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "negative.sqlite")
			assetAssert.NoError(t, os.WriteFile(path, after, 0600))
			db, e := sql.Open("sqlite", path)
			assetAssert.NoError(t, e)
			_, e = db.ExecContext(ctx, statement)
			assetAssert.NoError(t, e)
			assetAssert.NoError(t, db.Close())
			blob, e := os.ReadFile(path)
			assetAssert.NoError(t, e)
			meta := capture.Recovery.Receipt.Revision
			meta.Bytes = len(blob)
			meta.SHA256 = shippingHash(blob)
			row, e := readResolveRecovery(ctx, blob, meta, 11045, true)
			if e == nil || !reflect.DeepEqual(row, resolveRecoveryRow{}) {
				t.Fatal("broken source chain exposed recovery row", e)
			}
		})
	}
	meta := capture.Recovery.Receipt.Revision
	malformed := []byte("not a sqlite database")
	meta.Bytes = len(malformed)
	meta.SHA256 = shippingHash(malformed)
	if _, e := readResolveRecovery(ctx, malformed, meta, 11045, true); e == nil {
		t.Fatal("malformed database admitted")
	}
	t.Run("temporary source materialization unavailable", func(t *testing.T) {
		t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "absent"))
		if _, e := readResolveRecovery(ctx, after, capture.Recovery.Receipt.Revision, 11045, true); e == nil {
			t.Fatal("missing temporary directory admitted")
		}
	})
	if _, e := readResolveRecovery(ctx, after, capture.Recovery.Receipt.Revision, 11045, false); e == nil {
		t.Fatal("accepted state treated as pre-replay")
	}
	corrupt := append([]byte(nil), after...)
	corrupt[0] ^= 1
	if _, e := readResolveRecovery(ctx, corrupt, capture.Recovery.Receipt.Revision, 11045, true); e == nil {
		t.Fatal("hash mismatch ignored")
	}
	for name, mutate := range map[string]func(*resolveCapture){
		"wrong selected type": func(c *resolveCapture) {
			c.State.Criterion.Scope.AffectedInputs["order_id"] = apicontract.NewStringValue("11045")
		},
		"invalid saved profile":     func(c *resolveCapture) { c.Run.Results[0].SavedQuery = []byte(`{`) },
		"different column identity": func(c *resolveCapture) { c.Run.Results[0].Result.Recordset.Columns[0].Name = "other" },
	} {
		t.Run(name, func(t *testing.T) {
			c := criterionCoverageClone(t, capture)
			mutate(&c)
			proof, e := prepareResolveProof(ctx, c, before, after, request)
			if e == nil || !reflect.DeepEqual(proof, incidents.ResolutionProof{}) {
				t.Fatal("unsupported proof admitted", e)
			}
		})
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if proof, e := prepareResolveProof(canceled, capture, before, after, request); e == nil || !reflect.DeepEqual(proof, incidents.ResolutionProof{}) {
		t.Fatal("canceled proof admitted")
	}
}
