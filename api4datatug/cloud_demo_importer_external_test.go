package api4datatug_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/api4datatug"
	"github.com/datatug/backend/datatugext"
	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/host4datatug"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/backend/template4datatug"
	"github.com/datatug/backend/testsupport4datatug"
	"github.com/sneat-co/sneat-go-core/apicore"
	"github.com/sneat-co/sneat-go-core/facade"
	"github.com/sneat-co/sneat-go-core/sneatauth"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
)

const cloudImportFutureCommit = "ffffffffffffffffffffffffffffffffffffffff"
const cloudImportRepositoryProof = `{"id":330379815,"name":"datatug-demo-project","full_name":"datatug/datatug-demo-project","owner":{"login":"datatug"},"private":false,"fork":false,"default_branch":"main"}`

var cloudImportProfiles sync.Once

type cloudImportDB struct {
	dal.DB
	transactions int
}

func (db *cloudImportDB) RunReadwriteTransaction(ctx context.Context, worker dal.RWTxWorker, options ...dal.TransactionOption) error {
	db.transactions++
	return db.DB.RunReadwriteTransaction(ctx, worker, options...)
}

type cloudImportFixture struct {
	db                 *cloudImportDB
	service            *facade4datatug.SharedProjectService
	handlers           map[string]http.HandlerFunc
	files              map[string][]byte
	tree, repo, status string
	comparisonOverride string
	proofFailure       bool
	proofStatus        int
	archives, proofs   int
}

func cloudImportService(t *testing.T, db dal.DB) *facade4datatug.SharedProjectService {
	t.Helper()
	contacts := host4datatug.ProjectContacts()
	service, err := facade4datatug.NewDetectiveSharedProjectService(db, shippingNativeFixtureAuthority{}, time.Now, &facade4datatug.PaidProjectOwnerLinksOptions{
		Roles: facade4datatug.ProjectRoleCatalog{Version: "cloud-api-1", Roles: []string{"viewer", "contributor", "owner"}, OwnerRole: "owner"}, Owner: contacts, Contacts: contacts,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err = service.ConfigureCloudProjects(host4datatug.CloudProjectSpaces()); err != nil {
		t.Fatal(err)
	}
	return service
}

func newCloudImportFixture(t *testing.T, version string) *cloudImportFixture {
	t.Helper()
	testsupport4datatug.EnsureNativeContactusComposition()
	cloudImportProfiles.Do(func() { _ = datatugext.Extension(shippingNativeFixtureAuthority{}) })
	db := &cloudImportDB{DB: sneatcoretesting.NewMemoryDB()}
	projectContactFixture(t, db)
	service := cloudImportService(t, db)
	prefixed, err := template4datatug.CloudDemoProjectFiles(template4datatug.DemoProjectID)
	if err != nil {
		t.Fatal(err)
	}
	f := &cloudImportFixture{db: db, service: service, handlers: map[string]http.HandlerFunc{}, files: map[string][]byte{}, repo: cloudImportRepositoryProof, status: "identical"}
	for name, body := range prefixed {
		f.files[strings.TrimPrefix(name, template4datatug.DemoProjectID+"/")] = body
	}
	if len(f.files) != 810 || cloudImportTree(f.files) != template4datatug.CloudDemoProjectTree {
		t.Fatal("baseline fixture is not the canonical full project")
	}
	if version != "0.1.0" {
		before := f.files["datatug-project.json"]
		f.files["datatug-project.json"] = bytes.Replace(before, []byte(`"version": "0.1.0"`), []byte(`"version": "`+version+`"`), 1)
		if bytes.Equal(before, f.files["datatug-project.json"]) {
			t.Fatal("future content version was not changed")
		}
	}
	f.tree = cloudImportTree(f.files)
	previousTransport, previousAuth := http.DefaultTransport, apicore.GetAuthTokenFromHttpRequest
	t.Cleanup(func() { http.DefaultTransport = previousTransport; apicore.GetAuthTokenFromHttpRequest = previousAuth })
	apicore.GetAuthTokenFromHttpRequest = func(*http.Request, bool) (*sneatauth.Token, error) {
		return &sneatauth.Token{UID: projectActorTestID}, nil
	}
	http.DefaultTransport = environmentTransport(func(r *http.Request) (*http.Response, error) {
		if r.Method != http.MethodGet || r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
			t.Fatal("public source request inherited request authority", r.URL)
		}
		var body []byte
		switch r.URL.String() {
		case "https://api.github.com/repos/datatug/datatug-demo-project":
			f.proofs++
			body = []byte(f.repo)
		case "https://api.github.com/repos/datatug/datatug-demo-project/compare/" + cloudImportFutureCommit + "...main?per_page=1&page=2":
			f.proofs++
			if f.proofFailure {
				return nil, errors.New("private proof failure detail")
			}
			if f.comparisonOverride != "" {
				body = []byte(f.comparisonOverride)
			} else {
				ahead := 0
				if f.status == "ahead" {
					ahead = 2
				}
				body, _ = json.Marshal(map[string]any{"status": f.status, "ahead_by": ahead, "behind_by": 0, "base_commit": map[string]string{"sha": cloudImportFutureCommit}, "merge_base_commit": map[string]string{"sha": cloudImportFutureCommit}})
			}
		case "https://codeload.github.com/datatug/datatug-demo-project/tar.gz/" + cloudImportFutureCommit:
			f.archives++
			body = cloudImportArchive(t, f.files)
		default:
			t.Fatalf("source request escaped the attested immutable input: %s", r.URL)
		}
		status := http.StatusOK
		if r.URL.Host == "api.github.com" && f.proofStatus != 0 {
			status = f.proofStatus
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(bytes.NewReader(body)), Header: make(http.Header), Request: r}, nil
	})
	f.bindRoutes()
	db.transactions = 0
	return f
}
func (f *cloudImportFixture) bindRoutes() {
	api4datatug.RegisterHttpRoutesWithOptions(func(method, path string, h http.HandlerFunc) { f.handlers[method+" "+path] = h }, shippingNativeFixtureAuthority{}, api4datatug.RouteOptions{
		CloudProjects: api4datatug.CloudProjectRouteOptions{Service: f.service}, SharedProjectQueries: api4datatug.SharedProjectQueryRouteOptions{Service: f.service},
	})
}

func (f *cloudImportFixture) call(t *testing.T, method, target string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var encoded []byte
	if body != nil {
		var err error
		encoded, err = json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
	}
	r := httptest.NewRequest(method, target, bytes.NewReader(encoded))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", "Bearer incoming-private-session")
	r = r.WithContext(facade.WithSneatDB(r.Context(), f.db))
	w := httptest.NewRecorder()
	h := f.handlers[method+" "+r.URL.Path]
	if h == nil {
		t.Fatal("owning route not registered", method, r.URL.Path)
	}
	h(w, r)
	return w
}
func (f *cloudImportFixture) create(t *testing.T) *httptest.ResponseRecorder {
	return f.call(t, http.MethodPost, "/v0/datatug/projects/create_cloud_project", map[string]any{"commandID": "future-public-copy", "title": "My future demo", "source": m.GitHubProjectCloneSource{
		Kind: "github-project", RepositoryID: 330379815, Owner: "datatug", Name: "datatug-demo-project", Folder: "demo-project-1", Branch: "main", Commit: cloudImportFutureCommit, Tree: f.tree,
	}})
}

func TestCloudCreateHTTPExecutesFutureMainlineReaderAndPersistsSelectedContentVersion(t *testing.T) {
	for _, version := range []string{"0.1.0", "0.2.0"} {
		t.Run(version, func(t *testing.T) {
			f := newCloudImportFixture(t, version)
			w := f.create(t)
			if w.Code != http.StatusCreated {
				t.Fatal("actual Cloud create rejected future mainline", w.Code, w.Body.String())
			}
			var created facade4datatug.CloudProjectRef
			if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil {
				t.Fatal(err)
			}
			want := m.CloudProjectCloneSource{RepositoryID: 330379815, Owner: "datatug", Name: "datatug-demo-project", Folder: "demo-project-1", Branch: "main", Commit: cloudImportFutureCommit, Tree: f.tree, Version: version, VersionStatus: "declared"}
			if created.CloneSource == nil || *created.CloneSource != want || f.archives != 1 || f.proofs != 2 || f.db.transactions == 0 {
				t.Fatal("source callback/version provenance not executed", created, f.archives, f.proofs, f.db.transactions)
			}
			r, p := m.NewSharedLinkedProjectRecord(created.SpaceID, created.ProjectID)
			if err := f.db.Get(context.Background(), r); err != nil {
				t.Fatal(err)
			}
			if p.CloneSource == nil || *p.CloneSource != want || len(p.CloneFiles) == 0 || len(p.EnvironmentIndex) != 5 {
				t.Fatal("provenance or complete demo was not durably copied", p.CloneSource, len(p.CloneFiles), len(p.EnvironmentIndex))
			}
			sourceGzip, err := gzip.NewReader(bytes.NewReader(p.CloneFiles))
			if err != nil {
				t.Fatal(err)
			}
			retainedBody, err := io.ReadAll(sourceGzip)
			if err != nil {
				t.Fatal(err)
			}
			if err = sourceGzip.Close(); err != nil {
				t.Fatal(err)
			}
			var retained map[string][]byte
			if err = json.Unmarshal(retainedBody, &retained); err != nil || len(retained) != 810 || !bytes.Equal(retained["datatug-project.json"], f.files["datatug-project.json"]) {
				t.Fatal("selected source bytes lost", len(retained), err)
			}
			// Rebuild both the service and registered readers: provenance must
			// survive without the creating service's in-memory command.
			f.service = cloudImportService(t, f.db)
			f.bindRoutes()
			scope := url.Values{"storage": {m.FirestoreStoreID}, "spaceID": {created.SpaceID}, "project": {created.ProjectID}}
			summary := f.call(t, http.MethodGet, "/v0/datatug/projects/project_summary?"+scope.Encode(), nil)
			var read struct {
				CloneSource *m.CloudProjectCloneSource `json:"cloneSource"`
			}
			if summary.Code != http.StatusOK || json.Unmarshal(summary.Body.Bytes(), &read) != nil || read.CloneSource == nil || *read.CloneSource != want {
				t.Fatal("normal authorized reader lost selected provenance", summary.Code, summary.Body.String())
			}
			// The default branch advances between attempts; replay must keep the
			// original immutable content/version rather than relabel it with new HEAD.
			f.status = "ahead"
			replay := f.create(t)
			var same facade4datatug.CloudProjectRef
			if replay.Code != http.StatusCreated || json.Unmarshal(replay.Body.Bytes(), &same) != nil || same.ProjectID != created.ProjectID || same.SpaceID != created.SpaceID || same.CloneSource == nil || *same.CloneSource != want {
				t.Fatal("mainline advancement changed the copied source", replay.Code, replay.Body.String())
			}
		})
	}
}
func TestCloudCreateHTTPRejectsUnprovedCanonicalMainlineBeforeAnyPersistence(t *testing.T) {
	for _, mode := range []string{"foreign repository", "private repository", "fork", "off mainline", "foreign merge base", "malformed proof", "proof HTTP failure", "proof transport failure", "subtree mismatch"} {
		t.Run(mode, func(t *testing.T) {
			f := newCloudImportFixture(t, "0.1.0")
			switch mode {
			case "foreign repository":
				f.repo = strings.Replace(f.repo, "330379815", "42", 1)
			case "private repository":
				f.repo = strings.Replace(f.repo, `"private":false`, `"private":true`, 1)
			case "fork":
				f.repo = strings.Replace(f.repo, `"fork":false`, `"fork":true`, 1)
			case "off mainline":
				f.status = "diverged"
			case "foreign merge base":
				f.comparisonOverride = `{"status":"ahead","ahead_by":2,"behind_by":0,"base_commit":{"sha":"` + cloudImportFutureCommit + `"},"merge_base_commit":{"sha":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}}`
			case "malformed proof":
				f.comparisonOverride = `{`
			case "proof HTTP failure":
				f.proofStatus = http.StatusServiceUnavailable
			case "proof transport failure":
				f.proofFailure = true
			case "subtree mismatch":
				f.tree = strings.Repeat("d", 40)
			}
			w := f.create(t)
			wantArchives := 0
			if mode == "subtree mismatch" {
				wantArchives = 1
			}
			if w.Code != http.StatusServiceUnavailable || f.db.transactions != 0 || f.archives != wantArchives || f.proofs == 0 || strings.Contains(w.Body.String(), "private proof failure detail") {
				t.Fatal("unproved source reached archive or database mutation", mode, w.Code, w.Body.String(), f.db.transactions, f.archives)
			}
			r, _ := m.NewSharedProjectRecord(host4datatug.CloudProjectSpaces().CloudProjectSpaceID(projectActorTestID, "future-public-copy"), facade4datatug.CloudProjectID(projectActorTestID, "future-public-copy"))
			space := record.NewKeyWithID("spaces", host4datatug.CloudProjectSpaces().CloudProjectSpaceID(projectActorTestID, "future-public-copy"))
			for _, key := range []*record.Key{r.Key(), space} {
				if exists, err := f.db.Exists(context.Background(), key); err != nil || exists {
					t.Fatal("failed proof left a project or Space", exists, err)
				}
			}
		})
	}
}

// A test archive producer uses the Git object format; checking the unmodified
// full fixture against its published subtree OID keeps this producer honest.
func cloudImportTree(files map[string][]byte) string {
	children := map[string]map[string][]byte{}
	entries := map[string][]byte{}
	for name, body := range files {
		head, rest, nested := strings.Cut(name, "/")
		if nested {
			if children[head] == nil {
				children[head] = map[string][]byte{}
			}
			children[head][rest] = body
		} else {
			entries[head] = body
		}
	}
	names := make([]string, 0, len(entries)+len(children))
	for name := range entries {
		names = append(names, name)
	}
	for name := range children {
		names = append(names, name+"/")
	}
	sort.Strings(names)
	var tree bytes.Buffer
	for _, name := range names {
		mode, oid := "100644", cloudImportObject("blob", entries[name])
		if strings.HasSuffix(name, "/") {
			name = strings.TrimSuffix(name, "/")
			mode, oid = "40000", cloudImportTree(children[name])
		}
		_, _ = fmt.Fprintf(&tree, "%s %s\x00", mode, name)
		raw, _ := hex.DecodeString(oid)
		_, _ = tree.Write(raw)
	}
	return cloudImportObject("tree", tree.Bytes())
}
func cloudImportObject(kind string, body []byte) string {
	h := sha1.New()
	_, _ = fmt.Fprintf(h, "%s %d\x00", kind, len(body))
	_, _ = h.Write(body)
	return hex.EncodeToString(h.Sum(nil))
}
func cloudImportArchive(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	var compressed bytes.Buffer
	gz := gzip.NewWriter(&compressed)
	tw := tar.NewWriter(gz)
	for name, body := range files {
		if err := tw.WriteHeader(&tar.Header{Name: "datatug-demo-project-" + cloudImportFutureCommit + "/demo-project-1/" + name, Mode: 0644, Typeflag: tar.TypeReg, Size: int64(len(body))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(body); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return compressed.Bytes()
}
