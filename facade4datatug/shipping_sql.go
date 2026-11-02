package facade4datatug

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/datatug"
	sqlast "github.com/rqlite/sql"
	"modernc.org/sqlite"
)

// specscore: shipping-sql-evidence
const shippingSQLMaxRows = 1000
const shippingSQLDeadline = 5 * time.Second

var shippingSQLTables = map[string]bool{"workspace_state": true, "requests": true, "publications": true, "receipts": true, "configurations": true, "partners": true, "routes": true, "attempts": true, "events": true, "assignments": true, "latest_attempts": true, "current_routes": true}
var shippingSQLFunctions = map[string]bool{"count": true, "sum": true, "min": true, "max": true, "avg": true, "coalesce": true, "ifnull": true, "nullif": true, "abs": true, "round": true, "length": true, "lower": true, "upper": true, "trim": true, "substr": true, "substring": true, "replace": true, "julianday": true, "typeof": true}

// The visitor rejects unknown node kinds and resolves table names within the
// enclosing SELECT/CTE scope. SQLite driver preparation is not this policy.
type shippingSQLAdmission struct {
	scopes         []map[string]bool
	cteScopes      map[*sqlast.CTE]map[string]bool
	savedCTEScopes []map[string]bool
	aliases        []map[string]string
	declared, used map[string]bool
	nodes, depth   int
}

func (v *shippingSQLAdmission) Visit(n sqlast.Node) (sqlast.Visitor, sqlast.Node, error) {
	v.nodes++
	v.depth++
	if v.nodes > 4096 || v.depth > 64 {
		return nil, n, ErrDetectiveCapacity
	}
	switch x := n.(type) {
	case *sqlast.SelectStatement:
		if !x.Select.IsValid() || x.Values.IsValid() {
			return nil, n, fmt.Errorf("%w: unsupported SELECT shape", ErrDetectiveInvalid)
		}
		scope := map[string]bool{}
		if len(v.scopes) > 0 {
			for k, b := range v.scopes[len(v.scopes)-1] {
				scope[k] = b
			}
		}
		if x.WithClause != nil {
			if x.WithClause.Recursive.IsValid() || len(x.WithClause.CTEs) > 32 {
				return nil, n, ErrDetectiveInvalid
			}
			seen := map[string]bool{}
			for _, cte := range x.WithClause.CTEs {
				name := strings.ToLower(sqlast.IdentName(cte.TableName))
				if name == "" || seen[name] || shippingSQLTables[name] {
					return nil, n, ErrDetectiveInvalid
				}
				seen[name] = true
				delete(scope, name)
			}
			// Each CTE may see earlier CTEs only. SQLite permits recursion even
			// without WITH RECURSIVE; the keyword is not an authority boundary.
			for _, cte := range x.WithClause.CTEs {
				visible := map[string]bool{}
				for name, allowed := range scope {
					visible[name] = allowed
				}
				if v.cteScopes == nil {
					v.cteScopes = map[*sqlast.CTE]map[string]bool{}
				}
				v.cteScopes[cte] = visible
				scope[strings.ToLower(sqlast.IdentName(cte.TableName))] = true
			}
		}
		v.scopes = append(v.scopes, scope)
		aliases := map[string]string{}

		if err := shippingSQLAliases(x.Source, aliases); err != nil {
			return nil, n, err
		}
		v.aliases = append(v.aliases, aliases)
	case *sqlast.CTE:
		last := len(v.scopes) - 1
		v.savedCTEScopes = append(v.savedCTEScopes, v.scopes[last])
		v.scopes[last] = v.cteScopes[x]
	case *sqlast.QualifiedTableName:
		name := strings.ToLower(sqlast.IdentName(x.Name))
		if x.Schema != nil || x.Index != nil || (!shippingSQLTables[name] && (len(v.scopes) == 0 || !v.scopes[len(v.scopes)-1][name])) {
			return nil, n, ErrDetectiveUnauthorized
		}
	case *sqlast.Call:
		if x.Schema != nil || !shippingSQLFunctions[strings.ToLower(sqlast.IdentName(x.Name))] || x.Over != nil {
			return nil, n, ErrDetectiveInvalid
		}
		if strings.EqualFold(sqlast.IdentName(x.Name), "julianday") {
			if len(x.Args) != 1 {
				return nil, n, ErrDetectiveInvalid
			}
			ref, ok := x.Args[0].(*sqlast.QualifiedRef)
			if !ok || ref.Schema != nil || len(v.aliases) == 0 {
				return nil, n, ErrDetectiveInvalid
			}
			table := v.aliases[len(v.aliases)-1][strings.ToLower(sqlast.IdentName(ref.Table))]
			column := strings.ToLower(sqlast.IdentName(ref.Column))
			// Only physical immutable fixture timestamps are admitted. Expressions,
			// CTE output and string parameters could otherwise synthesize SQLite now.
			if (table != "events" || column != "occurred_at") && (table != "attempts" || column != "started_at") {
				return nil, n, ErrDetectiveInvalid
			}
		}
	case *sqlast.BindExpr:
		if len(x.Name) < 2 || x.Name[0] != '@' || !v.declared[x.Name[1:]] {
			return nil, n, ErrDetectiveInvalid
		}
		v.used[x.Name[1:]] = true
	case *sqlast.StringLit:
		if strings.EqualFold(x.Value, "now") || strings.EqualFold(x.Value, "localtime") || strings.EqualFold(x.Value, "utc") {
			return nil, n, ErrDetectiveInvalid
		}
	case *sqlast.Ident, *sqlast.NumberLit, *sqlast.BoolLit, *sqlast.NullLit, *sqlast.Null, *sqlast.UnaryExpr, *sqlast.BinaryExpr, *sqlast.CastExpr, *sqlast.Type, *sqlast.CaseExpr, *sqlast.CaseBlock, *sqlast.Exists, *sqlast.ExprList, *sqlast.Range, *sqlast.QualifiedRef, *sqlast.FilterClause, *sqlast.OrderingTerm, *sqlast.ResultColumn, *sqlast.ParenSource, *sqlast.JoinClause, *sqlast.JoinOperator, *sqlast.OnConstraint, *sqlast.UsingConstraint, *sqlast.WithClause, *sqlast.ParenExpr, sqlast.SelectExpr:
	default:
		return nil, n, fmt.Errorf("%w: unsupported SQL node %T", ErrDetectiveInvalid, n)
	}
	return v, n, nil
}
func (v *shippingSQLAdmission) VisitEnd(n sqlast.Node) (sqlast.Node, error) {
	if _, ok := n.(*sqlast.CTE); ok {
		last := len(v.savedCTEScopes) - 1
		v.scopes[len(v.scopes)-1] = v.savedCTEScopes[last]
		v.savedCTEScopes = v.savedCTEScopes[:last]
	}
	if _, ok := n.(*sqlast.SelectStatement); ok {
		v.scopes = v.scopes[:len(v.scopes)-1]
		v.aliases = v.aliases[:len(v.aliases)-1]
	}
	v.depth--
	return n, nil
}
func admitShippingSQL(q datatug.QueryDef) error {
	if q.Type != datatug.QueryTypeSQL || q.ConnectionID != models4datatug.ShippingSourceID || q.Federation != nil || len(q.Targets) != 0 || len(q.Text) == 0 || len(q.Text) > maxHostedQueryBytes || len(q.Parameters) > 100 || len(q.Recordsets) != 1 || len(q.Recordsets[0].Columns) == 0 || len(q.Recordsets[0].Columns) > 128 {
		return ErrDetectiveInvalid
	}
	// Bound lexer work/nesting before the recursive parser allocates an AST.
	scanner := sqlast.NewScanner(strings.NewReader(q.Text))
	nesting := 0
	for tokens := 0; ; tokens++ {
		_, token, _ := scanner.Scan()
		if token == sqlast.EOF {
			break
		}
		if tokens >= 8192 {
			return ErrDetectiveCapacity
		}
		switch token {
		case sqlast.LP:
			nesting++
			if nesting > 64 {
				return ErrDetectiveCapacity
			}
		case sqlast.RP:
			nesting--
		}
	}
	statements, err := sqlast.NewParser(strings.NewReader(q.Text)).ParseStatements()
	if err != nil || len(statements) != 1 {
		return ErrDetectiveInvalid
	}
	if _, ok := statements[0].(*sqlast.SelectStatement); !ok {
		return ErrDetectiveInvalid
	}
	v := &shippingSQLAdmission{declared: map[string]bool{}, used: map[string]bool{}}
	for _, p := range q.Parameters {
		if !detectiveID(p.ID) || (apicontract.Column{Name: p.ID, Type: p.Type}).Validate() != nil || v.declared[p.ID] || p.Lookup != nil || p.IsMultiValue || p.DefaultValue != nil {
			return ErrDetectiveInvalid
		}
		v.declared[p.ID] = true
	}
	if _, err = sqlast.Walk(v, statements[0]); err != nil {
		return err
	}
	for name := range v.declared {
		if !v.used[name] {
			return ErrDetectiveInvalid
		}
	}
	names := map[string]bool{}
	for _, c := range q.Recordsets[0].Columns {
		if (apicontract.Column{Name: c.Name, Type: c.Type}).Validate() != nil || names[c.Name] {
			return ErrDetectiveInvalid
		}
		names[c.Name] = true
	}
	return nil
}

func shippingSQLArguments(q datatug.QueryDef, inputs map[string]apicontract.TypedValueOrSet) ([]any, error) {
	if err := validateHostedQueryInputs(q, inputs); err != nil {
		return nil, err
	}
	args := make([]any, 0, len(q.Parameters))
	for _, p := range q.Parameters {
		input, ok := inputs[p.ID]
		if !ok || input.Scalar == nil || input.Set != nil {
			return nil, ErrDetectiveInvalid
		}
		value := input.Scalar
		var bound any
		switch value.Type {
		case apicontract.ValueTypeInteger:
			n, e := strconv.ParseInt(value.Str, 10, 64)
			if e != nil {
				return nil, ErrDetectiveInvalid
			}
			bound = n
		case apicontract.ValueTypeString, apicontract.ValueTypeDate, apicontract.ValueTypeDatetime, apicontract.ValueTypeDecimal:
			bound = value.Str
		case apicontract.ValueTypeNumber:
			bound = value.Num
		case apicontract.ValueTypeBoolean:
			bound = value.Bool
		case apicontract.ValueTypeNull:
			bound = nil
		default:
			return nil, ErrDetectiveInvalid
		}
		if value.Validate() != nil {
			return nil, ErrDetectiveInvalid
		}
		args = append(args, sql.Named(p.ID, bound))
	}
	return args, nil
}

// executeShippingSQL accepts closed, hash-verified native bytes only. Private
// temporary files are disposable execution inputs, never durable storage.
func executeShippingSQL(ctx context.Context, bytes []byte, pin models4datatug.ShippingRevision, q datatug.QueryDefWithFolderPath, request HostedSavedQueryExecution, at time.Time) (HostedSavedQueryResult, error) {
	var out HostedSavedQueryResult
	if admitShippingSQL(q.QueryDef) != nil || !shippingValidRevision(pin) || len(bytes) != pin.Bytes || shippingHash(bytes) != pin.SHA256 {
		return out, ErrDetectiveInvalid
	}
	args, err := shippingSQLArguments(q.QueryDef, request.Inputs)
	if err != nil {
		return out, err
	}
	ctx, cancel := context.WithTimeout(ctx, shippingSQLDeadline)
	defer cancel()
	dir, err := os.MkdirTemp("", "datatug-shipping-read-")
	if err != nil {
		return out, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	return executeShippingSQLAt(ctx, dir, bytes, pin, q, request, args, at)
}

// executeShippingSQLAt only receives the server-owned private directory. The
// rooted fixed-name exclusive create also rejects collisions and symlinks.
func executeShippingSQLAt(ctx context.Context, dir string, bytes []byte, pin models4datatug.ShippingRevision, q datatug.QueryDefWithFolderPath, request HostedSavedQueryExecution, args []any, at time.Time) (HostedSavedQueryResult, error) {
	var out HostedSavedQueryResult
	err := withShippingSQLConnection(ctx, dir, bytes, func(conn *sql.Conn) error {
		var err error
		out, err = executeShippingSQLConnection(ctx, conn, pin, q, request, args, at)
		return err
	})
	if err != nil {
		return HostedSavedQueryResult{}, err
	}
	return out, nil
}

// withShippingSQLConnection shares the server-owned rooted readonly lifecycle.
// Callers supply only internal inspected queries, never paths or connections.
func withShippingSQLConnection(ctx context.Context, dir string, bytes []byte, work func(*sql.Conn) error) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	if err := materializeShippingSQL(root, bytes); err != nil {
		return err
	}
	u := url.URL{Scheme: "file", Path: filepath.Join(dir, "application.sqlite"), RawQuery: "mode=ro&immutable=1"}
	db := openShippingSQLite(u.String())
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	return work(conn)
}
func executeShippingSQLConnection(ctx context.Context, conn *sql.Conn, pin models4datatug.ShippingRevision, q datatug.QueryDefWithFolderPath, request HostedSavedQueryExecution, args []any, at time.Time) (HostedSavedQueryResult, error) {
	var out HostedSavedQueryResult
	if err := configureShippingSQLConnection(ctx, conn); err != nil {
		return out, err
	}
	if request.dispatch != nil {
		pinJSON, _ := json.Marshal(pin)
		fingerprint := spaceAccessNativeSourceFingerprint("shipping", request.SpaceID, request.ProjectID, request.Environment, models4datatug.ShippingSourceID, string(pinJSON))
		wire, _ := json.Marshal(struct {
			Text string
			Args []any
		}{Text: q.Text, Args: args})
		if err := request.dispatch.fence(ctx, request, fingerprint, wire); err != nil {
			return out, err
		}
	}
	rows, err := conn.QueryContext(ctx, q.Text, args...)
	if err != nil {
		return out, ErrDetectiveInvalid
	}
	out, err = readShippingSQLRows(rows, pin, q, request, at)
	err = errors.Join(err, rows.Close())
	if err != nil {
		return HostedSavedQueryResult{}, err
	}
	if q.Comparison != nil {
		var result apicontract.Result
		// readShippingSQLRows built and validated this fixed Result before
		// encoding it. Its only populated custom values are validated scalar
		// TypedValues; no dynamic object keys/raw JSON are present. Decode cannot
		// fail, but MUST still run to preserve JSON's UTF-8 string normalization.
		_ = apicontract.DecodeStrict(out.ResultJSON, &result)
		if err := verifyShippingComparisonRows(ctx, conn, q, request, result); err != nil {
			return HostedSavedQueryResult{}, err
		}
	}
	return out, ctx.Err()
}

func materializeShippingSQL(root *os.Root, bytes []byte) error {
	file, err := root.OpenFile("application.sqlite", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	return writeShippingSQLFile(file, bytes)
}
func writeShippingSQLFile(file interface {
	io.Writer
	io.Closer
}, bytes []byte) error {
	written, err := file.Write(bytes)
	if written != len(bytes) && err == nil {
		err = io.ErrShortWrite
	}
	return errors.Join(err, file.Close())
}

// withShippingSQLConfiguration owns the configured read-only continuation.
// The connection is already lifecycle-owned by the caller; configuration must
// succeed before any semantic/original/recovery reader can run.
func withShippingSQLConfiguration(ctx context.Context, conn *sql.Conn, work func(*sql.Conn) error) error {
	if err := configureShippingSQLConnection(ctx, conn); err != nil {
		return err
	}
	return work(conn)
}

func configureShippingSQLConnection(ctx context.Context, conn *sql.Conn) error {
	// Public modernc limits apply before preparing untrusted SQL. Numeric IDs
	// are SQLite's stable SQLITE_LIMIT_* ABI constants.
	for id, limit := range map[int]int{0: 150 << 10, 1: 64 << 10, 2: 128, 3: 64, 4: 32, 5: 100000, 6: 32, 7: 0, 8: 0, 9: 100, 10: 0, 11: 0} {
		if _, err := sqlite.Limit(conn, id, limit); err != nil {
			return err
		}
	}
	if _, err := conn.ExecContext(ctx, "PRAGMA query_only=ON; PRAGMA trusted_schema=OFF"); err != nil {
		return err
	}
	return nil
}
func readShippingSQLRows(rows *sql.Rows, pin models4datatug.ShippingRevision, q datatug.QueryDefWithFolderPath, request HostedSavedQueryExecution, at time.Time) (HostedSavedQueryResult, error) {
	var out HostedSavedQueryResult
	names, err := rows.Columns()
	if err != nil {
		return out, err
	}
	if len(names) != len(q.Recordsets[0].Columns) {
		return out, ErrDetectiveUnavailable
	}
	result := apicontract.Result{Recordset: apicontract.Recordset{Columns: []apicontract.Column{}, Rows: [][]apicontract.TypedValue{}}, Limitations: []apicontract.Limitation{}, BindingsApplied: []apicontract.Binding{}, Provenance: apicontract.Provenance{Source: "datatug-shipping:///" + pin.Generation + "/" + strconv.Itoa(pin.Revision) + "?sha256=" + pin.SHA256, QueryID: request.QueryID, Mode: apicontract.ProvenanceModeLive, ObservedAt: at.UTC().Format(time.RFC3339Nano), ExecutionProfile: apicontract.ExecutionProfileOpaquePrivileged}}
	for i, c := range q.Recordsets[0].Columns {
		if c.Name != names[i] {
			return out, ErrDetectiveUnavailable
		}
		result.Recordset.Columns = append(result.Recordset.Columns, apicontract.Column{Name: c.Name, Type: c.Type})
	}
	for rows.Next() {
		if len(result.Recordset.Rows) >= shippingSQLMaxRows {
			return out, ErrDetectiveCapacity
		}
		raw := make([]any, len(names))
		dest := make([]any, len(names))
		for i := range raw {
			dest[i] = &raw[i]
		}
		if err = rows.Scan(dest...); err != nil {
			return out, err
		}
		row := make([]apicontract.TypedValue, len(names))
		for i, value := range raw {
			row[i], err = shippingSQLCell(value, result.Recordset.Columns[i].Type)
			if err != nil {
				return out, err
			}
		}
		result.Recordset.Rows = append(result.Recordset.Rows, row)
		encoded, e := json.Marshal(result.Recordset)
		if e != nil || len(encoded) > maxHostedSnapshotBytes {
			return out, ErrDetectiveCapacity
		}
	}
	if err = rows.Err(); err != nil {
		return out, err
	}
	if result.Validate() != nil {
		return out, ErrDetectiveUnavailable
	}
	encoded, err := json.Marshal(result)
	if err != nil || len(encoded) > maxHostedSnapshotBytes {
		return out, ErrDetectiveCapacity
	}
	return HostedSavedQueryResult{ResultJSON: encoded, Revision: request.Revision, Fingerprint: shippingHash(encoded)}, nil
}
func shippingSQLCell(raw any, kind string) (apicontract.TypedValue, error) {
	var value apicontract.TypedValue
	if raw == nil {
		return apicontract.TypedValue{Type: apicontract.ValueTypeNull}, nil
	}
	switch kind {
	case "integer":
		n, ok := raw.(int64)
		if !ok {
			return value, ErrDetectiveUnavailable
		}
		value = apicontract.NewIntegerValue(strconv.FormatInt(n, 10))
	case "decimal":
		switch n := raw.(type) {
		case int64:
			value = apicontract.NewDecimalValue(strconv.FormatInt(n, 10))
		case string:
			value = apicontract.NewDecimalValue(n)
		default:
			return value, ErrDetectiveUnavailable
		}
	case "number":
		switch n := raw.(type) {
		case float64:
			if math.IsNaN(n) || math.IsInf(n, 0) {
				return value, ErrDetectiveUnavailable
			}
			value = apicontract.NewNumberValue(n)
		case int64:
			if n > 9007199254740991 || n < -9007199254740991 {
				return value, ErrDetectiveUnavailable
			}
			value = apicontract.NewNumberValue(float64(n))
		default:
			return value, ErrDetectiveUnavailable
		}
	case "boolean":
		n, ok := raw.(int64)
		if !ok || (n != 0 && n != 1) {
			return value, ErrDetectiveUnavailable
		}
		value = apicontract.NewBooleanValue(n == 1)
	case "string", "date", "datetime":
		s, ok := raw.(string)
		if !ok {
			return value, ErrDetectiveUnavailable
		}
		switch kind {
		case "date":
			value = apicontract.NewDateValue(s)
		case "datetime":
			value = apicontract.NewDatetimeValue(s)
		default:
			value = apicontract.NewStringValue(s)
		}
	default:
		return value, fmt.Errorf("%w: unsupported SQL column", ErrDetectiveInvalid)
	}
	return value, value.Validate()
}

func shippingSQLAliases(source sqlast.Source, aliases map[string]string) error {
	switch x := source.(type) {
	case nil:
		return nil
	case *sqlast.QualifiedTableName:
		name := strings.ToLower(x.TableName())
		table := strings.ToLower(sqlast.IdentName(x.Name))
		if _, exists := aliases[name]; exists {
			return ErrDetectiveInvalid
		}
		aliases[name] = table
		return nil
	case *sqlast.JoinClause:
		if err := shippingSQLAliases(x.X, aliases); err != nil {
			return err
		}
		return shippingSQLAliases(x.Y, aliases)
	case *sqlast.ParenSource:
		if x.Alias != nil {
			aliases[strings.ToLower(sqlast.IdentName(x.Alias))] = "subquery"
			return nil
		}
		return shippingSQLAliases(x.X, aliases)
	case *sqlast.SelectStatement:
		return nil
	default:
		return ErrDetectiveInvalid
	}
}
