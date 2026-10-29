package models4datatug

import (
	"encoding/json"
	"testing"
)

func TestProjectKeyAndRecord(t *testing.T) {
	record, project := NewProjectRecord("proj1234")
	if got := record.Key().String(); got != "ext/datatug/"+ProjectsCollection+"/proj1234" {
		t.Errorf("project key = %q, want %q", got, "ext/datatug/"+ProjectsCollection+"/proj1234")
	}
	if record.Data() != project {
		t.Error("NewProjectRecord must return the DBO it wrapped in the record")
	}
}

func TestUserExtRecord(t *testing.T) {
	record, userExt := NewUserExtRecord("user1", "datatug")
	want := UsersCollection + "/user1/" + UserExtCollection + "/datatug"
	if got := record.Key().String(); got != want {
		t.Errorf("user ext key = %q, want %q", got, want)
	}
	if record.Data() != userExt {
		t.Error("NewUserExtRecord must return the DBO it wrapped in the record")
	}
}

// The json tags are the wire contract with the datatug-apps client
// (IDatatugStoreBrief / IProjectBrief in libs/datatug/main models/interfaces.ts)
// and the firestore tags are what the cloud database stores. Both are pinned
// here: renaming either silently breaks project listing in the app.
func TestUserExtJSONContract(t *testing.T) {
	userExt := UserExt{Stores: map[string]*StoreBrief{
		FirestoreStoreID: {
			Title: FirestoreStoreTitle,
			Type:  FirestoreStoreID,
			Projects: map[string]*ProjectBrief{
				"proj1234": {Title: "My project", Access: AccessPrivate},
			},
		},
	}}
	encoded, err := json.Marshal(userExt)
	if err != nil {
		t.Fatalf("failed to marshal the user index: %v", err)
	}
	const want = `{"stores":{"firestore":{"title":"DataTug cloud","type":"firestore",` +
		`"projects":{"proj1234":{"title":"My project","access":"private"}}}}}`
	if string(encoded) != want {
		t.Errorf("user index JSON =\n%s\nwant\n%s", encoded, want)
	}
}

func TestProjectJSONContract(t *testing.T) {
	project := Project{Title: "My project", Access: AccessPrivate, UserIDs: []string{"user1"}}
	encoded, err := json.Marshal(project)
	if err != nil {
		t.Fatalf("failed to marshal the project: %v", err)
	}
	const want = `{"title":"My project","access":"private","userIDs":["user1"]}`
	if string(encoded) != want {
		t.Errorf("project JSON =\n%s\nwant\n%s", encoded, want)
	}
}

// A Space project's brief carries its Space, project id, role and archived
// flag (datatug-apps IProjectBrief), keyed so two Spaces cannot collide.
func TestUserExtSpaceProjectBriefJSONContract(t *testing.T) {
	key := SpaceProjectBriefKey("space1", "proj1")
	userExt := UserExt{Stores: map[string]*StoreBrief{
		FirestoreStoreID: {
			Title: FirestoreStoreTitle,
			Type:  FirestoreStoreID,
			Projects: map[string]*ProjectBrief{
				key: {SpaceID: "space1", ProjectID: "proj1", Role: "owner", Title: "My project", Archived: true},
			},
		},
	}}
	encoded, err := json.Marshal(userExt)
	if err != nil {
		t.Fatalf("failed to marshal the user index: %v", err)
	}
	const want = `{"stores":{"firestore":{"title":"DataTug cloud","type":"firestore",` +
		`"projects":{"space1:proj1":{"spaceID":"space1","projectID":"proj1","role":"owner",` +
		`"title":"My project","archived":true}}}}}`
	if string(encoded) != want {
		t.Errorf("user index JSON =\n%s\nwant\n%s", encoded, want)
	}
	// archived is absent while false: an absent flag means "not archived".
	userExt.Stores[FirestoreStoreID].Projects[key].Archived = false
	encoded, err = json.Marshal(userExt)
	if err != nil {
		t.Fatal(err)
	}
	const active = `{"stores":{"firestore":{"title":"DataTug cloud","type":"firestore",` +
		`"projects":{"space1:proj1":{"spaceID":"space1","projectID":"proj1","role":"owner","title":"My project"}}}}}`
	if string(encoded) != active {
		t.Errorf("active brief JSON =\n%s\nwant\n%s", encoded, active)
	}
}

func TestCloudProjectModel(t *testing.T) {
	var nilProject *Project
	if nilProject.IsCloudProject() || (&Project{}).IsCloudProject() || !(&Project{ConnectionCatalog: ConnectionCatalogOwn}).IsCloudProject() {
		t.Fatal("IsCloudProject must follow the own connection catalog")
	}
	project := Project{ConnectionCatalog: ConnectionCatalogOwn, Connections: map[string]string{"chinook-sqlite": `{"id":"chinook-sqlite"}`}, ConnectionsRevision: 2, DedicatedSpace: true, Title: "T", Access: AccessPrivate}
	encoded, err := json.Marshal(project)
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"connectionCatalog":"own","connections":{"chinook-sqlite":"{\"id\":\"chinook-sqlite\"}"},"connectionsRevision":2,"dedicatedSpace":true,"title":"T","access":"private"}`
	if string(encoded) != want {
		t.Errorf("project JSON =\n%s\nwant\n%s", encoded, want)
	}
	first, _ := NewProjectConnectionSaveReceiptRecord("space", "project", "actor", "op")
	other, _ := NewProjectConnectionSaveReceiptRecord("space", "project", "other", "op")
	if first.Key().String() == other.Key().String() || first.Key().Parent().String() != "spaces/space/ext/datatug/projects/project" {
		t.Fatalf("receipt keys = %s, %s", first.Key(), other.Key())
	}
	if ProjectConnectionSaveDigest("a", "s", "p", "o", "1", "chinook") == ProjectConnectionSaveDigest("a", "s", "p", "o", "1", "northwind") {
		t.Fatal("digest must bind the demo database")
	}
}
