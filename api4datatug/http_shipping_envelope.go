package api4datatug

import (
	"cmp"
	"encoding/json"
	"reflect"
	"strings"

	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
)

// Canonical root names prevent encoding/json aliases from selecting a different
// authority envelope. Nested evidence DTOs enforce their own canonical schema;
// Core's strict decoder also rejects semantic duplicates in typed descendants.
func decodeShippingEnvelope(body []byte, out any) (bool, error) {
	switch out.(type) {
	case *facade4datatug.HostedQueryRunRequest, *facade4datatug.HostedDetectiveAction, *facade4datatug.ShippingEvidenceOpenRequest, *facade4datatug.ShippingSourceOperationOpenRequest:
	default:
		return false, nil
	}
	allowed := map[string]bool{}
	var fields func(reflect.Type)
	fields = func(t reflect.Type) {
		for i := 0; i < t.NumField(); i++ {
			f := t.Field(i)
			if f.PkgPath != "" {
				continue
			}
			name := strings.Split(f.Tag.Get("json"), ",")[0]
			if name == "-" {
				continue
			}
			if f.Anonymous && name == "" {
				fields(f.Type)
				continue
			}
			allowed[cmp.Or(name, f.Name)] = true
		}
	}
	fields(reflect.TypeOf(out).Elem())
	var members map[string]json.RawMessage
	if json.Unmarshal(body, &members) != nil || members == nil {
		return true, facade4datatug.ErrDetectiveInvalid
	}
	for name := range members {
		if !allowed[name] {
			return true, facade4datatug.ErrDetectiveInvalid
		}
	}
	if _, selected := out.(*facade4datatug.HostedQueryRunRequest); selected {
		if raw, exists := members["comparison"]; exists && strings.TrimSpace(string(raw)) == "null" {
			return true, facade4datatug.ErrDetectiveInvalid
		}
	}
	if _, selected := out.(*facade4datatug.ShippingSourceOperationOpenRequest); selected {
		root, err := shippingRequiredMembers(body, "spaceID", "projectId", "environment", "reference")
		if err != nil {
			return true, err
		}
		ref, err := shippingRequiredMembers(root["reference"], "storeId", "spaceID", "projectId", "sourceId", "receiptActorId", "operationId", "requestSHA256", "result")
		if err != nil {
			return true, err
		}
		if _, err = shippingRequiredMembers(ref["result"], "generation", "revision", "sha256"); err != nil {
			return true, err
		}
	}
	if _, selected := out.(*facade4datatug.ShippingEvidenceOpenRequest); selected {
		for name := range allowed {
			if raw, ok := members[name]; !ok || strings.TrimSpace(string(raw)) == "null" {
				return true, facade4datatug.ErrDetectiveInvalid
			}
		}
		selector, err := shippingRequiredMembers(members["selector"], "execution", "recordsetFingerprint", "scope", "source", "rowKeyColumn", "rowKey", "slotColumn")
		if err != nil || selector == nil {
			return true, facade4datatug.ErrDetectiveInvalid
		}
		for field, names := range map[string][]string{"execution": {"storeId", "projectId", "executionId"}, "scope": {"storeId", "spaceID", "projectId", "environment"}, "source": {"id", "generation"}, "rowKey": {"type", "value"}} {
			object, err := shippingRequiredMembers(selector[field], names...)
			if err != nil || object == nil {
				return true, facade4datatug.ErrDetectiveInvalid
			}
		}
	}
	return true, apicontract.DecodeStrict(body, out)
}

func shippingRequiredMembers(body []byte, names ...string) (map[string]json.RawMessage, error) {
	members, err := shippingCanonicalMembers(body, names...)
	if err != nil || len(members) != len(names) {
		return nil, facade4datatug.ErrDetectiveInvalid
	}
	for _, name := range names {
		if raw, ok := members[name]; !ok || strings.TrimSpace(string(raw)) == "null" {
			return nil, facade4datatug.ErrDetectiveInvalid
		}
	}
	return members, nil
}
