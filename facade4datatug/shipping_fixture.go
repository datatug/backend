package facade4datatug

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"database/sql/driver"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/datatug/backend/models4datatug"
	"modernc.org/sqlite" // Real SQLite application bytes, never a JSON database.
)

//go:embed shippingfixture/38a51dda/* shippingfixture/38a51dda/logs/*
var shippingFixture embed.FS

const shippingFixturePath = "shippingfixture/38a51dda/"
const shippingManifestHash = "fd9c22c47ea5ab589e4e0b00a6bb2b86de6046a678d078684f7feb8422878ab1"

const shippingSchemaHash = "df7cbb329274eb7b9365c6215ee5083359a43b9ae6f0ee6b3c5f61ef748bedd5"

type shippingManifest struct {
	Logs []struct {
		Path    string `json:"path"`
		SHA256  string `json:"sha256"`
		Bytes   int64  `json:"bytes"`
		Entries map[string]struct {
			Artifact       string `json:"artifact"`
			ByteStart      int64  `json:"byte_start"`
			ByteEnd        int64  `json:"byte_end"`
			ArtifactSHA256 string `json:"artifact_sha256"`
		} `json:"entries"`
	} `json:"logs"`
}

type shippingConnector struct{ path string }

func (c shippingConnector) Connect(context.Context) (driver.Conn, error) {
	return (&sqlite.Driver{}).Open(c.path)
}
func (c shippingConnector) Driver() driver.Driver { return &sqlite.Driver{} }
func openShippingSQLite(path string) *sql.DB      { return sql.OpenDB(shippingConnector{path: path}) }

func loadShippingFixture(source fs.FS) ([]byte, []byte, shippingManifest, error) {
	var manifest shippingManifest
	base, err := fs.ReadFile(source, shippingFixturePath+"base.sqlite")
	if err != nil || shippingHash(base) != models4datatug.ShippingBaseSHA256 {
		return nil, nil, manifest, ErrDetectiveUnavailable
	}
	schema, err := readShippingSchemaResource(source, ErrDetectiveUnavailable)
	if err != nil {
		return nil, nil, manifest, err
	}
	manifestBytes, err := fs.ReadFile(source, shippingFixturePath+"manifest.json")
	if err != nil || shippingHash(manifestBytes) != shippingManifestHash || json.Unmarshal(manifestBytes, &manifest) != nil || len(manifest.Logs) != 3 {
		return nil, nil, manifest, ErrDetectiveUnavailable
	}
	for _, artifact := range manifest.Logs {
		b, e := fs.ReadFile(source, shippingFixturePath+artifact.Path)
		if e != nil || int64(len(b)) != artifact.Bytes || shippingHash(b) != artifact.SHA256 {
			return nil, nil, manifest, ErrDetectiveUnavailable
		}
	}

	return base, schema, manifest, nil
}

// readShippingSchemaResource reads the fixed server-owned schema and verifies
// its compiled digest; callers retain their established resource error identity.
func readShippingSchemaResource(source fs.FS, resourceError error) ([]byte, error) {
	schema, err := fs.ReadFile(source, shippingFixturePath+"schema.sql")
	if err != nil || shippingHash(schema) != shippingSchemaHash {
		return nil, resourceError
	}
	return schema, nil
}

// SQL/scan failures propagate unchanged for each caller's existing policy.
func validateShippingSchemaResource(ctx context.Context, db shippingSchemaReader, source fs.FS, resourceError error) error {
	schema, err := readShippingSchemaResource(source, resourceError)
	if err != nil {
		return err
	}
	return shippingValidateSchema(ctx, db, schema)
}

func shippingHash(b []byte) string { sum := sha256.Sum256(b); return hex.EncodeToString(sum[:]) }

// prepareShipping uses only server-packaged operations. It has no network or
// caller-controlled path/SQL input. Closing the connection precedes reading the
// accepted bytes; DELETE journal mode makes no sidecar part of durability.
func prepareShipping(ctx context.Context, prior []byte, generation, action string, order int64) ([]byte, models4datatug.ShippingRevision, bool, error) {
	var meta models4datatug.ShippingRevision
	dir, err := os.MkdirTemp("", "datatug-shipping-")
	if err != nil {
		return nil, meta, false, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	return prepareShippingAt(ctx, dir, shippingFixture, prior, generation, action, order)
}

func prepareShippingAt(ctx context.Context, dir string, source fs.FS, prior []byte, generation, action string, order int64) ([]byte, models4datatug.ShippingRevision, bool, error) {
	var meta models4datatug.ShippingRevision
	base, schema, manifest, err := loadShippingFixture(source)
	if err != nil {
		return nil, meta, false, err
	}
	if action == "initialize" || action == "reset" {
		prior = base
	}
	if len(prior) == 0 || len(prior) > models4datatug.ShippingMaxBytes {
		return nil, meta, false, ErrDetectiveUnavailable
	}
	path := filepath.Join(dir, "application.sqlite")
	if err = os.WriteFile(path, prior, 0600); err != nil {
		return nil, meta, false, err
	}
	db := openShippingSQLite(path)
	meta, err = applyShippingSQLite(ctx, db, schema, manifest, generation, action, order)
	err = errors.Join(err, db.Close())
	if err != nil {
		return nil, meta, false, err
	}
	return readShippingOutput(dir, prior, generation, meta)
}

func applyShippingSQLite(ctx context.Context, db *sql.DB, schema []byte, manifest shippingManifest, generation, action string, order int64) (models4datatug.ShippingRevision, error) {
	var meta models4datatug.ShippingRevision
	var err error
	db.SetMaxOpenConns(1)
	if _, err = db.ExecContext(ctx, "PRAGMA foreign_keys=ON; PRAGMA journal_mode=DELETE"); err != nil {
		return meta, ErrDetectiveUnavailable
	}
	var integrity string
	if err = db.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&integrity); err != nil || integrity != "ok" {
		return meta, ErrDetectiveUnavailable
	}
	if err = shippingValidateSchema(ctx, db, schema); err != nil {
		return meta, err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return meta, err
	}
	defer func() { _ = tx.Rollback() }()
	var oldGeneration string
	if err = tx.QueryRowContext(ctx, "SELECT generation,current_config,business_clock FROM workspace_state").Scan(&oldGeneration, &meta.Configuration, &meta.BusinessClock); err != nil {
		return meta, ErrDetectiveUnavailable
	}
	if action != "initialize" && action != "reset" && oldGeneration != generation {
		return meta, ErrDetectiveUnavailable
	}
	switch action {
	case "initialize", "reset":
		_, err = tx.ExecContext(ctx, "UPDATE workspace_state SET generation=?", generation)
	case "correct":
		_, err = tx.ExecContext(ctx, `INSERT OR IGNORE INTO configurations VALUES(18,'2018-05-20T10:05:00Z');
INSERT OR IGNORE INTO routes VALUES('route-18-2',18,2,'united-package','2018-05-20T10:05:00Z',NULL);
INSERT OR IGNORE INTO routes SELECT route_id||'-18',18,shipper_id,partner_id,valid_from,valid_until FROM routes WHERE revision=17 AND shipper_id<>2;
UPDATE workspace_state SET current_config=18,business_clock='2018-05-20T10:05:00Z'`)
	case "replay":
		err = shippingReplay(ctx, tx, order, manifest)
	}
	if err != nil {
		return meta, err
	}
	if err = tx.QueryRowContext(ctx, "SELECT current_config,business_clock FROM workspace_state").Scan(&meta.Configuration, &meta.BusinessClock); err != nil {
		return meta, err
	}
	for i, artifact := range manifest.Logs {
		var observed int
		if i > 0 {
			if err = tx.QueryRowContext(ctx, "SELECT count(*) FROM attempts WHERE attempt_id=?", fmt.Sprintf("attempt-%d-2", []int64{0, 11045, 11062}[i])).Scan(&observed); err != nil {
				return meta, err
			}
			if observed == 0 {
				continue
			}
		}
		meta.Artifacts = append(meta.Artifacts, models4datatug.ShippingArtifact{ID: artifact.Path, SHA256: artifact.SHA256, Bytes: artifact.Bytes})
	}
	if err = tx.Commit(); err != nil {
		return meta, err
	}
	return meta, nil
}

func readShippingOutput(dir string, prior []byte, generation string, meta models4datatug.ShippingRevision) ([]byte, models4datatug.ShippingRevision, bool, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, meta, false, err
	}
	defer func() { _ = root.Close() }()
	for _, suffix := range []string{"-wal", "-journal"} {
		if _, e := root.Stat("application.sqlite" + suffix); !errors.Is(e, os.ErrNotExist) {
			return nil, meta, false, ErrDetectiveUnavailable
		}
	}
	accepted, err := root.ReadFile("application.sqlite")
	if err != nil {
		return nil, meta, false, err
	}
	if len(accepted) > models4datatug.ShippingMaxBytes {
		return nil, meta, false, ErrDetectiveCapacity
	}
	meta.FixtureCommit = models4datatug.ShippingFixtureCommit
	meta.FixtureSHA256 = models4datatug.ShippingBaseSHA256
	meta.SchemaSHA256 = shippingSchemaHash
	meta.Bytes = len(accepted)
	meta.SHA256 = shippingHash(accepted)
	meta.Generation = generation
	return accepted, meta, shippingHash(prior) == meta.SHA256, nil
}

type shippingSchemaReader interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func shippingValidateSchema(ctx context.Context, db shippingSchemaReader, schema []byte) error {
	reference := openShippingSQLite(":memory:")
	defer func() { _ = reference.Close() }()
	reference.SetMaxOpenConns(1)
	if _, err := reference.ExecContext(ctx, string(schema)); err != nil {
		return err
	}
	read := func(d shippingSchemaReader) (string, error) {
		rows, e := d.QueryContext(ctx, "SELECT type,name,tbl_name,coalesce(sql,'') FROM sqlite_master ORDER BY type,name")
		if e != nil {
			return "", e
		}
		defer func() { _ = rows.Close() }()
		var all string
		for rows.Next() {
			var a, b, c, v string
			if e = rows.Scan(&a, &b, &c, &v); e != nil {
				return "", e
			}
			all += a + "\x00" + b + "\x00" + c + "\x00" + v + "\n"
		}
		return all, rows.Err()
	}
	actual, err := read(db)
	if err != nil {
		return err
	}
	expected, err := read(reference)
	if err != nil {
		return err
	}
	if actual != expected {
		return ErrDetectiveUnavailable
	}
	return nil
}

func shippingReplay(ctx context.Context, tx *sql.Tx, order int64, manifest shippingManifest) error {
	var request string
	if err := tx.QueryRowContext(ctx, "SELECT request_id FROM requests WHERE order_id=?", order).Scan(&request); err != nil {
		return ErrDetectiveInvalid
	}
	var existing string
	err := tx.QueryRowContext(ctx, "SELECT assignment_id FROM assignments WHERE deduplication_key=?", request+":assignment").Scan(&existing)
	if err == nil {
		return nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	rows, err := tx.QueryContext(ctx, "SELECT route_id,partner_id FROM current_routes WHERE order_id=? AND route_id IS NOT NULL", order)
	if err != nil {
		return err
	}
	var route, partner string
	count := 0
	for rows.Next() {
		if err = rows.Scan(&route, &partner); err != nil {
			_ = rows.Close()
			return err
		}
		count++
	}
	err = rows.Err()
	_ = rows.Close()
	if err != nil {
		return err
	}
	var enabled, receipt int
	if count != 1 {
		return ErrDetectiveInvalid
	}
	if err = tx.QueryRowContext(ctx, "SELECT enabled FROM partners WHERE partner_id=?", partner).Scan(&enabled); err != nil {
		return err
	}
	if err = tx.QueryRowContext(ctx, "SELECT count(*) FROM receipts x JOIN requests r ON r.request_id=x.request_id AND r.message_id=x.message_id WHERE r.order_id=?", order).Scan(&receipt); err != nil {
		return err
	}
	if enabled != 1 || receipt == 0 {
		return ErrDetectiveInvalid
	}
	attempt := fmt.Sprintf("attempt-%d-2", order)
	if _, err = tx.ExecContext(ctx, "INSERT INTO attempts VALUES(?,?,2,18,?,?)", attempt, request, "2018-05-20T10:05:00Z", "accepted"); err != nil {
		return err
	}
	for i, kind := range []string{"replay-started", "route-resolved", "assignment-accepted"} {
		id := fmt.Sprintf("%s-e%d", attempt, i+1)
		var found bool
		for _, artifact := range manifest.Logs {
			if ref, ok := artifact.Entries[id]; ok {
				found = true
				_, err = tx.ExecContext(ctx, "INSERT INTO events VALUES(?,?,?,?,?,?,?,?,?,?,?)", id, attempt, i+1, kind, fmt.Sprintf("2018-05-20T10:05:%02dZ", i), "synthetic-shipping-utc", 1000, ref.Artifact, ref.ByteStart, ref.ByteEnd, ref.ArtifactSHA256)
			}
		}
		if !found {
			return ErrDetectiveUnavailable
		}
		if err != nil {
			return err
		}
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO assignments VALUES(?,?,?,?,?)", fmt.Sprintf("assignment-%d", order), attempt, partner, "2018-05-20T10:05:02Z", request+":assignment")
	return err
}
