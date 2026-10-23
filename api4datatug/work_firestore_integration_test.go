//go:build integration

package api4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"testing"
	"time"

	"cloud.google.com/go/firestore"
	firebase "firebase.google.com/go/v4"
	firebaseauth "firebase.google.com/go/v4/auth"
	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/dalgo2firestore"
	"github.com/datatug/backend/facade4datatug"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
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

type workFirestoreFixture struct {
	t            *testing.T
	ctx          context.Context
	projectID    string
	now          time.Time
	client       *firestore.Client
	service      *facade4datatug.WorkService
	mounted      sessioncontext.MountedDatabase
	environments []m.WorkEnvironment
	actor        string
}

func workRequireEmulator(t *testing.T, variable string) string {
	t.Helper()
	host := os.Getenv(variable)
	if host == "" {
		t.Skip(variable + " required; no live cloud fallback")
	}
	name, _, err := net.SplitHostPort(host)
	if err != nil || name != "127.0.0.1" && name != "localhost" {
		t.Fatalf("%s must name an owned loopback emulator", variable)
	}
	return host
}
func newWorkFirestoreFixture(t *testing.T, ctx context.Context, browser bool) *workFirestoreFixture {
	t.Helper()
	workRequireEmulator(t, "FIRESTORE_EMULATOR_HOST")
	projectID := os.Getenv("GCLOUD_PROJECT")
	if !strings.HasPrefix(projectID, "demo-") {
		t.Fatal("GCLOUD_PROJECT must be an emulator demo project")
	}
	if !browser {
		projectID = fmt.Sprintf("%s-work-%d", projectID, time.Now().UnixNano())
	}
	f := &workFirestoreFixture{t: t, ctx: ctx, projectID: projectID, now: time.Date(2026, 10, 23, 12, 0, 0, 0, time.UTC), actor: "alice"}
	f.environments = []m.WorkEnvironment{
		{EnvironmentID: "uat", IdentityDomain: "configured-uat", Title: "UAT", Subjects: []m.WorkSubject{
			{ID: "order-id", Label: "Order ID", Type: "integer", Shape: "scalar", Subject: sessioncontext.Subject{ConceptID: "Order", FieldID: "id", FieldMappingRef: "orders.id"}},
			{ID: "shipment-id", Label: "Shipment ID", Type: "integer", Shape: "scalar", Subject: sessioncontext.Subject{ConceptID: "Shipment", FieldID: "id", FieldMappingRef: "shipments.id"}},
		}},
		{EnvironmentID: "dev", IdentityDomain: "configured-dev", Title: "Development", Subjects: []m.WorkSubject{}},
	}
	f.open()
	seedWorkAdmission(t, ctx, f.client, f.now)
	f.configure()
	return f
}
func (f *workFirestoreFixture) open() {
	f.t.Helper()
	client, err := firestore.NewClient(f.ctx, f.projectID, option.WithoutAuthentication())
	if err != nil {
		f.t.Fatal(err)
	}
	f.client = client
	f.t.Cleanup(func() { _ = client.Close() })
}
func (f *workFirestoreFixture) configure() {
	f.t.Helper()
	db := dalgo2firestore.NewDatabase("(default)", f.client)
	definition := manifest.Manifest{Database: manifest.Database{ID: "datatug-sessions", SchemaMode: schema.ModeStrict}, Storage: manifest.Storage{Engine: "firestore", Firestore: &manifest.FirestoreOptions{Project: f.projectID}}}
	var collections schema.Schemas
	if err := yaml.Unmarshal([]byte(sessioncontext.ManifestCollectionsYAML()), &collections); err != nil {
		f.t.Fatal(err)
	}
	definition.Schemas = &collections
	mounted, err := ovdb.Open(&definition, db, []schema.Mode{schema.ModeStrict}, "")
	if err != nil {
		f.t.Fatal(err)
	}
	f.mounted = mounted
	shared := workAdmissionService(f.t, db, f.now)
	f.service, err = facade4datatug.NewWorkService(shared, mounted, func(_ context.Context, actor, space, project string) ([]m.WorkEnvironment, error) {
		if space != "space" || project != "project" {
			return nil, facade4datatug.ErrSharedProjectUnauthorized
		}
		return f.environments, nil
	})
	if err != nil {
		f.t.Fatal(err)
	}
}
func (f *workFirestoreFixture) installAttestationSeam() {
	// Unit/integration transport seam only. The browser host below installs the
	// Firebase Admin SDK verifier and never trusts a supplied actor identifier.
	setQueryActivityVerifier(f.t, func(_ http.ResponseWriter, r *http.Request, _ verify.RequestOptions) (facade.ContextWithUser, error) {
		return facade.NewContextWithUser(r.Context(), facade.NewUserContext(f.actor)), nil
	})
}
func (f *workFirestoreFixture) request(mode string, body any, query string, want int) *httptest.ResponseRecorder {
	f.t.Helper()
	method := http.MethodGet
	var encoded []byte
	if body != nil {
		method = http.MethodPost
		var err error
		encoded, err = json.Marshal(body)
		if err != nil {
			f.t.Fatal(err)
		}
	}
	target := "/v0/datatug/work/" + mode
	if query != "" {
		target += "?" + query
	}
	req := httptest.NewRequest(method, target, strings.NewReader(string(encoded))).WithContext(f.ctx)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res := httptest.NewRecorder()
	workHandler(f.service, mode)(res, req)
	if res.Code != want {

		f.t.Fatalf("actor=%s %s %s: got %d want %d: %s", f.actor, method, target, res.Code, want, res.Body.String())
	}
	return res
}
func (f *workFirestoreFixture) action(command m.WorkAction, want int) m.WorkDetail {
	f.t.Helper()
	command.SpaceID, command.ProjectID = "space", "project"
	res := f.request("actions", command, "", want)
	var detail m.WorkDetail
	if want == http.StatusOK && json.Unmarshal(res.Body.Bytes(), &detail) != nil {
		f.t.Fatal("invalid Work detail")
	}
	return detail
}
func (f *workFirestoreFixture) context(id string) sessioncontext.Snapshot {
	f.t.Helper()
	var out sessioncontext.Snapshot
	if err := json.Unmarshal(f.request("context", nil, "spaceID=space&projectID=project&id="+id, http.StatusOK).Body.Bytes(), &out); err != nil {
		f.t.Fatal(err)
	}
	return out
}
func (f *workFirestoreFixture) detail(id string) m.WorkDetail {
	f.t.Helper()
	var out m.WorkDetail
	if err := json.Unmarshal(f.request("item", nil, "spaceID=space&projectID=project&id="+id, http.StatusOK).Body.Bytes(), &out); err != nil {
		f.t.Fatal(err)
	}
	return out
}
func (f *workFirestoreFixture) list(query string) m.WorkPage {
	f.t.Helper()
	var out m.WorkPage
	if err := json.Unmarshal(f.request("items", nil, "spaceID=space&projectID=project"+query, http.StatusOK).Body.Bytes(), &out); err != nil {
		f.t.Fatal(err)
	}
	return out
}
func workCreateCommand(operation, kind string) m.WorkAction {
	d := &m.WorkDraft{Type: kind, Title: "Delayed shipment investigation", Priority: "high"}
	if kind == "incident" {
		d.Severity, d.Environment = "major", "uat"
	}
	return m.WorkAction{OperationID: operation, Action: "create", Draft: d, ContextScope: &sessioncontext.Scope{EnvironmentID: "uat", IdentityDomain: "configured-uat"}}
}
func (f *workFirestoreFixture) put(item m.WorkItem, op, entry, alias, concept, value string) m.WorkDetail {
	f.t.Helper()
	snap := f.context(item.ID)
	bag := snap.Bags[0]
	val := apicontract.NewIntegerValue(value)
	command := sessioncontext.Command{OpID: op, Action: "putEntry", SessionID: snap.Session.ID, ExpectedVersion: snap.Session.Version, BagID: bag.ID, ExpectedBagVersion: bag.Version, EntryID: entry, RevisionID: entry + "-v1", Alias: alias, Subject: &sessioncontext.Subject{ConceptID: concept, FieldID: "id", FieldMappingRef: strings.ToLower(concept) + "s.id"}, Value: &sessioncontext.ValueEnvelope{SchemaVersion: 1, Kind: "scalar", Scalar: &val}}
	return f.action(m.WorkAction{OperationID: op, Action: "context", ItemID: item.ID, ExpectedVersion: item.Version, ContextCommand: &command}, http.StatusOK)
}
func workHasValue(s sessioncontext.Snapshot, want string) bool {
	for _, r := range s.Revisions {
		if r.Value.Scalar != nil && r.Value.Scalar.Str == want {
			return true
		}
	}
	return false
}

func TestWorkFirestoreHTTPDelegationPersistenceAndAuthorization(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	f := newWorkFirestoreFixture(t, ctx, false)
	f.installAttestationSeam()
	incidentCommand := workCreateCommand("incident-create", "incident")
	f.request("actions", map[string]any{"spaceID": "space", "projectID": "project", "operationId": "forged-actor", "action": "create", "draft": incidentCommand.Draft, "actorId": "outsider"}, "", http.StatusBadRequest)
	incident := f.action(incidentCommand, http.StatusOK)
	if incident.Item.OwnerID != "alice" || incident.Item.ContextSessionID == "" || incident.Item.Version != 1 {
		t.Fatalf("bad create: %+v", incident.Item)
	}
	// Every canonical type can be created independently with an actual bag.
	independentCase := f.action(workCreateCommand("independent-case", "case"), http.StatusOK)
	independentTask := f.action(workCreateCommand("independent-task", "task"), http.StatusOK)
	for _, item := range []m.WorkItem{incident.Item, independentCase.Item, independentTask.Item} {
		if len(f.context(item.ID).Bags) != 1 {
			t.Fatal("missing independent bag")
		}
	}
	incident = f.put(incident.Item, "incident-order", "order-11045", "orderId", "Order", "11045")
	parentSnapshot := f.context(incident.Item.ID)
	childCommand := workCreateCommand("delegate", "case")
	childCommand.ParentID, childCommand.ParentVersion, childCommand.Inheritance = incident.Item.ID, incident.Item.Version, "snapshot"
	due := f.now.Add(24 * time.Hour)
	childCommand.Draft.OwnerID, childCommand.Draft.AssigneeIDs, childCommand.Draft.PrimaryAssigneeID, childCommand.Draft.DueAt = "alice", []string{"bob"}, "bob", &due
	child := f.action(childCommand, http.StatusOK)
	if child.Item.ParentID != incident.Item.ID || len(child.Links) != 1 {
		t.Fatalf("missing parent edge: %+v", child)
	}
	f.actor = "bob"
	mine := f.list("&assignee=bob")
	if len(mine.Items) != 1 || mine.Items[0].ID != child.Item.ID {
		t.Fatalf("assignment inventory: %+v", mine)
	}
	inherited := f.context(child.Item.ID)
	if !workHasValue(inherited, "11045") || len(inherited.ContextSet.Slots) != 0 {
		t.Fatal("inheritance lost value or silently applied it")
	}
	child = f.put(child.Item, "discover-shipment", "shipment-998", "shipmentId", "Shipment", "998")
	if workHasValue(f.context(incident.Item.ID), "998") {
		t.Fatal("child silently changed parent")
	}
	childSnapshot := f.context(child.Item.ID)
	var selection []sessioncontext.EntryRef
	for _, e := range childSnapshot.Entries {
		if e.ID == "shipment-998" {
			selection = append(selection, sessioncontext.EntryRef{EntryID: e.ID, RevisionID: e.CurrentRevisionID})
		}
	}
	proposed := f.action(m.WorkAction{OperationID: "propose-shipment", Action: "propose-context", ItemID: child.Item.ID, ExpectedVersion: child.Item.Version, TargetItemID: incident.Item.ID, TargetVersion: incident.Item.Version, SourceSessionVersion: childSnapshot.Session.Version, TargetSessionVersion: parentSnapshot.Session.Version, Selection: selection}, http.StatusOK)
	if len(proposed.Proposals) != 1 {
		t.Fatalf("missing proposal: %+v", proposed.Proposals)
	}
	f.actor = "alice"
	incident = f.action(m.WorkAction{OperationID: "accept-shipment", Action: "accept-context", ItemID: incident.Item.ID, ExpectedVersion: incident.Item.Version, ProposalID: proposed.Proposals[0].ID}, http.StatusOK)
	if !workHasValue(f.context(incident.Item.ID), "998") {
		t.Fatal("accepted proposal not copied")
	}
	if len(incident.Proposals) != 0 {
		t.Fatal("accepted proposal remains pending")
	}
	proposalRecord, _ := m.NewDetectiveDocumentRecord("space", "project", "workProposals", proposed.Proposals[0].ID)
	storedProposal, e := f.client.Doc(proposalRecord.Key().String()).Get(ctx)
	var envelope m.DetectiveDocument
	if e != nil || storedProposal.DataTo(&envelope) != nil {
		t.Fatal("accepted proposal record unavailable")
	}
	var accepted m.WorkProposal
	if json.Unmarshal(envelope.Payload, &accepted) != nil || accepted.State != "accepted" {
		t.Fatal("acceptance receipt missing")
	}

	f.actor = "bob"
	child = f.detail(child.Item.ID)
	taskCommand := workCreateCommand("remediate", "task")
	taskCommand.ParentID, taskCommand.ParentVersion, taskCommand.Inheritance = child.Item.ID, child.Item.Version, "snapshot"
	task := f.action(taskCommand, http.StatusOK)
	if task.Item.OwnerID != "bob" || task.Item.PrimaryAssigneeID != "bob" {
		t.Fatal("contributor task defaults are incorrect")
	}
	// A Check stays an artefact; Work stores only the authorized reference.
	checkID := "shipment-check"
	checkRecord, checkDoc := m.NewDetectiveDocumentRecord("space", "project", m.DetectiveChecksCollection, checkID)
	payload, _ := json.Marshal(map[string]any{"id": checkID, "title": "Inspect shipment"})
	*checkDoc = m.DetectiveDocument{Version: 1, SpaceID: "space", ProjectID: "project", Kind: m.DetectiveChecksCollection, ID: checkID, Revision: 1, Payload: payload, UpdatedAt: f.now}
	if _, err := f.client.Doc(checkRecord.Key().String()).Set(ctx, checkDoc); err != nil {
		t.Fatal(err)
	}
	task = f.action(m.WorkAction{OperationID: "task-check", Action: "link", ItemID: task.Item.ID, ExpectedVersion: task.Item.Version, Relation: "reference", Target: &m.WorkTarget{Kind: "check", ID: checkID, StoreID: "firestore", ProjectID: "project", Environment: "uat"}}, http.StatusOK)
	if len(task.Links) != 2 {
		t.Fatalf("task parent and artefact links: %+v", task.Links)
	}
	before := task.Item.Version
	task = f.action(m.WorkAction{OperationID: "task-comment", Action: "comment", ItemID: task.Item.ID, ExpectedVersion: before, Comment: "Investigating the shipment"}, http.StatusOK)
	f.action(m.WorkAction{OperationID: "stale-comment", Action: "comment", ItemID: task.Item.ID, ExpectedVersion: before, Comment: "Stale writer"}, http.StatusConflict)
	if f.detail(task.Item.ID).Item.Version != task.Item.Version {
		t.Fatal("stale write mutated head")
	}
	// Two authenticated participants race from one version. Firestore retries
	// the loser against the committed version; exactly one mutation must win.
	type raceResult struct {
		detail m.WorkDetail
		err    error
	}
	races := make(chan raceResult, 2)
	for _, op := range []string{"race-a", "race-b"} {
		command := m.WorkAction{SpaceID: "space", ProjectID: "project", OperationID: op, Action: "comment", ItemID: task.Item.ID, ExpectedVersion: task.Item.Version, Comment: "Concurrent update"}
		go func() { result, err := f.service.Action(ctx, "bob", command); races <- raceResult{result, err} }()
	}
	wins, conflicts := 0, 0
	for i := 0; i < 2; i++ {
		result := <-races
		if result.err == nil {
			wins++
			task = result.detail
		} else if errors.Is(result.err, facade4datatug.ErrDetectiveConflict) {
			conflicts++
		} else {
			t.Fatalf("unexpected concurrent-write error: %v", result.err)
		}
	}
	if wins != 1 || conflicts != 1 {
		t.Fatalf("concurrent writes: wins=%d conflicts=%d", wins, conflicts)
	}
	f.action(m.WorkAction{OperationID: "invalid-transition", Action: "transition", ItemID: task.Item.ID, ExpectedVersion: task.Item.Version, Status: "done", Summary: "Skipped execution"}, http.StatusConflict)
	// Neither assignment nor item ownership grants role-administration power.
	illegal := workCreateCommand("outsider-assignment", "task")
	illegal.Draft.OwnerID = "bob"
	illegal.Draft.AssigneeIDs = []string{"outsider"}
	illegal.Draft.PrimaryAssigneeID = "outsider"
	f.action(illegal, http.StatusForbidden)
	f.actor = "alice"
	illegal.OperationID = "owner-assign-outsider"
	f.action(illegal, http.StatusForbidden)
	f.actor = "viewer"
	f.request("item", nil, "spaceID=space&projectID=project&id="+task.Item.ID, http.StatusOK)
	f.action(workCreateCommand("viewer-create", "task"), http.StatusForbidden)
	f.action(m.WorkAction{OperationID: "viewer-comment", Action: "comment", ItemID: task.Item.ID, ExpectedVersion: task.Item.Version, Comment: "Forbidden"}, http.StatusForbidden)
	f.actor = "outsider"
	f.request("item", nil, "spaceID=space&projectID=project&id="+task.Item.ID, http.StatusForbidden)
	f.request("context", nil, "spaceID=space&projectID=project&id="+task.Item.ID, http.StatusForbidden)
	f.actor = "bob"
	child = f.detail(child.Item.ID)
	child = f.action(m.WorkAction{OperationID: "case-close", Action: "transition", ItemID: child.Item.ID, ExpectedVersion: child.Item.Version, Status: "closed", Summary: "Evidence returned to lead"}, http.StatusOK)
	child = f.action(m.WorkAction{OperationID: "case-reopen", Action: "transition", ItemID: child.Item.ID, ExpectedVersion: child.Item.Version, Status: "active", Summary: "Follow up shipment status"}, http.StatusOK)
	if child.Item.Closure != nil || !workHasValue(f.context(child.Item.ID), "998") {
		t.Fatal("reopen destroyed context or retained active closure")
	}
	executionSource := f.context(child.Item.ID)
	execution := m.WorkAction{OperationID: "execution", Action: "execution-snapshot", ItemID: child.Item.ID, ExpectedVersion: child.Item.Version, SourceSessionVersion: executionSource.Session.Version, Selection: []sessioncontext.EntryRef{{EntryID: executionSource.Entries[0].ID, RevisionID: executionSource.Entries[0].CurrentRevisionID}}}
	executed := f.action(execution, http.StatusOK)
	if executed.ExecutionSessionID == "" {
		t.Fatal("private execution snapshot missing")
	}
	oldClient := f.client
	f.open()
	f.configure()
	_ = oldClient.Close()
	reloaded := f.detail(task.Item.ID)
	if reloaded.Item.Version != task.Item.Version || len(reloaded.Links) != len(task.Links) || len(reloaded.Activity) != len(task.Activity) {
		t.Fatal("service reconstruction lost records/history/links")
	}
	replay := f.action(execution, http.StatusOK)
	if replay.ExecutionSessionID != executed.ExecutionSessionID {
		t.Fatal("execution replay after reconstruction lost snapshot identity")
	}
	f.actor = "alice"
	if f.action(incidentCommand, http.StatusOK).Item.ID != incident.Item.ID {
		t.Fatal("create replay changed identity")
	}
	// Revocation denies metadata, context and idempotent action replay.
	ref := sessionContextContactRef("bob-contact")
	r, _ := m.NewProjectContactLinkageRecord(ref)
	if _, err := f.client.Doc(r.Key().String()).Update(ctx, []firestore.Update{{Path: "active", Value: false}}); err != nil {
		t.Fatal(err)
	}
	f.actor = "bob"
	f.request("context", nil, "spaceID=space&projectID=project&id="+child.Item.ID, http.StatusForbidden)
	f.action(execution, http.StatusForbidden)
}

func TestWorkFirestoreFailedDelegationRollsBackBufferedContext(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	f := newWorkFirestoreFixture(t, ctx, false)
	f.installAttestationSeam()
	parent := f.action(workCreateCommand("parent", "incident"), http.StatusOK)
	parent = f.put(parent.Item, "parent-value", "order", "orderId", "Order", "11045")
	before := f.list("")
	// Destination creation succeeds in dev, then copying the parent's now-denied
	// uat scope fails after its destination context records have been buffered.
	admitted := f.environments
	f.environments = []m.WorkEnvironment{admitted[1]}
	bad := workCreateCommand("failed-child", "case")
	bad.ContextScope = &sessioncontext.Scope{EnvironmentID: "dev", IdentityDomain: "configured-dev"}
	bad.ParentID, bad.ParentVersion, bad.Inheritance = parent.Item.ID, parent.Item.Version, "snapshot"
	f.action(bad, http.StatusForbidden)
	f.environments = admitted
	after := f.list("")
	if len(after.Items) != len(before.Items) || f.detail(parent.Item.ID).Item.Version != parent.Item.Version {
		t.Fatal("failed delegation committed Work records")
	}
	// Count real session documents to prove the buffered create did not orphan a bag.
	docs, err := f.client.CollectionGroup(sessioncontext.Sessions).Documents(ctx).GetAll()
	if err != nil || len(docs) != 1 {
		t.Fatalf("failed delegation orphaned sessions: count=%d err=%v", len(docs), err)
	}
	// Reusing the original failed operation succeeds only after scope restoration.
	child := f.action(bad, http.StatusOK)
	if child.Item.ParentID != parent.Item.ID || !workHasValue(f.context(child.Item.ID), "11045") {
		t.Fatal("failed transaction left an unrecoverable receipt")
	}
}

func seedWorkAdmission(t *testing.T, ctx context.Context, client *firestore.Client, now time.Time) {
	t.Helper()
	seedSessionContextAdmission(t, ctx, client, now)
	pr, project := m.NewSharedLinkedProjectRecord("space", "project")
	snapshot, err := client.Doc(pr.Key().String()).Get(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err = snapshot.DataTo(project); err != nil {
		t.Fatal(err)
	}
	project.WithRelatedAndIDs = contract4linkage.WithRelatedAndIDs{WithRelatedIDs: contract4linkage.WithRelatedIDs{RelatedIDs: []string{contract4linkage.NoRelatedID}}}
	for _, member := range []struct{ actor, role string }{{"alice", "owner"}, {"bob", "contributor"}, {"viewer", "viewer"}} {
		ref := sessionContextContactRef(member.actor + "-contact")
		if _, err = project.ApplyDirectedRelationshipAndID(now, "alice", "space", contract4linkage.RelationshipItemRolesCommand{ItemRef: ref.ItemRef, Add: &contract4linkage.RolesCommand{RolesOfItem: []string{member.role}}}); err != nil {
			t.Fatal(err)
		}
		contact := sessionContextContact{UserID: member.actor, Active: true, WithRelatedAndIDs: contract4linkage.WithRelatedAndIDs{WithRelatedIDs: contract4linkage.WithRelatedIDs{RelatedIDs: []string{contract4linkage.NoRelatedID}}}}
		if _, err = contact.ApplyDirectedRelationshipAndID(now, "alice", "space", contract4linkage.RelationshipItemRolesCommand{ItemRef: coretypes.ItemRef{ExtID: "datatug", Collection: "projects", ItemID: "project"}, Add: &contract4linkage.RolesCommand{RolesToItem: []string{member.role}}}); err != nil {
			t.Fatal(err)
		}
		cr, _ := m.NewProjectContactLinkageRecord(ref)
		if _, err = client.Doc(cr.Key().String()).Set(ctx, &contact); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = client.Doc(pr.Key().String()).Set(ctx, project); err != nil {
		t.Fatal(err)
	}
}

// TestWorkBrowserHost is an opt-in fixture host, not a passing browser test.
// Start with real Firestore and Auth emulators, GCLOUD_PROJECT=demo-..., and
// DATATUG_WORK_BROWSER_HOST=1. It listens only on loopback 8090 and terminates
// on SIGTERM/SIGINT. Backend requests always go through Firebase VerifyIDToken.
func TestWorkBrowserHost(t *testing.T) {
	if os.Getenv("DATATUG_WORK_BROWSER_HOST") != "1" {
		t.Skip("opt-in browser fixture host")
	}
	workRequireEmulator(t, "FIREBASE_AUTH_EMULATOR_HOST")
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	f := newWorkFirestoreFixture(t, ctx, true)
	app, err := firebase.NewApp(ctx, &firebase.Config{ProjectID: f.projectID}, option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	authClient, err := app.Auth(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"alice", "bob", "viewer", "outsider"} {
		if _, err = authClient.GetUser(ctx, id); firebaseauth.IsUserNotFound(err) {
			_, err = authClient.CreateUser(ctx, (&firebaseauth.UserToCreate{}).UID(id).Email(id+"@work.example.test").Password("work-emulator-only-2026").EmailVerified(true))
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	setQueryActivityVerifier(t, func(w http.ResponseWriter, r *http.Request, _ verify.RequestOptions) (facade.ContextWithUser, error) {
		authorization := r.Header.Get("Authorization")
		if !strings.HasPrefix(authorization, "Bearer ") {
			http.Error(w, "authentication required", http.StatusUnauthorized)
			return nil, errors.New("missing bearer token")
		}
		token, verifyErr := authClient.VerifyIDToken(r.Context(), strings.TrimPrefix(authorization, "Bearer "))
		if verifyErr != nil {
			http.Error(w, "invalid authentication", http.StatusUnauthorized)
			return nil, verifyErr
		}
		return facade.NewContextWithUser(r.Context(), facade.NewUserContext(token.UID)), nil
	})
	mux := http.NewServeMux()
	for _, mode := range []string{"items", "item", "context", "activity", "actions"} {
		method := "GET "
		if mode == "actions" {
			method = "POST "
		}
		mux.HandleFunc(method+"/v0/datatug/work/"+mode, workHandler(f.service, mode))
	}
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		if origin == "http://localhost:4200" || origin == "http://127.0.0.1:4200" || origin == "http://localhost:4201" || origin == "http://127.0.0.1:4201" {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Vary", "Origin")
			w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type")
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
		}
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		mux.ServeHTTP(w, r)
	})
	listener, err := net.Listen("tcp", "127.0.0.1:8090")
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second}
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	t.Log("WORK_BROWSER_HOST_READY http://127.0.0.1:8090 project=" + f.projectID)
	select {
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = server.Shutdown(shutdown)
	case err := <-done:
		if !errors.Is(err, http.ErrServerClosed) {
			t.Fatal(err)
		}
	}
}

func workAdmissionService(t *testing.T, db dal.DB, now time.Time) *facade4datatug.SharedProjectService {
	t.Helper()
	zero, five := int64(0), int64(5)
	free := m.PlanLimits{Contributors: 1, ProjectGuests: 2, ProtectedProjects: &zero, ProtectedProjectUsers: &zero, AIQuestions: 7, AIModelClasses: []string{"fast"}, AIPaysFor: "owner"}
	pro := m.PlanLimits{Contributors: 1, ProjectGuests: 3, ProjectContributors: &five, ProtectedProjects: &five, ProtectedProjectUsers: &five, AIQuestions: 11, AIModelClasses: []string{"fast"}, AIPaysFor: "owner"}
	config := facade4datatug.PlanConfig{FreeFirstMonthLimits: free, FreeLaterMonthLimits: free, ProLimits: pro, FreeModels: []facade4datatug.PlanModel{{ID: "fast", Class: "fast", Weight: 1, Default: true}}, ProModels: []facade4datatug.PlanModel{{ID: "fast", Class: "fast", Weight: 1, Default: true}}, DailyLimit: 17, UpgradeURL: "https://example.test/pro"}
	ports := sessionContextAdmissionPorts{}
	options := facade4datatug.PaidSharedProjectOptions{Version: "integration-1", Mode: "live", Product: "datatug", Config: config, Directory: ports, Personal: ports, Owner: ports, ContactLinks: &facade4datatug.PaidProjectOwnerLinksOptions{Roles: facade4datatug.ProjectRoleCatalog{Version: "roles-1", Roles: []string{"owner", "contributor", "viewer"}, OwnerRole: "owner"}, Owner: ports, Contacts: ports}}
	service, err := facade4datatug.NewPaidSharedProjectService(db, fakeIDs{next: "unused"}, &sharedHTTPAuthority{issuedAt: now}, func() time.Time { return now }, options)
	if err != nil {
		t.Fatal(err)
	}
	return service
}
