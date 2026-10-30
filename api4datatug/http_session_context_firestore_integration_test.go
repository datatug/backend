//go:build integration

package api4datatug

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"cloud.google.com/go/firestore"
	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/dalgo2firestore"
	"github.com/dal-go/record"
	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
	ovdb "github.com/openvaultdb/openvaultdb-go/pkg/core"
	"github.com/openvaultdb/openvaultdb-go/pkg/manifest"
	"github.com/openvaultdb/openvaultdb-go/pkg/schema"
	"github.com/sneat-co/sneat-core-modules/linkage/contract4linkage"
	"github.com/sneat-co/sneat-go-core/apicore/verify"
	"github.com/sneat-co/sneat-go-core/coretypes"
	"github.com/sneat-co/sneat-go-core/facade"
	"google.golang.org/api/option"
	"gopkg.in/yaml.v3"
)

// The only attestation seam is the HTTP verifier. Project admission, reciprocal
// contact roles, private ownership, CAS and replay all use actual stored docs.
func TestHostedSessionContextOVDBFirestoreAdmissionRecovery(t *testing.T) {
	host, projectID := os.Getenv("FIRESTORE_EMULATOR_HOST"), os.Getenv("GCLOUD_PROJECT")
	if host == "" {
		t.Skip("owned FIRESTORE_EMULATOR_HOST and demo GCLOUD_PROJECT required")
	}
	hostname, _, err := net.SplitHostPort(host)
	if err != nil || (hostname != "127.0.0.1" && hostname != "localhost") || !strings.HasPrefix(projectID, "demo-") {
		t.Fatal("owned loopback emulator and demo project required; no ADC/cloud fallback")
	}
	projectID = fmt.Sprintf("%s-%d", projectID, time.Now().UnixNano())
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	openClient := func() *firestore.Client {
		client, openErr := firestore.NewClient(ctx, projectID, option.WithoutAuthentication())
		if openErr != nil {
			t.Fatal(openErr)
		}
		t.Cleanup(func() { _ = client.Close() })
		return client
	}
	client := openClient()
	now := time.Date(2026, 10, 13, 12, 0, 0, 0, time.UTC)
	seedSessionContextAdmission(t, ctx, client, now)
	actor := "alice"
	setQueryActivityVerifier(t, func(_ http.ResponseWriter, _ *http.Request, _ verify.RequestOptions) (facade.ContextWithUser, error) {
		return facade.NewContextWithUser(ctx, facade.NewUserContext(actor)), nil
	})
	var currentOptions SessionContextRouteOptions
	newHandler := func(client *firestore.Client) http.HandlerFunc {
		db := dalgo2firestore.NewDatabase("(default)", client)
		definition := manifest.Manifest{Database: manifest.Database{ID: "datatug-sessions", SchemaMode: schema.ModeStrict}, Storage: manifest.Storage{Engine: "firestore", Firestore: &manifest.FirestoreOptions{Project: projectID}}}
		var collections schema.Schemas
		if parseErr := yaml.Unmarshal([]byte(sessioncontext.ManifestCollectionsYAML()), &collections); parseErr != nil {
			t.Fatal(parseErr)
		}
		definition.Schemas = &collections
		mounted, mountErr := ovdb.Open(&definition, db, []schema.Mode{schema.ModeStrict}, "")
		if mountErr != nil {
			t.Fatal(mountErr)
		}
		shared := sessionContextAdmissionService(t, db, now)
		options := NewSessionContextRouteOptions(mounted, shared, GitHubProjectRouteOptions{}, func(_ context.Context, selected SessionContextProject) ([]SessionContextEnvironment, error) {
			if selected.SpaceID != "space" || selected.ProjectID != "project" {
				return nil, errors.New("foreign project")
			}
			return []SessionContextEnvironment{{EnvironmentID: "uat", IdentityDomain: "configured-uat"}}, nil
		})
		currentOptions = options
		return sessionContextHandler(options, "/v0/datatug/session-context")
	}
	handler := newHandler(client)
	request := func(method, path string, command any, status int) *httptest.ResponseRecorder {
		var body []byte
		if command != nil {
			body, err = json.Marshal(command)
			if err != nil {
				t.Fatal(err)
			}
		}
		separator := "?"
		if strings.Contains(path, "?") {
			separator = "&"
		}
		url := "/v0/datatug/session-context" + path + separator + "storage=firestore&spaceID=space&project=project&databaseId=datatug-sessions&projectId=project"
		w := httptest.NewRecorder()
		handler(w, httptest.NewRequest(method, url, strings.NewReader(string(body))))
		if w.Code != status {
			if path == "/operations/create" {
				service, principal, _, resolveErr := currentOptions.Resolve(ctx, actor, SessionContextProject{Storage: "firestore", SpaceID: "space", Project: "project"})
				var readErr error
				if resolveErr == nil {
					_, readErr = service.ReadOperation(ctx, principal, "create")
				}
				parentDigest := sha256.Sum256([]byte("firestore\x00project"))
				identity, _ := json.Marshal([]string{actor, "datatug-sessions", "project", "create"})
				opDigest := sha256.Sum256(identity)
				opPath := "spaces/space/ext/datatug/sessionProjects/" + hex.EncodeToString(parentDigest[:]) + "/" + sessioncontext.Operations + "/" + hex.EncodeToString(opDigest[:])
				stored, storedErr := client.Doc(opPath).Get(ctx)
				var storedReceipt sessioncontext.Receipt
				if storedErr == nil {
					if payload, ok := stored.Data()["payload"].(string); ok {
						_ = json.Unmarshal([]byte(payload), &storedReceipt)
					}
				}
				t.Logf("operation diagnostic: actor=%s resolve=%v directRead=%v storedRead=%v storedOp=%s storedSession=%s", principal.Actor, resolveErr, readErr, storedErr, storedReceipt.OpID, storedReceipt.SessionID)
			}
			t.Fatalf("%s %s: status=%d body=%s", method, path, w.Code, w.Body.String())
		}
		return w
	}
	caps := request(http.MethodGet, "/capabilities", nil, http.StatusOK)
	if !strings.Contains(caps.Body.String(), `"actorId":"alice"`) {
		t.Fatal("unattested actor capability")
	}
	scope := sessioncontext.Scope{EnvironmentID: "uat", IdentityDomain: "configured-uat"}
	create := sessioncontext.Command{OpID: "create", Action: "createSession", SessionID: "session", BagID: "bag", Title: "private-value-title", DatabaseID: "datatug-sessions", ProjectID: "project", Scope: &scope}
	first := request(http.MethodPost, "/commands", create, http.StatusOK)
	if strings.Contains(first.Body.String(), create.Title) {
		t.Fatal("receipt disclosed private title")
	}
	handler = newHandler(openClient())
	request(http.MethodGet, "/sessions/session", nil, http.StatusOK)
	if replay := request(http.MethodPost, "/commands", create, http.StatusOK); replay.Body.String() != first.Body.String() {
		t.Fatal("restart changed original receipt")
	}
	request(http.MethodGet, "/operations/create", nil, http.StatusOK)
	rename := sessioncontext.Command{OpID: "rename", Action: "renameSession", SessionID: "session", ExpectedVersion: 1, Title: "renamed", DatabaseID: create.DatabaseID, ProjectID: create.ProjectID}
	request(http.MethodPost, "/commands", rename, http.StatusOK)
	rename.OpID = "stale"
	request(http.MethodPost, "/commands", rename, http.StatusConflict)
	pin := sessioncontext.Command{OpID: "pin-interrupted", Action: "pinInput", Kind: "chat", SessionID: create.SessionID, ExpectedVersion: 2, DatabaseID: create.DatabaseID, ProjectID: create.ProjectID, Scope: &scope, InputSnapshotID: "interrupted-input", RunID: "interrupted-run", DefinitionID: "chat", DefinitionRevision: "chat-1", DefinitionDocument: json.RawMessage(`{"schemaVersion":1,"kind":"chat","queries":[]}`), Text: "private-question"}
	pinned := request(http.MethodPost, "/commands", pin, http.StatusOK)
	if strings.Contains(pinned.Body.String(), pin.Text) {
		t.Fatal("pin receipt disclosed private question")
	}
	var accepted sessioncontext.CommandResult
	if json.Unmarshal(pinned.Body.Bytes(), &accepted) != nil {
		t.Fatal("invalid pin receipt")
	}
	resolve := sessioncontext.Command{OpID: "resolve-interrupted", Action: "reportClientRun", Kind: "chat", SessionID: create.SessionID, RunID: pin.RunID, ExpectedVersion: accepted.Receipt.SessionVersion, ExpectedRunVersion: 1, RunState: "outcome-unknown", ErrorCode: "CLIENT_OUTCOME_UNKNOWN", DatabaseID: create.DatabaseID, ProjectID: create.ProjectID}
	resolved := request(http.MethodPost, "/commands", resolve, http.StatusOK)
	if replay := request(http.MethodPost, "/commands", resolve, http.StatusOK); replay.Body.String() != resolved.Body.String() {
		t.Fatal("explicit unknown resolution changed its receipt")
	}
	var run sessioncontext.Run
	if json.Unmarshal(request(http.MethodGet, "/runs/"+pin.RunID, nil, http.StatusOK).Body.Bytes(), &run) != nil || run.State != "outcome-unknown" || run.OutcomeOrigin != "client-outcome-unknown" {
		t.Fatal("unknown outcome not retained")
	}
	var snapshot sessioncontext.Snapshot
	if json.Unmarshal(request(http.MethodGet, "/sessions/session", nil, http.StatusOK).Body.Bytes(), &snapshot) != nil || snapshot.Session.PendingRunCount != 0 {
		t.Fatal("unknown resolution did not settle pending counter")
	}
	actor = "bob" // Bob is a real admitted viewer of the same project.
	listed := request(http.MethodGet, "/sessions", nil, http.StatusOK)
	var page sessioncontext.Page[sessioncontext.Session]
	if json.Unmarshal(listed.Body.Bytes(), &page) != nil || len(page.Items) != 0 {
		t.Fatal("admitted peer listed private sessions")
	}
	request(http.MethodGet, "/sessions/session", nil, http.StatusForbidden)
	request(http.MethodGet, "/operations/create", nil, http.StatusNotFound)
	actor = "alice"
	contact := sessionContextContactRef("alice-contact")
	contactRecord, _ := models4datatug.NewProjectContactLinkageRecord(contact)
	if _, err = client.Doc(contactRecord.Key().String()).Update(ctx, []firestore.Update{{Path: "active", Value: false}}); err != nil {
		t.Fatal(err)
	}
	request(http.MethodGet, "/sessions/session", nil, http.StatusForbidden)
	request(http.MethodPost, "/commands", create, http.StatusForbidden)
	digest := sha256.Sum256([]byte("firestore\x00project"))
	privatePath := "spaces/space/ext/datatug/sessionProjects/" + hex.EncodeToString(digest[:]) + "/" + sessioncontext.Sessions
	docs, err := client.Collection(privatePath).Limit(2).Documents(ctx).GetAll()
	if err != nil || len(docs) != 1 || !strings.Contains(docs[0].Ref.Path, privatePath) {
		t.Fatalf("private namespace docs=%v err=%v", docs, err)
	}
}

type sessionContextContact struct {
	contract4linkage.WithRelatedAndIDs
	UserID string `firestore:"userID"`
	Active bool   `firestore:"active"`
}
type sessionContextAdmissionPorts struct{}

func (sessionContextAdmissionPorts) ReadCurrentProjectContact(ctx context.Context, tx dal.ReadTransaction, ref contract4linkage.RelationshipEntityRef) (facade4datatug.ProjectContactState, error) {
	r, _ := models4datatug.NewProjectContactLinkageRecord(ref)
	var current sessionContextContact
	err := tx.Get(ctx, record.NewRecordWithData(r.Key(), &current))
	return facade4datatug.ProjectContactState{Ref: ref, Exists: err == nil, Active: current.Active, UserID: current.UserID}, err
}
func (sessionContextAdmissionPorts) ResolveProjectOwnerContact(context.Context, dal.ReadTransaction, facade4datatug.SharedProjectCreateBinding) (contract4linkage.RelationshipEntityRef, error) {
	return contract4linkage.RelationshipEntityRef{}, errors.New("create not exercised")
}
func (sessionContextAdmissionPorts) PersonalAccount(context.Context, string) (facade4datatug.PersonalAccount, error) {
	return facade4datatug.PersonalAccount{}, errors.New("create not exercised")
}
func (sessionContextAdmissionPorts) ReadPersonalAccount(context.Context, dal.ReadTransaction, string) (facade4datatug.PersonalAccount, error) {
	return facade4datatug.PersonalAccount{}, errors.New("create not exercised")
}
func (sessionContextAdmissionPorts) VerifyPersonalOwner(context.Context, dal.ReadTransaction, string, string) error {
	return errors.New("create not exercised")
}
func (sessionContextAdmissionPorts) ReadOwner(context.Context, dal.ReadTransaction, string, string, string) (facade4datatug.PlanOwnerFence, error) {
	return facade4datatug.PlanOwnerFence{}, errors.New("create not exercised")
}
func sessionContextContactRef(id string) contract4linkage.RelationshipEntityRef {
	return contract4linkage.RelationshipEntityRef{SpaceID: "space", ItemRef: coretypes.ItemRef{ExtID: "contactus", Collection: "contacts", ItemID: id}}
}
func sessionContextAdmissionService(t *testing.T, db dal.DB, now time.Time) *facade4datatug.SharedProjectService {
	t.Helper()
	zero, five := int64(0), int64(5)
	free := models4datatug.PlanLimits{Contributors: 1, ProjectGuests: 2, ProtectedProjects: &zero, ProtectedProjectUsers: &zero, AIQuestions: 7, AIModelClasses: []string{"fast"}, AIPaysFor: "owner"}
	pro := models4datatug.PlanLimits{Contributors: 1, ProjectGuests: 3, ProjectContributors: &five, ProtectedProjects: &five, ProtectedProjectUsers: &five, AIQuestions: 11, AIModelClasses: []string{"fast"}, AIPaysFor: "owner"}
	config := facade4datatug.PlanConfig{FreeFirstMonthLimits: free, FreeLaterMonthLimits: free, ProLimits: pro, FreeModels: []facade4datatug.PlanModel{{ID: "fast", Class: "fast", Weight: 1, Default: true}}, ProModels: []facade4datatug.PlanModel{{ID: "fast", Class: "fast", Weight: 1, Default: true}}, DailyLimit: 17, UpgradeURL: "https://example.test/pro"}
	ports := sessionContextAdmissionPorts{}
	options := facade4datatug.PaidSharedProjectOptions{Version: "integration-1", Mode: "live", Product: "datatug", Config: config, Directory: ports, Personal: ports, Owner: ports, ContactLinks: &facade4datatug.PaidProjectOwnerLinksOptions{Roles: facade4datatug.ProjectRoleCatalog{Version: "roles-1", Roles: []string{"owner", "viewer"}, OwnerRole: "owner"}, Owner: ports, Contacts: ports}}
	service, err := facade4datatug.NewPaidSharedProjectService(db, fakeIDs{next: "unused"}, &sharedHTTPAuthority{issuedAt: now}, func() time.Time { return now }, options)
	if err != nil {
		t.Fatal(err)
	}
	return service
}
func seedSessionContextAdmission(t *testing.T, ctx context.Context, client *firestore.Client, now time.Time) {
	t.Helper()
	projectRecord, project := models4datatug.NewSharedLinkedProjectRecord("space", "project")
	project.Project = models4datatug.Project{Title: "Shared fixture", Access: models4datatug.AccessProtected, Storage: models4datatug.FirestoreStoreID, Created: &models4datatug.Created{At: now}}
	project.WithRelatedAndIDs = contract4linkage.WithRelatedAndIDs{WithRelatedIDs: contract4linkage.WithRelatedIDs{RelatedIDs: []string{contract4linkage.NoRelatedID}}}
	owner := models4datatug.ProjectOwnerContactProof{Version: 1, Contact: sessionContextContactRef("alice-contact"), Role: "owner", CatalogVersion: "roles-1"}
	for _, member := range []struct{ actor, contact, role string }{{"alice", "alice-contact", "owner"}, {"bob", "bob-contact", "viewer"}} {
		ref := sessionContextContactRef(member.contact)
		if _, err := project.ApplyDirectedRelationshipAndID(now, "alice", "space", contract4linkage.RelationshipItemRolesCommand{ItemRef: ref.ItemRef, Add: &contract4linkage.RolesCommand{RolesOfItem: []string{member.role}}}); err != nil {
			t.Fatal(err)
		}
		contact := sessionContextContact{UserID: member.actor, Active: true, WithRelatedAndIDs: contract4linkage.WithRelatedAndIDs{WithRelatedIDs: contract4linkage.WithRelatedIDs{RelatedIDs: []string{contract4linkage.NoRelatedID}}}}
		if _, err := contact.ApplyDirectedRelationshipAndID(now, "alice", "space", contract4linkage.RelationshipItemRolesCommand{ItemRef: coretypes.ItemRef{ExtID: "datatug", Collection: "projects", ItemID: "project"}, Add: &contract4linkage.RolesCommand{RolesToItem: []string{member.role}}}); err != nil {
			t.Fatal(err)
		}
		r, _ := models4datatug.NewProjectContactLinkageRecord(ref)
		if _, err := client.Doc(r.Key().String()).Set(ctx, &contact); err != nil {
			t.Fatal(err)
		}
	}
	receiptRecord, receipt := models4datatug.NewSharedProjectCreateReceiptRecord("space", "shared-create")
	*receipt = models4datatug.SharedProjectCreateReceipt{Version: 1, ActorID: "alice", SpaceID: "space", ProjectID: "project", CommandID: "shared-create", Title: project.Title, CreatedAt: now, PayerID: "personal", Mode: "live", Product: "datatug", OwnerContact: owner}
	receipt.RequestDigest = models4datatug.PaidSharedProjectCreateDigest(receipt.ActorID, receipt.SpaceID, receipt.CommandID, receipt.Title, receipt.PayerID, receipt.Mode, receipt.Product)
	admissionRecord, admission := models4datatug.NewProjectAdmissionRecord("space", "project")
	*admission = models4datatug.ProjectAdmission{Version: 1, ActorID: "alice", SpaceID: "space", ProjectID: "project", CommandID: receipt.CommandID, RequestDigest: receipt.RequestDigest, CreatedAt: now, PayerID: receipt.PayerID, Mode: "live", Product: "datatug", OwnerContact: owner, ProfileVersion: "profile-1", LimitsVersion: "limits-1", SubscriptionID: "subscription", OwnerGeneration: 1, QuotaBasisDigest: "fixture-inventory", QuotaRevision: 1, ProtectedProjectsLimit: 5, ProtectedUsersLimit: 5}
	if receipt.Validate() != nil || admission.Validate() != nil {
		t.Fatal("invalid integration admission fixture")
	}
	for _, doc := range []struct {
		key  *record.Key
		data any
	}{{projectRecord.Key(), project}, {receiptRecord.Key(), receipt}, {admissionRecord.Key(), admission}} {
		if _, err := client.Doc(doc.key.String()).Set(ctx, doc.data); err != nil {
			t.Fatal(err)
		}
	}
}
