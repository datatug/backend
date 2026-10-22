package facade4datatug

import (
	"context"
	"encoding/json"
)

// boundedJSONValue seals the JSON size of an already constructed response.
// The exact same value is returned on success; encoding or capacity failure
// returns its zero value. Admission and authorization remain with each caller.
func boundedJSONValue[T any](value T, limit int, limitError error) (T, error) {
	var zero T
	encoded, err := json.Marshal(value)
	if err != nil {
		return zero, err
	}
	if len(encoded) > limit {
		return zero, limitError
	}
	return value, nil
}

// boundedJSONValueAtCompletion seals an already constructed value before checking
// completion cancellation. Encoding/capacity errors retain precedence; all failures
// return zero. Admission and source reads stay with the caller.
func boundedJSONValueAtCompletion[T any](ctx context.Context, value T, limit int, limitError error) (T, error) {
	var zero T
	sealed, err := boundedJSONValue(value, limit, limitError)
	if err != nil {
		return zero, err
	}
	if err = ctx.Err(); err != nil {
		return zero, err
	}
	return sealed, nil
}
