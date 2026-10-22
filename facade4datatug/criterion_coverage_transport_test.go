package facade4datatug

import (
	"encoding/json"
	"strings"
	"testing"
)

// Exercise the owning decoder in this package: HTTP tests alone do not collect
// facade coverage, and a permissive nested DTO would change the frozen intent.
func TestCriterionCoverageStrictTransport(t *testing.T) {
	const common = `"storage":"firestore","spaceID":"space","project":"project","environment":"demo","operationId":"criterion-1","incidentRef":"store/INC-1","expectedSeq":1,`
	draft := `{` + common + `"type":"criterion-draft","criterion":{"version":1,"checkID":"request-received","maxAgeSeconds":3600},"evidence":{"retention":"project-pinned","incidentRef":"store/INC-1","context":{"sessionId":"session","expectedSessionVersion":1,"expectedContextSetId":"context","scope":{"environmentId":"demo","identityDomain":"source"},"bindings":[{"inputName":"order_id","entryId":"order","revisionId":"revision"}]}}}`
	final := `{` + common + `"type":"criterion-finalize","criterionVersion":1}`
	resolve := `{` + common + `"type":"resolve","criterionVersion":2,"run":{"storeId":"firestore","projectId":"project","environment":"demo","checkId":"assignment","checkVersion":1,"runId":"actual-run"},"recovery":{"storeId":"firestore","spaceID":"space","projectId":"project","sourceId":"shipping-working-copy","receiptActorId":"actor","operationId":"replay","requestSHA256":"` + strings.Repeat("a", 64) + `","result":{"generation":"g-1","revision":3,"sha256":"` + strings.Repeat("b", 64) + `"}},"humanNote":"Verified assignment."}`
	for _, raw := range []string{draft, final, resolve} {
		var out HostedIncidentAction
		handled, err := DecodeIncidentCriterionAction([]byte(raw), &out)
		if !handled || err != nil {
			t.Fatalf("valid DTO refused %v %v", handled, err)
		}
		var digest string
		if out.Type == "resolve" {
			digest, err = resolveRequestDigest(out)
		} else {
			digest, err = criterionRequestDigest(out)
		}
		if err != nil || len(digest) != 64 {
			t.Fatalf("digest %q %v", digest, err)
		}
		// Every required member at each closed object boundary must be present,
		// nonnull, correctly cased, and reject unrelated members.
		var value map[string]any
		if err = json.Unmarshal([]byte(raw), &value); err != nil {
			t.Fatal(err)
		}
		var visit func(map[string]any, []string)
		visit = func(obj map[string]any, path []string) {
			check := func(name string, change func(map[string]any)) {
				t.Run(out.Type+"/"+strings.Join(path, "/")+"/"+name, func(t *testing.T) {
					var cloned map[string]any
					b, _ := json.Marshal(value)
					if e := json.Unmarshal(b, &cloned); e != nil {
						t.Fatal(e)
					}
					target := cloned
					for _, p := range path {
						if p == "0" {
							target = target["bindings"].([]any)[0].(map[string]any)
						} else {
							target = target[p].(map[string]any)
						}
					}
					change(target)
					bad, _ := json.Marshal(cloned)
					var denied HostedIncidentAction
					h, e := DecodeIncidentCriterionAction(bad, &denied)
					if !h || e == nil {
						t.Fatalf("invalid nested DTO admitted: %s", bad)
					}
				})
			}
			check("unknown", func(o map[string]any) { o["untrusted"] = true })
			for k, v := range obj {
				key := k
				check("missing-"+key, func(o map[string]any) { delete(o, key) })
				check("null-"+key, func(o map[string]any) { o[key] = nil })
				check("case-"+key, func(o map[string]any) { o[strings.ToUpper(key)] = o[key]; delete(o, key) })
				if child, ok := v.(map[string]any); ok {
					visit(child, append(append([]string{}, path...), key))
				}
				if key == "bindings" {
					visit(v.([]any)[0].(map[string]any), append(append([]string{}, path...), "0"))
				}
			}
		}
		visit(value, nil)
	}
	for _, raw := range []string{`{`, `[]`, `{"type":"append-message","criterion":{}}`, `{"type":"append-message","run":{}}`} {
		var out HostedIncidentAction
		h, e := DecodeIncidentCriterionAction([]byte(raw), &out)
		if !h || e == nil {
			t.Fatalf("invalid %s %v %v", raw, h, e)
		}
	}
	for _, raw := range []string{strings.Replace(draft, `"caseId"`, `"caseId"`, 1), strings.Replace(draft, `"retention":"project-pinned"`, `"caseId":"case-1","retention":"project-pinned"`, 1)} {
		var out HostedIncidentAction
		_, err := DecodeIncidentCriterionAction([]byte(raw), &out)
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, bad := range []string{strings.Replace(draft, `"retention":"project-pinned"`, `"caseId":"","retention":"project-pinned"`, 1), strings.Replace(draft, `"bindings":[{`, `"bindings":[{}, {`, 1), strings.Replace(draft, `"version":1`, `"version":"one"`, 1), strings.Replace(final, `"criterionVersion":1`, `"criterionVersion":"one"`, 1), strings.Replace(resolve, `"humanNote":"Verified assignment."`, `"humanNote":" "`, 1)} {
		var out HostedIncidentAction
		_, err := DecodeIncidentCriterionAction([]byte(bad), &out)
		if err == nil {
			t.Fatal("invalid scalar/selection admitted", bad)
		}
	}
	for _, bad := range []string{strings.Replace(draft, `"maxAgeSeconds":3600`, `"maxAgeSeconds":0`, 1), strings.Replace(resolve, `"expectedSeq":1`, `"expectedSeq":"one"`, 1)} {
		var out HostedIncidentAction
		if _, e := DecodeIncidentCriterionAction([]byte(bad), &out); e == nil {
			t.Fatal("invalid scalar bound admitted")
		}
	}
	var out HostedIncidentAction
	if h, e := DecodeIncidentCriterionAction([]byte(`{"type":"append-message"}`), &out); h || e != nil {
		t.Fatal("ordinary action consumed")
	}
	if _, e := criterionRequestDigest(HostedIncidentAction{}); e == nil {
		t.Fatal("invalid digest")
	}
	if _, e := resolveRequestDigest(HostedIncidentAction{}); e == nil {
		t.Fatal("invalid resolve digest")
	}
}
