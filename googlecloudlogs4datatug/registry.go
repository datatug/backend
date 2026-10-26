// Package googlecloudlogs4datatug provides durable host adapters for personal
// Cloud Logging grants. It stores no log entries, filters, or query results.
package googlecloudlogs4datatug

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"sort"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	logs "github.com/datatug/backend/personalcloudlogs4datatug"
)

const (
	pendingCollection       = "personalLogPending"
	completionCollection    = "personalLogCompletions"
	grantCollection         = "personalLogGrants"
	subjectCollection       = "personalLogSubjects"
	userCollection          = "personalLogUsers"
	terminalCollection      = "personalLogTerminals"
	cleanupCollection       = "personalLogCleanup"
	cleanupCursorCollection = "personalLogCleanupCursor"
	maxConnections          = 100
	maxActiveGrants         = 100
)

type pendingRow struct {
	StateHash       string    `firestore:"stateHash"`
	UID             string    `firestore:"uid"`
	FinishKeyHash   string    `firestore:"finishKeyHash"`
	Secret          []byte    `firestore:"secret"`
	ExpiresAt       time.Time `firestore:"expiresAt"`
	ActivationEpoch int64     `firestore:"activationEpoch"`
}
type completionRow struct {
	ReceiptHash     string    `firestore:"receiptHash"`
	FinishKeyHash   string    `firestore:"finishKeyHash"`
	Grant           grantRow  `firestore:"grant"`
	ExpiresAt       time.Time `firestore:"expiresAt"`
	ActivationEpoch int64     `firestore:"activationEpoch"`
}
type grantRow struct {
	ID                            string    `firestore:"id"`
	UID                           string    `firestore:"uid"`
	OAuthProject                  string    `firestore:"oauthProject"`
	Subject                       string    `firestore:"subject"`
	Email                         string    `firestore:"email"`
	Generation                    string    `firestore:"generation"`
	State                         string    `firestore:"state"`
	Ciphertext                    []byte    `firestore:"ciphertext"`
	CreatedAt                     time.Time `firestore:"createdAt"`
	DisconnectAt                  time.Time `firestore:"disconnectAt"`
	RevocationConfirmed           *bool     `firestore:"revocationConfirmed"`
	PreviousRevocationUnconfirmed bool      `firestore:"previousRevocationUnconfirmed"`
}
type cleanupRow struct {
	GrantID    string `firestore:"grantId"`
	Generation string `firestore:"generation"`
}
type cleanupCursorRow struct {
	LastID string `firestore:"lastId"`
}

func cleanupID(g grantRow) string {
	return fmt.Sprintf("%019d-%s", g.DisconnectAt.UTC().UnixNano(), grantID(g.ID))
}

type subjectRow struct {
	GrantID    string `firestore:"grantId"`
	Generation string `firestore:"generation"`
}
type terminalRow struct {
	RevocationConfirmed bool   `firestore:"revocationConfirmed"`
	GrantID             string `firestore:"grantId"`
	Generation          string `firestore:"generation"`
}
type userRow struct {
	GrantIDs         []string                 `firestore:"grantIds"`
	Connections      map[string]connectionRow `firestore:"connections"`
	ActivationPaused bool                     `firestore:"activationPaused"`
	ActivationEpoch  int64                    `firestore:"activationEpoch"`
}
type connectionRow struct {
	ID         string `firestore:"id"`
	GrantID    string `firestore:"grantId"`
	UID        string `firestore:"uid"`
	Generation string `firestore:"generation"`
	Project    string `firestore:"project"`
	View       string `firestore:"view"`
	Active     bool   `firestore:"active"`
}

func fromGrant(g logs.Grant) grantRow {
	return grantRow{g.ID, g.UID, g.OAuthProject, g.Subject, g.Email, g.Generation, g.State, append([]byte(nil), g.Ciphertext...), g.CreatedAt, g.DisconnectAt, g.RevocationConfirmed, g.PreviousRevocationUnconfirmed}
}
func (g grantRow) value() logs.Grant {
	return logs.Grant{ID: g.ID, UID: g.UID, OAuthProject: g.OAuthProject, Subject: g.Subject, Email: g.Email, Generation: g.Generation, State: g.State, Ciphertext: append([]byte(nil), g.Ciphertext...), CreatedAt: g.CreatedAt, DisconnectAt: g.DisconnectAt, RevocationConfirmed: g.RevocationConfirmed, PreviousRevocationUnconfirmed: g.PreviousRevocationUnconfirmed}
}
func fromConnection(c logs.Connection) connectionRow {
	return connectionRow{c.ID, c.GrantID, c.UID, c.Generation, c.Project, c.View, c.Active}
}
func (c connectionRow) value() logs.Connection {
	return logs.Connection{ID: c.ID, GrantID: c.GrantID, UID: c.UID, Generation: c.Generation, Project: c.Project, View: c.View, Active: c.Active}
}
func extensionKey() *record.Key { return record.NewKeyWithID("ext", "datatug") }

func key(collection, id string) *record.Key {
	return record.NewKeyWithParentAndID(extensionKey(), collection, id)
}
func digest(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		_, _ = io.WriteString(h, p)
		_, _ = h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}
func subjectID(project, subject string) string { return digest(project, subject) }
func grantID(id string) string                 { return digest(id) }
func userID(uid string) string                 { return digest(uid) }
func validHash(v string) bool {
	if len(v) != 43 {
		return false
	}
	b, err := base64.RawURLEncoding.DecodeString(v)
	return err == nil && len(b) == sha256.Size && base64.RawURLEncoding.EncodeToString(b) == v
}
func missing(err error) bool { return errors.Is(err, record.ErrRecordNotFound) }
func get[T any](ctx context.Context, tx dal.ReadSession, collection, id string) (T, bool, error) {
	var v T
	err := tx.Get(ctx, record.NewRecordWithData(key(collection, id), &v))
	if missing(err) {
		return v, false, nil
	}
	return v, err == nil, err
}
func put[T any](ctx context.Context, tx dal.ReadwriteTransaction, collection, id string, v T) error {
	return tx.Set(ctx, record.NewRecordWithData(key(collection, id), &v))
}

// Registry uses DALgo's Firestore DB; transactions must be backed by Firestore,
// never an eventually consistent in-memory substitute in production.
type Registry struct {
	db          dal.DB
	stateCipher cipher.AEAD
	entropy     io.Reader
}

var _ logs.Registry = (*Registry)(nil)

func NewRegistry(db dal.DB, stateKey []byte) (*Registry, error) {
	if db == nil || len(stateKey) != 32 {
		return nil, logs.ErrInvalid
	}
	// AES accepts every 32-byte key, and GCM accepts every AES block.
	block, _ := aes.NewCipher(stateKey)
	aead, _ := cipher.NewGCM(block)
	return &Registry{db: db, stateCipher: aead, entropy: rand.Reader}, nil
}
func (r *Registry) sealPending(p logs.Pending) ([]byte, error) {
	plain, _ := json.Marshal([2]string{p.Verifier, p.Nonce})
	nonce := make([]byte, r.stateCipher.NonceSize())
	if _, err := io.ReadFull(r.entropy, nonce); err != nil {
		return nil, err
	}
	return r.stateCipher.Seal(nonce, nonce, plain, []byte(p.StateHash+"\x00"+p.UID)), nil
}
func (r *Registry) openPending(p pendingRow) (string, string, error) {
	n := r.stateCipher.NonceSize()
	if len(p.Secret) < n {
		return "", "", logs.ErrUnauthorized
	}
	plain, err := r.stateCipher.Open(nil, p.Secret[:n], p.Secret[n:], []byte(p.StateHash+"\x00"+p.UID))
	if err != nil {
		return "", "", logs.ErrUnauthorized
	}
	var values [2]string
	if err = json.Unmarshal(plain, &values); err != nil || values[0] == "" || values[1] == "" {
		return "", "", logs.ErrUnauthorized
	}
	return values[0], values[1], nil
}
func (r *Registry) SavePending(ctx context.Context, p logs.Pending) error {
	if !validHash(p.StateHash) || !validHash(p.FinishKeyHash) || p.UID == "" || p.Verifier == "" || p.Nonce == "" || !p.ExpiresAt.After(time.Now()) {
		return logs.ErrInvalid
	}
	secret, err := r.sealPending(p)
	if err != nil {
		return logs.ErrUnavailable
	}
	var admissionRead bool
	var admissionEpoch int64
	return r.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		u, _, err := get[userRow](ctx, tx, userCollection, userID(p.UID))
		if err != nil {
			return err
		}
		if !admissionRead {
			admissionRead = true
			admissionEpoch = u.ActivationEpoch
		} else if admissionEpoch != u.ActivationEpoch {
			return logs.ErrConflict
		}
		if u.ActivationEpoch <= 0 || u.ActivationPaused {
			return logs.ErrConflict
		}
		p.ActivationEpoch = uint64(u.ActivationEpoch)
		row := pendingRow{StateHash: p.StateHash, UID: p.UID, FinishKeyHash: p.FinishKeyHash, Secret: secret, ExpiresAt: p.ExpiresAt, ActivationEpoch: u.ActivationEpoch}
		return tx.Insert(ctx, record.NewRecordWithData(key(pendingCollection, p.StateHash), &row))
	})
}
func (r *Registry) ConsumePending(ctx context.Context, hash string, now time.Time) (logs.Pending, error) {
	if !validHash(hash) {
		return logs.Pending{}, logs.ErrUnauthorized
	}
	var out logs.Pending
	err := r.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		p, ok, err := get[pendingRow](ctx, tx, pendingCollection, hash)
		if err != nil {
			return err
		}
		if !ok || p.StateHash != hash || !p.ExpiresAt.After(now) {
			return logs.ErrUnauthorized
		}
		u, _, err := get[userRow](ctx, tx, userCollection, userID(p.UID))
		if err != nil {
			return err
		}
		if p.ActivationEpoch <= 0 || u.ActivationEpoch <= 0 || u.ActivationPaused || p.ActivationEpoch != u.ActivationEpoch {
			return logs.ErrUnauthorized
		}
		verifier, nonce, e := r.openPending(p)
		if e != nil {
			return e
		}
		if err = tx.Delete(ctx, key(pendingCollection, hash)); err != nil {
			return err
		}
		out = logs.Pending{StateHash: p.StateHash, UID: p.UID, FinishKeyHash: p.FinishKeyHash, Verifier: verifier, Nonce: nonce, ExpiresAt: p.ExpiresAt, ActivationEpoch: uint64(p.ActivationEpoch)}
		return nil
	})
	return out, err
}
func (r *Registry) SaveCompletion(ctx context.Context, c logs.Completion) error {
	g := c.Grant
	if !validHash(c.ReceiptHash) || !validHash(c.FinishKeyHash) || c.ActivationEpoch == 0 || c.ActivationEpoch > maxActivationEpoch || g.ID == "" || g.UID == "" || g.OAuthProject == "" || g.Subject == "" || g.Generation == "" || g.State != logs.Active || len(g.Ciphertext) == 0 || !c.ExpiresAt.After(time.Now()) {
		return logs.ErrInvalid
	}
	return r.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		u, _, err := get[userRow](ctx, tx, userCollection, userID(g.UID))
		if err != nil {
			return err
		}
		if u.ActivationEpoch <= 0 || u.ActivationPaused || uint64(u.ActivationEpoch) != c.ActivationEpoch {
			return logs.ErrConflict
		}
		row := completionRow{ReceiptHash: c.ReceiptHash, FinishKeyHash: c.FinishKeyHash, Grant: fromGrant(g), ExpiresAt: c.ExpiresAt, ActivationEpoch: u.ActivationEpoch}
		return tx.Insert(ctx, record.NewRecordWithData(key(completionCollection, c.ReceiptHash), &row))
	})
}
func (r *Registry) ActivateCompletion(ctx context.Context, uid, receipt, finish, project string, now time.Time) (logs.Grant, error) {
	if uid == "" || project == "" || !validHash(receipt) || !validHash(finish) {
		return logs.Grant{}, logs.ErrUnauthorized
	}
	var out logs.Grant
	err := r.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		c, ok, err := get[completionRow](ctx, tx, completionCollection, receipt)
		if err != nil {
			return err
		}
		if !ok || c.ReceiptHash != receipt || c.FinishKeyHash != finish || c.Grant.UID != uid || c.Grant.OAuthProject != project || c.Grant.State != logs.Active || !c.ExpiresAt.After(now) || c.ActivationEpoch == 0 {
			return logs.ErrUnauthorized
		}
		sid := subjectID(project, c.Grant.Subject)
		owner, held, err := get[subjectRow](ctx, tx, subjectCollection, sid)
		if err != nil {
			return err
		}
		if held && owner.GrantID != "" {
			return logs.ErrConflict
		}
		_, exists, err := get[grantRow](ctx, tx, grantCollection, grantID(c.Grant.ID))
		if err != nil {
			return err
		}
		if exists {
			return logs.ErrConflict
		}
		u, _, err := get[userRow](ctx, tx, userCollection, userID(uid))
		if err != nil {
			return err
		}
		if u.ActivationEpoch <= 0 || u.ActivationPaused || int64(c.ActivationEpoch) != u.ActivationEpoch {
			return logs.ErrUnauthorized
		}
		terminal, was, err := get[terminalRow](ctx, tx, terminalCollection, sid)
		if err != nil {
			return err
		}
		if was && !terminal.RevocationConfirmed {
			c.Grant.PreviousRevocationUnconfirmed = true
		}
		if len(u.GrantIDs) >= maxActiveGrants {
			return logs.ErrThrottled
		}
		u.GrantIDs = append(u.GrantIDs, c.Grant.ID)
		if err = put(ctx, tx, subjectCollection, sid, subjectRow{c.Grant.ID, c.Grant.Generation}); err != nil {
			return err
		}
		if err = put(ctx, tx, grantCollection, grantID(c.Grant.ID), c.Grant); err != nil {
			return err
		}
		if err = put(ctx, tx, userCollection, userID(uid), u); err != nil {
			return err
		}
		if err = tx.Delete(ctx, key(completionCollection, receipt)); err != nil {
			return err
		}
		out = c.Grant.value()
		return nil
	})
	return out, err
}
func (r *Registry) GetGrant(ctx context.Context, uid, id string) (logs.Grant, error) {
	if uid == "" || id == "" {
		return logs.Grant{}, logs.ErrNotFound
	}
	g, ok, err := get[grantRow](ctx, r.db, grantCollection, grantID(id))
	if err != nil {
		return logs.Grant{}, err
	}
	if !ok || g.ID != id || g.UID != uid {
		return logs.Grant{}, logs.ErrNotFound
	}
	return g.value(), nil
}
func (r *Registry) List(ctx context.Context, uid string) (logs.Listing, error) {
	if uid == "" {
		return logs.Listing{}, logs.ErrNotFound
	}
	u, _, err := get[userRow](ctx, r.db, userCollection, userID(uid))
	if err != nil {
		return logs.Listing{}, err
	}
	out := logs.Listing{Grants: make([]logs.GrantInfo, 0, len(u.GrantIDs)), Connections: make([]logs.Connection, 0, len(u.Connections))}
	for _, id := range u.GrantIDs {
		g, err := r.GetGrant(ctx, uid, id)
		if err != nil {
			return logs.Listing{}, err
		}
		out.Grants = append(out.Grants, g.Info())
	}
	for _, c := range u.Connections {
		if c.UID == uid && c.Active {
			out.Connections = append(out.Connections, c.value())
		}
	}
	sort.Slice(out.Connections, func(i, j int) bool { return out.Connections[i].ID < out.Connections[j].ID })
	return out, nil
}
func (r *Registry) GetConnection(ctx context.Context, uid, id string) (logs.Connection, error) {
	if uid == "" || id == "" {
		return logs.Connection{}, logs.ErrNotFound
	}
	u, _, err := get[userRow](ctx, r.db, userCollection, userID(uid))
	if err != nil {
		return logs.Connection{}, err
	}
	c, ok := u.Connections[id]
	if !ok || c.ID != id || c.UID != uid || !c.Active {
		return logs.Connection{}, logs.ErrNotFound
	}
	g, err := r.GetGrant(ctx, uid, c.GrantID)
	if err != nil {
		return logs.Connection{}, err
	}
	if g.Generation != c.Generation || g.State != logs.Active {
		return logs.Connection{}, logs.ErrNotFound
	}
	return c.value(), nil
}
func (r *Registry) CreateConnection(ctx context.Context, c logs.Connection) error {
	if c.ID == "" || c.UID == "" || c.GrantID == "" || c.Generation == "" || !c.Active || logs.ValidateView(c.Project, c.View) != nil {
		return logs.ErrInvalid
	}
	return r.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		g, ok, err := get[grantRow](ctx, tx, grantCollection, grantID(c.GrantID))
		if err != nil {
			return err
		}
		if !ok || g.ID != c.GrantID || g.UID != c.UID {
			return logs.ErrNotFound
		}
		if g.Generation != c.Generation || g.State != logs.Active {
			return logs.ErrExpired
		}
		u, _, err := get[userRow](ctx, tx, userCollection, userID(c.UID))
		if err != nil {
			return err
		}
		if _, exists := u.Connections[c.ID]; exists {
			return logs.ErrConflict
		}
		if len(u.Connections) >= maxConnections {
			return logs.ErrThrottled
		}
		if u.Connections == nil {
			u.Connections = make(map[string]connectionRow)
		}
		u.Connections[c.ID] = fromConnection(c)
		return put(ctx, tx, userCollection, userID(c.UID), u)
	})
}
func (r *Registry) RemoveConnection(ctx context.Context, uid, id string) error {
	if uid == "" || id == "" {
		return logs.ErrNotFound
	}
	return r.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		u, _, err := get[userRow](ctx, tx, userCollection, userID(uid))
		if err != nil {
			return err
		}
		c, ok := u.Connections[id]
		if !ok || c.UID != uid {
			return logs.ErrNotFound
		}
		g, ok, err := get[grantRow](ctx, tx, grantCollection, grantID(c.GrantID))
		if err != nil {
			return err
		}
		if !ok || g.Generation != c.Generation {
			return logs.ErrExpired
		}
		delete(u.Connections, id)
		return put(ctx, tx, userCollection, userID(uid), u)
	})
}
func (r *Registry) BeginDisconnect(ctx context.Context, uid, id string, now time.Time) (logs.Grant, error) {
	if uid == "" || id == "" {
		return logs.Grant{}, logs.ErrNotFound
	}
	var out logs.Grant
	err := r.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		g, ok, err := get[grantRow](ctx, tx, grantCollection, grantID(id))
		if err != nil {
			return err
		}
		if !ok || g.ID != id || g.UID != uid {
			return logs.ErrNotFound
		}
		if g.State == logs.Retired {
			return logs.ErrExpired
		}
		u, _, err := get[userRow](ctx, tx, userCollection, userID(uid))
		if err != nil {
			return err
		}
		if g.State == logs.Active {
			g.State = logs.Revoking
			// Firestore stores timestamps at microsecond precision. Use that
			// precision before deriving the durable cleanup key and response.
			g.DisconnectAt = now.UTC().Truncate(time.Microsecond)
		}
		for k, c := range u.Connections {
			if c.GrantID == id {
				delete(u.Connections, k)
			}
		}
		if err = put(ctx, tx, grantCollection, grantID(id), g); err != nil {
			return err
		}
		if err = put(ctx, tx, cleanupCollection, cleanupID(g), cleanupRow{id, g.Generation}); err != nil {
			return err
		}
		if err = put(ctx, tx, userCollection, userID(uid), u); err != nil {
			return err
		}
		out = g.value()
		return nil
	})
	return out, err
}
func (r *Registry) FinishCleanup(ctx context.Context, id, generation string, confirmed bool) error {
	if id == "" || generation == "" {
		return logs.ErrNotFound
	}
	return r.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		g, ok, err := get[grantRow](ctx, tx, grantCollection, grantID(id))
		if err != nil {
			return err
		}
		if !ok || g.ID != id || g.Generation != generation {
			return logs.ErrNotFound
		}
		if g.State == logs.Retired && g.RevocationConfirmed != nil && *g.RevocationConfirmed == confirmed {
			return nil
		}
		if g.State != logs.Revoking {
			return logs.ErrConflict
		}
		op, ok, err := get[operationRow](ctx, tx, operationsCollection, operationID(g.ID, g.Generation))
		if err != nil {
			return err
		}
		if !ok || !op.Closed || len(op.Leases) != 0 || op.RevocationConfirmed == nil || *op.RevocationConfirmed != confirmed {
			return logs.ErrConflict
		}
		sid := subjectID(g.OAuthProject, g.Subject)
		owner, held, err := get[subjectRow](ctx, tx, subjectCollection, sid)
		if err != nil {
			return err
		}
		if !held || owner.GrantID != id || owner.Generation != generation {
			return logs.ErrConflict
		}
		u, _, err := get[userRow](ctx, tx, userCollection, userID(g.UID))
		if err != nil {
			return err
		}
		found := false
		for i, current := range u.GrantIDs {
			if current == id {
				u.GrantIDs = append(u.GrantIDs[:i], u.GrantIDs[i+1:]...)
				found = true
				break
			}
		}
		if !found {
			return logs.ErrConflict
		}
		g.Ciphertext = nil
		g.State = logs.Retired
		g.RevocationConfirmed = &confirmed
		if err = put(ctx, tx, grantCollection, grantID(id), g); err != nil {
			return err
		}
		if err = put(ctx, tx, terminalCollection, sid, terminalRow{confirmed, id, generation}); err != nil {
			return err
		}
		if err = put(ctx, tx, userCollection, userID(g.UID), u); err != nil {
			return err
		}
		if err = tx.Delete(ctx, key(subjectCollection, sid)); err != nil {
			return err
		}
		return tx.Delete(ctx, key(cleanupCollection, cleanupID(g)))
	})
}
func (r *Registry) PendingCleanup(ctx context.Context, limit int) ([]logs.Grant, error) {
	if limit < 1 || limit > 100 {
		return nil, logs.ErrInvalid
	}
	cursor, _, err := get[cleanupCursorRow](ctx, r.db, cleanupCursorCollection, "global")
	if err != nil {
		return nil, err
	}
	query := func(after string) ([]record.Record, error) {
		builder := dal.From(dal.NewCollectionRef(cleanupCollection, "", extensionKey())).NewQuery().OrderBy(dal.Ascending(dal.DocumentID())).Limit(limit)
		if after != "" {
			builder.StartAfter(dal.Cursor(after))
		}
		return dal.ExecuteQueryAndReadAllToRecords(ctx, builder.SelectIntoRecord(func() record.Record {
			return record.NewRecordWithData(record.NewIncompleteKey(cleanupCollection, reflect.String, extensionKey()), new(cleanupRow))
		}), r.db)
	}
	rows, err := query(cursor.LastID)
	if err == nil && len(rows) == 0 && cursor.LastID != "" {
		rows, err = query("")
	}
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, nil
	}
	lastID := rows[len(rows)-1].Key().ID.(string)
	err = r.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		current, _, e := get[cleanupCursorRow](ctx, tx, cleanupCursorCollection, "global")
		if e != nil {
			return e
		}
		if current.LastID != cursor.LastID {
			return logs.ErrUnavailable // Another sweep advanced; retry next sweep.
		}
		return put(ctx, tx, cleanupCursorCollection, "global", cleanupCursorRow{LastID: lastID})
	})
	if err != nil {
		return nil, err
	}
	grants := make([]logs.Grant, 0, len(rows))
	for _, row := range rows {
		item := row.Data().(*cleanupRow)
		stored, ok, e := get[grantRow](ctx, r.db, grantCollection, grantID(item.GrantID))
		if e != nil {
			return nil, e
		}
		if !ok || stored.ID != item.GrantID || stored.Generation != item.Generation || stored.State != logs.Revoking {
			return nil, logs.ErrUnavailable
		}
		grants = append(grants, stored.value())
	}
	return grants, nil
}
func (r *Registry) PurgeExpired(ctx context.Context, now time.Time, limit int) error {
	if limit < 1 || limit > 100 {
		return logs.ErrInvalid
	}
	for _, collection := range []string{pendingCollection, completionCollection} {
		rows, err := r.query(ctx, collection, "expiresAt", dal.LessOrEqual, now, limit, func() any {
			if collection == pendingCollection {
				return new(pendingRow)
			}
			return new(completionRow)
		})
		if err != nil {
			return err
		}
		for _, row := range rows {
			if err = ctx.Err(); err != nil {
				return err
			}
			id := row.Key().ID.(string)
			if err = r.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
				if collection == pendingCollection {
					p, ok, e := get[pendingRow](ctx, tx, collection, id)
					if e != nil {
						return e
					}
					if !ok || p.ExpiresAt.After(now) {
						return nil
					}
				} else {
					c, ok, e := get[completionRow](ctx, tx, collection, id)
					if e != nil {
						return e
					}
					if !ok || c.ExpiresAt.After(now) {
						return nil
					}
				}
				return tx.Delete(ctx, key(collection, id))
			}); err != nil {
				return err
			}
		}
		limit -= len(rows)
		if limit <= 0 {
			break
		}
	}
	return nil
}
func (r *Registry) query(ctx context.Context, collection, field string, op dal.Operator, value any, limit int, newValue func() any) ([]record.Record, error) {
	q := dal.From(dal.NewCollectionRef(collection, "", extensionKey())).NewQuery().WhereField(field, op, value).Limit(limit).SelectIntoRecord(func() record.Record {
		return record.NewRecordWithData(record.NewIncompleteKey(collection, reflect.String, extensionKey()), newValue())
	})
	return dal.ExecuteQueryAndReadAllToRecords(ctx, q, r.db)
}
