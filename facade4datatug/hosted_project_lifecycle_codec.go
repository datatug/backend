package facade4datatug

import (
	"encoding/json"
	"reflect"
	"strings"
	"time"

	"github.com/datatug/datatug-core/pkg/datatug"
)

// Collection-group scans deliberately read neutral maps before decoding. The
// Firestore SDK uses firestore tags (or Go names), while JSON uses json tags.
// Translate only declared members, preserving strict unknown/alias rejection.
// Native nil fields with JSON omitempty have the same absent-value semantics
// as the owning SDK's DataTo followed by JSON Marshal. This matters for Core's
// strict optional source unions, whose JSON contract rejects explicit null.
func decodeHostedLifecycleNative(raw map[string]any, destination any) error {
	value, ok := hostedLifecycleJSONValue(raw, reflect.TypeOf(destination), 0)
	if !ok {
		return datatug.ErrProjectUsageIncomplete
	}
	body, err := json.Marshal(value)
	if err != nil || strictAssetDecode(body, destination) != nil {
		return datatug.ErrProjectUsageIncomplete
	}
	return nil
}

type hostedLifecycleCodecField struct {
	json     string
	typ      reflect.Type
	optional bool
}

func hostedLifecycleJSONValue(value any, typ reflect.Type, depth int) (any, bool) {
	if depth > 32 || typ == nil {
		return nil, false
	}
	for typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	if value == nil {
		return nil, true
	}
	if typ == reflect.TypeOf(time.Time{}) {
		return value, true
	}
	switch typ.Kind() {
	case reflect.Struct:
		raw, ok := value.(map[string]any)
		if !ok {
			return nil, false
		}
		fields := map[string]hostedLifecycleCodecField{}
		if !hostedLifecycleCodecFields(typ, fields) {
			return nil, false
		}
		out := map[string]any{}
		seen := map[string]bool{}
		for key, item := range raw {
			field, ok := fields[key]
			if !ok || seen[field.json] {
				return nil, false
			}
			seen[field.json] = true
			if item == nil && field.optional {
				continue
			}
			converted, ok := hostedLifecycleJSONValue(item, field.typ, depth+1)
			if !ok {
				return nil, false
			}
			out[field.json] = converted
		}
		return out, true
	case reflect.Slice, reflect.Array:
		if typ.Elem().Kind() == reflect.Uint8 {
			return value, true
		}
		values := reflect.ValueOf(value)
		if values.Kind() != reflect.Slice && values.Kind() != reflect.Array {
			return nil, false
		}
		out := make([]any, values.Len())
		for i := range out {
			var ok bool
			out[i], ok = hostedLifecycleJSONValue(values.Index(i).Interface(), typ.Elem(), depth+1)
			if !ok {
				return nil, false
			}
		}
		return out, true
	case reflect.Map:
		raw, ok := value.(map[string]any)
		if !ok || typ.Key().Kind() != reflect.String {
			return nil, false
		}
		out := map[string]any{}
		for key, item := range raw {
			converted, ok := hostedLifecycleJSONValue(item, typ.Elem(), depth+1)
			if !ok {
				return nil, false
			}
			out[key] = converted
		}
		return out, true
	default:
		return value, true
	}
}

func hostedLifecycleCodecFields(typ reflect.Type, fields map[string]hostedLifecycleCodecField) bool {
	for i := 0; i < typ.NumField(); i++ {
		field := typ.Field(i)
		if !field.IsExported() {
			continue
		}
		native := strings.Split(field.Tag.Get("firestore"), ",")[0]
		jsonParts := strings.Split(field.Tag.Get("json"), ",")
		if native == "-" || jsonParts[0] == "-" {
			continue
		}
		if field.Anonymous && native == "" && jsonParts[0] == "" {
			embedded := field.Type
			for embedded.Kind() == reflect.Pointer {
				embedded = embedded.Elem()
			}
			if embedded.Kind() != reflect.Struct || !hostedLifecycleCodecFields(embedded, fields) {
				return false
			}
			continue
		}
		if native == "" {
			native = field.Name
		}
		name := jsonParts[0]
		if name == "" {
			name = field.Name
		}
		optional := false
		for _, option := range jsonParts[1:] {
			optional = optional || option == "omitempty"
		}
		descriptor := hostedLifecycleCodecField{json: name, typ: field.Type, optional: optional}
		for _, key := range []string{native, name} {
			if existing, ok := fields[key]; ok && existing != descriptor {
				return false
			}
			fields[key] = descriptor
		}
	}
	return true
}
