package facade4datatug

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"

	"github.com/datatug/backend/template4datatug"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
)

// EmbeddedDemoSessionScope names the real immutable native invoice source.
// It deliberately differs from Chinook even when both contain invoice ID 1.
// Fixture, template and reviewed catalog changes invalidate this identity.
func EmbeddedDemoSessionScope(space, project, environment string) (sessioncontext.Scope, sessioncontext.Subject, error) {
	queries, err := embeddedDemoQueries()
	if err != nil {
		return sessioncontext.Scope{}, sessioncontext.Subject{}, err
	}
	raw, err := json.Marshal(queries)
	if err != nil {
		return sessioncontext.Scope{}, sessioncontext.Subject{}, err
	}
	catalogHash := sha256.Sum256(raw)
	revision := hex.EncodeToString(catalogHash[:])
	source := HostedEmbeddedDemoOrigin + "/invoices-db/Invoice/invoice_id"
	digest := sha256.Sum256([]byte(template4datatug.DemoProjectCommit + "\x00" + hostedDemoAssetHashes["invoices-db.sqlite"] + "\x00" + revision + "\x00" + source + "\x00" + space + "\x00" + project + "\x00" + environment))
	scope := sessioncontext.Scope{EnvironmentID: environment, IdentityDomain: "source-" + hex.EncodeToString(digest[:16])}
	subject := sessioncontext.Subject{ConceptID: "embedded-demo-invoice", FieldID: "invoice_id", FieldMappingRef: source + "?template=" + template4datatug.DemoProjectCommit + "&catalog=" + revision, ModelRef: "datatug-demo:///invoices-db.Invoice", ModelRevision: revision, Record: "Invoice", Fields: []string{"invoice_id"}}
	return scope, subject, nil
}
