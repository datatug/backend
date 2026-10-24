package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
)

func TestWorkWatchRuntimeConfigurationRejectsAmbiguousAuthority(t *testing.T) {
	f, _ := newWorkWatchFixture(t)
	encoded, _ := json.Marshal(WorkWatchConfig{Bindings: f.s.watch.bindings})
	for _, tc := range []struct {
		name   string
		mutate func(*WorkWatchConfig)
	}{
		{"empty", func(c *WorkWatchConfig) { c.Bindings = nil }},
		{"duplicate project", func(c *WorkWatchConfig) { c.Bindings = append(c.Bindings, c.Bindings[0]) }},
		{"missing credential", func(c *WorkWatchConfig) {
			a := c.Bindings[0].Actors["actor"]
			a.Token = ""
			c.Bindings[0].Actors["actor"] = a
		}},
		{"duplicate check", func(c *WorkWatchConfig) { c.Bindings[0].Checks = append(c.Bindings[0].Checks, c.Bindings[0].Checks[0]) }},
		{"duplicate input", func(c *WorkWatchConfig) {
			check := &c.Bindings[0].Checks[0]
			check.Inputs = append(check.Inputs, check.Inputs[0])
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var c WorkWatchConfig
			if e := json.Unmarshal(encoded, &c); e != nil {
				t.Fatal(e)
			}
			tc.mutate(&c)
			if e := f.s.ConfigureWatch(c); !errors.Is(e, ErrDetectiveInvalid) {
				t.Fatal(e)
			}
		})
	}
	if e := (*WorkService)(nil).ConfigureWatch(WorkWatchConfig{}); !errors.Is(e, ErrDetectiveInvalid) {
		t.Fatal(e)
	}
	if _, _, e := (*WorkService)(nil).watchBinding("actor", f.space, f.project); !errors.Is(e, ErrDetectiveUnavailable) {
		t.Fatal(e)
	}
	if _, _, e := f.s.watchBinding("outsider", f.space, f.project); !errors.Is(e, ErrDetectiveUnauthorized) {
		t.Fatal(e)
	}
	if _, _, e := f.s.watchBinding("actor", f.space, "other"); !errors.Is(e, ErrDetectiveUnavailable) {
		t.Fatal(e)
	}
	path := filepath.Join(t.TempDir(), "unreadable.json")
	if e := os.WriteFile(path, encoded, 0000); e != nil {
		t.Fatal(e)
	}
	if e := f.s.ConfigureWatchFile(path); !errors.Is(e, ErrDetectiveUnavailable) {
		t.Fatal("unreadable private file", e)
	}
	if _, ok := f.s.watch.bindings[0].check("unknown", "version"); ok {
		t.Fatal("unconfigured check admitted")
	}
}

func workWatchResponse(t *testing.T, status int, body any) *http.Response {
	t.Helper()
	encoded, e := json.Marshal(body)
	if e != nil {
		t.Fatal(e)
	}
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(string(encoded)))}
}

func TestWorkWatchRemoteFailuresNeverCreateLocalWork(t *testing.T) {
	for _, tc := range []struct {
		name, path string
		status     int
		body       func(*workWatchHTTPFixture) any
		want       error
	}{
		{"identity authentication", "identity", 401, nil, ErrDetectiveUnauthorized},
		{"missing event", "event", 404, nil, ErrWorkNotFound},
		{"missing definition", "definition", 404, nil, ErrWorkNotFound},
		{"forged event identity", "event", 200, func(h *workWatchHTTPFixture) any { v := h.events[0]; v.ID = "other"; return map[string]any{"event": v} }, ErrDetectiveInvalid},
		{"forged definition identity", "definition", 200, func(h *workWatchHTTPFixture) any {
			v := h.definition
			v.ID = "other"
			return map[string]any{"definition": v}
		}, ErrDetectiveInvalid},
		{"future source scope", "definition", 200, func(h *workWatchHTTPFixture) any {
			v := h.definition
			v.Environment = "production"
			return map[string]any{"definition": v}
		}, ErrDetectiveUnauthorized},
		{"invalid event scope", "event", 200, func(h *workWatchHTTPFixture) any {
			v := h.events[0]
			v.Environment = "production"
			return map[string]any{"event": v}
		}, ErrDetectiveInvalid},
		{"invalid event baseline", "event", 200, func(h *workWatchHTTPFixture) any {
			v := h.events[0]
			v.Previous = "unknown"
			return map[string]any{"event": v}
		}, ErrDetectiveInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, h := newWorkWatchFixture(t)
			f.s.watch.client.Transport = detectiveRoundTrip(func(r *http.Request) (*http.Response, error) {
				if strings.HasSuffix(r.URL.Path, "/"+tc.path) {
					var b any
					if tc.body != nil {
						b = tc.body(h)
					}
					return workWatchResponse(t, tc.status, b), nil
				}
				return http.DefaultTransport.RoundTrip(r)
			})
			if _, e := f.s.WatchAction(f.ctx, "actor", watchCreate(f, "incident", "refused")); !errors.Is(e, tc.want) {
				t.Fatal(e)
			}
			page, e := f.s.List(f.ctx, "actor", f.space, f.project, WorkFilter{})
			if e != nil || len(page.Items) != 0 {
				t.Fatal("remote failure created work", page, e)
			}
		})
	}
	f, _ := newWorkWatchFixture(t)
	b := f.s.watch.bindings[0]
	b.Endpoint = "http://[invalid"
	if e := f.s.watchGet(f.ctx, b, WorkWatchActor{}, "identity", nil, new(any)); !errors.Is(e, ErrDetectiveUnavailable) {
		t.Fatal(e)
	}
	if _, e := f.s.watchRemote(f.ctx, "actor", f.space, "other", "watch", ""); !errors.Is(e, ErrDetectiveUnavailable) {
		t.Fatal(e)
	}
}

func TestWorkWatchRemotePaginationRejectsBrokenContinuations(t *testing.T) {
	for _, mode := range []string{"definitions unavailable", "too many definitions", "events unavailable", "duplicate event", "foreign watch event", "empty continuation", "repeated continuation"} {
		t.Run(mode, func(t *testing.T) {
			f, h := newWorkWatchFixture(t)
			f.s.watch.client.Transport = detectiveRoundTrip(func(r *http.Request) (*http.Response, error) {
				if strings.HasSuffix(r.URL.Path, "/definitions") {
					if mode == "definitions unavailable" {
						return workWatchResponse(t, 503, nil), nil
					}
					if mode == "too many definitions" {
						return workWatchResponse(t, 200, map[string]any{"definitions": make([]m.WorkWatchDefinition, 21)}), nil
					}
				}
				if strings.HasSuffix(r.URL.Path, "/events") {
					switch mode {
					case "events unavailable":
						return workWatchResponse(t, 503, nil), nil
					case "duplicate event":
						return workWatchResponse(t, 200, map[string]any{"events": []workWatchNativeEvent{h.events[0], h.events[0]}}), nil
					case "foreign watch event":
						v := h.events[0]
						v.WatchID = "other"
						return workWatchResponse(t, 200, map[string]any{"events": []workWatchNativeEvent{v}}), nil
					case "empty continuation":
						return workWatchResponse(t, 200, map[string]any{"events": []workWatchNativeEvent{}, "nextCursor": "again"}), nil
					case "repeated continuation":
						v := h.events[0]
						if r.URL.Query().Get("before") != "" {
							v.ID = "event-2"
						}
						return workWatchResponse(t, 200, map[string]any{"events": []workWatchNativeEvent{v}, "nextCursor": "again"}), nil
					}
				}
				return http.DefaultTransport.RoundTrip(r)
			})
			if _, e := f.s.watchRemote(context.Background(), "actor", f.space, f.project, "", ""); e == nil {
				t.Fatal("broken source accepted")
			}
		})
	}
}

func TestWorkWatchCoordinatorPublicationFailsClosedAtEveryStorageBoundary(t *testing.T) {
	f, _ := newWorkWatchFixture(t)
	observed := 0
	for boundary := 0; boundary <= observed; boundary++ {
		fault := &workIOFault{target: boundary}
		f.inject(fault)
		e := f.s.PublishWatchCoordination(f.ctx, "actor", f.space, f.project)
		f.s.project.db = f.db
		if boundary == 0 {
			if e != nil {
				t.Fatal(e)
			}
			observed = fault.count
		}
		if fault.triggered && e == nil {
			t.Fatalf("boundary%d silently published after failed authority read", boundary)
		}
		if e = f.s.PublishWatchCoordination(f.ctx, "actor", f.space, f.project); e != nil {
			t.Fatal(e)
		}
	}
	f.s.watch.bindings[0].Endpoint = "not-an-endpoint"
	if e := f.s.PublishWatchCoordination(f.ctx, "actor", f.space, f.project); !errors.Is(e, ErrDetectiveInvalid) {
		t.Fatal(e)
	}
	f.s.watch = nil
	if e := f.s.PublishWatchCoordination(f.ctx, "actor", f.space, f.project); !errors.Is(e, ErrDetectiveUnavailable) {
		t.Fatal(e)
	}
}

func TestWorkWatchViewNeverPresentsPartialRemoteDeliveryState(t *testing.T) {
	for _, path := range []string{"status", "inbox", "deliveries"} {
		t.Run(path, func(t *testing.T) {
			f, _ := newWorkWatchFixture(t)
			f.s.watch.client.Transport = detectiveRoundTrip(func(r *http.Request) (*http.Response, error) {
				if strings.HasSuffix(r.URL.Path, "/"+path) {
					return workWatchResponse(t, 503, nil), nil
				}
				return http.DefaultTransport.RoundTrip(r)
			})
			if _, e := f.s.WatchEvents(f.ctx, "actor", f.space, f.project, "watch"); !errors.Is(e, ErrDetectiveUnavailable) {
				t.Fatal(e)
			}
		})
	}
	f, h := newWorkWatchFixture(t)
	h.events[0].CheckVersion = "unconfigured"
	view, e := f.s.WatchEvents(f.ctx, "actor", f.space, f.project, "watch")
	if e != nil || len(view.Contexts) != 1 || len(view.Contexts[0].Entries) != 0 || len(view.Contexts[0].Omitted) != 1 {
		t.Fatal("unconfigured context was shared", view, e)
	}
}

type workWatchCorruptCoordinatorRead struct{ dal.ReadTransaction }

func (r workWatchCorruptCoordinatorRead) Get(ctx context.Context, row record.Record) error {
	if e := r.ReadTransaction.Get(ctx, row); e != nil {
		return e
	}
	if project, ok := row.Data().(*m.SharedLinkedProject); ok {
		// Native document SDKs hydrate stored structs directly. The JSON-backed
		// fixture would reject this corrupt value during UnmarshalJSON first.
		// Expose the same invalid stored descriptor on every snapshot read.
		project.Coordination = &datatug.WatchCoordination{Endpoint: "not-an-endpoint", Namespace: "native"}
	}
	return nil
}

func TestWorkWatchProjectSummaryRejectsCorruptCoordinatorDescriptor(t *testing.T) {
	f, _ := newWorkWatchFixture(t)
	f.s.project.db = incidentFaultDB{DB: f.db, wrapRO: func(tx dal.ReadTransaction) dal.ReadTransaction { return workWatchCorruptCoordinatorRead{tx} }}
	summary, e := f.s.project.ReadSharedProjectSummary(f.ctx, "actor", f.space, f.project)
	if !errors.Is(e, ErrSharedProjectQueryUnavailable) || len(summary) != 0 {
		t.Fatal("invalid coordinator escaped through project summary", e)
	}
}
