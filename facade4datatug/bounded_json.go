package facade4datatug

import "encoding/json"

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
