package googlecloudlogs4datatug

import (
	"context"
	"io"
	"strings"
	"time"

	"cloud.google.com/go/auth"
	"github.com/dal-go/dalgo/dal"
	personal "github.com/datatug/backend/personalcloudlogs4datatug"
)

const hostedEntryBytes = 256 << 10

// Reader performs request-scoped delegated reads. The domain Service must acquire
// a generation lease before calling it and reauthorize before publishing results.
// It retains neither credentials nor results across requests.
type Reader struct {
	open     func(context.Context, personal.Grant) (string, error)
	refresh  func(context.Context, string) (string, time.Time, error)
	openDB   func(context.Context, LogViewConfig, LogView, auth.TokenProvider) (dal.DB, error)
	classify func(error) error
}

var _ personal.Reader = (*Reader)(nil)

// LogView names one fixed project-local Cloud Logging view.
type LogView struct {
	ProjectID, Location, Bucket, View string
}

// LogViewConfig is trusted server configuration for one request-scoped,
// read-only log-view database. The Reader fixes every value; an adapter must
// enforce every limit exactly and never widen one.
type LogViewConfig struct {
	ID, ProjectID, Collection string
	MaxResults                int
	MaxWindow                 time.Duration
	MaxQueryDuration          time.Duration
	MaxPages                  int // provider API pages
	MaxEntryBytes             int // complete mapped entry plus response envelope allowance
	MaxScanBytes              int // all entries examined, including local predicate misses
	MaxResultBytes            int // entries returned after local predicate checks
}

// LogViewAdapter is the host-composed log engine. Open builds a request-scoped
// read-only DALgo database for one view; the token provider's Token(ctx) must be
// used for every provider request, and a returned io.Closer is closed after the
// request. Classify translates the adapter's own errors, wherever they surface
// (open, query or row read), to personal.ErrInvalid for an invalid view and
// personal.ErrThrottled for an exceeded limit; any other error is returned
// unchanged and classified by the Reader.
type LogViewAdapter struct {
	Open     func(context.Context, LogViewConfig, LogView, auth.TokenProvider) (dal.DB, error)
	Classify func(error) error
}

// NewReader fails closed unless every dependency, including both adapter
// functions, is supplied.
func NewReader(vault *Vault, oauth *OAuth, adapter LogViewAdapter) (*Reader, error) {
	if vault == nil || oauth == nil || adapter.Open == nil || adapter.Classify == nil {
		return nil, personal.ErrInvalid
	}
	return &Reader{open: vault.Open, refresh: oauth.Refresh, openDB: adapter.Open, classify: adapter.Classify}, nil
}

func (r *Reader) readerError(err error) error { return readerError(r.classify(err)) }

// Probe executes entries.list even when the view is empty. No schema-only
// discovery, local metadata or successful token refresh can prove view IAM.
func (r *Reader) Probe(ctx context.Context, grant personal.Grant, connection personal.Connection) error {
	now := time.Now().UTC()
	_, err := r.Query(ctx, grant, connection, personal.Query{From: now.Add(-personal.MaxWindow), To: now, Limit: 1})
	return err
}

func (r *Reader) Query(ctx context.Context, grant personal.Grant, connection personal.Connection, query personal.Query) (personal.Result, error) {
	if r == nil || r.open == nil || r.refresh == nil || r.openDB == nil || r.classify == nil {
		return personal.Result{}, personal.ErrInvalid
	}
	query, err := personal.ValidateQuery(query)
	if err != nil {
		return personal.Result{}, err
	}
	if err = personal.ValidateView(connection.Project, connection.View); err != nil {
		return personal.Result{}, err
	}
	if grant.UID == "" || grant.ID == "" || grant.Generation == "" || connection.UID != grant.UID || connection.GrantID != grant.ID || connection.Generation != grant.Generation {
		return personal.Result{}, personal.ErrNotFound
	}
	if grant.State != personal.Active || !connection.Active {
		return personal.Result{}, personal.ErrExpired
	}
	for _, value := range []string{query.Service, query.OrderID, query.CorrelationID} {
		for _, char := range value {
			if char > 127 {
				return personal.Result{}, personal.ErrUnsupported
			}
		}
	}
	ctx, cancel := context.WithTimeout(ctx, personal.QueryTimeout)
	defer cancel()
	if ctx.Err() != nil {
		return personal.Result{}, personal.ErrUnavailable
	}
	token, err := r.open(ctx, grant)
	if err != nil {
		return personal.Result{}, r.readerError(err)
	}
	if ctx.Err() != nil {
		return personal.Result{}, personal.ErrUnavailable
	}
	if token == "" {
		return personal.Result{}, personal.ErrExpired
	}
	parts := strings.Split(connection.View, "/") // ValidateView proved the exact eight-part shape.
	view := LogView{ProjectID: connection.Project, Location: parts[3], Bucket: parts[5], View: parts[7]}
	config := LogViewConfig{ID: "personal-cloud-logs", ProjectID: connection.Project, Collection: "entries", MaxResults: personal.MaxEntries, MaxWindow: personal.MaxWindow, MaxQueryDuration: personal.QueryTimeout, MaxPages: 10, MaxEntryBytes: hostedEntryBytes, MaxScanBytes: personal.MaxResponseBytes, MaxResultBytes: personal.MaxResponseBytes}
	provider := &requestToken{ctx: ctx, refreshToken: token, refresh: r.refresh}
	db, err := r.openDB(ctx, config, view, provider)
	if err != nil {
		return personal.Result{}, r.readerError(err)
	}
	if closer, ok := db.(io.Closer); ok {
		defer func() { _ = closer.Close() }()
	}
	rows, err := db.ExecuteQueryToRecordsReader(ctx, readerQuery(query))
	if err != nil {
		return personal.Result{}, r.readerError(err)
	}
	defer func() { _ = rows.Close() }()
	result, err := readResult(ctx, rows, query.Limit, r.readerError)
	if ctx.Err() != nil {
		return personal.Result{}, personal.ErrUnavailable
	}
	return result, err
}

func readerQuery(query personal.Query) dal.StructuredQuery {
	q := dal.From(dal.NewRootCollectionRef("entries", "")).NewQuery().
		WhereField("timestamp", dal.GreaterOrEqual, query.From.Format(time.RFC3339Nano)).
		WhereField("timestamp", dal.LessOrEqual, query.To.Format(time.RFC3339Nano))
	for _, filter := range []struct{ name, value string }{{"severity", query.Severity}, {"service", query.Service}, {"correlation_id", query.CorrelationID}, {"order_id", query.OrderID}} {
		if filter.value != "" {
			q = q.WhereField(filter.name, dal.Equal, filter.value)
		}
	}
	return q.OrderBy(dal.DescendingField("timestamp")).Limit(query.Limit).SelectIntoRecord(nil)
}

type requestToken struct {
	ctx          context.Context
	refreshToken string
	refresh      func(context.Context, string) (string, time.Time, error)
}

// Token combines the adapter's cancellation with the enclosing generation lease.
// It deliberately has no reusable token cache or background refresh goroutine.
func (p *requestToken) Token(ctx context.Context) (*auth.Token, error) {
	if p.ctx.Err() != nil || ctx.Err() != nil {
		return nil, personal.ErrUnavailable
	}
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(p.ctx, cancel)
	defer stop()
	defer cancel()
	value, expiry, err := p.refresh(ctx, p.refreshToken)
	if ctx.Err() != nil || p.ctx.Err() != nil {
		return nil, personal.ErrUnavailable
	}
	if err != nil {
		return nil, readerError(err)
	}
	if value == "" || !expiry.After(time.Now()) {
		return nil, personal.ErrExpired
	}
	return &auth.Token{Value: value, Type: "Bearer", Expiry: expiry}, nil
}
