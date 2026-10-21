package githubstore4datatug

import (
	"context"
	"errors"
	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/githubauth4datatug"
	"github.com/datatug/datatug-core/pkg/dto"
	"strings"
	"testing"
)

func TestEnvironmentRepositoryAuthorizationIdentityAndFailures(t *testing.T) {
	ctx := context.Background()
	old := authorizeQueryClient
	t.Cleanup(func() { authorizeQueryClient = old })
	fake := &queryFake{snapshotFake: newSnapshotFake(t)}
	for _, authorize := range []func(context.Context, *githubauth4datatug.Provider, string, int64, string, string) (facade4datatug.GitHubEnvironmentRepository, error){AuthorizeEnvironmentRepository, AuthorizeEnvironmentReadRepository} {
		if _, err := authorize(ctx, nil, "actor", 123, "owner", "repo"); err == nil {
			t.Fatal("nil provider accepted")
		}
		authorizeQueryClient = func(context.Context, *githubauth4datatug.Provider, string, githubauth4datatug.RepositoryRef, githubauth4datatug.RepositoryOperation) (scopedQueryClient, error) {
			return nil, errors.New("revoked")
		}
		if _, err := authorize(ctx, &githubauth4datatug.Provider{}, "actor", 123, "owner", "repo"); err == nil {
			t.Fatal("denial ignored")
		}
		authorizeQueryClient = func(_ context.Context, _ *githubauth4datatug.Provider, actor string, ref githubauth4datatug.RepositoryRef, op githubauth4datatug.RepositoryOperation) (scopedQueryClient, error) {
			if actor != "actor" || ref.ID != 123 || (op != githubauth4datatug.RepositoryRead && op != githubauth4datatug.RepositoryWrite) {
				t.Fatal("identity lost")
			}
			return fake, nil
		}
		if repo, err := authorize(ctx, &githubauth4datatug.Provider{}, "actor", 123, "owner", "repo"); err != nil || repo.Scope().RepositoryID != 123 {
			t.Fatalf("authorized %v %v", repo, err)
		}
	}
	repo := &queryRepository{client: fake}
	scope := environmentRepoScope()
	if _, err := repo.ReadEnvironmentState(ctx, "actor", scope, createCommittedHead); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		head, project string
		valid         bool
	}{{createCommittedHead, "datatug-demo-project", true}, {createCommittedHead, "foreign", false}, {"bad", "datatug-demo-project", false}} {
		err := repo.VerifyEnvironmentProjectIdentity(ctx, scope, tc.head, tc.project)
		if (err == nil) != tc.valid {
			t.Fatalf("identity %s/%s %v", tc.head, tc.project, err)
		}
	}
	for _, mode := range []string{"ref", "manifest", "json", "environment", "stale", "collision", "order"} {
		t.Run(mode, func(t *testing.T) {
			fake := &queryFake{snapshotFake: newSnapshotFake(t)}
			repo := &queryRepository{client: fake}
			scope := environmentRepoScope()
			state, err := repo.ReadEnvironmentState(ctx, "actor", scope, "")
			if err != nil {
				t.Fatal(err)
			}
			revision := state.Revision
			kind := "create-environment"
			result := dto.EnvironmentOperationResult{EnvironmentID: "qa"}
			switch mode {
			case "ref":
				*scope.ResolvedBranch = "wrong"
			case "manifest":
				for i, e := range fake.tree {
					if e.Path == "demo-project-1/datatug-project.json" {
						fake.tree = append(fake.tree[:i], fake.tree[i+1:]...)
						break
					}
				}
			case "json":
				replaceEnvironmentFixtureFile(fake, "demo-project-1/datatug-project.json", []byte(`{`))
			case "environment":
				data := []byte(`{`)
				oid := testGitBlobOID(data)
				fake.files[oid] = data
				fake.tree = append(fake.tree, githubauth4datatug.GitHubTreeEntry{Path: "demo-project-1/environments/bad/bad.env.json", OID: oid, Type: "blob", Mode: "100644", Size: int64(len(data))})
			case "stale":
				revision = "stale"
			case "collision":
				result.EnvironmentID = state.Environments[0].ID
			case "order":
				kind = "save-environment-order"
			}
			if plan, _, err := repo.PrepareEnvironment(ctx, "actor", scope, revision, kind, "QA", []string{"foreign"}, result); err == nil || plan != nil {
				t.Fatalf("%s accepted", mode)
			}
		})
	}
}
func replaceEnvironmentFixtureFile(fake *queryFake, path string, data []byte) {
	for i, e := range fake.tree {
		if e.Path == path {
			oid := testGitBlobOID(data)
			fake.files[oid] = data
			fake.tree[i].OID = oid
			fake.tree[i].Size = int64(len(data))
			return
		}
	}
}
func TestEnvironmentHistoryProofRejectsCorruption(t *testing.T) {
	ctx := context.Background()
	fake := &queryFake{snapshotFake: newSnapshotFake(t)}
	repo := &queryRepository{client: fake}
	scope := environmentRepoScope()
	state, err := repo.ReadEnvironmentState(ctx, "actor", scope, "")
	if err != nil {
		t.Fatal(err)
	}
	plan, _, err := repo.PrepareEnvironment(ctx, "actor", scope, state.Revision, "create-environment", "QA", nil, dto.EnvironmentOperationResult{EnvironmentID: "qa", OperationID: "op"})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = repo.FindEnvironmentCommit(ctx, "work", createCommittedHead, "marker", plan, "bad-json"); err == nil {
		t.Fatal("invalid proof cursor accepted")
	}
	if found, next, e := repo.FindEnvironmentCommit(ctx, "work", createCommittedHead, "marker", plan, `["`+createCommittedHead+`","`+createCommittedHead+`"]`); e != nil || found != "" || next != "" {
		t.Fatalf("baseline proof %s %s %v", found, next, e)
	}
	if _, _, err = repo.FindEnvironmentCommit(ctx, "work", createCommittedHead, "marker", plan, `["bad"]`); err == nil {
		t.Fatal("broken history accepted")
	}
	if _, err = repo.CreateEnvironmentCommit(ctx, "work", createCommittedHead, "marker", plan); err != nil {
		t.Fatal(err)
	}
	fake.newCommit.ParentOIDs = []string{"wrong"}
	if _, _, err = repo.FindEnvironmentCommit(ctx, "work", createCommittedHead, "marker", plan, ""); err == nil {
		t.Fatal("wrong-parent effect accepted")
	}
}

func TestEnvironmentSnapshotRejectsOpaquePresentationAndOrder(t *testing.T) {
	ctx := context.Background()
	for _, mode := range []string{"presentation", "unicode-order", "missing-env", "missing-manifest"} {
		t.Run(mode, func(t *testing.T) {
			fake := &queryFake{snapshotFake: newSnapshotFake(t)}
			scope := environmentRepoScope()
			switch mode {
			case "presentation":
				replaceEnvironmentFixtureFile(fake, "demo-project-1/environments/qa/qa.env.json", []byte(`{"id":"qa","title":"QA","presentation":7}`))
				// Add a declared canonical entry rather than depending on template stage names.
				data := []byte(`{"id":"opaque","title":"Opaque","presentation":7}`)
				oid := testGitBlobOID(data)
				fake.files[oid] = data
				fake.tree = append(fake.tree, githubauth4datatug.GitHubTreeEntry{Path: "demo-project-1/environments/opaque/opaque.env.json", Type: "blob", OID: oid, Mode: "100644", Size: int64(len(data))})
			case "unicode-order":
				replaceEnvironmentFixtureFile(fake, "demo-project-1/datatug-project.json", []byte(`{"id":"p","environmentOrder":42}`))
			case "missing-env":
				for _, e := range fake.tree {
					if strings.Contains(e.Path, "/environments/") && (strings.HasSuffix(e.Path, ".env.json") || strings.HasSuffix(e.Path, "environment-summary.json")) {
						delete(fake.files, e.OID)
						break
					}
				}
			case "missing-manifest":
				for i, e := range fake.tree {
					if e.Path == "demo-project-1/datatug-project.json" {
						fake.tree = append(fake.tree[:i], fake.tree[i+1:]...)
						break
					}
				}
			}
			if _, err := (&queryRepository{client: fake}).ReadEnvironmentState(ctx, "actor", scope, ""); err == nil {
				t.Fatal("malformed environment snapshot admitted")
			}
		})
	}
	repo := &queryRepository{client: &queryFake{snapshotFake: newSnapshotFake(t)}}
	scope := environmentRepoScope()
	*scope.ResolvedBranch = "wrong"
	bad := &queryRepository{client: environmentRefFailure{repo.client.(*queryFake)}}
	if _, _, err := bad.FindEnvironmentCommit(ctx, "wrong", createCommittedHead, "m", &facade4datatug.GitHubQuerySavePlan{}, ""); err == nil {
		t.Fatal("provider ref outage accepted")
	}
	if _, err := bad.ReadEnvironmentState(ctx, "actor", scope, ""); err == nil {
		t.Fatal("provider ref outage accepted")
	}
	snapshot, err := OpenProjectSnapshot(ctx, repo.client, "demo-project-1", "work")
	if err != nil {
		t.Fatal(err)
	}
	delete(snapshot.files, "datatug-project.json")
	if _, err = snapshot.EnvironmentState(ctx, "actor", scope, false); err == nil {
		t.Fatal("missing manifest accepted")
	}
}

type environmentRefFailure struct{ *queryFake }

func (environmentRefFailure) GetRef(context.Context, string) (githubauth4datatug.GitHubRef, error) {
	return githubauth4datatug.GitHubRef{}, errors.New("provider ref unavailable")
}

func TestEnvironmentPinnedSnapshotReadFailures(t *testing.T) {
	ctx := context.Background()
	fake := &queryFake{snapshotFake: newSnapshotFake(t)}
	repo := &queryRepository{client: fake}
	scope := environmentRepoScope()
	replaceEnvironmentFixtureFile(fake, "demo-project-1/datatug-project.json", []byte(`{}`))
	if err := repo.VerifyEnvironmentProjectIdentity(ctx, scope, createCommittedHead, "project"); err == nil {
		t.Fatal("invalid summary accepted")
	}
	snapshot, err := OpenProjectSnapshot(ctx, fake, "demo-project-1", "work")
	if err != nil {
		t.Fatal(err)
	}
	snapshot.files["environments/missing/missing.env.json"] = githubauth4datatug.GitHubTreeEntry{Path: "demo-project-1/environments/missing/missing.env.json", OID: strings.Repeat("0", 40), Type: "blob", Mode: "100644", Size: 10}
	if _, err = snapshot.Environments(ctx); err == nil {
		t.Fatal("missing declaration body accepted")
	}
}

type environmentManifestOutage struct {
	*queryFake
	manifest string
	reads    int
}

func (f *environmentManifestOutage) GetBlob(ctx context.Context, oid string) ([]byte, error) {
	if oid == f.manifest {
		f.reads++
		if f.reads == 3 {
			return nil, errors.New("manifest read outage")
		}
	}
	return f.queryFake.GetBlob(ctx, oid)
}
func TestEnvironmentProviderRechecksManifestAndPostMembership(t *testing.T) {
	ctx := context.Background()
	base := &queryFake{snapshotFake: newSnapshotFake(t)}
	repo := &queryRepository{client: base}
	scope := environmentRepoScope()
	state, err := repo.ReadEnvironmentState(ctx, "actor", scope, "")
	if err != nil {
		t.Fatal(err)
	}
	fault := &environmentManifestOutage{queryFake: base}
	for _, e := range base.tree {
		if e.Path == "demo-project-1/datatug-project.json" {
			fault.manifest = e.OID
		}
	}
	repo.client = fault
	if plan, _, err := repo.PrepareEnvironment(ctx, "actor", scope, state.Revision, "save-environment-order", "", state.Order, dto.EnvironmentOperationResult{}); err == nil || plan != nil || fault.reads != 3 {
		t.Fatalf("manifest outage hidden plan=%v err=%v reads=%d", plan, err, fault.reads)
	}
	repo.client = base
	if plan, _, err := repo.PrepareEnvironment(ctx, "actor", scope, state.Revision, "create-environment", "QA", nil, dto.EnvironmentOperationResult{EnvironmentID: string([]byte{255})}); err == nil || plan != nil {
		t.Fatal("invalid post-membership accepted")
	}
	snapshot, err := OpenProjectSnapshot(ctx, base, "demo-project-1", "work")
	if err != nil {
		t.Fatal(err)
	}
	invalid := string([]byte{255})
	snapshot.files["environments/"+invalid+"/"+invalid+".env.json"] = githubauth4datatug.GitHubTreeEntry{}
	if _, err = snapshot.Environments(ctx); err == nil {
		t.Fatal("invalid Unicode membership accepted")
	}
	replaceEnvironmentFixtureFile(base, "demo-project-1/datatug-project.json", []byte(`{"environmentOrder":42}`))
	snapshot, err = OpenProjectSnapshot(ctx, base, "demo-project-1", "work")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = snapshot.Environments(ctx); err == nil {
		t.Fatal("malformed canonical saved order accepted")
	}
}
func TestEnvironmentProviderNullManifestFailsClosed(t *testing.T) {
	defer func() {
		if value := recover(); value != nil {
			t.Errorf("null manifest panicked instead of failing closed: %v", value)
		}
	}()
	ctx := context.Background()
	base := &queryFake{snapshotFake: newSnapshotFake(t)}
	replaceEnvironmentFixtureFile(base, "demo-project-1/datatug-project.json", []byte(`null`))
	repo := &queryRepository{client: base}
	scope := environmentRepoScope()
	state, err := repo.ReadEnvironmentState(ctx, "actor", scope, "")
	if err != nil {
		return
	}
	if plan, _, err := repo.PrepareEnvironment(ctx, "actor", scope, state.Revision, "save-environment-order", "", state.Order, dto.EnvironmentOperationResult{}); err == nil || plan != nil {
		t.Fatal("null manifest admitted")
	}
	if base.createCount != 0 {
		t.Fatal("invalid manifest committed")
	}
}
