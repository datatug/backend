package facade4datatug

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/dalgo/tugql"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/datatug"
)

// HostedOVDBExecutor executes admitted, saved structured TugQL against one operator-pinned
// OVDB origin. AllowedSources is an operator-owned database/collection map;
// query federation metadata cannot expand it. A production host must provide
// the public origin and source list it has actually published.
// Stored text-form TugQL is readable but unsupported by this structured-only adapter.
type HostedOVDBExecutor struct {
	Origin         string
	AllowedSources map[string]map[string]bool
	Client         *http.Client
	Now            func() time.Time
}

const (
	maxHostedQueryBytes = 64 << 10
	maxHostedReplyBytes = 4 << 20
	maxHostedRows       = 1000
)

func (e *HostedOVDBExecutor) ExecuteSavedQuery(ctx context.Context, request HostedSavedQueryExecution) (HostedSavedQueryResult, error) {
	var zero HostedSavedQueryResult
	if e == nil || e.Now == nil || len(e.AllowedSources) == 0 || len(request.QueryJSON) == 0 || len(request.QueryJSON) > maxHostedQueryBytes || request.Revision == "" {
		return zero, ErrDetectiveUnavailable
	}
	origin, err := url.Parse(e.Origin)
	if err != nil || origin.Scheme != "https" && origin.Scheme != "http" || origin.User != nil || origin.RawQuery != "" || origin.Fragment != "" || origin.Host == "" {
		return zero, ErrDetectiveUnavailable
	}
	var saved datatug.QueryDefWithFolderPath
	if json.Unmarshal(request.QueryJSON, &saved) != nil || saved.Validate() != nil || saved.Type != datatug.QueryTypeTugQL || !saved.StructuredBody || saved.Federation == nil || saved.Federation.OVDBBaseURL != e.Origin || len(saved.Targets) != 0 || len(saved.Federation.Lookups) != 0 || len(saved.Federation.Tables) == 0 || len(saved.Recordsets) != 1 || len(saved.Recordsets[0].Columns) == 0 {
		return zero, ErrDetectiveInvalid
	}
	parsed, err := tugql.Deserialize([]byte(saved.Text))
	if err != nil || parsed.Limit() < 1 || parsed.Limit() > maxHostedRows || dal.HasSubquery(parsed) {
		return zero, ErrDetectiveInvalid
	}
	declared := make(map[string]bool, len(saved.Federation.Tables))
	for _, table := range saved.Federation.Tables {
		if !e.AllowedSources[table.Database][table.Name] || table.Schema != "" {
			return zero, ErrDetectiveInvalid
		}
		declared[table.Database+"/"+table.Name] = true
	}
	seen := make(map[string]bool)
	if err := admittedOVDBFrom(parsed.From(), declared, seen); err != nil || len(seen) != len(declared) {
		return zero, ErrDetectiveInvalid
	}
	// The public DemoDB worker exposes only per-database TugQL. Cross-database
	// queries require a separately admitted server route, never a guessed URL.
	var database string
	for source := range seen {
		id, _, _ := strings.Cut(source, "/")
		if database != "" && database != id {
			return zero, ErrDetectiveUnavailable
		}
		database = id
	}
	parameters := make(map[string]any, len(request.Inputs))
	for name, input := range request.Inputs {
		if input.Validate() != nil {
			return zero, ErrDetectiveInvalid
		}
		if input.Scalar != nil {
			plain, err := plainHostedValue(*input.Scalar)
			if err != nil {
				return zero, ErrDetectiveInvalid
			}
			parameters[name] = plain
		} else {
			values := make([]any, 0, len(input.Set.Values))
			for _, value := range input.Set.Values {
				plain, err := plainHostedValue(value)
				if err != nil {
					return zero, ErrDetectiveInvalid
				}
				values = append(values, plain)
			}
			parameters[name] = values
		}
	}
	body, err := json.Marshal(struct {
		Query      string         `json:"query"`
		Parameters map[string]any `json:"parameters,omitempty"`
	}{saved.Text, parameters})
	if err != nil || len(body) > maxHostedQueryBytes {
		return zero, ErrDetectiveInvalid
	}
	endpoint := strings.TrimRight(e.Origin, "/") + "/v1/databases/" + url.PathEscape(database) + "/tugql"
	queryCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	httpRequest, _ := http.NewRequestWithContext(queryCtx, http.MethodPost, endpoint, bytes.NewReader(body))
	httpRequest.Header.Set("Content-Type", "application/json")
	httpRequest.Header.Set("Accept", "application/vnd.openvaultdb.query-stream+json")
	client := e.Client
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	} else {
		copyClient := *client
		copyClient.Timeout = 10 * time.Second
		copyClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		client = &copyClient
	}
	if request.dispatch != nil {
		sources := make([]string, 0, len(seen))
		for source := range seen {
			sources = append(sources, source)
		}
		sort.Strings(sources)
		fingerprint := spaceAccessNativeSourceFingerprint("ovdb", e.Origin, strings.Join(sources, ","))
		wire := make([]byte, 0, len(endpoint)+1+len(body))
		wire = append(wire, endpoint...)
		wire = append(wire, 0)
		wire = append(wire, body...)
		if err = request.dispatch.fence(ctx, request, fingerprint, wire); err != nil {
			return zero, err
		}
	}
	httpResponse, err := client.Do(httpRequest)
	if err != nil {
		return zero, ErrDetectiveUnavailable
	}
	defer func() { _ = httpResponse.Body.Close() }()
	if httpResponse.StatusCode != http.StatusOK {
		return zero, ErrDetectiveUnavailable
	}
	responseBytes, err := io.ReadAll(io.LimitReader(httpResponse.Body, maxHostedReplyBytes+1))
	if err != nil || len(responseBytes) > maxHostedReplyBytes {
		return zero, ErrDetectiveUnavailable
	}
	var wire struct {
		Records []struct {
			Data map[string]json.RawMessage `json:"data"`
		} `json:"records"`
		Complete bool            `json:"complete"`
		Error    json.RawMessage `json:"error"`
	}
	if json.Unmarshal(responseBytes, &wire) != nil || !wire.Complete || len(wire.Error) != 0 || len(wire.Records) > maxHostedRows || len(wire.Records) > parsed.Limit() {
		return zero, ErrDetectiveUnavailable
	}
	var envelope map[string]json.RawMessage
	_ = json.Unmarshal(responseBytes, &envelope)
	for name := range envelope {
		// A policy-bearing footer whose semantics are not mapped into Core's
		// limitations cannot be treated as an unfiltered set result.
		if name != "records" && name != "complete" && name != "columns" && name != "execution" {
			return zero, ErrDetectiveUnavailable
		}
	}
	columns := make([]apicontract.Column, 0, len(saved.Recordsets[0].Columns))
	for _, column := range saved.Recordsets[0].Columns {
		c := apicontract.Column{Name: column.Name, Type: column.Type}
		if c.Validate() != nil {
			return zero, ErrDetectiveInvalid
		}
		columns = append(columns, c)
	}
	rows := make([][]apicontract.TypedValue, 0, len(wire.Records))
	for _, item := range wire.Records {
		row := make([]apicontract.TypedValue, 0, len(columns))
		for _, column := range columns {
			value, err := hostedTypedValue(item.Data[column.Name], column.Type)
			if err != nil {
				return zero, ErrDetectiveUnavailable
			}
			row = append(row, value)
		}
		rows = append(rows, row)
	}
	stamp := e.Now().UTC()
	if stamp.IsZero() {
		return zero, ErrDetectiveUnavailable
	}
	fingerprint := sha256.Sum256(responseBytes)
	executionID := hex.EncodeToString(fingerprint[:16])
	result := apicontract.Result{Recordset: apicontract.Recordset{Columns: columns, Rows: rows}, Limitations: []apicontract.Limitation{}, BindingsApplied: []apicontract.Binding{}, Provenance: apicontract.Provenance{Source: e.Origin, QueryID: request.QueryID, Mode: apicontract.ProvenanceModeLive, ObservedAt: stamp.Format(time.RFC3339Nano), ExecutionProfile: apicontract.ExecutionProfileProtected}, Truncated: len(rows) == parsed.Limit(), Execution: &apicontract.ExecutionRef{StoreID: models4datatug.FirestoreStoreID, ProjectID: request.ProjectID, ExecutionID: executionID}}
	if result.Validate() != nil {
		return zero, ErrDetectiveUnavailable
	}
	encoded, _ := json.Marshal(result)
	return HostedSavedQueryResult{ResultJSON: encoded, Revision: request.Revision, Fingerprint: hex.EncodeToString(fingerprint[:])}, nil
}

func admittedOVDBFrom(from dal.FromSource, declared, seen map[string]bool) error {
	if from == nil {
		return errors.New("missing source")
	}
	visit := func(source dal.RecordsetSource) error {
		collection, ok := source.(dal.CollectionRef)
		if !ok || collection.Database() == "" || collection.Schema() != "" || !declared[collection.Database()+"/"+collection.Name()] {
			return errors.New("source not admitted")
		}
		seen[collection.Database()+"/"+collection.Name()] = true
		return nil
	}
	if err := visit(from.Base()); err != nil {
		return err
	}
	for _, join := range from.Joins() {
		if join.From() != nil {
			if err := admittedOVDBFrom(join.From(), declared, seen); err != nil {
				return err
			}
		} else if err := visit(join.RecordsetSource); err != nil {
			return err
		}
	}
	return nil
}

func plainHostedValue(value apicontract.TypedValue) (any, error) {
	switch value.Type {
	case apicontract.ValueTypeNumber:
		return value.Num, nil
	case apicontract.ValueTypeInteger:
		parsed, err := strconv.ParseInt(value.Str, 10, 64)
		if err != nil || parsed > 1<<53 || parsed < -(1<<53) {
			return nil, ErrDetectiveInvalid
		}
		return parsed, nil
	case apicontract.ValueTypeDecimal:
		// OVDB's JSON binder currently decodes numbers through float64.
		// Refuse exact decimals until it accepts lossless numeric tokens.
		return nil, ErrDetectiveInvalid
	case apicontract.ValueTypeBoolean:
		return value.Bool, nil
	case apicontract.ValueTypeNull:
		return nil, ErrDetectiveInvalid
	default:
		return value.Str, nil
	}
}

func hostedTypedValue(raw json.RawMessage, kind string) (apicontract.TypedValue, error) {
	if len(raw) == 0 {
		return apicontract.TypedValue{}, errors.New("missing column")
	}
	if bytes.Equal(raw, []byte("null")) {
		return apicontract.NewNullValue(), nil
	}
	var value apicontract.TypedValue
	switch kind {
	case "string", "date", "datetime":
		var text string
		if json.Unmarshal(raw, &text) != nil {
			return value, errors.New("invalid text")
		}
		switch kind {
		case "date":
			value = apicontract.NewDateValue(text)
		case "datetime":
			value = apicontract.NewDatetimeValue(text)
		default:
			value = apicontract.NewStringValue(text)
		}
	case "number":
		var number float64
		if json.Unmarshal(raw, &number) != nil {
			return value, errors.New("invalid number")
		}
		value = apicontract.NewNumberValue(number)
	case "integer", "decimal":
		if len(raw) == 0 || raw[0] == '"' {
			return value, errors.New("numeric column is not a JSON number")
		}
		var number json.Number
		if json.Unmarshal(raw, &number) != nil {
			return value, errors.New("invalid decimal")
		}
		if kind == "integer" {
			if _, err := strconv.ParseInt(string(number), 10, 64); err != nil {
				return value, err
			}
			value = apicontract.NewIntegerValue(string(number))
		} else {
			value = apicontract.NewDecimalValue(string(number))
		}
	case "boolean":
		var b bool
		if json.Unmarshal(raw, &b) != nil {
			return value, errors.New("invalid boolean")
		}
		value = apicontract.NewBooleanValue(b)
	default:
		return value, fmt.Errorf("unsupported column type %s", kind)
	}
	return value, value.Validate()
}
