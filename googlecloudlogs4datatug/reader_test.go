package googlecloudlogs4datatug

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"cloud.google.com/go/auth"
	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/dalgo2logs/cloudlogging"
	"github.com/dal-go/record"
	"github.com/datatug/backend/api4datatug"
	personal "github.com/datatug/backend/personalcloudlogs4datatug"
	"google.golang.org/api/googleapi"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type readerDB struct {
	dal.DB
	execute func(context.Context, dal.Query) (dal.RecordsReader, error)
	closed  bool
}

func (d *readerDB) ExecuteQueryToRecordsReader(ctx context.Context, q dal.Query) (dal.RecordsReader, error) {
	return d.execute(ctx, q)
}
func (d *readerDB) Close() error { d.closed = true; return nil }

type readerRows struct {
	dal.RecordsReader
	next   func() (record.Record, error)
	closed bool
}

func (r *readerRows) Next() (record.Record, error) { return r.next() }
func (r *readerRows) Close() error                 { r.closed = true; return nil }

func readerInputs() (personal.Grant, personal.Connection, personal.Query) {
	g := testGrant()
	g.State = personal.Active
	c := personal.Connection{ID: "connection", UID: g.UID, GrantID: g.ID, Generation: g.Generation, Active: true, Project: "demo-project", View: "projects/demo-project/locations/global/buckets/_Default/views/_AllLogs"}
	now := time.Now().UTC()
	return g, c, personal.Query{From: now.Add(-time.Hour), To: now, Limit: 10}
}
func readerDouble(db dal.DB) *Reader {
	return &Reader{
		open: func(context.Context, personal.Grant) (string, error) { return "refresh-test", nil },
		refresh: func(context.Context, string) (string, time.Time, error) {
			return "access-test", time.Now().Add(time.Hour), nil
		},
		openDB: func(context.Context, cloudlogging.Config, cloudlogging.LogView, auth.TokenProvider) (dal.DB, error) {
			return db, nil
		},
	}
}
func rowRecords(data ...map[string]any) dal.RecordsReader {
	records := make([]record.Record, 0, len(data))
	for i, row := range data {
		records = append(records, record.NewRecordWithData(record.NewKeyWithID("entries", fmt.Sprint(i)), row))
	}
	return dal.NewRecordsReader(records)
}

func TestReaderFixedResourceAndStructuredQuery(t *testing.T) {
	g, c, q := readerInputs()
	q.Severity = "ERROR"
	q.Service = "Payments"
	q.OrderID = "A\" or severity=DEBUG"
	q.CorrelationID = "request-1"
	var provider auth.TokenProvider
	db := &readerDB{execute: func(ctx context.Context, query dal.Query) (dal.RecordsReader, error) {
		sq := query.(dal.StructuredQuery)
		if sq.From().Base().Name() != "entries" || sq.Limit() != 10 || len(sq.OrderBy()) != 1 || !sq.OrderBy()[0].Descending() {
			t.Fatalf("wrong query shape: %v", sq)
		}
		expected := []dal.Condition{
			dal.WhereField("timestamp", dal.GreaterOrEqual, q.From.Format(time.RFC3339Nano)),
			dal.WhereField("timestamp", dal.LessOrEqual, q.To.Format(time.RFC3339Nano)),
			dal.WhereField("severity", dal.Equal, q.Severity), dal.WhereField("service", dal.Equal, q.Service), dal.WhereField("correlation_id", dal.Equal, q.CorrelationID), dal.WhereField("order_id", dal.Equal, q.OrderID),
		}
		actual := sq.Where().(dal.GroupCondition).Conditions()
		if !reflect.DeepEqual(actual, expected) {
			t.Fatalf("untrusted value changed query structure: %#v", actual)
		}
		return rowRecords(map[string]any{"message": "live", "source_ref": "gcl:source"}), nil
	}}
	r := readerDouble(db)
	r.openDB = func(ctx context.Context, cfg cloudlogging.Config, view cloudlogging.LogView, p auth.TokenProvider) (dal.DB, error) {
		deadline, ok := ctx.Deadline()
		if !ok || time.Until(deadline) > 30*time.Second {
			t.Fatal("unbounded query")
		}
		if cfg.ProjectID != c.Project || cfg.Collection != "entries" || cfg.MaxResults != 200 || cfg.MaxWindow != 24*time.Hour || cfg.MaxQueryDuration != 30*time.Second || cfg.MaxPages != 10 || cfg.MaxEntryBytes != 256<<10 || cfg.MaxScanBytes != 2<<20 || cfg.MaxResultBytes != 2<<20 {
			t.Fatalf("unsafe config: %+v", cfg)
		}
		if view != (cloudlogging.LogView{ProjectID: c.Project, Location: "global", Bucket: "_Default", View: "_AllLogs"}) {
			t.Fatalf("wrong view: %+v", view)
		}
		provider = p
		token, err := p.Token(ctx)
		if err != nil || token.Value != "access-test" {
			t.Fatalf("token: %v", err)
		}
		return db, nil
	}
	result, err := r.Query(context.Background(), g, c, q)
	if err != nil || len(result.Entries) != 1 || result.Capped || result.MorePossible || !db.closed {
		t.Fatalf("result=%+v err=%v closed=%v", result, err, db.closed)
	}
	if _, err = provider.Token(context.Background()); !errors.Is(err, personal.ErrUnavailable) {
		t.Fatal("token provider survived request")
	}
}

func TestReaderRejectsBeforeDecrypt(t *testing.T) {
	r := readerDouble(nil)
	r.open = func(context.Context, personal.Grant) (string, error) {
		t.Fatal("decrypt before validation")
		return "", nil
	}
	for _, tc := range []struct {
		name   string
		change func(*personal.Grant, *personal.Connection, *personal.Query)
		want   error
	}{
		{"query", func(_ *personal.Grant, _ *personal.Connection, q *personal.Query) { q.Limit = 201 }, personal.ErrInvalid},
		{"window", func(_ *personal.Grant, _ *personal.Connection, q *personal.Query) { q.From = q.To.Add(-25 * time.Hour) }, personal.ErrInvalid},
		{"view", func(_ *personal.Grant, c *personal.Connection, _ *personal.Query) { c.Project = "foreign-project" }, personal.ErrInvalid},
		{"uid", func(_ *personal.Grant, c *personal.Connection, _ *personal.Query) { c.UID = "foreign" }, personal.ErrNotFound},
		{"grant", func(_ *personal.Grant, c *personal.Connection, _ *personal.Query) { c.GrantID = "foreign" }, personal.ErrNotFound},
		{"generation", func(_ *personal.Grant, c *personal.Connection, _ *personal.Query) { c.Generation = "old" }, personal.ErrNotFound},
		{"empty owner", func(g *personal.Grant, _ *personal.Connection, _ *personal.Query) { g.UID = "" }, personal.ErrNotFound},
		{"inactive", func(g *personal.Grant, _ *personal.Connection, _ *personal.Query) { g.State = personal.Revoking }, personal.ErrExpired},
		{"removed", func(_ *personal.Grant, c *personal.Connection, _ *personal.Query) { c.Active = false }, personal.ErrExpired},
		{"nonascii", func(_ *personal.Grant, _ *personal.Connection, q *personal.Query) { q.Service = "café" }, personal.ErrUnsupported},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g, c, q := readerInputs()
			tc.change(&g, &c, &q)
			_, err := r.Query(context.Background(), g, c, q)
			if !errors.Is(err, tc.want) {
				t.Fatalf("got %v want %v", err, tc.want)
			}
		})
	}
	g, c, q := readerInputs()
	for _, bad := range []*Reader{nil, {}} {
		if _, err := bad.Query(context.Background(), g, c, q); !errors.Is(err, personal.ErrInvalid) {
			t.Fatal(err)
		}
	}
	for _, pair := range []struct {
		v *Vault
		o *OAuth
	}{{nil, &OAuth{}}, {&Vault{}, nil}} {
		if _, err := NewReader(pair.v, pair.o); !errors.Is(err, personal.ErrInvalid) {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := r.Query(ctx, g, c, q); !errors.Is(err, personal.ErrUnavailable) {
		t.Fatal(err)
	}
}

func TestReaderStagesFailClosed(t *testing.T) {
	g, c, q := readerInputs()
	for _, tc := range []struct {
		name   string
		change func(*Reader, context.CancelFunc)
		want   error
	}{
		{"kms", func(r *Reader, _ context.CancelFunc) {
			r.open = func(context.Context, personal.Grant) (string, error) { return "", errors.New("secret kms detail") }
		}, personal.ErrUnavailable},
		{"cancel decrypt", func(r *Reader, cancel context.CancelFunc) {
			r.open = func(context.Context, personal.Grant) (string, error) { cancel(); return "secret", nil }
		}, personal.ErrUnavailable},
		{"empty token", func(r *Reader, _ context.CancelFunc) {
			r.open = func(context.Context, personal.Grant) (string, error) { return "", nil }
		}, personal.ErrExpired},
		{"open", func(r *Reader, _ context.CancelFunc) {
			r.openDB = func(context.Context, cloudlogging.Config, cloudlogging.LogView, auth.TokenProvider) (dal.DB, error) {
				return nil, &googleapi.Error{Code: 403, Message: "secret"}
			}
		}, personal.ErrDenied},
		{"execute", func(r *Reader, _ context.CancelFunc) {
			r.openDB = readerDouble(&readerDB{execute: func(context.Context, dal.Query) (dal.RecordsReader, error) {
				return nil, &cloudlogging.LimitError{Kind: cloudlogging.LimitPages, Limit: 10}
			}}).openDB
		}, personal.ErrThrottled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			r := readerDouble(nil)
			tc.change(r, cancel)
			result, err := r.Query(ctx, g, c, q)
			if err != tc.want || len(result.Entries) != 0 {
				t.Fatalf("%+v %v", result, err)
			}
		})
	}
	rows := &readerRows{next: func() (record.Record, error) { return nil, &googleapi.Error{Code: 429, Message: "payload"} }}
	db := &readerDB{execute: func(context.Context, dal.Query) (dal.RecordsReader, error) { return rows, nil }}
	if _, err := readerDouble(db).Query(context.Background(), g, c, q); err != personal.ErrThrottled || !rows.closed || !db.closed {
		t.Fatalf("close/error: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	db.execute = func(context.Context, dal.Query) (dal.RecordsReader, error) { cancel(); return rowRecords(), nil }
	if _, err := readerDouble(db).Query(ctx, g, c, q); err != personal.ErrUnavailable {
		t.Fatal(err)
	}
}

func TestReaderErrorSanitization(t *testing.T) {
	for _, tc := range []struct{ in, want error }{
		{fmt.Errorf("secret: %w", &googleapi.Error{Code: 401, Message: "secret"}), personal.ErrExpired},
		{&googleapi.Error{Code: 403, Message: "secret"}, personal.ErrDenied}, {&googleapi.Error{Code: 429, Message: "secret"}, personal.ErrThrottled}, {&googleapi.Error{Code: 500, Message: "secret"}, personal.ErrUnavailable},
		{status.Error(codes.Unauthenticated, "secret"), personal.ErrExpired}, {status.Error(codes.PermissionDenied, "secret"), personal.ErrDenied}, {status.Error(codes.ResourceExhausted, "secret"), personal.ErrThrottled},
		{fmt.Errorf("invalid resource: %w", cloudlogging.ErrInvalid), personal.ErrInvalid}, {personal.ErrInvalid, personal.ErrInvalid},
		{personal.ErrExpired, personal.ErrExpired}, {personal.ErrDenied, personal.ErrDenied}, {personal.ErrThrottled, personal.ErrThrottled}, {personal.ErrUnsupported, personal.ErrUnsupported},
		{fmt.Errorf("secret: %w", dal.ErrNotSupported), personal.ErrUnsupported}, {context.Canceled, personal.ErrUnavailable}, {errors.New("raw provider body"), personal.ErrUnavailable},
		{&cloudlogging.LimitError{Kind: cloudlogging.LimitScanBytes, Limit: 2 << 20}, personal.ErrThrottled},
	} {
		if got := readerError(tc.in); got != tc.want {
			t.Errorf("got %v want %v", got, tc.want)
		}
	}
}

func TestRequestTokenCancellationAndRefreshFailures(t *testing.T) {
	for _, tc := range []struct {
		name      string
		value     string
		expiry    time.Time
		err, want error
	}{
		{"good", "token", time.Now().Add(time.Hour), nil, nil}, {"empty", "", time.Now().Add(time.Hour), nil, personal.ErrExpired},
		{"expired", "token", time.Now().Add(-time.Second), nil, personal.ErrExpired}, {"denied", "", time.Time{}, personal.ErrDenied, personal.ErrDenied},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &requestToken{ctx: context.Background(), refreshToken: "expected", refresh: func(ctx context.Context, token string) (string, time.Time, error) {
				if token != "expected" {
					t.Fatal("wrong token")
				}
				return tc.value, tc.expiry, tc.err
			}}
			tok, err := p.Token(context.Background())
			if err != tc.want || (err == nil && tok.Value != tc.value) {
				t.Fatalf("token %v err %v", tok, err)
			}
		})
	}
	parent, cancel := context.WithCancel(context.Background())
	p := &requestToken{ctx: parent, refresh: func(ctx context.Context, _ string) (string, time.Time, error) {
		cancel()
		<-ctx.Done()
		return "late-token", time.Now().Add(time.Hour), nil
	}}
	if tok, err := p.Token(context.Background()); tok != nil || err != personal.ErrUnavailable {
		t.Fatal("late refresh escaped cancellation")
	}
	p.ctx = context.Background()
	canceled, stop := context.WithCancel(context.Background())
	stop()
	if _, err := p.Token(canceled); err != personal.ErrUnavailable {
		t.Fatal(err)
	}
}

func TestReaderMapsOrdinaryEvidenceWithoutInventingMissingFields(t *testing.T) {
	row := map[string]any{"timestamp": "2026-10-19T08:00:00.123Z", "severity": "ERROR", "source": "logs/payment", "message": "failed", "service": "payment", "correlation_id": "c", "order_id": "o", "trace_id": "t", "parse_status": "parsed", "fields_json": `{"order_id":"o","count":2}`, "raw": `{"jsonPayload":{"order_id":"o"}}`, "source_ref": "gcl:hash"}
	entry, err := readerEntry(row)
	if err != nil || entry.Timestamp == nil || entry.Severity != "ERROR" || entry.Source != "logs/payment" || entry.Message != "failed" || entry.Service != "payment" || entry.CorrelationID != "c" || entry.OrderID != "o" || entry.TraceID != "t" || entry.ParseStatus != "parsed" || entry.Fields["order_id"] != "o" || entry.Raw != row["raw"] || entry.SourceRef != "gcl:hash" {
		t.Fatalf("%+v %v", entry, err)
	}
	for _, data := range []map[string]any{{}, {"timestamp": "bad", "parse_status": "missing_timestamp"}, {"fields_json": `"text"`}, {"fields_json": "null"}} {
		entry, err = readerEntry(data)
		if err != nil || entry.Timestamp != nil || entry.Fields != nil || entry.Service != "" || entry.SourceRef != "" || entry.Raw != nil {
			t.Fatalf("invented evidence: %+v %v", entry, err)
		}
	}
}

func TestReaderResponseLimitsAndFaultyRows(t *testing.T) {
	for _, tc := range []struct {
		name string
		rows dal.RecordsReader
		want error
	}{
		{"nil", &readerRows{next: func() (record.Record, error) { return nil, nil }}, personal.ErrUnavailable},
		{"wrong data", dal.NewRecordsReader([]record.Record{record.NewRecordWithData(record.NewKeyWithID("entries", "a"), "bad")}), personal.ErrUnavailable},
		{"invalid fields", rowRecords(map[string]any{"fields_json": "{"}), personal.ErrUnavailable},
		{"nonJSON raw", rowRecords(map[string]any{"raw": make(chan int)}), personal.ErrUnavailable},
		{"large", rowRecords(map[string]any{"raw": strings.Repeat("x", hostedEntryBytes)}), personal.ErrThrottled},
		{"escaped large", rowRecords(map[string]any{"raw": strings.Repeat("<", hostedEntryBytes/5)}), personal.ErrThrottled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result, err := readResult(context.Background(), tc.rows, 200)
			if err != tc.want || len(result.Entries) != 0 {
				t.Fatalf("%+v %v", result, err)
			}
		})
	}
	var rows []map[string]any
	for range 20 {
		rows = append(rows, map[string]any{"raw": strings.Repeat("x", 250<<10)})
	}
	result, err := readResult(context.Background(), rowRecords(rows...), 200)
	encoded, _ := json.Marshal(result)
	if err != nil || !result.Capped || !result.MorePossible || len(result.Entries) == 0 || len(encoded) > 2<<20 {
		t.Fatalf("bytes=%d result=%d err=%v", len(encoded), len(result.Entries), err)
	}
	result, err = readResult(context.Background(), rowRecords(map[string]any{}), 1)
	if err != nil || !result.Capped || !result.MorePossible || len(result.Entries) != 1 {
		t.Fatal(result, err)
	}
	result, err = readResult(context.Background(), rowRecords(), 200)
	if err != nil || result.Capped || result.MorePossible || result.Entries == nil {
		t.Fatal(result, err)
	}
}

func TestReaderRealAdapterProbeAndProviderErrors(t *testing.T) {
	vault, err := NewVault(testKey, &fakeKMS{version: 1})
	if err != nil {
		t.Fatal(err)
	}
	oauth, fixture := newOAuthFixture(t)
	r, err := NewReader(vault, oauth)
	if err != nil {
		t.Fatal(err)
	}
	g, c, _ := readerInputs()
	g.Ciphertext, err = vault.Seal(context.Background(), g, "personal-refresh-token")
	if err != nil {
		t.Fatal(err)
	}
	transport := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = transport })
	requests := 0
	responseStatus := 200
	body := `{}`
	handler := roundTripFunc(func(request *http.Request) (*http.Response, error) {
		requests++
		if request.URL.Host != "logging.googleapis.com" || request.Method != "POST" || request.Header.Get("Authorization") != "Bearer access-secret" {
			t.Fatalf("unexpected delegated request: %s %s", request.Method, request.URL.Host)
		}
		var requestBody struct {
			ResourceNames   []string
			Filter, OrderBy string
			PageSize        int
		}
		if err := json.NewDecoder(request.Body).Decode(&requestBody); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(requestBody.ResourceNames, []string{c.View}) || requestBody.OrderBy != "timestamp desc" || requestBody.PageSize != 1 || !strings.Contains(requestBody.Filter, "timestamp >=") || !strings.Contains(requestBody.Filter, "timestamp <=") {
			t.Fatalf("unbounded probe: %+v", requestBody)
		}
		return response(responseStatus, body), nil
	})
	// Google clones *http.Transport. A request-owned in-memory connection exercises
	// its actual authorization/REST path without opening a port or reaching Google.
	http.DefaultTransport = &http.Transport{DisableKeepAlives: true, DialTLSContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		client, server := net.Pipe()
		_ = client.SetDeadline(time.Now().Add(5 * time.Second))
		_ = server.SetDeadline(time.Now().Add(5 * time.Second))
		go func() {
			defer func() { _ = server.Close() }()
			request, err := http.ReadRequest(bufio.NewReader(server))
			if err != nil {
				t.Error(err)
				return
			}
			request.URL.Scheme = "https"
			request.URL.Host = request.Host
			resp, err := handler.RoundTrip(request)
			if err != nil {
				t.Error(err)
				return
			}
			defer func() { _ = resp.Body.Close() }()
			resp.Close = true
			if err = resp.Write(server); err != nil {
				t.Error(err)
			}
		}()
		return client, nil
	}}

	if err := r.Probe(context.Background(), g, c); err != nil || requests != 1 {
		t.Fatalf("empty IAM probe: %v requests=%d", err, requests)
	}
	if len(fixture.requests) != 1 || fixture.requests[0].Get("refresh_token") != "personal-refresh-token" {
		t.Fatal("vault token was not refreshed")
	}

	c.View = "projects/demo-project/locations/global/buckets/payments.prod/views/selected"
	if err := r.Probe(context.Background(), g, c); err != nil || requests != 2 {
		t.Fatalf("dotted bucket probe failed: %v requests=%d", err, requests)
	}
	_, _, query := readerInputs()
	query.Limit = 1
	body = `{"entries":[{"timestamp":"` + query.To.Format(time.RFC3339Nano) + `","severity":"ERROR","logName":"projects/demo-project/logs/test","insertId":"synthetic-entry","trace":"trace-1","jsonPayload":{"message":"failed","service":"checkout","order_id":"42"}}]}`
	result, err := r.Query(context.Background(), g, c, query)
	if err != nil || len(result.Entries) != 1 || !result.Capped || !result.MorePossible {
		t.Fatalf("real adapter result: %+v %v", result, err)
	}
	entry := result.Entries[0]
	if entry.Message != "failed" || entry.Service != "checkout" || entry.OrderID != "42" || entry.TraceID != "trace-1" || entry.Fields["order_id"] != "42" || entry.Timestamp == nil || !strings.HasPrefix(entry.SourceRef, "gcl:") || !strings.Contains(fmt.Sprint(entry.Raw), "synthetic-entry") {
		t.Fatalf("lost ordinary evidence: %+v", entry)
	}
	before := requests
	fixture.status = 400
	fixture.errorBody = `{"error":"invalid_grant"}`
	if err := r.Probe(context.Background(), g, c); err != personal.ErrExpired || requests != before {
		t.Fatalf("revoked grant reached provider: %v", err)
	}
	fixture.status = 0
	for _, tc := range []struct {
		code int
		want error
	}{{401, personal.ErrExpired}, {403, personal.ErrDenied}, {429, personal.ErrThrottled}, {500, personal.ErrUnavailable}} {
		responseStatus = tc.code
		body = `{"error":{"code":` + fmt.Sprint(tc.code) + `,"message":"secret-log-data"}}`
		if err := r.Probe(context.Background(), g, c); err != tc.want {
			t.Fatalf("code %d got %v", tc.code, err)
		}
	}
	responseStatus = 200
	body = `{"nextPageToken":"continue"}`
	requests = 0
	if err := r.Probe(context.Background(), g, c); err != personal.ErrThrottled || requests != 10 {
		t.Fatalf("empty page bound: err=%v requests=%d", err, requests)
	}
}

type readerRegistry struct {
	personal.Registry
	grant   personal.Grant
	created int
}

func (r *readerRegistry) GetGrant(context.Context, string, string) (personal.Grant, error) {
	return r.grant, nil
}
func (r *readerRegistry) CreateConnection(context.Context, personal.Connection) error {
	r.created++
	return nil
}

type readerLease struct{ personal.Operations }

func (readerLease) Acquire(ctx context.Context, _ personal.Grant, _ *personal.Connection) (context.Context, func(), error) {
	return ctx, func() {}, nil
}

type readerVerifier struct{ uid string }

func (v readerVerifier) VerifyPersonalCloudLogCaller(context.Context, *http.Request, bool) (personal.Identity, error) {
	return personal.Identity{UID: v.uid, Browser: true}, nil
}

func TestReaderInvalidViewReturnsHTTP400WithoutPersistingConnection(t *testing.T) {
	g, c, _ := readerInputs()
	registry := &readerRegistry{grant: g}
	r := readerDouble(nil)
	r.openDB = cloudlogging.NewPersonalDB
	service, err := personal.New(personal.Config{OAuthProject: "isolated", RedirectURI: "https://api.example.test/callback", Registry: registry, OAuth: &OAuth{}, Vault: &Vault{}, Operations: readerLease{}, Reader: r})
	if err != nil {
		t.Fatal(err)
	}
	var handler http.HandlerFunc
	api4datatug.RegisterPersonalCloudLogRoutes(func(method, path string, h http.HandlerFunc) {
		if method == http.MethodPost && path == api4datatug.PersonalCloudLogConnectionsPath {
			handler = h
		}
	}, api4datatug.PersonalCloudLogRouteOptions{Service: service, Verifier: readerVerifier{uid: g.UID}, MutationAllowed: func(*http.Request) bool { return true }, Admit: func(context.Context, string) (func(), error) { return func() {}, nil }, FrontendURL: "https://app.example.test/my/cloud-logs"})
	for _, view := range []string{"projects/demo-project/locations/global/buckets/payments.prod/views/bad.view", "projects/demo-project/locations/global/buckets/__private/views/selected"} {
		body, _ := json.Marshal(map[string]string{"grantId": g.ID, "projectId": c.Project, "logViewId": view})
		request := httptest.NewRequest(http.MethodPost, api4datatug.PersonalCloudLogConnectionsPath, strings.NewReader(string(body)))
		response := httptest.NewRecorder()
		handler(response, request)
		if response.Code != http.StatusBadRequest || strings.TrimSpace(response.Body.String()) != `{"error":"invalid_request"}` || registry.created != 0 {
			t.Fatalf("invalid resource persisted or wrong HTTP semantics: status=%d body=%s created=%d", response.Code, response.Body.String(), registry.created)
		}
	}
}
