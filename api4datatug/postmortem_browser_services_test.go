//go:build integration

package api4datatug

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	firebase "firebase.google.com/go/v4"
	"github.com/dal-go/dalgo/dal"
	"github.com/sneat-co/sneat-core-modules/spaceus/facade4spaceus"
	"github.com/sneat-co/sneat-core-modules/userus/dbo4userus"
	"github.com/sneat-co/sneat-go-core/models/dbmodels"
	"google.golang.org/api/option"
	"iter"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/datatug/backend/facade4datatug"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-cli/pkg/watch"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/sneat-co/sneat-go-core/apicore/verify"
	"github.com/strongo/aichat/ai"
)

// Test-only provider seams surround production report handlers and persistence.
// They do not intercept Work, evidence, approval, publication or catalog writes.
func registerPostmortemBrowserServices(t *testing.T, f *workFirestoreFixture, mux *http.ServeMux, detectiveService *facade4datatug.DetectiveService) {
	t.Helper()
	mailbox := &postmortemBrowserMailbox{messages: map[string]facade4datatug.PostmortemEmailMessage{}}
	cloudWatch := postmortemBrowserWatch(t, f, detectiveService)
	f.service.ConfigureWatchArtifacts(cloudWatch)
	registerCloudWatchRoutes(func(method, path string, h http.HandlerFunc) {
		segments := strings.Split(path, "/")
		for i, part := range segments {
			if strings.HasPrefix(part, ":") {
				segments[i] = "{" + strings.TrimPrefix(part, ":") + "}"
			}
		}
		mux.HandleFunc(method+" "+strings.Join(segments, "/"), h)
	}, CloudWatchRouteOptions{Service: cloudWatch})
	service := &facade4datatug.PostmortemService{Work: f.service, Email: mailbox, PublicBaseURL: "https://datatug.app", Promote: facade4datatug.NewNativePostmortemPromoter(detectiveService, cloudWatch)}
	// A separate clock exercises expiry without mutating shared clock state.
	// Admission setup preserves existing records, including revoked access.
	// The future-clock fixture shares the exact mounted DB port: NewWorkService
	// admits only the same native port, and a second wrapper over the same client
	// is a different port at that seam.
	futureWork, err := facade4datatug.NewWorkService(workAdmissionService(t, f.mounted.DB(), f.now.Add(8*24*time.Hour)), f.mounted, func(_ context.Context, _, space, project string) ([]m.WorkEnvironment, error) {
		if space != "space" || project != "project" {
			return nil, facade4datatug.ErrSharedProjectUnauthorized
		}
		return f.environments, nil
	})
	if err != nil {
		t.Fatalf("future work service: %v", err)
	}
	futureShared := postmortemHandler(PostmortemRouteOptions{Service: &facade4datatug.PostmortemService{Work: futureWork}}, "shared")
	registerPostmortemRoutes(func(method, path string, h http.HandlerFunc) {
		mux.HandleFunc(method+" "+path, func(w http.ResponseWriter, r *http.Request) {
			if method == http.MethodGet && path == "/v0/datatug/postmortems/shared" && r.Header.Get("X-Postmortem-Test-Future-Clock") == "1" {
				futureShared(w, r)
				return
			}
			if r.Header.Get("X-Postmortem-Test-Email-Failure") == "1" {
				r = r.WithContext(context.WithValue(r.Context(), postmortemBrowserEmailFailureKey{}, true))
			}
			h(w, r)
		})
	}, PostmortemRouteOptions{Service: service, AIProvider: func(_ context.Context, r *http.Request) (ai.LLMProvider, error) {
		if r.Header.Get("X-Postmortem-Test-AI-Failure") == "1" {
			return nil, facade4datatug.ErrDetectiveUnavailable
		}
		return postmortemBrowserProvider{}, nil
	}})
	// A private deterministic local mailbox is available only in this explicit
	// integration test host. It requires the same verified owner principal as UI.
	mux.HandleFunc("GET /__postmortem-test/mail", func(w http.ResponseWriter, r *http.Request) {
		ctx, err := verifyAuthenticatedRequest(w, r, verify.NoContentAuthRequired)
		if err != nil {
			return
		}
		actor, err := verifiedFirebaseUID(ctx)
		if err != nil || actor != "alice" {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		w.Header().Set("Cache-Control", "no-store, private")
		mailbox.mu.Lock()
		defer mailbox.mu.Unlock()
		writeGitHubJSON(w, http.StatusOK, mailbox.messages)
	})
	t.Log("POSTMORTEM_BROWSER_READY real production handlers; deterministic AI and private local mailbox; no real AI/SES claim")
}

type postmortemBrowserMailbox struct {
	mu       sync.Mutex
	messages map[string]facade4datatug.PostmortemEmailMessage
}

// Fault switches exist only at test provider ports in this integration host.
// They never bypass production authorization, approval or persistence.
type postmortemBrowserEmailFailureKey struct{}

func (s *postmortemBrowserMailbox) Send(ctx context.Context, message facade4datatug.PostmortemEmailMessage) (string, error) {
	if failed, _ := ctx.Value(postmortemBrowserEmailFailureKey{}).(bool); failed {
		return "", facade4datatug.ErrDetectiveUnavailable
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if previous, found := s.messages[message.ID]; found && previous != message {
		return "", facade4datatug.ErrDetectiveConflict
	}
	s.messages[message.ID] = message
	return "local-mailbox-" + message.ID, nil
}

type postmortemBrowserProvider struct{}

func (postmortemBrowserProvider) Name() string { return "deterministic-postmortem-browser-test" }
func (postmortemBrowserProvider) Stream(ctx context.Context, request ai.ChatRequest) iter.Seq2[ai.Event, error] {
	return func(yield func(ai.Event, error) bool) {
		if err := ctx.Err(); err != nil {
			yield(ai.Event{}, err)
			return
		}
		var evidence []m.PostmortemEvidence
		if len(request.Messages) == 0 || json.Unmarshal([]byte(request.Messages[0].Text), &evidence) != nil || len(evidence) == 0 {
			yield(ai.Event{}, facade4datatug.ErrDetectiveInvalid)
			return
		}
		refs := []string{evidence[0].ID}
		sourceHash := sha256.Sum256([]byte(evidence[0].SourceID))
		sourceSuffix := hex.EncodeToString(sourceHash[:6])
		query := datatug.QueryDefWithFolderPath{FolderPath: "postmortems"}
		query.ID, query.Title, query.CreatedAt = "northwind-receipt-review-"+sourceSuffix, "Review Northwind receipt evidence", "2026-10-24T00:00:00Z"
		query.Type, query.ConnectionID, query.Text = datatug.QueryTypeSQL, m.ShippingSourceID, "SELECT order_id FROM requests WHERE order_id=@order_id"
		query.Parameters = datatug.Parameters{{ID: "order_id", Type: "integer", IsRequired: true}}
		query.Recordsets = []datatug.RecordsetDefinition{{Type: "recordset", Columns: datatug.RecordsetColumnDefs{{Name: "order_id", Type: "integer"}}}}
		one := apicontract.NewIntegerValue("1")
		check := detective.Check{ID: "northwind-prevention-proposal-" + sourceSuffix, Title: "Review shipping receipt presence", Inputs: []detective.Input{{Name: "order_id", Type: apicontract.ValueTypeInteger, Cardinality: "scalar", Required: true}}, Steps: []detective.Step{{ID: "receipt", Kind: "query", QueryID: "shipping/order-receipt", Bindings: []detective.Binding{{Input: "order_id", FromInput: "order_id"}}, Validators: []detective.Validator{{ID: "one-receipt", Scope: "set", Kind: "row-count", Severity: "error", Expected: &one}}}}}
		order := apicontract.NewIntegerValue("11045")
		definition := watch.Definition{Scope: watch.Scope{Namespace: "space", Project: "project", Environment: "uat"}, ID: "northwind-watch-proposal-" + sourceSuffix, Title: "Watch receipt evidence after review", Visibility: "personal", CheckID: "shipping-request-received", CheckVersion: "1", Schedule: watch.Schedule{IntervalSeconds: 300}, Trigger: "becomes_false", InitialObservation: "baseline", Mode: "continuous", Lifecycle: "paused", Inputs: map[string]detective.InputValue{"order_id": {Scalar: &order}}}
		proposal := func(id, kind, rationale string, native any) m.PostmortemRecommendation {
			body, _ := json.Marshal(native)
			return m.PostmortemRecommendation{ID: id, Kind: kind, DTO: body, EvidenceIDs: refs, Rationale: rationale, Dependencies: []m.PostmortemDependency{}}
		}
		draft := m.PostmortemDraft{Sections: []m.PostmortemSection{{Name: "executive-summary", Text: "A completed investigation is recorded. Review its retained evidence before concluding cause or recovery.", Classification: "hypothesis", EvidenceIDs: refs}, {Name: "root-cause", Text: "Unknown: the available evidence does not establish root cause.", Classification: "unknown", EvidenceIDs: []string{}}, {Name: "verification", Text: "Review retained Check outcomes; completion of Work alone is not proof of business recovery.", Classification: "unknown", EvidenceIDs: refs}}, Recommendations: []m.PostmortemRecommendation{proposal("query-review", "query", "Inspect receipt records for the selected order without claiming a cause.", query), proposal("check-review", "check", "Propose a reusable receipt assertion for explicit human review.", check), proposal("watch-review", "watch", "Consider recurring observation only after separate approval, saving and activation.", definition)}}
		body, err := json.Marshal(draft)
		if err != nil {
			yield(ai.Event{}, err)
			return
		}
		if strings.TrimSpace(request.System) == "" {
			yield(ai.Event{}, facade4datatug.ErrDetectiveInvalid)
			return
		}
		yield(ai.Event{Type: ai.EventTextDelta, Text: string(body)}, nil)
	}
}

// Reuse current native account ownership and Auth emulator provider evidence.
// The Watch coordinator is real DALGO/Firestore authority; no runner is started
// and promotion must persist a paused definition before any later activation.
func postmortemBrowserWatch(t *testing.T, f *workFirestoreFixture, detectiveService *facade4datatug.DetectiveService) *facade4datatug.CloudWatchService {
	t.Helper()
	app, err := firebase.NewApp(f.ctx, &firebase.Config{ProjectID: f.projectID}, option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	auth, err := app.Auth(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	identity := func(ctx context.Context, tx dal.ReadTransaction, id string) (watch.RecipientAuthority, error) {
		user := dbo4userus.NewUserEntry(id)
		if err := tx.Get(ctx, user.Record); err != nil {
			return watch.RecipientAuthority{}, err
		}
		account := user.Data.GetPersonalSpaceID()
		if account == "" || user.Data.Status != dbmodels.StatusActive || user.Data.IsAnonymous || user.Data.MergedIntoUserID != "" {
			return watch.RecipientAuthority{}, watch.ErrForbidden
		}
		if err := facade4spaceus.VerifyPersonalSpaceOwner(ctx, tx, id, account); err != nil {
			return watch.RecipientAuthority{}, err
		}
		provider, err := auth.GetUser(ctx, id)
		if err != nil {
			return watch.RecipientAuthority{}, err
		}
		if provider.Disabled {
			return watch.RecipientAuthority{}, watch.ErrForbidden
		}
		result := watch.RecipientAuthority{AccountID: string(account)}
		if provider.EmailVerified && user.Data.EmailVerified && provider.Email == user.Data.Email {
			result.Email = provider.Email
		}
		return result, nil
	}
	service, err := facade4datatug.NewCloudWatchService(facade4datatug.CloudWatchOptions{DB: f.mounted.DB(), Detective: detectiveService, Identity: identity, Now: func() time.Time { return f.now }, AllowedOrigins: []string{"http://127.0.0.1:4201"}, ProjectUIBase: func(facade4datatug.WatchCloudScope) string {
		return "https://datatug.app/space/space/store/firestore/project/project"
	}, Enqueue: func(context.Context, string, time.Duration) error { return facade4datatug.ErrDetectiveUnavailable }})
	if err != nil {
		t.Fatal(err)
	}
	return service
}

func TestPostmortemBrowserProviderNativeContract(t *testing.T) {
	evidence := []m.PostmortemEvidence{{ID: "source-evidence", Kind: "check-run", Summary: "A retained Check run passed", Availability: "available"}}
	input, _ := json.Marshal(evidence)
	body, _, _, err := ai.Collect((postmortemBrowserProvider{}).Stream(context.Background(), ai.ChatRequest{System: "untrusted evidence", Messages: []ai.Message{{Role: ai.RoleUser, Text: string(input)}}}))
	if err != nil {
		t.Fatal(err)
	}
	var draft m.PostmortemDraft
	if err = apicontract.DecodeStrict([]byte(body), &draft, "actorId", "approvedBy", "credentials"); err != nil {
		t.Fatalf("provider strict envelope: %v", err)
	}
	if err = json.Unmarshal([]byte(body), &draft); err != nil {
		t.Fatal(err)
	}
	for _, p := range draft.Recommendations {
		switch p.Kind {
		case "query":
			var q datatug.QueryDefWithFolderPath
			err = json.Unmarshal(p.DTO, &q)
			if err == nil {
				err = q.Validate()
			}
		case "check":
			var c detective.Check
			err = json.Unmarshal(p.DTO, &c)
			if err == nil {
				err = detective.ValidateCheck(c)
			}
		case "watch":
			var w watch.Definition
			err = json.Unmarshal(p.DTO, &w)
			if err == nil {
				err = watch.ValidateDefinition(w)
			}
		}
		if err != nil {
			t.Fatalf("native %s proposal is invalid: %v", p.Kind, err)
		}
	}
}
