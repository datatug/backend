package facade4datatug

import (
	"context"
	"database/sql"
	"strconv"
	"strings"

	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/datatug"
)

func semanticOwnedCollection(c models4datatug.NativeSemanticCollection) bool {
	if c.Name != "requests" && c.Name != "current_routes" {
		return false
	}
	column, _ := semanticColumn(c, "order_id")
	return column.Type == "INTEGER"
}
func semanticRowToken(actor string, scope models4datatug.NativeSemanticScope, read nativeSemanticRead, c models4datatug.NativeSemanticCollection, cells []apicontract.TypedValue) (string, error) {
	return semanticDigest(struct {
		Version                            int
		Actor, Space, Project, Environment string
		Pin                                models4datatug.ShippingSourcePin
		SchemaToken, ManifestRef           string
		Collection                         models4datatug.NativeSemanticCollection
		Cells                              []apicontract.TypedValue
	}{1, actor, scope.SpaceID, scope.ProjectID, scope.Environment, read.pin, read.schema.SchemaToken, read.manifest.Ref, c, cells})
}
func semanticReadRows(ctx context.Context, actor string, scope models4datatug.NativeSemanticScope, read nativeSemanticRead, name, column string, value *apicontract.TypedValue) (models4datatug.NativeSemanticRows, error) {
	var zero models4datatug.NativeSemanticRows
	c, ok := semanticCollection(read.schema, name)
	if !ok {
		return zero, ErrDetectiveInvalid
	}
	if !semanticOwnedCollection(c) {
		return zero, ErrDetectiveUnavailable
	}
	names := []string{}
	for _, col := range c.Columns {
		if semanticType(col.Type) == "" {
			return zero, ErrDetectiveUnavailable
		}
		names = append(names, semanticQuote(col.Name))
	}
	order := read.inputs["order_id"].Scalar
	if order == nil || order.Type != "integer" {
		return zero, ErrDetectiveInvalid
	}
	args, err := shippingSQLArguments(semanticOrderQuery(), read.inputs)
	if err != nil {
		return zero, err
	}
	var query strings.Builder
	query.WriteString("SELECT ")
	query.WriteString(strings.Join(names, ","))
	query.WriteString(" FROM ")
	query.WriteString(semanticQuote(name))
	query.WriteString(" WHERE ")
	query.WriteString(semanticQuote("order_id"))
	query.WriteString("=@order_id")
	if value != nil {
		col, _ := semanticColumn(c, column)
		if semanticType(col.Type) != string(value.Type) || value.Validate() != nil {
			return zero, ErrDetectiveInvalid
		}
		query.WriteString(" AND ")
		query.WriteString(semanticQuote(column))
		query.WriteString("=@selected_value")
		switch value.Type {
		case "string":
			args = append(args, sql.Named("selected_value", value.Str))
		case "integer":
			n, e := semanticInteger(value.Str)
			if e != nil {
				return zero, e
			}
			args = append(args, sql.Named("selected_value", n))
		} // The preceding semanticType equality admits only string or integer.
	}
	query.WriteString(" LIMIT 1001")
	var out models4datatug.NativeSemanticRows
	err = withSemanticSQLite(ctx, read.blob, read.pin, func(conn *sql.Conn) error {
		var e error
		out, e = readNativeSemanticRows(ctx, conn, actor, scope, read, c, query.String(), args)
		return e
	})
	if err != nil {
		return zero, err
	}
	return out, nil
}

// readNativeSemanticRows owns the typed scan on the already admitted SQLite
// connection. Connection/pin admission remains in semanticReadRows.
func readNativeSemanticRows(ctx context.Context, conn *sql.Conn, actor string, scope models4datatug.NativeSemanticScope, read nativeSemanticRead, c models4datatug.NativeSemanticCollection, query string, args []any) (models4datatug.NativeSemanticRows, error) {
	out := models4datatug.NativeSemanticRows{SchemaToken: read.schema.SchemaToken, Collection: c.Name, Columns: c.Columns, Rows: []models4datatug.NativeSemanticRow{}}
	rows, e := conn.QueryContext(ctx, query, args...)
	if e != nil {
		return models4datatug.NativeSemanticRows{}, e
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		if len(out.Rows) >= shippingSQLMaxRows {
			return models4datatug.NativeSemanticRows{}, ErrDetectiveCapacity
		}
		raw := make([]any, len(c.Columns))
		dest := make([]any, len(raw))
		for i := range raw {
			dest[i] = &raw[i]
		}
		if e = rows.Scan(dest...); e != nil {
			return models4datatug.NativeSemanticRows{}, e
		}
		cells := make([]apicontract.TypedValue, len(raw))
		for i, v := range raw {
			cells[i], e = shippingSQLCell(v, semanticType(c.Columns[i].Type))
			if e != nil {
				return models4datatug.NativeSemanticRows{}, e
			}
		}
		token, e := semanticRowToken(actor, scope, read, c, cells)
		if e != nil {
			return models4datatug.NativeSemanticRows{}, e
		}
		out.Rows = append(out.Rows, models4datatug.NativeSemanticRow{RowToken: token, Cells: cells})
		out, e = boundedJSONValue(out, maxHostedSnapshotBytes, ErrDetectiveCapacity)
		if e != nil {
			return models4datatug.NativeSemanticRows{}, e
		}
	}
	if err := rows.Err(); err != nil {
		return models4datatug.NativeSemanticRows{}, err
	}
	return out, nil
}

func (s *DetectiveService) BrowseNativeSemantic(ctx context.Context, actor string, request models4datatug.NativeSemanticBrowseRequest) (models4datatug.NativeSemanticRows, error) {
	read, err := s.prepareNativeSemantic(ctx, actor, request.NativeSemanticScope, request.SchemaToken)
	if err != nil {
		return models4datatug.NativeSemanticRows{}, err
	}
	rows, err := semanticReadRows(ctx, actor, request.NativeSemanticScope, read, request.Collection, "", nil)
	if err != nil {
		return models4datatug.NativeSemanticRows{}, err
	}
	if err = s.finishNativeSemantic(ctx, actor, request.NativeSemanticScope, read); err != nil {
		return models4datatug.NativeSemanticRows{}, err
	}
	return rows, nil
}
func semanticSelect(ctx context.Context, actor string, scope models4datatug.NativeSemanticScope, read nativeSemanticRead, selection models4datatug.NativeSemanticSelection) (models4datatug.NativeSemanticColumn, apicontract.TypedValue, error) {
	var zero apicontract.TypedValue
	if selection.SchemaToken != read.schema.SchemaToken || len(selection.RowToken) != 64 {
		return models4datatug.NativeSemanticColumn{}, zero, ErrDetectiveInvalid
	}
	rows, err := semanticReadRows(ctx, actor, scope, read, selection.Collection, "", nil)
	if err != nil {
		return models4datatug.NativeSemanticColumn{}, zero, err
	}
	// The row owner already admitted this collection and returned its exact
	// immutable schema columns. Return the selected column projection directly.
	column, index := semanticColumn(models4datatug.NativeSemanticCollection{Columns: rows.Columns}, selection.Column)
	if index < 0 {
		return column, zero, ErrDetectiveInvalid
	}
	matches := 0
	for _, row := range rows.Rows {
		if row.RowToken == selection.RowToken {
			matches++
			zero = row.Cells[index]
		}
	}
	if matches != 1 || zero.Type == apicontract.ValueTypeNull {
		return column, apicontract.TypedValue{}, ErrDetectiveInvalid
	}
	return column, zero, nil
}
func semanticInteger(value string) (int64, error) {
	n, err := strconv.ParseInt(value, 10, 64)
	if err != nil {
		return 0, ErrDetectiveInvalid
	}
	return n, nil
}
func semanticOrderQuery() datatug.QueryDef {
	return datatug.QueryDef{Parameters: datatug.Parameters{{ID: "order_id", Type: "integer", IsRequired: true}}}
}
