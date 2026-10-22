package facade4datatug

import (
	"context"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"os"
	"path/filepath"
	"testing"
)

func originalMutatedSQLite(t *testing.T, pin models4datatug.ShippingSourcePin, blob []byte, statement string) (models4datatug.ShippingSourcePin, []byte) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "original.sqlite")
	assetAssert.NoError(t, os.WriteFile(path, blob, 0600))
	db := openShippingSQLite(path)
	_, err := db.ExecContext(context.Background(), statement)
	assetAssert.NoError(t, err)
	assetAssert.NoError(t, db.Close())
	changed, err := os.ReadFile(path)
	assetAssert.NoError(t, err)
	pin.Revision.SHA256 = shippingHash(changed)
	pin.Revision.Bytes = len(changed)
	return pin, changed
}
func TestShippingOriginalActualHistoricalRouteSetAndFailures(t *testing.T) {
	_, _, open, fence, blob := shippingOriginalFixture(t)
	selected, _, err := shippingOriginalProfile(fence.Snapshot, open.Selector)
	assetAssert.NoError(t, err)
	order := *fence.Snapshot.Inputs["order_id"].Scalar
	read := func(pin models4datatug.ShippingSourcePin, b []byte) ([]ShippingOriginalRecord, error) {
		records, _, err := shippingOriginalReadRecords(context.Background(), pin, b, selected, order)
		return records, err
	}
	// The two new candidates are expired/future at the fixture business clock.
	// They still belong to the attempt's actual configuration and must appear.
	pin, b := originalMutatedSQLite(t, fence.Snapshot.Pinned.SourcePin, blob, `INSERT INTO routes SELECT 'expired-original',a.config_revision,r.shipper_id,'partner-original','1900-01-01','1901-01-01' FROM attempts a JOIN requests r USING(request_id) WHERE a.attempt_id='attempt-11045-1'; INSERT INTO partners VALUES('partner-original',0); INSERT INTO routes SELECT 'future-original',a.config_revision,r.shipper_id,'partner-original','2100-01-01',NULL FROM attempts a JOIN requests r USING(request_id) WHERE a.attempt_id='attempt-11045-1';`)
	records, err := read(pin, b)
	assetAssert.NoError(t, err)
	routes := map[string]bool{}
	partners := 0
	for _, r := range records {
		if r.Collection == "routes" {
			routes[r.Key.Str] = true
		}
		if r.Collection == "partners" && r.Key == apicontract.NewStringValue("partner-original") {
			partners++
		}
	}
	if !routes["expired-original"] || !routes["future-original"] || partners != 1 {
		t.Fatal("candidate filter/LIMIT1/partner duplication", routes, partners)
	}
	for _, tc := range []struct {
		name, sql string
		want      error
	}{
		{"missing-attempt", `DELETE FROM attempts WHERE attempt_id='attempt-11045-1'`, errOriginalMissing},
		{"missing-config", `DELETE FROM configurations WHERE revision=17`, errOriginalMissing},
		{"schema-drift", `ALTER TABLE events ADD COLUMN extra TEXT`, errOriginalInvalid},
		{"dangling-partner", `DELETE FROM partners`, errOriginalMissing},
		{"too-many-routes", `WITH RECURSIVE n(v) AS(SELECT 1 UNION ALL SELECT v+1 FROM n WHERE v<17) INSERT INTO routes SELECT 'over-'||v,17,r.shipper_id,'extra-partner','2000-01-01',NULL FROM n CROSS JOIN requests r WHERE r.order_id=11045`, errOriginalLimit},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, b := originalMutatedSQLite(t, fence.Snapshot.Pinned.SourcePin, blob, tc.sql)
			records, err := read(p, b)
			assetAssert.ErrorIs(t, err, tc.want)
			if records != nil {
				t.Fatal("partial record payload")
			}
		})
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	records, _, err = shippingOriginalReadRecords(ctx, fence.Snapshot.Pinned.SourcePin, blob, selected, order)
	if err == nil || records != nil {
		t.Fatal("canceled SQLite read leaked records")
	}
}
