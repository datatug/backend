package githubstore4datatug

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/githubauth4datatug"
	"github.com/datatug/backend/models4datatug"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

const meaningCloneCommit = "9a02edbad726a2b7c3d8d2702e433a72e5c60366"
const meaningCloneTree = "c506f688f6e7f605618a2587560bc52577004b07"

func meaningCloneFiles() map[string][]byte {
	return map[string][]byte{
		"datatug-project.json":        []byte(`{"id":"demo","title":"Demo","access":"public"}`),
		"queries/nested/q.query.json": []byte(`{"type":"SQL","parameters":[{"id":"CustomerId"}],"recordsets":[{"columns":[{"name":"Country"}]}],"federation":{"z":"雪","a":1}}`),
		"queries/nested/q.query.sql":  []byte("SELECT Country FROM Customer WHERE CustomerId = :CustomerId;\n"),
		cloneMeaningUsesFile:          []byte(`{"version":1,"bindings":[{"query":"nested/q","queryHash":"` + strings.Repeat("a", 64) + `","parameter":"CustomerId","meaning":"customer-id"}]}`),
	}
}
func meaningCloneSnapshot(files map[string][]byte) *ProjectSnapshot {
	client := &cloneMemoryClient{files: map[string][]byte{}}
	snapshot := &ProjectSnapshot{client: client, Head: meaningCloneCommit, tree: cloneGitTree(files), files: map[string]githubauth4datatug.GitHubTreeEntry{}}
	for name, body := range files {
		oid := gitObjectSHA1OID("blob", body)
		client.files[oid] = body
		snapshot.files[name] = githubauth4datatug.GitHubTreeEntry{Path: name, OID: oid, Mode: "100644", Type: "blob", Size: int64(len(body))}
	}
	return snapshot
}
func meaningArchive(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	var buffer bytes.Buffer
	gz := gzip.NewWriter(&buffer)
	tarWriter := tar.NewWriter(gz)
	for name, body := range files {
		if err := tarWriter.WriteHeader(&tar.Header{Name: "datatug-demo-project-" + meaningCloneCommit + "/demo-project-1/" + name, Mode: 0644, Size: int64(len(body))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tarWriter.Write(body); err != nil {
			t.Fatal(err)
		}
	}
	if err := tarWriter.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}
func TestCloneMeaningsPinnedSourceAndUnchangedExecutables(t *testing.T) {
	files := meaningCloneFiles()
	explicit := "meaning://github.com/meaninggraph/core/country?ref=" + strings.Repeat("b", 40)
	files[cloneMeaningUsesFile] = bytes.ReplaceAll(files[cloneMeaningUsesFile], []byte(`}]}`), []byte(`},{"query":"nested/q","queryHash":"`+strings.Repeat("c", 64)+`","column":{"recordset":0,"name":"Country"},"meaning":"`+explicit+`"}]}`))
	original := append([]byte(nil), files[cloneMeaningUsesFile]...)
	archive := meaningArchive(t, files)
	previous := publicDemoClient
	t.Cleanup(func() { publicDemoClient = previous })
	publicDemoClient = func() *http.Client {
		return &http.Client{Transport: cloneRoundTripper(func(r *http.Request) (*http.Response, error) {
			if r.URL.String() != "https://codeload.github.com/datatug/datatug-demo-project/tar.gz/"+meaningCloneCommit || r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
				t.Fatal("unexpected public authority")
			}
			return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(archive))}, nil
		})}
	}
	output, err := ClonePublicDemo(context.Background(), meaningCloneCommit, cloneGitTree(files))
	if err != nil {
		t.Fatal(err)
	}
	for name, body := range files {
		if name != cloneMeaningUsesFile && !bytes.Equal(body, output[name]) {
			t.Fatalf("changed %s", name)
		}
	}
	if !bytes.Equal(original, files[cloneMeaningUsesFile]) {
		t.Fatal("source mutated")
	}
	var doc struct{ Bindings []cloneMeaningUse }
	if err = json.Unmarshal(output[cloneMeaningUsesFile], &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Bindings[0].Meaning != "meaning://github.com/datatug/datatug-demo-project/customer-id?ref="+meaningCloneCommit || doc.Bindings[1].Meaning != explicit || doc.Bindings[1].QueryHash != strings.Repeat("c", 64) {
		t.Fatal(doc)
	}
	// A valid stale hash is intentionally copied unchanged; copying grants no execution authority.
	files[cloneMeaningUsesFile] = []byte(`{"version":1,"bindings":[{"query":"nested/q","queryHash":"` + strings.Repeat("f", 64) + `","parameter":"CustomerId","meaning":"` + explicit + `"}]}`)
	snapshot := meaningCloneSnapshot(files)
	snapshot.client = &snapshotFake{files: snapshot.client.(*cloneMemoryClient).files}
	preserved, err := snapshot.CloneFiles(context.Background(), snapshot.tree)
	if err != nil || !bytes.Equal(preserved[cloneMeaningUsesFile], files[cloneMeaningUsesFile]) {
		t.Fatalf("qualified bytes/hash changed: %v", err)
	}
}

type meaningScopedClient struct {
	*cloneMemoryClient
	owner, name string
}

func (c meaningScopedClient) Scope() githubauth4datatug.RepositoryScope {
	return githubauth4datatug.RepositoryScope{Repository: githubauth4datatug.GitHubRepository{Owner: c.owner, Name: c.name}}
}
func TestPrivateCloneMeaningScopeAndProof(t *testing.T) {
	files := meaningCloneFiles()
	s := meaningCloneSnapshot(files)
	s.client = meaningScopedClient{s.client.(*cloneMemoryClient), "MixedOwner", "RealRepo"}
	s.Head = strings.ToUpper(meaningCloneCommit)
	output, err := s.PrivateCloneFiles(context.Background(), s.tree)
	if err != nil || !bytes.Contains(output[cloneMeaningUsesFile], []byte("meaning://github.com/mixedowner/realrepo/customer-id?ref="+meaningCloneCommit)) {
		t.Fatalf("scope canonicalization %v", err)
	}
	for _, mutate := range []func(*ProjectSnapshot){func(s *ProjectSnapshot) { s.client = &snapshotFake{files: s.client.(*cloneMemoryClient).files} }, func(s *ProjectSnapshot) { s.Head = "HEAD" }, func(s *ProjectSnapshot) { s.client = meaningScopedClient{s.client.(*cloneMemoryClient), "..", "repo"} }, func(s *ProjectSnapshot) {
		s.files[cloneMeaningUsesFile] = githubauth4datatug.GitHubTreeEntry{OID: strings.Repeat("b", 40), Size: 1}
	}} {
		s = meaningCloneSnapshot(files)
		mutate(s)
		if _, err = s.CloneFiles(context.Background(), s.tree); err == nil {
			t.Fatal("unproved scope/blob accepted")
		}
	}
}
func TestCloneMeaningUsesRejectInvalidDeclarations(t *testing.T) {
	base := string(meaningCloneFiles()[cloneMeaningUsesFile])
	cases := []string{
		`null`, `[]`, `{"version":2,"bindings":[]}`, `{"version":1,"bindings":null}`, `{"version":1,"bindings":[] ,"query":1}`,
		strings.Replace(base, `"version":1`, `"version":1,"version":1`, 1), strings.Replace(base, `"version"`, `"Version"`, 1), strings.Replace(base, `"meaning"`, `"password"`, 1),
		strings.Replace(base, `"customer-id"`, `"meaning://github.com/../repo/id?ref=`+strings.Repeat("a", 40)+`"`, 1),
		strings.Replace(base, `"customer-id"`, `"meaning://github.com/o/r/id?ref=HEAD"`, 1),
		strings.Replace(base, `"customer-id"`, `"meaning://github.com/o/r/bad--id?ref=`+strings.Repeat("a", 40)+`"`, 1),
		strings.Replace(base, `"customer-id"`, `"`+strings.Repeat("a", 81)+`"`, 1),
		strings.Replace(base, strings.Repeat("a", 64), "bad", 1), strings.Replace(base, `"parameter":"CustomerId",`, "", 1), strings.Replace(base, `"parameter":"CustomerId"`, `"parameter":null`, 1),
		strings.Replace(base, `"parameter":"CustomerId"`, `"parameter":"CustomerId","column":{"recordset":0,"name":"Country"}`, 1),
		strings.Replace(base, `"CustomerId"`, `"missing"`, 1), strings.Replace(base, `"CustomerId"`, `""`, 1), strings.Replace(base, `"CustomerId"`, `"`+strings.Repeat("x", 4097)+`"`, 1),
		strings.Replace(base, `"nested/q"`, `"../q"`, 1), strings.Replace(base, `"nested/q"`, `".hidden/q"`, 1), strings.Replace(base, `"nested/q"`, `"missing"`, 1),
	}
	for _, column := range []string{`{"name":"Country"}`, `{"recordset":-1,"name":"Country"}`, `{"recordset":2,"name":"Country"}`, `{"recordset":0,"name":""}`, `{"recordset":0,"name":"Missing"}`, `{"recordset":0,"name":"` + strings.Repeat("x", 4097) + `"}`} {
		cases = append(cases, strings.Replace(base, `"parameter":"CustomerId"`, `"column":`+column, 1))
	}
	for i, body := range cases {
		files := meaningCloneFiles()
		files[cloneMeaningUsesFile] = []byte(body)
		s := meaningCloneSnapshot(files)
		if _, err := s.CloneFiles(context.Background(), s.tree); err == nil {
			t.Errorf("case %d accepted", i)
		}
	}
	for _, metadata := range []string{`null`, `{"type":"unknown"}`, `{"type":"HTTP"}`, `{"type":"SQL","parameters":[{"id":"CustomerId"},{"id":"CustomerId"}]}`, `{"type":"SQL","recordsets":[{"columns":[{"name":"Country"},{"name":"Country"}]}]}`} {
		files := meaningCloneFiles()
		files["queries/nested/q.query.json"] = []byte(metadata)
		if strings.Contains(metadata, `"recordsets"`) {
			files[cloneMeaningUsesFile] = []byte(strings.Replace(base, `"parameter":"CustomerId"`, `"column":{"recordset":0,"name":"Country"}`, 1))
		}
		s := meaningCloneSnapshot(files)
		if _, err := s.CloneFiles(context.Background(), s.tree); err == nil {
			t.Fatalf("metadata accepted %s", metadata)
		}
	}
	files := meaningCloneFiles()
	files["unexpected.json"] = []byte(`{}`)
	s := meaningCloneSnapshot(files)
	if _, err := s.CloneFiles(context.Background(), s.tree); err == nil {
		t.Fatal("arbitrary root admitted")
	}
}
func TestCloneMeaningsBoundsAndLegacyTargets(t *testing.T) {
	files := meaningCloneFiles()
	base := string(files[cloneMeaningUsesFile])
	var doc struct {
		Version  int               `json:"version"`
		Bindings []cloneMeaningUse `json:"bindings"`
	}
	_ = json.Unmarshal(files[cloneMeaningUsesFile], &doc)
	for _, count := range []int{1001, 1000} {
		bindings := make([]cloneMeaningUse, count)
		for i := range bindings {
			bindings[i] = doc.Bindings[0]
		}
		doc.Bindings = bindings
		body, _ := json.Marshal(doc)
		files = meaningCloneFiles()
		files[cloneMeaningUsesFile] = body
		s := meaningCloneSnapshot(files)
		if _, err := s.CloneFiles(context.Background(), s.tree); err == nil {
			t.Fatalf("count/expanded bound %d accepted", count)
		}
	}
	files = meaningCloneFiles()
	files[cloneMeaningUsesFile] = append([]byte(base), bytes.Repeat([]byte{' '}, maxCloneMeaningUses)...)
	s := meaningCloneSnapshot(files)
	if _, err := s.CloneFiles(context.Background(), s.tree); err == nil {
		t.Fatal("oversize uses accepted")
	}
	files = meaningCloneFiles()
	files["fixtures/padding.log"] = bytes.Repeat([]byte{'x'}, facade4datatug.MaxGitHubCloneBytes)
	s = meaningCloneSnapshot(files)
	if _, err := s.CloneFiles(context.Background(), s.tree); err == nil {
		t.Fatal("source aggregate accepted")
	}
	// Keep source immediately below the budget; URI expansion must still be checked.
	files = meaningCloneFiles()
	total := len("fixtures/padding.log")
	for name, body := range files {
		total += len(name) + len(body)
	}
	files["fixtures/padding.log"] = bytes.Repeat([]byte{'x'}, facade4datatug.MaxGitHubCloneBytes-total)
	s = meaningCloneSnapshot(files)
	if _, err := s.CloneFiles(context.Background(), s.tree); err == nil {
		t.Fatal("expanded aggregate accepted")
	}
	files = meaningCloneFiles()
	files["queries/nested/q.sql.json"] = bytes.ReplaceAll(files["queries/nested/q.query.json"], []byte(`"type":"SQL",`), nil)
	files["queries/nested/q.sql"] = files["queries/nested/q.query.sql"]
	delete(files, "queries/nested/q.query.json")
	delete(files, "queries/nested/q.query.sql")
	s = meaningCloneSnapshot(files)
	if _, err := s.CloneFiles(context.Background(), s.tree); err != nil {
		t.Fatal(err)
	}
	files[cloneMeaningUsesFile] = []byte(`{"version":1,"bindings":[]}`)
	s = meaningCloneSnapshot(files)
	if _, err := s.CloneFiles(context.Background(), s.tree); err != nil {
		t.Fatal(err)
	}
	// Malformed metadata is rejected by the target helper even when called independently.
	if cloneMeaningTarget(map[string][]byte{"queries/q.query.json": []byte(`{`)}, cloneMeaningUse{Query: "q", Parameter: doc.Bindings[0].Parameter}) {
		t.Fatal("malformed target accepted")
	}
	if validCloneMeaningRepository(strings.Repeat("a", 202) + "/r") {
		t.Fatal("long repository accepted")
	}
}
func TestCloneMeaningJSONSyntax(t *testing.T) {
	for _, body := range []string{``, `{"version":`, `{"version":1,`, `{"version":1 "bindings":[]}`, `{"bindings":[`, `{"bindings":[1,`, `{"bindings":[1}`, strings.Repeat("[", 10) + strings.Repeat("]", 10), `{} {}`, `{"version":1,1:2}`} {
		if cloneMeaningJSON([]byte(body)) {
			t.Errorf("accepted %q", body)
		}
	}
	if !cloneMeaningJSON([]byte(`{"version":1,"bindings":[]}`)) {
		t.Fatal("valid JSON refused")
	}
}

func TestClonePublishedMeaningsDemo(t *testing.T) {
	if os.Getenv("DATATUG_CLONE_MEANINGS_LIVE") != "1" {
		t.Skip("opt-in immutable public archive acceptance")
	}
	previous := publicDemoClient
	t.Cleanup(func() { publicDemoClient = previous })
	var archive []byte
	publicDemoClient = func() *http.Client {
		c := previous()
		transport := c.Transport
		if transport == nil {
			transport = http.DefaultTransport
		}
		c.Transport = cloneRoundTripper(func(r *http.Request) (*http.Response, error) {
			if r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
				t.Fatal("private credentials on public archive")
			}
			response, err := transport.RoundTrip(r)
			if err != nil {
				return nil, err
			}
			defer func() { _ = response.Body.Close() }()
			archive, err = io.ReadAll(response.Body)
			if err != nil {
				return nil, err
			}
			response.Body = io.NopCloser(bytes.NewReader(archive))
			return response, nil
		})
		return c
	}
	output, err := ClonePublicDemo(context.Background(), meaningCloneCommit, meaningCloneTree)
	if err != nil {
		t.Fatal(err)
	}
	gz, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = gz.Close() }()
	reader := tar.NewReader(gz)
	source := map[string][]byte{}
	prefix := "datatug-demo-project-" + meaningCloneCommit + "/demo-project-1/"
	for {
		header, err := reader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if header.Typeflag == tar.TypeReg && strings.HasPrefix(header.Name, prefix) {
			body, err := io.ReadAll(reader)
			if err != nil {
				t.Fatal(err)
			}
			source[strings.TrimPrefix(header.Name, prefix)] = body
		}
	}
	if cloneGitTree(source) != meaningCloneTree || len(source) != len(output) {
		t.Fatal("source proof mismatch")
	}
	for name, body := range source {
		if name != cloneMeaningUsesFile && !bytes.Equal(body, output[name]) {
			t.Fatalf("changed source %s", name)
		}
	}
	var doc struct{ Bindings []cloneMeaningUse }
	if err = json.Unmarshal(output[cloneMeaningUsesFile], &doc); err != nil || len(doc.Bindings) != 8 {
		t.Fatalf("uses %v", err)
	}
	for _, binding := range doc.Bindings {
		if !strings.HasPrefix(binding.Meaning, "meaning://github.com/datatug/datatug-demo-project/") || !strings.HasSuffix(binding.Meaning, "?ref="+meaningCloneCommit) {
			t.Fatal(binding.Meaning)
		}
	}
	destination := map[string][]byte{}
	for name, body := range output {
		destination[strings.Repeat("f", 100)+"/"+name] = body
	}
	destination["README.md"] = []byte("## DataTug projects\n- [project](" + strings.Repeat("f", 100) + "/)\n")
	destination[setupWorkflowPath(strings.Repeat("f", 100))] = []byte(setupWorkflow(strings.Repeat("f", 100), "main"))
	encoded, _ := json.Marshal(destination)
	operation := models4datatug.GitHubProjectCreateOperation{Version: 1, ActorID: "actor", OperationID: "clone", SpaceID: "space", ProjectID: strings.Repeat("p", 64), RequestDigest: strings.Repeat("a", 64), Binding: models4datatug.GitHubProjectBinding{RepositoryID: 91, Owner: "owner", Name: "repo", Folder: strings.Repeat("f", 100), Branch: "main"}, ExpectedHead: meaningCloneCommit, TemplateID: "github-project", TemplateCommit: meaningCloneCommit, SetupFiles: destination, Status: "pending_merge", CreatedAt: time.Now().UTC(), SetupDigest: strings.Repeat("a", 64), SetupPR: models4datatug.GitHubProjectSetupPR{RepositoryID: 91, Number: 1, URL: "https://github.com/owner/repo/pull/1"}}
	fullProof, _ := json.Marshal(operation)
	if len(fullProof) > facade4datatug.MaxGitHubSetupOperationBytes {
		t.Fatal("final persisted operation exceeds safety budget")
	}
	t.Logf("final persisted operation=%d safety-limit=%d", len(fullProof), facade4datatug.MaxGitHubSetupOperationBytes)
	// A legal but longer destination can exceed the independent proof budget.
	// It must be refused rather than enlarge the persisted operation allowance.
	longestFolder := strings.Repeat("f", 128) + "/" + strings.Repeat("g", 127)
	oversized := map[string][]byte{}
	for name, body := range output {
		oversized[longestFolder+"/"+name] = body
	}
	oversizedJSON, _ := json.Marshal(oversized)
	if len(oversizedJSON)+64*1024 <= facade4datatug.MaxGitHubSetupOperationBytes {
		t.Fatal("long-folder rejection fixture no longer exceeds budget")
	}

	if len(encoded) > facade4datatug.MaxGitHubSetupProofBytes || len(encoded)+64*1024 > facade4datatug.MaxGitHubSetupOperationBytes {
		t.Fatal("100-character folder proof exceeds safety budget")
	}
	t.Logf("source=%s tree=%s files=%d compressed=%d 100char-folder-proof=%d plus-reserve=%d", meaningCloneCommit, meaningCloneTree, len(output), len(archive), len(encoded), len(encoded)+64*1024)
}
