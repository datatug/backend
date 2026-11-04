package api4datatug

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/dataaccess"
)

type accessTableReadFunc func(context.Context, facade4datatug.AccessActor, facade4datatug.AccessTableReadCommand, dataaccess.ResultRequest) (*dataaccess.Result, error)

func (f accessTableReadFunc) ReadAccessTable(c context.Context, a facade4datatug.AccessActor, q facade4datatug.AccessTableReadCommand, r dataaccess.ResultRequest) (*dataaccess.Result, error) {
	return f(c, a, q, r)
}

const tableReadBody = `{"spaceID":"s","projectId":"p","connectionId":"catalog","operation":{"object":{"namespace":"main","name":"customers"},"maxRows":1,"maxBytes":1024}}`

// Import a Core-authenticated closed envelope to obtain an actual private
// Result; HTTP tests cannot manufacture or expose Core's private fields. Native
// source execution is a separate host/provider composition acceptance test.
func tableHTTPResult(t *testing.T, ctx context.Context, a facade4datatug.AccessActor, c facade4datatug.AccessTableReadCommand, q dataaccess.ResultRequest, agent bool, deny *bool) *dataaccess.Result {
	t.Helper()
	subject := a.Subject
	if agent {
		subject.Kind = dataaccess.Agent
	}
	fp := dataaccess.Fingerprint{Engine: "sqlite", Database: "controlled", EngineIdentity: "owned-test-source"}
	conn := dataaccess.ConnectionRef{Space: c.SpaceID, ID: models4datatug.AccessProtectionID(c.ProjectID, c.ConnectionID), Fingerprint: fp}
	protection := dataaccess.ConnectionProtection{ID: conn.ID, Fingerprint: fp, ReadOnly: true, ReadPosture: dataaccess.ReadAll, AgentRead: dataaccess.AgentInherit, Revision: 1}
	grants := []dataaccess.Grant{}
	digestBody, _ := json.Marshal(struct {
		Protection dataaccess.ConnectionProtection
		Grants     []dataaccess.Grant
	}{protection, grants})
	digest := sha256.Sum256(digestBody)
	if agent {
		// Core binds an agent's lease to its user's identity and access.
		agentUser := subject.Realm + "\x00" + subject.ID + "\x00" + hex.EncodeToString(digest[:])
		digestBody, _ = json.Marshal(struct {
			Protection dataaccess.ConnectionProtection
			Grants     []dataaccess.Grant
			AgentUser  string `json:"agentUser,omitempty"`
		}{protection, grants, agentUser})
		digest = sha256.Sum256(digestBody)
	}
	now := time.Now()
	payload := []byte(`{"columns":["name"],"rows":[["controlled"]],"preview":{"returnedRows":1,"hasMore":false,"complete":true}}`)
	hash := sha256.Sum256(payload)
	env := dataaccess.TableResultEnvelope{Payload: payload, Lease: dataaccess.TableResultLease{ResultLease: dataaccess.ResultLease{Version: 2, Subject: subject, Connection: conn, GrantSetDigest: hex.EncodeToString(digest[:]), Nonce: q.Nonce, RequestSHA256: q.RequestSHA256, PayloadSHA256: hex.EncodeToString(hash[:]), ServerTime: now, ExpiresAt: now.Add(time.Minute)}, Profile: dataaccess.TableReadProfile, Operation: c.Operation}}
	authority, e := dataaccess.NewAuthority(subject, conn, func(context.Context, dataaccess.ResolveRequest) (dataaccess.Resolution, error) {
		p := protection
		if deny != nil && *deny {
			p.ReadPosture = dataaccess.ReadNone
		}
		at := time.Now()
		return withTestAgentUser(dataaccess.Resolution{Subject: subject, Connection: conn, Protection: p, Grants: grants, ServerTime: at, ValidUntil: at.Add(time.Minute)}), nil
	})
	if e != nil {
		t.Fatal(e)
	}
	result, e := authority.ImportTableResult(ctx, q, now, c.Operation, env)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(result.Close)
	return result
}
func tablePath(agent bool) string {
	if agent {
		return "/v0/datatug/access/agent/table/read"
	}
	return "/v0/datatug/access/table/read"
}
func setTablePort(o *AccessControlRouteOptions, agent bool, f accessTableReadFunc) {
	if agent {
		o.AgentTableReader = f
	} else {
		o.TableReader = f
	}
}

func TestTableReadOptionalPortsDormantBeforeVerificationNoFallback(t *testing.T) {
	for _, agent := range []bool{false, true} {
		for _, typed := range []bool{false, true} {
			verifies := 0
			o := accessRouteTestOptions(new(accessRouteRecorder))
			o.Verifier = accessVerifierFunc(func(context.Context, string, bool) (facade4datatug.AccessActor, error) {
				verifies++
				return facade4datatug.AccessActor{}, nil
			})
			forbidden := accessTableReadFunc(func(context.Context, facade4datatug.AccessActor, facade4datatug.AccessTableReadCommand, dataaccess.ResultRequest) (*dataaccess.Result, error) {
				t.Fatal("other mode table fallback")
				return nil, nil
			})
			setTablePort(&o, !agent, forbidden)
			o.RecordReader = accessRecordReadFunc(func(context.Context, facade4datatug.AccessActor, facade4datatug.AccessRecordReadCommand, dataaccess.ResultRequest) (*dataaccess.Result, error) {
				t.Fatal("point fallback")
				return nil, nil
			})
			if typed {
				var missing accessTableReadFunc
				setTablePort(&o, agent, missing)
			}
			w := agentHTTP(t, agentRouter(o), http.MethodPost, tablePath(agent), tableReadBody, nil)
			if w.Code != 503 || w.Header().Get("Cache-Control") != "no-store" || verifies != 0 {
				t.Fatalf("dormant %d verifies=%d", w.Code, verifies)
			}
		}
	}
}
func TestTableReadCanonicalContractCredentialAndVersion2(t *testing.T) {
	for _, agent := range []bool{false, true} {
		o := accessRouteTestOptions(new(accessRouteRecorder))
		o.Service = nil
		calls := 0
		setTablePort(&o, agent, func(ctx context.Context, a facade4datatug.AccessActor, c facade4datatug.AccessTableReadCommand, q dataaccess.ResultRequest) (*dataaccess.Result, error) {
			calls++
			deadline, bounded := ctx.Deadline()
			if !bounded || deadline.After(a.ValidUntil) || a.Subject.Kind != dataaccess.User || a.Subject.ID != "uid" || a.Decision != nil {
				t.Fatal("verified actor/context changed")
			}
			canonical, _ := json.Marshal(c)
			hash := sha256.Sum256([]byte(tableReadBody))
			if string(canonical) != tableReadBody || q.RequestSHA256 != hex.EncodeToString(hash[:]) || q.Nonce != strings.Repeat("a", 32) {
				t.Fatalf("canonical scope/operation changed: %s %+v", canonical, q)
			}
			return tableHTTPResult(t, ctx, a, c, q, agent, nil), nil
		})
		w := agentHTTP(t, agentRouter(o), http.MethodPost, tablePath(agent), tableReadBody, nil)
		env, e := dataaccess.DecodeTableResultEnvelope(w.Body.Bytes())
		wantKind := dataaccess.User
		if agent {
			wantKind = dataaccess.Agent
		}
		if w.Code != 200 || e != nil || calls != 1 || env.Lease.Subject.Kind != wantKind || !bytes.Contains(env.Payload, []byte("controlled")) || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("v2 failed %d %s %v", w.Code, w.Body, e)
		}
		clear(env.Payload)
		if _, e = dataaccess.DecodeResultEnvelope(w.Body.Bytes()); e == nil {
			t.Fatal("v1 decoder accepted v2")
		}
	}
}
func TestTableReadStrictClosedTransportNeverDispatchesBadInput(t *testing.T) {
	for _, agent := range []bool{false, true} {
		o := accessRouteTestOptions(new(accessRouteRecorder))
		calls := 0
		setTablePort(&o, agent, func(context.Context, facade4datatug.AccessActor, facade4datatug.AccessTableReadCommand, dataaccess.ResultRequest) (*dataaccess.Result, error) {
			calls++
			return nil, nil
		})
		bad := []string{`{}`, `null`, tableReadBody + ` {}`, strings.Replace(tableReadBody, `"maxRows":1`, `"maxRows":0`, 1), strings.Replace(tableReadBody, `"maxRows":1`, `"maxRows":101`, 1), strings.Replace(tableReadBody, `"maxRows":1`, `"maxRows":-1`, 1), strings.Replace(tableReadBody, `"maxRows":1`, `"maxRows":1.5`, 1), strings.Replace(tableReadBody, `"maxBytes":1024`, `"maxBytes":0`, 1), strings.Replace(tableReadBody, `"maxBytes":1024`, `"maxBytes":262145`, 1), strings.Replace(tableReadBody, `"main"`, `""`, 1), strings.Replace(tableReadBody, `"customers"`, `"customer*"`, 1), strings.Replace(tableReadBody, `"customers"`, `"main.customers"`, 1), strings.Replace(tableReadBody, `"customers"`, `"\ud800"`, 1), strings.Replace(tableReadBody, `"main"`, `"\udc00"`, 1), strings.Replace(tableReadBody, `"customers"`, `"cust`+string([]byte{0xff})+`"`, 1), strings.Replace(tableReadBody, `"spaceID":"s"`, `"spaceID":"../s"`, 1), strings.Replace(tableReadBody, `"projectId":"p"`, `"projectId":"../p"`, 1), strings.Replace(tableReadBody, `"connectionId":"catalog"`, `"connectionId":"../c"`, 1), strings.Replace(tableReadBody, `"maxRows":1`, `"maxRows":1,"MaxRows":2`, 1), strings.Replace(tableReadBody, `"namespace":"main"`, `"namespace":"main","Namespace":"other"`, 1), strings.Replace(tableReadBody, `"operation":{`, `"operation":{"query":"SELECT secret",`, 1), strings.Replace(tableReadBody, `"spaceID":"s"`, `"spaceID":"s","subject":{"id":"owner"}`, 1)}
		router := agentRouter(o)
		for _, body := range bad {
			w := agentHTTP(t, router, http.MethodPost, tablePath(agent), body, nil)
			if w.Code != 400 || calls != 0 {
				t.Fatalf("bad input dispatched %d calls=%d body=%q response=%s", w.Code, calls, body, w.Body)
			}
		}
		for _, nonces := range [][]string{nil, {""}, {strings.Repeat("A", 32)}, {strings.Repeat("a", 31)}, {strings.Repeat("a", 32), strings.Repeat("a", 32)}} {
			w := agentHTTP(t, router, http.MethodPost, tablePath(agent), tableReadBody, func(r *http.Request) {
				r.Header.Del("X-DataTug-Result-Nonce")
				for _, n := range nonces {
					r.Header.Add("X-DataTug-Result-Nonce", n)
				}
			})
			if w.Code != 400 || calls != 0 {
				t.Fatal("bad nonce dispatched")
			}
		}
		for _, suffix := range []string{"?mode=user", "?"} {
			w := agentHTTP(t, router, http.MethodPost, tablePath(agent)+suffix, tableReadBody, nil)
			if w.Code != 400 || calls != 0 {
				t.Fatal("query input dispatched")
			}
		}
		w := agentHTTP(t, router, http.MethodPost, strings.Replace(tablePath(agent), "table", "%74able", 1), tableReadBody, nil)
		if w.Code != 400 || calls != 0 {
			t.Fatal("encoded alias dispatched")
		}
		for _, method := range []string{http.MethodGet, http.MethodPut, http.MethodDelete} {
			w := agentHTTP(t, router, method, tablePath(agent), tableReadBody, nil)
			if w.Code < 400 || calls != 0 {
				t.Fatal("wrong method dispatched")
			}
		}
	}
}
func TestTableReadWrongResultBindingAndPortFailuresReturnZeroData(t *testing.T) {
	for _, mode := range []string{"nil", "error", "partial-error", "v1", "operation", "nonce", "hash", "subject", "space", "project", "connection", "revoked", "cancelled", "expired"} {
		t.Run(mode, func(t *testing.T) {
			o := accessRouteTestOptions(new(accessRouteRecorder))
			parent, cancel := context.WithCancel(context.Background())
			defer cancel()
			original := o.Verifier
			o.Verifier = accessVerifierFunc(func(ctx context.Context, b string, d bool) (facade4datatug.AccessActor, error) {
				a, e := original.VerifyAccessActor(ctx, b, d)
				if mode == "expired" {
					a.ValidUntil = time.Now().Add(30 * time.Millisecond)
				}
				return a, e
			})
			var retained *dataaccess.Result
			o.TableReader = accessTableReadFunc(func(ctx context.Context, a facade4datatug.AccessActor, c facade4datatug.AccessTableReadCommand, q dataaccess.ResultRequest) (*dataaccess.Result, error) {
				if mode == "nil" {
					return nil, nil
				}
				if mode == "error" {
					return nil, facade4datatug.ErrAccessControlDenied
				}
				if mode == "v1" {
					retained = accessRetainedHTTPResult(t, ctx, a, q, nil)
					return retained, nil
				}
				switch mode {
				case "operation":
					c.Operation.MaxRows = 2
				case "nonce":
					q.Nonce = strings.Repeat("b", 32)
				case "hash":
					q.RequestSHA256 = strings.Repeat("b", 64)
				case "subject":
					a.Subject.ID = "other"
				case "space":
					c.SpaceID = "other"
				case "project":
					c.ProjectID = "other"
				case "connection":
					c.ConnectionID = "other"
				}
				denied := false
				retained = tableHTTPResult(t, ctx, a, c, q, false, &denied)
				switch mode {
				case "partial-error":
					return retained, facade4datatug.ErrAccessControlDenied
				case "revoked":
					denied = true
				case "cancelled":
					cancel()
				case "expired":
					<-ctx.Done()
				}
				return retained, nil
			})
			w := agentHTTP(t, agentRouter(o), http.MethodPost, tablePath(false), tableReadBody, func(r *http.Request) { *r = *r.WithContext(parent) })
			if w.Code < 400 || strings.Contains(w.Body.String(), "controlled") || strings.Contains(w.Body.String(), "payload") {
				t.Fatalf("bad result released %d %s", w.Code, w.Body)
			}
			if retained != nil {
				var data bytes.Buffer
				if retained.WritePayload(context.Background(), &data) == nil || data.Len() != 0 {
					t.Fatal("failed result not closed")
				}
			}
		})
	}
	// Agent route must refuse a trusted port that forgot to reduce the subject.
	o := accessRouteTestOptions(new(accessRouteRecorder))
	o.AgentTableReader = accessTableReadFunc(func(ctx context.Context, a facade4datatug.AccessActor, c facade4datatug.AccessTableReadCommand, q dataaccess.ResultRequest) (*dataaccess.Result, error) {
		return tableHTTPResult(t, ctx, a, c, q, false, nil), nil
	})
	w := agentHTTP(t, agentRouter(o), http.MethodPost, tablePath(true), tableReadBody, nil)
	if w.Code != 503 || strings.Contains(w.Body.String(), "controlled") {
		t.Fatal("User result escaped Agent route")
	}
}
func TestTableReadWriterFailureDoesNotAppendOrRetain(t *testing.T) {
	o := accessRouteTestOptions(new(accessRouteRecorder))
	o.TableReader = accessTableReadFunc(func(ctx context.Context, a facade4datatug.AccessActor, c facade4datatug.AccessTableReadCommand, q dataaccess.ResultRequest) (*dataaccess.Result, error) {
		return tableHTTPResult(t, ctx, a, c, q, false, nil), nil
	})
	r := httptest.NewRequest(http.MethodPost, tablePath(false), strings.NewReader(tableReadBody))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", "Bearer verified")
	r.Header.Set("X-DataTug-Result-Nonce", strings.Repeat("a", 32))
	w := &accessFailedResultWriter{header: make(http.Header)}
	accessControlHandler(o, "table-read")(w, r)
	if w.writes != 1 {
		t.Fatalf("appended error after failed write: %d", w.writes)
	}
	// Check the format-only adapter forwards the original bytes exactly once.
	var c facade4datatug.AccessTableReadCommand
	_ = json.Unmarshal([]byte(tableReadBody), &c)
	q := dataaccess.ResultRequest{Nonce: strings.Repeat("a", 32), RequestSHA256: strings.Repeat("b", 64)}
	a := facade4datatug.AccessActor{Subject: dataaccess.Subject{Realm: "realm", Kind: dataaccess.User, ID: "uid"}}
	result := tableHTTPResult(t, context.Background(), a, c, q, false, nil)
	var original bytes.Buffer
	if e := result.WriteEnvelope(context.Background(), &original); e != nil {
		t.Fatal(e)
	}
	target := httptest.NewRecorder()
	writer := accessTableResultWriter{output: &accessResultWriter{ResponseWriter: target}, command: c, request: q, subject: a.Subject}
	n, e := writer.Write(original.Bytes())
	if e != nil || n != original.Len() || !bytes.Equal(target.Body.Bytes(), original.Bytes()) {
		t.Fatal("authorized bytes changed")
	}
}

var _ io.Writer = (*accessTableResultWriter)(nil)

// Partial output is already outside revocation. The handler must return the
// I/O failure without appending a second error document to that prefix.
type accessPartialTableWriter struct {
	header http.Header
	body   bytes.Buffer
	writes int
}

func (w *accessPartialTableWriter) Header() http.Header { return w.header }
func (w *accessPartialTableWriter) WriteHeader(int)     {}
func (w *accessPartialTableWriter) Write(p []byte) (int, error) {
	w.writes++
	n := len(p) / 2
	_, _ = w.body.Write(p[:n])
	return n, io.ErrClosedPipe
}
func TestTableReadPartialWriterFailureDoesNotAppendError(t *testing.T) {
	o := accessRouteTestOptions(new(accessRouteRecorder))
	o.TableReader = accessTableReadFunc(func(ctx context.Context, a facade4datatug.AccessActor, c facade4datatug.AccessTableReadCommand, q dataaccess.ResultRequest) (*dataaccess.Result, error) {
		return tableHTTPResult(t, ctx, a, c, q, false, nil), nil
	})
	r := httptest.NewRequest(http.MethodPost, tablePath(false), strings.NewReader(tableReadBody))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", "Bearer verified")
	r.Header.Set("X-DataTug-Result-Nonce", strings.Repeat("a", 32))
	w := &accessPartialTableWriter{header: make(http.Header)}
	accessControlHandler(o, "table-read")(w, r)
	if w.writes != 1 || w.body.Len() == 0 || strings.Contains(w.body.String(), "ACCESS_CONTROL_UNAVAILABLE") {
		t.Fatalf("failed partial output appended: writes=%d", w.writes)
	}
}
