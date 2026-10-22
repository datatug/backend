package facade4datatug

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/datatug/backend/models4datatug"
)

func semanticDigest(value any) (string, error) {
	body, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	return shippingHash(body), nil
}

func semanticResponseCapacity(value any) error {
	body, err := json.Marshal(value)
	if err != nil {
		return err
	}
	if len(body) > maxHostedSnapshotBytes {
		return ErrDetectiveCapacity
	}
	return nil
}
func semanticQuote(name string) string { return `"` + strings.ReplaceAll(name, `"`, `""`) + `"` }
func semanticType(declared string) string {
	switch declared {
	case "TEXT":
		return "string"
	case "INTEGER":
		return "integer"
	default:
		return ""
	}
}
func semanticCollection(schema models4datatug.NativeSemanticSchema, name string) (models4datatug.NativeSemanticCollection, bool) {
	for _, c := range schema.Collections {
		if c.Name == name {
			return c, true
		}
	}
	return models4datatug.NativeSemanticCollection{}, false
}
func semanticColumn(collection models4datatug.NativeSemanticCollection, name string) (models4datatug.NativeSemanticColumn, int) {
	for i, c := range collection.Columns {
		if c.Name == name {
			return c, i
		}
	}
	return models4datatug.NativeSemanticColumn{}, -1
}
func withSemanticSQLite(ctx context.Context, blob []byte, pin models4datatug.ShippingSourcePin, work func(*sql.Conn) error) error {
	if !shippingValidRevision(pin.Revision) || len(blob) != pin.Revision.Bytes || shippingHash(blob) != pin.Revision.SHA256 {
		return ErrDetectiveUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, shippingSQLDeadline)
	defer cancel()
	dir, err := os.MkdirTemp("", "datatug-semantic-read-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	return withShippingSQLConnection(ctx, dir, blob, func(conn *sql.Conn) error {
		if err := configureShippingSQLConnection(ctx, conn); err != nil {
			return err
		}
		return work(conn)
	})
}
func inspectSemanticSchema(ctx context.Context, blob []byte, pin models4datatug.ShippingSourcePin) (models4datatug.NativeSemanticSchema, error) {
	out := models4datatug.NativeSemanticSchema{Source: models4datatug.NativeSemanticSource{SourceID: pin.SourceID, Environment: pin.Environment, Generation: pin.Revision.Generation, Revision: pin.Revision.Revision, SHA256: pin.Revision.SHA256, BindingRevision: pin.BindingRevision, SchemaSHA256: pin.Revision.SchemaSHA256}, Collections: []models4datatug.NativeSemanticCollection{}}
	err := withSemanticSQLite(ctx, blob, pin, func(conn *sql.Conn) error {
		var e error
		out.Collections, e = inspectNativeSemanticCollections(ctx, conn)
		return e
	})
	if err != nil {
		return models4datatug.NativeSemanticSchema{}, err
	}
	// Full pin, including publication and immutable metadata, is part of currentness.
	token, err := semanticDigest(struct {
		Version     int
		Pin         models4datatug.ShippingSourcePin
		Collections []models4datatug.NativeSemanticCollection
	}{1, pin, out.Collections})
	if err != nil {
		return models4datatug.NativeSemanticSchema{}, err
	}
	out.SchemaToken = token
	return out, nil
}

// inspectNativeSemanticCollections reads only SQLite-owned schema facts from
// the already configured connection; source proof remains in its caller.
func inspectNativeSemanticCollections(ctx context.Context, conn *sql.Conn) ([]models4datatug.NativeSemanticCollection, error) {
	collections := []models4datatug.NativeSemanticCollection{}
	rows, err := conn.QueryContext(ctx, "SELECT name,type FROM sqlite_master WHERE type IN ('table','view') ORDER BY name")
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var name, kind string
		if err = rows.Scan(&name, &kind); err != nil {
			_ = rows.Close()
			return nil, err
		}
		if shippingSQLTables[name] {
			collections = append(collections, models4datatug.NativeSemanticCollection{Name: name, Kind: kind, Columns: []models4datatug.NativeSemanticColumn{}, ForeignKeys: []models4datatug.NativeSemanticForeignKey{}})
		}
	}
	err = rows.Err()
	_ = rows.Close()
	if err != nil {
		return nil, err
	}
	for i := range collections {
		if err = inspectSemanticCollection(ctx, conn, &collections[i]); err != nil {
			return nil, err
		}
	}
	return collections, nil
}
func inspectSemanticCollection(ctx context.Context, conn *sql.Conn, c *models4datatug.NativeSemanticCollection) error {
	rows, err := conn.QueryContext(ctx, "PRAGMA table_xinfo("+semanticQuote(c.Name)+")")
	if err != nil {
		return err
	}
	keys := map[int]string{}
	for rows.Next() {
		var cid, notNull, pk, hidden int
		var name, kind string
		var defaultValue any
		if err = rows.Scan(&cid, &name, &kind, &notNull, &defaultValue, &pk, &hidden); err != nil {
			_ = rows.Close()
			return err
		}
		if hidden == 0 {
			c.Columns = append(c.Columns, models4datatug.NativeSemanticColumn{Name: name, Type: kind, Nullable: notNull == 0 && pk == 0})
			if pk > 0 {
				keys[pk] = name
			}
		}
	}
	err = rows.Err()
	_ = rows.Close()
	if err != nil {
		return err
	}
	if len(keys) > 0 {
		c.PrimaryKey = &models4datatug.NativeSemanticKey{Columns: []string{}}
		for i := 1; i <= len(keys); i++ {
			name, ok := keys[i]
			if !ok {
				return ErrDetectiveUnavailable
			}
			c.PrimaryKey.Columns = append(c.PrimaryKey.Columns, name)
		}
	}
	rows, err = conn.QueryContext(ctx, "PRAGMA foreign_key_list("+semanticQuote(c.Name)+")")
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	groups := map[int]*models4datatug.NativeSemanticForeignKey{}
	for rows.Next() {
		var id, seq int
		var target, from, onUpdate, onDelete, match string
		var to sql.NullString
		if err = rows.Scan(&id, &seq, &target, &from, &to, &onUpdate, &onDelete, &match); err != nil {
			return err
		}
		f := groups[id]
		if f == nil {
			f = &models4datatug.NativeSemanticForeignKey{Collection: target, Columns: []string{}, ReferencedColumns: []string{}}
			groups[id] = f
		}
		if seq != len(f.Columns) {
			return ErrDetectiveUnavailable
		}
		f.Columns = append(f.Columns, from)
		f.ReferencedColumns = append(f.ReferencedColumns, to.String)
	}
	if err = rows.Err(); err != nil {
		return err
	}
	ids := []int{}
	for id := range groups {
		ids = append(ids, id)
	}
	sort.Ints(ids)
	for _, id := range ids {
		c.ForeignKeys = append(c.ForeignKeys, *groups[id])
	}
	if len(c.Columns) == 0 || len(c.Columns) > 128 {
		return fmt.Errorf("%w: unsupported column count", ErrDetectiveCapacity)
	}
	return nil
}
