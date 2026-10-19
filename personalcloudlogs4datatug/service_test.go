package personalcloudlogs4datatug

import (
	"context"
	"crypto/rand"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"
)

type registryFake struct {
	completions map[string]Completion
	mu          sync.Mutex
	pending     map[string]Pending
	grants      map[string]Grant
	subjects    map[string]string
	connections map[string]Connection
}

func newRegistry() *registryFake {
	return &registryFake{completions: map[string]Completion{}, pending: map[string]Pending{}, grants: map[string]Grant{}, subjects: map[string]string{}, connections: map[string]Connection{}}
}
func (r *registryFake) SavePending(_ context.Context, p Pending) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.pending[p.StateHash] = p
	return nil
}
func (r *registryFake) ConsumePending(_ context.Context, hash string, now time.Time) (Pending, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	p, ok := r.pending[hash]
	if !ok || !p.ExpiresAt.After(now) {
		return Pending{}, ErrUnauthorized
	}
	delete(r.pending, hash)
	return p, nil
}

func (r *registryFake) GetGrant(_ context.Context, uid, id string) (Grant, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	g, ok := r.grants[id]
	if !ok || g.UID != uid {
		return Grant{}, ErrNotFound
	}
	return g, nil
}
func (r *registryFake) List(_ context.Context, uid string) (Listing, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	result := Listing{Grants: []GrantInfo{}, Connections: []Connection{}}
	for _, g := range r.grants {
		if g.UID == uid {
			result.Grants = append(result.Grants, g.Info())
		}
	}
	for _, c := range r.connections {
		if c.UID == uid {
			result.Connections = append(result.Connections, c)
		}
	}
	return result, nil
}
func (r *registryFake) GetConnection(_ context.Context, uid, id string) (Connection, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	c, ok := r.connections[id]
	if !ok || c.UID != uid {
		return Connection{}, ErrNotFound
	}
	return c, nil
}
func (r *registryFake) CreateConnection(_ context.Context, c Connection) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	g := r.grants[c.GrantID]
	if g.UID != c.UID || g.State != Active || g.Generation != c.Generation {
		return ErrExpired
	}
	r.connections[c.ID] = c
	return nil
}
func (r *registryFake) RemoveConnection(_ context.Context, uid, id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	c, ok := r.connections[id]
	if !ok || c.UID != uid {
		return ErrNotFound
	}
	c.Active = false
	r.connections[id] = c
	return nil
}
func (r *registryFake) BeginDisconnect(_ context.Context, uid, id string, now time.Time) (Grant, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	g, ok := r.grants[id]
	if !ok || g.UID != uid {
		return Grant{}, ErrNotFound
	}
	if g.State == Retired {
		return Grant{}, ErrConflict
	}
	g.State = Revoking
	g.DisconnectAt = now
	r.grants[id] = g
	for key, c := range r.connections {
		if c.GrantID == id {
			c.Active = false
			r.connections[key] = c
		}
	}
	return g, nil
}
func (r *registryFake) FinishCleanup(_ context.Context, id, generation string, confirmed bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	g := r.grants[id]
	if g.Generation != generation || g.State != Revoking {
		return ErrConflict
	}
	g.State = Retired
	g.RevocationConfirmed = &confirmed
	g.Ciphertext = nil
	r.grants[id] = g
	delete(r.subjects, g.OAuthProject+"/"+g.Subject)
	return nil
}

type oauthFake struct {
	mu       sync.Mutex
	starts   []Authorization
	identity GoogleIdentity
	err      error
	exchange Exchange
}

func (o *oauthFake) AuthorizationURL(a Authorization) (string, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.starts = append(o.starts, a)
	return "https://accounts.google.com/consent", o.err
}
func (o *oauthFake) Exchange(_ context.Context, e Exchange) (GoogleIdentity, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.exchange = e
	return o.identity, o.err
}

type vaultFake struct{ err error }

func (v vaultFake) Seal(_ context.Context, _ Grant, token string) ([]byte, error) {
	if token != "secret" {
		return nil, ErrInvalid
	}
	return []byte("encrypted"), v.err
}

type operationsFake struct {
	acquireErr, cleanupErr error
	confirmed              bool
	released               int
	cleanup                func(Grant)
}

func (o *operationsFake) Acquire(ctx context.Context, _ Grant, _ *Connection) (context.Context, func(), error) {
	return ctx, func() { o.released++ }, o.acquireErr
}
func (o *operationsFake) Cleanup(_ context.Context, g Grant) (bool, error) {
	if o.cleanup != nil {
		o.cleanup(g)
	}
	return o.confirmed, o.cleanupErr
}

type readerFake struct {
	probeErr, queryErr error
	result             Result
	duringRead         func()
	seen               Connection
	query              Query
}

func (r *readerFake) Probe(_ context.Context, _ Grant, c Connection) error {
	r.seen = c
	if r.duringRead != nil {
		r.duringRead()
	}
	return r.probeErr
}
func (r *readerFake) Query(ctx context.Context, _ Grant, c Connection, q Query) (Result, error) {
	r.seen = c
	r.query = q
	if _, ok := ctx.Deadline(); !ok {
		panic("missing deadline")
	}
	if r.duringRead != nil {
		r.duringRead()
	}
	return r.result, r.queryErr
}
func setup(t *testing.T) (*Service, *registryFake, *oauthFake, *operationsFake, *readerFake) {
	t.Helper()
	registry := newRegistry()
	oauth := &oauthFake{identity: GoogleIdentity{Subject: "google-sub", Email: "owner@example.test", RefreshToken: "secret"}}
	ops := &operationsFake{confirmed: true}
	reader := &readerFake{result: Result{Entries: []Entry{{Message: "synthetic"}}}}
	s, err := New(Config{OAuthProject: "isolated-oauth", RedirectURI: "https://api.example.test/callback", Registry: registry, OAuth: oauth, Vault: vaultFake{}, Operations: ops, Reader: reader})
	if err != nil {
		t.Fatal(err)
	}
	return s, registry, oauth, ops, reader
}
func user(uid string) Identity { return Identity{UID: uid, Browser: true} }
func connectGrant(t *testing.T, s *Service, o *oauthFake, id Identity) GrantInfo {
	t.Helper()
	start, err := s.Begin(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := s.Complete(context.Background(), o.starts[len(o.starts)-1].State, "code")
	if err != nil {
		t.Fatal(err)
	}
	g, err := s.Finish(context.Background(), id, receipt, start.FinishKey)
	if err != nil {
		t.Fatal(err)
	}
	return g
}

func queryNow() Query { now := time.Now().UTC(); return Query{From: now.Add(-time.Hour), To: now} }

const view = "projects/my-project/locations/global/buckets/_Default/views/app"

func TestPersonalCloudOAuthStatePKCEAndConcurrentOwnership(t *testing.T) {
	s, registry, oauth, _, _ := setup(t)
	ctx := context.Background()
	a := user("a")
	b := user("b")
	startA, _ := s.Begin(ctx, a)
	authA := oauth.starts[0]
	startB, _ := s.Begin(ctx, b)
	authB := oauth.starts[1]
	receiptA, err := s.Complete(ctx, authA.State, "code")
	if err != nil {
		t.Fatal(err)
	}
	receiptB, err := s.Complete(ctx, authB.State, "code")
	if err != nil {
		t.Fatal(err)
	}
	if len(registry.grants) != 0 {
		t.Fatal("grant claimed before authenticated finish")
	}
	if _, err = s.Finish(ctx, b, receiptA, startA.FinishKey); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("cross UID: %v", err)
	}
	if _, err = s.Finish(ctx, a, receiptA, startB.FinishKey); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("wrong binding: %v", err)
	}
	var wg sync.WaitGroup
	results := make(chan error, 2)
	for _, pair := range []struct {
		receipt, key string
		id           Identity
	}{{receiptA, startA.FinishKey, a}, {receiptB, startB.FinishKey, b}} {
		wg.Add(1)
		go func() { defer wg.Done(); _, err := s.Finish(ctx, pair.id, pair.receipt, pair.key); results <- err }()
	}
	wg.Wait()
	close(results)
	successes, conflicts := 0, 0
	for err := range results {
		if err == nil {
			successes++
		} else if errors.Is(err, ErrConflict) {
			conflicts++
		} else {
			t.Fatal(err)
		}
	}
	if successes != 1 || conflicts != 1 {
		t.Fatalf("success=%d conflict=%d", successes, conflicts)
	}
	if _, err = s.Complete(ctx, authA.State, "code"); !errors.Is(err, ErrUnauthorized) {
		t.Fatal("state replay", err)
	}
	if _, err = s.Finish(ctx, a, receiptA, startA.FinishKey); !errors.Is(err, ErrUnauthorized) && !errors.Is(err, ErrConflict) {
		t.Fatal("receipt replay", err)
	}
	if oauth.exchange.Verifier == "" || oauth.exchange.Nonce == "" || oauth.exchange.RedirectURI != s.config.RedirectURI {
		t.Fatal("exchange binding missing")
	}
	if authB.Challenge != digest(oauth.exchange.Verifier) {
		t.Fatal("PKCE challenge mismatch")
	}
}

func TestPersonalCloudFixedViewAndRemovalDuringRead(t *testing.T) {
	s, _, oauth, ops, reader := setup(t)
	id := user("a")
	grant := connectGrant(t, s, oauth, id)
	ctx := context.Background()
	if _, err := s.Create(ctx, id, grant.ID, "other-project", view); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	conn, err := s.Create(ctx, id, grant.ID, "my-project", view)
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.Create(ctx, id, grant.ID, "my-project", view+"-second")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Query(ctx, user("b"), conn.ID, queryNow()); !errors.Is(err, ErrNotFound) {
		t.Fatalf("IDOR: %v", err)
	}
	result, err := s.Query(ctx, Identity{UID: id.UID}, conn.ID, queryNow())
	if err != nil || len(result.Entries) != 1 {
		t.Fatalf("query: %v", err)
	}
	if reader.seen.View != view || reader.query.Limit != MaxEntries {
		t.Fatal("fixed view or limit lost")
	}
	reader.duringRead = func() {
		if err := s.Remove(ctx, id, conn.ID); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = s.Query(ctx, id, conn.ID, queryNow()); !errors.Is(err, ErrNotFound) {
		t.Fatalf("inflight removal: %v", err)
	}
	reader.duringRead = nil
	if _, err = s.Query(ctx, id, second.ID, queryNow()); err != nil {
		t.Fatalf("other view: %v", err)
	}
	if ops.released != 5 {
		t.Fatalf("release count %d", ops.released)
	}
	listing, err := s.List(ctx, id)
	if err != nil || len(listing.Connections) != 2 {
		t.Fatal("list failed")
	}
}

func TestPersonalCloudDisconnectCleanupBarrierAndRelink(t *testing.T) {
	s, registry, oauth, ops, _ := setup(t)
	ctx := context.Background()
	id := user("a")
	grant := connectGrant(t, s, oauth, id)
	conn, err := s.Create(ctx, id, grant.ID, "my-project", view)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Disconnect(ctx, id, grant.ID, false); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	if err = s.Disconnect(ctx, id, grant.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Query(ctx, id, conn.ID, queryNow()); !errors.Is(err, ErrNotFound) {
		t.Fatalf("disconnected: %v", err)
	}
	b := user("b")
	pendingStart, _ := s.Begin(ctx, b)
	pendingReceipt, completeErr := s.Complete(ctx, oauth.starts[1].State, "code")
	if completeErr != nil {
		t.Fatal(completeErr)
	}
	if _, err = s.Finish(ctx, b, pendingReceipt, pendingStart.FinishKey); !errors.Is(err, ErrConflict) {
		t.Fatalf("pending cross UID relink: %v", err)
	}
	ops.cleanupErr = ErrUnavailable
	if _, err = s.Cleanup(ctx, id.UID, grant.ID); !errors.Is(err, ErrUnavailable) {
		t.Fatal(err)
	}
	g, _ := registry.GetGrant(ctx, id.UID, grant.ID)
	if len(g.Ciphertext) == 0 || g.State != Revoking {
		t.Fatal("cleanup failed open")
	}
	ops.cleanupErr = nil
	ops.confirmed = false
	ops.cleanup = func(g Grant) {
		if g.State != Revoking {
			t.Fatal("must disable first")
		}
	}
	if confirmed, err := s.Cleanup(ctx, id.UID, grant.ID); err != nil || confirmed {
		t.Fatalf("cleanup result %v %v", confirmed, err)
	}
	g, _ = registry.GetGrant(ctx, id.UID, grant.ID)
	if len(g.Ciphertext) != 0 || g.State != Retired {
		t.Fatal("credential not destroyed")
	}
	fresh := connectGrant(t, s, oauth, b)
	if fresh.ID == grant.ID {
		t.Fatal("generation reused")
	}
	if _, err = s.Cleanup(ctx, id.UID, grant.ID); !errors.Is(err, ErrConflict) {
		t.Fatal("old job cleanup accepted")
	}
	if err = registry.FinishCleanup(ctx, grant.ID, g.Generation, true); !errors.Is(err, ErrConflict) {
		t.Fatal("old finalize accepted")
	}
}

func TestPersonalCloudValidationAndProviderFailures(t *testing.T) {
	if _, err := New(Config{}); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	for _, bad := range []Query{{}, {From: time.Now(), To: time.Now().Add(25 * time.Hour)}, {From: time.Now(), To: time.Now().Add(-time.Hour)}} {
		if _, err := ValidateQuery(bad); !errors.Is(err, ErrInvalid) {
			t.Fatal(err)
		}
	}
	for _, change := range []func(*Query){func(q *Query) { q.Limit = 201 }, func(q *Query) { q.Severity = "bogus" }, func(q *Query) { q.OrderID = "bad\nvalue" }, func(q *Query) { q.Service = strings.Repeat("x", 257) }, func(q *Query) { q.From = q.From.In(time.FixedZone("offset", 3600)) }} {
		q := queryNow()
		change(&q)
		if _, err := ValidateQuery(q); !errors.Is(err, ErrInvalid) {
			t.Fatal(err)
		}
	}
	for _, method := range []func(*Service) error{
		func(s *Service) error { _, e := s.Begin(context.Background(), Identity{}); return e },
		func(s *Service) error { _, e := s.Create(context.Background(), Identity{}, "", "", ""); return e },
		func(s *Service) error { _, e := s.List(context.Background(), Identity{}); return e },
		func(s *Service) error { return s.Remove(context.Background(), Identity{}, "") },
		func(s *Service) error { return s.Disconnect(context.Background(), Identity{}, "", true) },
	} {
		s, _, _, _, _ := setup(t)
		if err := method(s); !errors.Is(err, ErrUnauthorized) {
			t.Fatal(err)
		}
	}
	s, _, oauth, ops, reader := setup(t)
	id := user("a")
	ctx := context.Background()
	oauth.identity.RefreshToken = ""
	_, _ = s.Begin(ctx, id)
	if _, err := s.Complete(ctx, oauth.starts[0].State, "code"); !errors.Is(err, ErrExpired) {
		t.Fatal(err)
	}
	oauth.identity.RefreshToken = "secret"
	grant := connectGrant(t, s, oauth, id)
	reader.probeErr = ErrDenied
	if _, err := s.Create(ctx, id, grant.ID, "my-project", view); !errors.Is(err, ErrDenied) {
		t.Fatal(err)
	}
	reader.probeErr = nil
	conn, err := s.Create(ctx, id, grant.ID, "my-project", view)
	if err != nil {
		t.Fatal(err)
	}
	for _, failure := range []error{ErrExpired, ErrDenied, ErrUnsupported, context.Canceled} {
		reader.queryErr = failure
		if _, err = s.Query(ctx, id, conn.ID, queryNow()); !errors.Is(err, failure) {
			t.Fatal(err)
		}
	}
	reader.queryErr = nil
	reader.result.Entries = []Entry{{Message: strings.Repeat("x", MaxResponseBytes)}}
	if _, err = s.Query(ctx, id, conn.ID, queryNow()); !errors.Is(err, ErrUnavailable) {
		t.Fatal("oversize accepted")
	}
	reader.result.Entries = make([]Entry, MaxEntries+1)
	if _, err = s.Query(ctx, id, conn.ID, queryNow()); !errors.Is(err, ErrUnavailable) {
		t.Fatal("limit accepted")
	}
	reader.result.Entries = []Entry{{Raw: make(chan int)}}
	if _, err = s.Query(ctx, id, conn.ID, queryNow()); !errors.Is(err, ErrUnavailable) {
		t.Fatal("unsupported raw accepted")
	}
	ops.acquireErr = ErrThrottled
	if _, err = s.Query(ctx, id, conn.ID, queryNow()); !errors.Is(err, ErrThrottled) {
		t.Fatal(err)
	}
}

func (r *registryFake) PendingCleanup(_ context.Context, limit int) ([]Grant, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	result := []Grant{}
	for _, g := range r.grants {
		if g.State == Revoking {
			result = append(result, g)
			if len(result) == limit {
				break
			}
		}
	}
	return result, nil
}
func TestPersonalCloudCleanupRecoveryAndDisconnectDuringRead(t *testing.T) {
	s, registry, oauth, ops, reader := setup(t)
	ctx := context.Background()
	id := user("a")
	grant := connectGrant(t, s, oauth, id)
	conn, err := s.Create(ctx, id, grant.ID, "my-project", view)
	if err != nil {
		t.Fatal(err)
	}
	reader.duringRead = func() {
		if err := s.Disconnect(ctx, id, grant.ID, true); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = s.Query(ctx, id, conn.ID, queryNow()); !errors.Is(err, ErrNotFound) {
		t.Fatalf("disconnected in flight: %v", err)
	}
	ops.cleanupErr = ErrUnavailable
	if err = s.CleanupPending(ctx, 10); !errors.Is(err, ErrUnavailable) {
		t.Fatal(err)
	}
	// Simulate a crashed caller: a fresh Service resumes the durable tombstone.
	restarted, err := New(s.config)
	if err != nil {
		t.Fatal(err)
	}
	ops.cleanupErr = nil
	if err = restarted.CleanupPending(ctx, 10); err != nil {
		t.Fatal(err)
	}
	g, _ := registry.GetGrant(ctx, id.UID, grant.ID)
	if g.State != Retired || len(g.Ciphertext) != 0 {
		t.Fatal("recovery did not retire credentials")
	}
	if err = restarted.CleanupPending(ctx, 10); err != nil {
		t.Fatal("idempotent sweep", err)
	}
	if err = restarted.CleanupPending(ctx, 0); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
}

// Fault injection checks fail-closed behavior when persistence, key management,
// cancellation or an invalid host adapter violates a port contract.
type faultyRegistry struct {
	completionErr, purgeErr error
	consume                 func() (Grant, error)
	*registryFake
	saveErr, createErr, finishErr, scanErr error
	getGrant                               func(string, string) (Grant, error)
	scan                                   []Grant
}

func (r faultyRegistry) SavePending(ctx context.Context, p Pending) error {
	if r.saveErr != nil {
		return r.saveErr
	}
	return r.registryFake.SavePending(ctx, p)
}
func (r faultyRegistry) CreateConnection(ctx context.Context, c Connection) error {
	if r.createErr != nil {
		return r.createErr
	}
	return r.registryFake.CreateConnection(ctx, c)
}
func (r faultyRegistry) GetGrant(ctx context.Context, uid, id string) (Grant, error) {
	if r.getGrant != nil {
		return r.getGrant(uid, id)
	}
	return r.registryFake.GetGrant(ctx, uid, id)
}
func (r faultyRegistry) FinishCleanup(ctx context.Context, id, generation string, confirmed bool) error {
	if r.finishErr != nil {
		return r.finishErr
	}
	return r.registryFake.FinishCleanup(ctx, id, generation, confirmed)
}
func (r faultyRegistry) PendingCleanup(ctx context.Context, limit int) ([]Grant, error) {
	if r.scanErr != nil {
		return nil, r.scanErr
	}
	if r.scan != nil {
		return r.scan, nil
	}
	return r.registryFake.PendingCleanup(ctx, limit)
}

func TestPersonalCloudFailClosedPersistenceAndCancellation(t *testing.T) {
	ctx := context.Background()
	id := user("a")
	t.Run("OAuth failures", func(t *testing.T) {
		s, registry, oauth, _, _ := setup(t)
		if _, err := s.Begin(ctx, Identity{UID: "a", Browser: false}); !errors.Is(err, ErrUnauthorized) {
			t.Fatal(err)
		}
		oauth.err = ErrDenied
		if _, err := s.Begin(ctx, id); !errors.Is(err, ErrUnavailable) {
			t.Fatal(err)
		}
		oauth.err = nil
		s.config.Registry = faultyRegistry{registryFake: registry, saveErr: ErrUnavailable}
		if _, err := s.Begin(ctx, id); !errors.Is(err, ErrUnavailable) {
			t.Fatal(err)
		}
		s.config.Registry = registry
		if _, err := s.Complete(ctx, "invalid", "code"); !errors.Is(err, ErrInvalid) {
			t.Fatal(err)
		}
		_, _ = s.Begin(ctx, id)
		oauth.err = ErrDenied
		if _, err := s.Complete(ctx, oauth.starts[len(oauth.starts)-1].State, "code"); !errors.Is(err, ErrUnavailable) {
			t.Fatal(err)
		}
		oauth.err = nil
		_, _ = s.Begin(ctx, id)
		s.config.Vault = vaultFake{err: ErrUnavailable}
		if _, err := s.Complete(ctx, oauth.starts[len(oauth.starts)-1].State, "code"); !errors.Is(err, ErrUnavailable) {
			t.Fatal(err)
		}
	})
	t.Run("owner and generation corruption", func(t *testing.T) {
		s, registry, oauth, _, _ := setup(t)
		g := connectGrant(t, s, oauth, id)
		conn, err := s.Create(ctx, id, g.ID, "my-project", view)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = s.activeGrant(ctx, "", g.ID); !errors.Is(err, ErrUnauthorized) {
			t.Fatal(err)
		}
		if _, err = s.Create(ctx, id, "missing", "my-project", view); !errors.Is(err, ErrNotFound) {
			t.Fatal(err)
		}
		real := registry.grants[g.ID]
		s.config.Registry = faultyRegistry{registryFake: registry, getGrant: func(string, string) (Grant, error) { bad := real; bad.UID = "other"; return bad, nil }}
		if _, err = s.activeGrant(ctx, id.UID, g.ID); !errors.Is(err, ErrNotFound) {
			t.Fatal(err)
		}
		s.config.Registry = registry
		bad := real
		bad.State = Revoking
		registry.grants[g.ID] = bad
		if _, err = s.Query(ctx, id, conn.ID, queryNow()); !errors.Is(err, ErrExpired) {
			t.Fatal(err)
		}
		bad = real
		bad.Generation = "new"
		registry.grants[g.ID] = bad
		if _, err = s.Query(ctx, id, conn.ID, queryNow()); !errors.Is(err, ErrExpired) {
			t.Fatal(err)
		}
		registry.grants[g.ID] = real
		broken := conn
		broken.View = "invalid"
		registry.connections[conn.ID] = broken
		if _, err = s.Query(ctx, id, conn.ID, queryNow()); !errors.Is(err, ErrUnavailable) {
			t.Fatal(err)
		}
		if _, err = s.Query(ctx, Identity{}, conn.ID, queryNow()); !errors.Is(err, ErrUnauthorized) {
			t.Fatal(err)
		}
		if _, err = s.Query(ctx, id, conn.ID, Query{}); !errors.Is(err, ErrInvalid) {
			t.Fatal(err)
		}
	})
	t.Run("provider completion races", func(t *testing.T) {
		s, registry, oauth, ops, reader := setup(t)
		g := connectGrant(t, s, oauth, id)
		ops.acquireErr = ErrExpired
		if _, err := s.Create(ctx, id, g.ID, "my-project", view); !errors.Is(err, ErrExpired) {
			t.Fatal(err)
		}
		ops.acquireErr = nil
		cancelled, cancel := context.WithCancel(ctx)
		reader.duringRead = cancel
		if _, err := s.Create(cancelled, id, g.ID, "my-project", view); !errors.Is(err, ErrUnavailable) {
			t.Fatal(err)
		}
		reader.duringRead = nil
		s.config.Registry = faultyRegistry{registryFake: registry, createErr: ErrExpired}
		if _, err := s.Create(ctx, id, g.ID, "my-project", view); !errors.Is(err, ErrExpired) {
			t.Fatal(err)
		}
		s.config.Registry = registry
		conn, err := s.Create(ctx, id, g.ID, "my-project", view)
		if err != nil {
			t.Fatal(err)
		}
		cancelled, cancel = context.WithCancel(ctx)
		reader.duringRead = cancel
		if _, err = s.Query(cancelled, id, conn.ID, queryNow()); !errors.Is(err, ErrUnavailable) {
			t.Fatal(err)
		}
		reader.duringRead = func() {
			g := registry.grants[conn.GrantID]
			g.Generation = "new"
			registry.grants[g.ID] = g
			c := registry.connections[conn.ID]
			c.Generation = "new"
			registry.connections[c.ID] = c
		}
		if _, err = s.Query(ctx, id, conn.ID, queryNow()); !errors.Is(err, ErrExpired) {
			t.Fatal(err)
		}
	})
	t.Run("cleanup persistence", func(t *testing.T) {
		s, registry, oauth, _, _ := setup(t)
		g := connectGrant(t, s, oauth, id)
		if _, err := s.Cleanup(ctx, id.UID, "missing"); !errors.Is(err, ErrNotFound) {
			t.Fatal(err)
		}
		_ = s.Disconnect(ctx, id, g.ID, true)
		s.config.Registry = faultyRegistry{registryFake: registry, finishErr: ErrUnavailable}
		if _, err := s.Cleanup(ctx, id.UID, g.ID); !errors.Is(err, ErrUnavailable) {
			t.Fatal(err)
		}
		s.config.Registry = faultyRegistry{registryFake: registry, scanErr: ErrUnavailable}
		if err := s.CleanupPending(ctx, 1); !errors.Is(err, ErrUnavailable) {
			t.Fatal(err)
		}
		s.config.Registry = faultyRegistry{registryFake: registry, scan: []Grant{{}, {}}}
		if err := s.CleanupPending(ctx, 1); !errors.Is(err, ErrUnavailable) {
			t.Fatal(err)
		}
		s.config.Registry = registry
		cancelled, cancel := context.WithCancel(ctx)
		cancel()
		if err := s.CleanupPending(cancelled, 1); !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	})
}

func (r *registryFake) SaveCompletion(_ context.Context, c Completion) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.completions[c.ReceiptHash] = c
	return nil
}
func (r *registryFake) ActivateCompletion(_ context.Context, uid, receiptHash, keyHash, project string, now time.Time) (Grant, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	c, ok := r.completions[receiptHash]
	if !ok || c.Grant.UID != uid || c.FinishKeyHash != keyHash || c.Grant.OAuthProject != project || c.Grant.State != Active || !c.ExpiresAt.After(now) {
		return Grant{}, ErrUnauthorized
	}
	key := c.Grant.OAuthProject + "/" + c.Grant.Subject
	if r.subjects[key] != "" {
		return Grant{}, ErrConflict
	}
	g := c.Grant
	var latest time.Time
	for _, old := range r.grants {
		if old.OAuthProject == g.OAuthProject && old.Subject == g.Subject && old.State == Retired && old.DisconnectAt.After(latest) {
			latest = old.DisconnectAt
			g.PreviousRevocationUnconfirmed = old.RevocationConfirmed != nil && !*old.RevocationConfirmed
		}
	}
	r.subjects[key] = g.ID
	r.grants[g.ID] = g
	delete(r.completions, receiptHash)
	return g, nil
}

func (r *registryFake) PurgeExpired(_ context.Context, now time.Time, limit int) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	count := 0
	for key, p := range r.pending {
		if !p.ExpiresAt.After(now) && count < limit {
			delete(r.pending, key)
			count++
		}
	}
	for key, c := range r.completions {
		if !c.ExpiresAt.After(now) && count < limit {
			delete(r.completions, key)
			count++
		}
	}
	return nil
}
func TestPersonalCloudReceiptExpiryAndCallbackCrashRecovery(t *testing.T) {
	s, registry, oauth, _, _ := setup(t)
	ctx := context.Background()
	id := user("a")
	start, err := s.Begin(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := s.Complete(ctx, oauth.starts[0].State, "code")
	if err != nil {
		t.Fatal(err)
	}
	if len(registry.grants) != 0 || len(registry.completions) != 1 {
		t.Fatal("callback granted access")
	}
	// A new process can finish with the original browser proof after callback.
	restarted, err := New(s.config)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = restarted.Finish(ctx, id, receipt, start.FinishKey); err != nil {
		t.Fatal(err)
	}
	start, err = s.Begin(ctx, user("b"))
	if err != nil {
		t.Fatal(err)
	}
	receipt, err = s.Complete(ctx, oauth.starts[1].State, "code")
	if err != nil {
		t.Fatal(err)
	}
	s.now = func() time.Time { return time.Now().Add(11 * time.Minute) }
	if _, err = s.Finish(ctx, user("b"), receipt, start.FinishKey); !errors.Is(err, ErrUnauthorized) {
		t.Fatal("expired receipt accepted", err)
	}
	if err = s.CleanupPending(ctx, 100); err != nil {
		t.Fatal(err)
	}
	if len(registry.completions) != 0 {
		t.Fatal("expired ciphertext retained")
	}
	if _, err = s.Finish(ctx, Identity{}, receipt, start.FinishKey); !errors.Is(err, ErrUnauthorized) {
		t.Fatal(err)
	}
	if _, err = s.Finish(ctx, id, "invalid", start.FinishKey); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
}

func (r faultyRegistry) SaveCompletion(ctx context.Context, c Completion) error {
	if r.completionErr != nil {
		return r.completionErr
	}
	return r.registryFake.SaveCompletion(ctx, c)
}
func (r faultyRegistry) ActivateCompletion(ctx context.Context, uid, receipt, key, project string, now time.Time) (Grant, error) {
	if r.consume != nil {
		return r.consume()
	}
	return r.registryFake.ActivateCompletion(ctx, uid, receipt, key, project, now)
}
func (r faultyRegistry) PurgeExpired(ctx context.Context, now time.Time, limit int) error {
	if r.purgeErr != nil {
		return r.purgeErr
	}
	return r.registryFake.PurgeExpired(ctx, now, limit)
}
func TestPersonalCloudCompletionStorageFailsClosed(t *testing.T) {
	s, registry, oauth, _, _ := setup(t)
	ctx := context.Background()
	id := user("a")
	start, err := s.Begin(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	s.config.Registry = faultyRegistry{registryFake: registry, completionErr: ErrUnavailable}
	if _, err = s.Complete(ctx, oauth.starts[0].State, "code"); !errors.Is(err, ErrUnavailable) {
		t.Fatal(err)
	}
	if len(registry.grants) != 0 || len(registry.completions) != 0 {
		t.Fatal("failed storage persisted authorization")
	}
	s.config.Registry = faultyRegistry{registryFake: registry, consume: func() (Grant, error) { return Grant{UID: "other"}, nil }}
	if _, err = s.Finish(ctx, id, testRandomID(), start.FinishKey); !errors.Is(err, ErrUnauthorized) {
		t.Fatal("foreign completion accepted", err)
	}
	s.config.Registry = faultyRegistry{registryFake: registry, purgeErr: ErrUnavailable}
	if err = s.CleanupPending(ctx, 100); !errors.Is(err, ErrUnavailable) {
		t.Fatal(err)
	}
}

func testRandomID() string {
	value, err := randomID(rand.Reader)
	if err != nil {
		panic(err)
	}
	return value
}

type brokenEntropy struct{}

func (brokenEntropy) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }
func TestPersonalCloudEntropyFailureFailsClosed(t *testing.T) {
	s, _, oauth, _, _ := setup(t)
	ctx := context.Background()
	id := user("a")
	s.entropy = brokenEntropy{}
	if _, err := s.Begin(ctx, id); !errors.Is(err, ErrUnavailable) {
		t.Fatal(err)
	}
	s.entropy = rand.Reader
	_, err := s.Begin(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	s.entropy = brokenEntropy{}
	if _, err = s.Complete(ctx, oauth.starts[0].State, "code"); !errors.Is(err, ErrUnavailable) {
		t.Fatal(err)
	}
	s.entropy = rand.Reader
	grant := connectGrant(t, s, oauth, id)
	s.entropy = brokenEntropy{}
	if _, err = s.Create(ctx, id, grant.ID, "my-project", view); !errors.Is(err, ErrUnavailable) {
		t.Fatal(err)
	}
}

func TestPersonalCloudAtomicActivationPreservesCredentialAcrossFailure(t *testing.T) {
	s, registry, oauth, _, _ := setup(t)
	ctx := context.Background()
	id := user("a")
	start, err := s.Begin(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := s.Complete(ctx, oauth.starts[0].State, "code")
	if err != nil {
		t.Fatal(err)
	}
	// A failed persistence transaction must not delete the only sealed refresh
	// credential. A fresh process retries the same receipt and browser proof.
	s.config.Registry = faultyRegistry{registryFake: registry, consume: func() (Grant, error) { return Grant{}, ErrUnavailable }}
	if _, err = s.Finish(ctx, id, receipt, start.FinishKey); !errors.Is(err, ErrUnavailable) {
		t.Fatal(err)
	}
	pending, ok := registry.completions[digest(receipt)]
	if !ok || len(pending.Grant.Ciphertext) == 0 || len(registry.grants) != 0 || len(registry.subjects) != 0 {
		t.Fatal("aborted activation lost credential or reserved subject")
	}
	config := s.config
	config.Registry = registry
	restarted, err := New(config)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = restarted.Finish(ctx, id, receipt, start.FinishKey); err != nil {
		t.Fatal("retry failed", err)
	}
	// Model a committed transaction whose HTTP response was lost: replay cannot
	// activate twice, while List lets the same owner discover the durable grant.
	if _, err = restarted.Finish(ctx, id, receipt, start.FinishKey); !errors.Is(err, ErrUnauthorized) {
		t.Fatal("receipt replay accepted", err)
	}
	listing, err := restarted.List(ctx, id)
	if err != nil || len(listing.Grants) != 1 {
		t.Fatal("committed activation undiscoverable", err)
	}
	grant, err := registry.GetGrant(ctx, id.UID, listing.Grants[0].ID)
	if err != nil || len(grant.Ciphertext) == 0 {
		t.Fatal("committed credential lost", err)
	}
	if len(registry.completions) != 0 || len(registry.subjects) != 1 {
		t.Fatal("activation not atomic")
	}
	// A duplicate subject conflict also leaves the sealed completion available
	// until the existing owner releases it or the completion expires.
	next, err := s.Begin(ctx, user("b"))
	if err != nil {
		t.Fatal(err)
	}
	nextReceipt, err := s.Complete(ctx, oauth.starts[1].State, "code")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = restarted.Finish(ctx, user("b"), nextReceipt, next.FinishKey); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	if _, ok = registry.completions[digest(nextReceipt)]; !ok {
		t.Fatal("conflict consumed completion")
	}
}

func TestPersonalCloudRevocationOutcomeSurvivesRetirementAndReconnect(t *testing.T) {
	s, registry, oauth, ops, _ := setup(t)
	ctx := context.Background()
	id := user("a")
	grant := connectGrant(t, s, oauth, id)
	if err := s.Disconnect(ctx, id, grant.ID, true); err != nil {
		t.Fatal(err)
	}
	ops.confirmed = false
	if _, err := s.Cleanup(ctx, id.UID, grant.ID); err != nil {
		t.Fatal(err)
	}
	listing, err := s.List(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	retired := listing.Grants[0]
	if retired.State != Retired || retired.RevocationConfirmed == nil || *retired.RevocationConfirmed {
		t.Fatal("unconfirmed terminal outcome forgotten")
	}
	old, _ := registry.GetGrant(ctx, id.UID, grant.ID)
	if len(old.Ciphertext) != 0 {
		t.Fatal("terminal audit retained credential")
	}
	fresh := connectGrant(t, s, oauth, user("b"))
	if !fresh.PreviousRevocationUnconfirmed {
		t.Fatal("finish omitted previous revocation warning")
	}
	listing, err = s.List(ctx, user("b"))
	if err != nil || !listing.Grants[0].PreviousRevocationUnconfirmed {
		t.Fatal("reload omitted warning", err)
	}
	// A later confirmed provider revocation supersedes the old warning for the
	// next fresh consent, rather than making unconfirmed state permanent.
	if err = s.Disconnect(ctx, user("b"), fresh.ID, true); err != nil {
		t.Fatal(err)
	}
	ops.confirmed = true
	if _, err = s.Cleanup(ctx, "b", fresh.ID); err != nil {
		t.Fatal(err)
	}
	latest := connectGrant(t, s, oauth, user("c"))
	if latest.PreviousRevocationUnconfirmed {
		t.Fatal("latest confirmed outcome ignored")
	}
}

func TestPersonalCloudUnexpiredConflictReceiptRetriesOnlyAfterCleanup(t *testing.T) {
	s, registry, oauth, ops, _ := setup(t)
	ctx := context.Background()
	owner := user("a")
	old := connectGrant(t, s, oauth, owner)
	next := user("b")
	start, err := s.Begin(ctx, next)
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := s.Complete(ctx, oauth.starts[1].State, "code")
	if err != nil {
		t.Fatal(err)
	}
	for _, phase := range []string{"active", "revoking"} {
		if phase == "revoking" {
			if err = s.Disconnect(ctx, owner, old.ID, true); err != nil {
				t.Fatal(err)
			}
		}
		if _, err = s.Finish(ctx, next, receipt, start.FinishKey); !errors.Is(err, ErrConflict) {
			t.Fatalf("%s owner taken over: %v", phase, err)
		}
		if _, ok := registry.completions[digest(receipt)]; !ok {
			t.Fatal("conflict lost sealed completion")
		}
	}
	ops.confirmed = false
	if _, err = s.Cleanup(ctx, owner.UID, old.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Finish(ctx, owner, receipt, start.FinishKey); !errors.Is(err, ErrUnauthorized) {
		t.Fatal("UID binding changed after cleanup", err)
	}
	grant, err := s.Finish(ctx, next, receipt, start.FinishKey)
	if err != nil || !grant.PreviousRevocationUnconfirmed {
		t.Fatalf("bounded retry after cleanup: %#v %v", grant, err)
	}
}
