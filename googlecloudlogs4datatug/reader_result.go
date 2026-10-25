package googlecloudlogs4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/dalgo2logs/cloudlogging"
	personal "github.com/datatug/backend/personalcloudlogs4datatug"
	"google.golang.org/api/googleapi"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func readerError(err error) error {
	switch {
	case errors.Is(err, cloudlogging.ErrInvalid), errors.Is(err, personal.ErrInvalid):
		return personal.ErrInvalid
	case errors.Is(err, cloudlogging.ErrLimitExceeded), errors.Is(err, personal.ErrThrottled):
		return personal.ErrThrottled
	case errors.Is(err, dal.ErrNotSupported), errors.Is(err, personal.ErrUnsupported):
		return personal.ErrUnsupported
	case errors.Is(err, personal.ErrExpired):
		return personal.ErrExpired
	case errors.Is(err, personal.ErrDenied):
		return personal.ErrDenied
	}
	var apiError *googleapi.Error
	if errors.As(err, &apiError) {
		switch apiError.Code {
		case 401:
			return personal.ErrExpired
		case 403:
			return personal.ErrDenied
		case 429:
			return personal.ErrThrottled
		}
	}
	switch status.Code(err) {
	case codes.Unauthenticated:
		return personal.ErrExpired
	case codes.PermissionDenied:
		return personal.ErrDenied
	case codes.ResourceExhausted:
		return personal.ErrThrottled
	default:
		return personal.ErrUnavailable
	}
}

func readResult(ctx context.Context, rows dal.RecordsReader, limit int) (personal.Result, error) {
	result := personal.Result{Entries: make([]personal.Entry, 0)}
	// The fixed Result envelope is under 64 bytes even with both booleans false;
	// reserve one comma per entry and measure JSON after escaping, not raw strings.
	size := 64
	for len(result.Entries) < limit {
		row, err := rows.Next()
		if ctx.Err() != nil {
			return personal.Result{}, personal.ErrUnavailable
		}
		if errors.Is(err, dal.ErrNoMoreRecords) {
			return result, nil
		}
		if err != nil {
			return personal.Result{}, readerError(err)
		}
		if row == nil {
			return personal.Result{}, personal.ErrUnavailable
		}
		data, ok := row.Data().(map[string]any)
		if !ok {
			return personal.Result{}, personal.ErrUnavailable
		}
		entry, err := readerEntry(data)
		if err != nil {
			return personal.Result{}, err
		}
		encoded, err := json.Marshal(entry)
		if err != nil {
			return personal.Result{}, personal.ErrUnavailable
		}
		if len(encoded) > hostedEntryBytes {
			return personal.Result{}, personal.ErrThrottled
		}
		if size+len(encoded)+1 > personal.MaxResponseBytes {
			result.Capped, result.MorePossible = true, true
			return result, nil
		}
		size += len(encoded) + 1
		result.Entries = append(result.Entries, entry)
	}
	// Exactly filling the requested limit cannot establish whether another row
	// exists. No extra provider request is issued just to claim an exact count.
	result.Capped, result.MorePossible = true, true
	return result, nil
}

func readerEntry(row map[string]any) (personal.Entry, error) {
	text := func(name string) string { value, _ := row[name].(string); return value }
	entry := personal.Entry{Severity: text("severity"), Source: text("source"), Message: text("message"), Service: text("service"), CorrelationID: text("correlation_id"), OrderID: text("order_id"), TraceID: text("trace_id"), ParseStatus: text("parse_status"), SourceRef: text("source_ref"), Raw: row["raw"]}
	if timestamp, err := time.Parse(time.RFC3339Nano, text("timestamp")); err == nil {
		entry.Timestamp = &timestamp
	}
	if fields := text("fields_json"); fields != "" {
		var value any
		if json.Unmarshal([]byte(fields), &value) != nil {
			return personal.Entry{}, personal.ErrUnavailable
		}
		entry.Fields, _ = value.(map[string]any) // A text/scalar payload has no object fields; Raw retains evidence.
	}
	return entry, nil
}
