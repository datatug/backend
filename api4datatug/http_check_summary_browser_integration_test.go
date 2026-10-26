//go:build integration

package api4datatug_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"cloud.google.com/go/firestore"
	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/dalgo2firestore"
	"github.com/datatug/backend/api4datatug"
	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/google/uuid"
	"github.com/sneat-co/contactus/backend/dal4contactus"
	"github.com/sneat-co/sneat-go-core/apicore"
	"github.com/sneat-co/sneat-go-core/coretypes"
	"github.com/sneat-co/sneat-go-core/models/dbmodels"
	"google.golang.org/api/option"
)

const summaryBrowserRoot = "/private/tmp/datatug-everywhere-summary-01a17328"
const summaryBrowserOrigin = "http://localhost:18491"
const summaryBrowserAPI = "http://127.0.0.1:18492/v0/"

// Test-only configuration keeps the browser/extension fixture isolated from
// production and from previous private acceptance artifacts.
type summaryBrowserConfig struct{ Root, API, Address, Auth string }

func summaryBrowserConfiguration(root, api, project, auth, firestore string) (summaryBrowserConfig, error) {
	var c summaryBrowserConfig
	if root == "" {
		root = summaryBrowserRoot
	}
	if api == "" {
		api = summaryBrowserAPI
	}
	if !strings.HasPrefix(root, "/private/tmp/datatug-") || filepath.Clean(root) != root {
		return c, errors.New("private owned fixture root required")
	}
	loopback := func(address string) bool {
		host, port, err := net.SplitHostPort(address)
		value, numberErr := strconv.Atoi(port)
		return err == nil && numberErr == nil && host == "127.0.0.1" && value > 0 && value <= 65535
	}
	u, err := url.Parse(api)
	if err != nil || u.Scheme != "http" || u.User != nil || u.Path != "/v0/" || u.RawPath != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || !loopback(u.Host) || !loopback(auth) || !loopback(firestore) {
		return c, errors.New("owned literal loopback fixture endpoints required")
	}
	if !strings.HasPrefix(project, "demo-") || len(project) <= 5 {
		return c, errors.New("disposable demo project required")
	}
	for _, ch := range project {
		if (ch < 'a' || ch > 'z') && (ch < '0' || ch > '9') && ch != '-' {
			return c, errors.New("disposable demo project required")
		}
	}
	return summaryBrowserConfig{Root: root, API: api, Address: u.Host, Auth: "http://" + auth}, nil
}

type summaryBrowserEvent struct {
	Method    string `json:"method"`
	Status    int    `json:"status"`
	TokenHash string `json:"tokenHash"`
}
type summaryBrowserLedger struct {
	sync.Mutex
	Events    []summaryBrowserEvent
	Truncated bool
}
type summaryBrowserStatus struct {
	http.ResponseWriter
	status int
}

func (w *summaryBrowserStatus) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
	w.ResponseWriter.WriteHeader(status)
}
func (w *summaryBrowserStatus) Write(data []byte) (int, error) {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(data)
}

type summaryBrowserReady struct {
	APIBase        string `json:"apiBase"`
	AuthEmulator   string `json:"authEmulator"`
	ProjectID      string `json:"projectID"`
	SpaceID        string `json:"spaceID"`
	Project        string `json:"project"`
	Environment    string `json:"environment"`
	SummaryID      string `json:"summaryId"`
	UserEmail      string `json:"userEmail"`
	Password       string `json:"password"`
	ForeignEmail   string `json:"foreignEmail"`
	FrontendOrigin string `json:"frontendOrigin"`
	CLIAcceptance  bool   `json:"cliAcceptance"`
}

type summaryBrowserHold struct {
	mu      sync.Mutex
	gate    chan struct{}
	next    bool
	waiting atomic.Int64
}

type summaryBrowserOutput struct {
	bytes.Buffer
	limit int
}

func (o *summaryBrowserOutput) Write(p []byte) (int, error) {
	if len(p) > o.limit-o.Len() {
		return 0, errors.New("synthetic CLI output limit")
	}
	return o.Buffer.Write(p)
}

func (h *summaryBrowserHold) release() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.gate != nil {
		close(h.gate)
		h.gate = nil
	}
	h.next = false
}
func (h *summaryBrowserHold) arm() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.gate != nil {
		close(h.gate)
	}
	h.gate = make(chan struct{})
	h.next = true
}
func (h *summaryBrowserHold) await(ctx context.Context) bool {
	h.mu.Lock()
	var gate chan struct{}
	if h.next {
		gate = h.gate
		h.next = false
	}
	h.mu.Unlock()
	if gate == nil {
		return true
	}
	h.waiting.Add(1)
	defer h.waiting.Add(-1)
	select {
	case <-gate:
		return ctx.Err() == nil
	case <-ctx.Done():
		return false
	}
}

// This opt-in, loopback-only host is owned and started by the outer test run.
// It installs no background job, production route, IAM policy or TTL setting.
func TestCheckSummaryBrowserHost(t *testing.T) {
	if os.Getenv("DATATUG_CHECK_SUMMARY_BROWSER_HOST") != "1" {
		t.Skip("explicitly owned browser host only")
	}
	config, err := summaryBrowserConfiguration(os.Getenv("DATATUG_SUMMARY_BROWSER_ROOT"), os.Getenv("DATATUG_SUMMARY_BROWSER_API"), os.Getenv("GCLOUD_PROJECT"), os.Getenv("FIREBASE_AUTH_EMULATOR_HOST"), os.Getenv("FIRESTORE_EMULATOR_HOST"))
	if err != nil {
		t.Fatal(err)
	}
	if err = os.MkdirAll(config.Root, 0700); err != nil {
		t.Fatal(err)
	}
	if real, e := filepath.EvalSymlinks(config.Root); e != nil || real != config.Root {
		t.Fatal("fixture root must be physical and owned")
	}
	if err = os.Chmod(config.Root, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(filepath.Join(config.Root, "stop")); err == nil {
		t.Fatal("outer owner must remove the previous stop marker before starting")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	client, err := firestore.NewClient(ctx, os.Getenv("GCLOUD_PROJECT"), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close() }()
	db, fixtureCtx := projectContactFixture(t, dalgo2firestore.NewDatabase("(default)", client))
	seedProjectOwnerContact(t, db, dbmodels.StatusActive, projectActorTestID)
	var clockOffset atomic.Int64
	now := func() time.Time { return time.Now().UTC().Add(time.Duration(clockOffset.Load())) }
	_, service, _ := shippingNativeOwners(t, db, now)
	ref, err := service.CreateOrResumeDemo(fixtureCtx, projectActorTestID, facade4datatug.DetectiveDemoProjectRequest{OperationID: "summary-browser-demo"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = service.ShippingAction(fixtureCtx, projectActorTestID, models4datatug.ShippingAction{SpaceID: ref.SpaceID, ProjectID: ref.ProjectID, SourceID: models4datatug.ShippingSourceID, OperationID: "summary-browser-initialize", Action: "initialize"})
	if err != nil {
		t.Fatal(err)
	}
	source := os.Getenv("DATATUG_SUMMARY_DEMO_PATH")
	if !filepath.IsAbs(source) {
		t.Fatal("explicit absolute synthetic CLI demo path required")
	}
	before := summaryBrowserSourceHash(t, source)
	summaryBrowserSeedChecks(t, ctx, db, ref, source, now())
	originalAuth := apicore.GetAuthTokenFromHttpRequest
	t.Cleanup(func() { apicore.GetAuthTokenFromHttpRequest = originalAuth })
	tokens := checkSummaryEmulatorAuth(t)
	handlers := map[string]http.HandlerFunc{}
	api4datatug.RegisterHttpRoutesWithOptions(func(method, path string, h http.HandlerFunc) { handlers[method+" "+path] = h }, nil, api4datatug.RouteOptions{Shipping: api4datatug.ShippingRouteOptions{Service: service}, CheckSummaries: api4datatug.CheckSummaryRouteOptions{Enabled: true}})
	var ready atomic.Bool
	hold := new(summaryBrowserHold)
	ledger := new(summaryBrowserLedger)
	defer hold.release()
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		if !ready.Load() {
			http.Error(w, "starting", http.StatusServiceUnavailable)
			return
		}
		summaryBrowserJSON(w, map[string]bool{"ok": true})
	})
	mux.HandleFunc("/v0/datatug/shipping/check-summary", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && !hold.await(r.Context()) {
			return
		}
		handler := handlers[r.Method+" /v0/datatug/shipping/check-summary"]
		if handler == nil {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		observed := &summaryBrowserStatus{ResponseWriter: w}
		handler(observed, r)
		// Only fixed method/status and a hash of the emulator credential are
		// recorded. No bodies, actor IDs, SQL or credential values enter this ledger.
		tokenHash := sha256.Sum256([]byte(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")))
		ledger.Lock()
		if len(ledger.Events) < 128 {
			ledger.Events = append(ledger.Events, summaryBrowserEvent{Method: r.Method, Status: observed.status, TokenHash: hex.EncodeToString(tokenHash[:])})
		} else {
			ledger.Truncated = true
		}
		ledger.Unlock()
	})
	for _, control := range []string{"revoke", "restore", "expire", "delay-next-read", "hold", "release", "hold-state", "reset", "events", "reset-events"} {
		control := control
		mux.HandleFunc("/test/"+control, func(w http.ResponseWriter, r *http.Request) {
			if !summaryBrowserControlRequest(r) {
				http.Error(w, "test control denied", http.StatusForbidden)
				return
			}
			switch control {
			case "events":
				ledger.Lock()
				defer ledger.Unlock()
				summaryBrowserJSON(w, ledger)
				return
			case "reset-events":
				ledger.Lock()
				ledger.Events = nil
				ledger.Truncated = false
				ledger.Unlock()
			case "revoke", "restore", "reset":
				status := dbmodels.StatusActive
				if control == "revoke" {
					status = dbmodels.StatusArchived
				}
				if err := summaryBrowserActorStatus(r.Context(), db, status); err != nil {
					http.Error(w, "test control unavailable", http.StatusServiceUnavailable)
					return
				}
				if control == "reset" {
					clockOffset.Store(0)
					hold.release()
				}
			case "expire":
				clockOffset.Add(int64(models4datatug.CheckSummaryRetention))
			case "hold":
				hold.arm()
			case "release":
				hold.release()
			case "hold-state":
				summaryBrowserJSON(w, map[string]int64{"waiting": hold.waiting.Load()})
				return
			case "delay-next-read":
				hold.arm()
				time.AfterFunc(1500*time.Millisecond, hold.release)
			}
			summaryBrowserJSON(w, map[string]bool{"ok": true})
		})
	}
	listener, err := net.Listen("tcp", config.Address)
	if err != nil {
		t.Fatal(err)
	}
	server := &httptest.Server{Listener: listener, Config: &http.Server{Handler: summaryBrowserCORS(mux), ReadHeaderTimeout: 5 * time.Second}}
	server.Start()
	defer func() { hold.release(); server.Close() }()
	initial := ""
	cliBinary := os.Getenv("DATATUG_SUMMARY_CLI_BINARY")
	if cliBinary != "" {
		if !filepath.IsAbs(cliBinary) {
			t.Fatal("explicit absolute CLI binary required")
		}
		initial = summaryBrowserCLIAcceptance(t, ctx, cliBinary, source, ref, tokens["verified"], config.API)
	} else {
		initial = summaryBrowserInitialReport(t, ctx, ref, tokens["verified"], config.API)
	}
	if after := summaryBrowserSourceHash(t, source); after != before {
		t.Fatal("synthetic source project changed")
	}
	receipt := summaryBrowserReady{APIBase: config.API, AuthEmulator: config.Auth, ProjectID: os.Getenv("GCLOUD_PROJECT"), SpaceID: ref.SpaceID, Project: ref.ProjectID, Environment: "demo", SummaryID: initial, UserEmail: projectActorTestID + "@summary.example.test", Password: "summary-emulator-only-2026", ForeignEmail: "summary-outsider@summary.example.test", FrontendOrigin: summaryBrowserOrigin, CLIAcceptance: cliBinary != ""}
	summaryBrowserWriteReady(t, config.Root, receipt)
	ready.Store(true)
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			t.Fatal("owned browser host maximum lifetime reached")
		case <-ticker.C:
			if _, err = os.Stat(filepath.Join(config.Root, "stop")); err == nil {
				return
			}
		}
	}
}

func summaryBrowserJSON(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(value)
}
func summaryBrowserControlRequest(r *http.Request) bool {
	if r.Method != http.MethodPost || r.Header.Get("X-Summary-Test") != "1" {
		return false
	}
	if r.Header.Get("Origin") == summaryBrowserOrigin {
		return true
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	ip := net.ParseIP(host)
	return r.Header.Get("Origin") == "" && err == nil && ip != nil && ip.IsLoopback()
}
func summaryBrowserCORS(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		origin := r.Header.Get("Origin")
		if origin != "" && origin != summaryBrowserOrigin {
			http.Error(w, "test origin denied", http.StatusForbidden)
			return
		}
		if origin == summaryBrowserOrigin {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Vary", "Origin")
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, X-Summary-Test")
		}
		if r.Method == http.MethodOptions {
			if origin != summaryBrowserOrigin {
				http.Error(w, "test origin denied", http.StatusForbidden)
				return
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func summaryBrowserActorStatus(ctx context.Context, db dal.DB, status dbmodels.Status) error {
	return db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		contact := dal4contactus.NewContactEntry(coretypes.SpaceID(projectSpaceTestID), projectContactTestID)
		if err := tx.Get(ctx, contact.Record); err != nil {
			return err
		}
		contact.Data.Status = status
		return tx.Set(ctx, contact.Record)
	})
}

func summaryBrowserSeedChecks(t *testing.T, ctx context.Context, db dal.DB, ref models4datatug.SharedProjectRef, source string, at time.Time) {
	t.Helper()
	for _, id := range []string{"pass", "fail"} {
		raw, err := os.ReadFile(filepath.Join(source, "checks", id+".json"))
		if err != nil {
			t.Fatal(err)
		}
		var check detective.Check
		if apicontract.DecodeStrict(raw, &check) != nil || check.ID != id || check.Version != 1 {
			t.Fatal("unexpected synthetic Check fixture")
		}
		record, doc := models4datatug.NewDetectiveDocumentRecord(ref.SpaceID, ref.ProjectID, models4datatug.DetectiveChecksCollection, id)
		*doc = models4datatug.DetectiveDocument{Version: 1, SpaceID: ref.SpaceID, ProjectID: ref.ProjectID, Kind: models4datatug.DetectiveChecksCollection, ID: id, Revision: 1, Payload: raw, UpdatedAt: at}
		if doc.Validate(ref.SpaceID, ref.ProjectID, models4datatug.DetectiveChecksCollection, id) != nil {
			t.Fatal("invalid synthetic catalog wrapper")
		}
		if err = db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Insert(ctx, record) }); err != nil {
			t.Fatal(err)
		}
	}
}

func summaryBrowserSourceHash(t *testing.T, root string) string {
	t.Helper()
	hash := sha256.New()
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return errors.New("synthetic source must contain regular files")
		}
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		_, _ = hash.Write([]byte(relative + "\x00"))
		_, _ = hash.Write(raw)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(hash.Sum(nil))
}

func summaryBrowserWriteReady(t *testing.T, root string, value summaryBrowserReady) {
	t.Helper()
	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	raw, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	file, err := os.CreateTemp(root, ".browser-ready-*")
	if err != nil {
		t.Fatal(err)
	}
	name := file.Name()
	defer func() { _ = os.Remove(name) }()
	if _, err = file.Write(raw); err != nil {
		_ = file.Close()
		t.Fatal(err)
	}
	if err = file.Close(); err != nil {
		t.Fatal(err)
	}
	if err = os.Rename(name, filepath.Join(root, "browser-ready.json")); err != nil {
		t.Fatal(err)
	}
}

func summaryBrowserInitialReport(t *testing.T, ctx context.Context, ref models4datatug.SharedProjectRef, token, api string) string {
	t.Helper()
	operation, err := uuid.NewV7()
	if err != nil {
		t.Fatal(err)
	}
	request := models4datatug.CheckSummaryRequest{SchemaVersion: models4datatug.CheckSummarySchema, SpaceID: ref.SpaceID, Project: ref.ProjectID, Environment: "demo", OperationID: operation.String(), ExecutedAt: time.Now().UTC(), Checks: []models4datatug.ReportedCheckResult{{CheckID: "pass", CheckVersion: 1, ExecutionStatus: "completed", Outcome: "pass"}}}
	raw, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	summary := summaryBrowserHTTP(t, ctx, http.MethodPost, api+"datatug/shipping/check-summary", token, raw)
	return summary.SummaryID
}

func summaryBrowserHTTP(t *testing.T, ctx context.Context, method, address, token string, body []byte) models4datatug.CheckSummary {
	t.Helper()
	request, err := http.NewRequestWithContext(ctx, method, address, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("Content-Type", "application/json")
	client := &http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := client.Do(request)
	if err != nil {
		t.Fatal("actual summary HTTP request unavailable")
	}
	defer func() { _ = response.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(response.Body, models4datatug.CheckSummaryMaxBytes+1))
	if err != nil || len(raw) > models4datatug.CheckSummaryMaxBytes || response.StatusCode != 200 || response.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("actual summary HTTP status %d", response.StatusCode)
	}
	var summary models4datatug.CheckSummary
	if apicontract.DecodeStrict(raw, &summary) != nil {
		t.Fatal("invalid actual summary response")
	}
	return summary
}

func summaryBrowserCLIAcceptance(t *testing.T, ctx context.Context, binary, source string, ref models4datatug.SharedProjectRef, token, api string) string {
	t.Helper()
	project := filepath.Join(t.TempDir(), "project")
	if err := os.CopyFS(project, os.DirFS(source)); err != nil {
		t.Fatal(err)
	}
	manifest := filepath.Join(project, "datatug-project.json")
	raw, err := os.ReadFile(manifest)
	if err != nil {
		t.Fatal(err)
	}
	var definition map[string]json.RawMessage
	if err = json.Unmarshal(raw, &definition); err != nil {
		t.Fatal(err)
	}
	definition["id"], err = json.Marshal(ref.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	raw, err = json.Marshal(definition)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(manifest, raw, 0600); err != nil {
		t.Fatal(err)
	}
	local := filepath.Join(project, "environments", "local")
	demo := filepath.Join(project, "environments", "demo")
	if err = os.Rename(local, demo); err != nil {
		t.Fatal(err)
	}
	envPath := filepath.Join(demo, "environment-summary.json")
	raw, err = os.ReadFile(envPath)
	if err != nil {
		t.Fatal(err)
	}
	definition = nil
	if err = json.Unmarshal(raw, &definition); err != nil {
		t.Fatal(err)
	}
	definition["id"] = json.RawMessage(`"demo"`)
	raw, err = json.Marshal(definition)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(envPath, raw, 0600); err != nil {
		t.Fatal(err)
	}
	initial := ""
	for _, check := range []string{"pass", "fail"} {
		private := t.TempDir()
		if err = os.Chmod(private, 0700); err != nil {
			t.Fatal(err)
		}
		policies := t.TempDir()
		runCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		command := exec.CommandContext(runCtx, binary, "checks", "run", "--project", project, "--env", "demo", "--check", check, "--local-owner", "--evidence-dir", private, "--timeout", "20s", "--publish-summary", "--summary-space", ref.SpaceID, "--summary-token-env", "DATATUG_TEST_SUMMARY_TOKEN", "--summary-api-url", api)
		command.Env = append(os.Environ(), "DATATUG_TEST_SUMMARY_TOKEN="+token, "DATATUG_POLICIES_DIR="+policies, "DATATUG_NO_BROWSER_AUTH=1", "DATATUG_TELEMETRY=off", "DO_NOT_TRACK=1", "NO_COLOR=1", "TERM=dumb")
		stdout, stderr := summaryBrowserOutput{limit: models4datatug.CheckSummaryMaxBytes}, summaryBrowserOutput{limit: 4096}
		command.Stdout = &stdout
		command.Stderr = &stderr
		runErr := command.Run()
		cancel()
		want := 0
		if check == "fail" {
			want = 1
		}
		code := 0
		if runErr != nil {
			var exit *exec.ExitError
			if !errors.As(runErr, &exit) {
				t.Fatal("actual CLI process did not complete")
			}
			code = exit.ExitCode()
		}
		diagnostic := strings.TrimSpace(stderr.String())
		normalized := strings.Join(strings.Fields(diagnostic), " ")
		safeFailure := check == "fail" && (normalized == "checks run: fail" || normalized == "Error: checks run: fail" || normalized == "error: checks run: fail" || normalized == "ERROR checks run: fail.")
		if code != want || diagnostic != "" && !safeFailure || stdout.Len() > models4datatug.CheckSummaryMaxBytes {
			t.Fatalf("actual CLI %s exit %d, stderr bytes %d", check, code, stderr.Len())
		}
		for _, forbidden := range []string{token, "synthetic-private-row-sentinel", "SELECT ", `"rows"`, `"inputs"`, `"definition"`} {
			if strings.Contains(stdout.String(), forbidden) || strings.Contains(stderr.String(), forbidden) {
				t.Fatal("actual CLI emitted private execution data")
			}
		}
		var result struct {
			SchemaVersion string `json:"schemaVersion"`
			Status        string `json:"status"`
			ExitCode      int    `json:"exitCode"`
			Checks        []struct {
				Index           int    `json:"index"`
				Status          string `json:"status"`
				ExecutionStatus string `json:"executionStatus"`
				Outcome         string `json:"outcome"`
				Severity        string `json:"severity"`
				DurationMs      int64  `json:"durationMs"`
			} `json:"checks"`
			DeepLink string `json:"deepLink"`
			Reason   string `json:"deepLinkReason"`
		}
		if apicontract.DecodeStrict(stdout.Bytes(), &result) != nil || result.SchemaVersion != "datatug.checks.run/v1" || result.ExitCode != want || result.Status != check || result.Reason != "hosted_summary_published" || len(result.Checks) != 1 || result.Checks[0].Outcome != check {
			t.Fatal("actual CLI summary handoff failed")
		}
		prefix := "https://datatug.app/space/" + ref.SpaceID + "/store/firestore/project/" + ref.ProjectID + "/overview#check-summary="
		if !strings.HasPrefix(result.DeepLink, prefix) {
			t.Fatal("actual CLI returned wrong hosted scope")
		}
		fragment, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(result.DeepLink, prefix))
		if err != nil {
			t.Fatal(err)
		}
		var reference struct {
			Version     int    `json:"v"`
			Environment string `json:"environment"`
			SummaryID   string `json:"summaryId"`
		}
		if apicontract.DecodeStrict(fragment, &reference) != nil || reference.Version != 1 || reference.Environment != "demo" || !models4datatug.ValidCheckSummaryID(reference.SummaryID) {
			t.Fatal("actual CLI returned invalid summary reference")
		}
		query := url.Values{"spaceID": {ref.SpaceID}, "project": {ref.ProjectID}, "environment": {"demo"}, "summaryId": {reference.SummaryID}}
		opened := summaryBrowserHTTP(t, ctx, http.MethodGet, api+"datatug/shipping/check-summary?"+query.Encode(), token, nil)
		if len(opened.Checks) != 1 || opened.Checks[0].CheckID != check || opened.Checks[0].CheckVersion != 1 || opened.Checks[0].Outcome != check || opened.Provenance != "client-reported" {
			t.Fatal("actual CLI report did not reopen through real backend")
		}
		if check == "pass" {
			initial = reference.SummaryID
		}
	}
	return initial
}

func TestCheckSummaryBrowserControlAndCORSBoundaries(t *testing.T) {
	for _, tc := range []struct {
		origin, marker, remote string
		allowed                bool
	}{
		{summaryBrowserOrigin, "1", "127.0.0.1:1234", true}, {"", "1", "127.0.0.1:1234", true},
		{"http://foreign.example", "1", "127.0.0.1:1234", false}, {"null", "1", "127.0.0.1:1234", false},
		{summaryBrowserOrigin, "", "127.0.0.1:1234", false}, {"", "1", "192.0.2.1:1234", false},
	} {
		r := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18492/test/reset", nil)
		r.RemoteAddr = tc.remote
		r.Header.Set("Origin", tc.origin)
		r.Header.Set("X-Summary-Test", tc.marker)
		if summaryBrowserControlRequest(r) != tc.allowed {
			t.Fatal("test control origin/marker boundary changed")
		}
	}
	for _, origin := range []string{summaryBrowserOrigin, "http://foreign.example"} {
		called := false
		handler := summaryBrowserCORS(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { called = true; w.WriteHeader(http.StatusOK) }))
		r := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:18492/healthz", nil)
		r.Header.Set("Origin", origin)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if origin == summaryBrowserOrigin {
			if !called || w.Header().Get("Access-Control-Allow-Origin") != origin {
				t.Fatal("approved origin lost")
			}
		} else if called || w.Code != http.StatusForbidden || w.Header().Get("Access-Control-Allow-Origin") != "" {
			t.Fatal("foreign browser origin admitted")
		}
	}
	hold := new(summaryBrowserHold)
	hold.arm()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan bool, 1)
	go func() { done <- hold.await(ctx) }()
	deadline := time.NewTimer(time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for hold.waiting.Load() != 1 {
		select {
		case <-deadline.C:
			t.Fatal("hold did not observe request")
		case <-ticker.C:
		}
	}
	cancel()
	select {
	case continued := <-done:
		if continued {
			t.Fatal("cancelled held request continued")
		}
	case <-deadline.C:
		t.Fatal("held request ignored cancellation")
	}
	hold.release()
	if hold.waiting.Load() != 0 || !hold.await(context.Background()) {
		t.Fatal("hold did not reset")
	}
}

func TestSummaryBrowserConfigurationKeepsOwnedLoopbackBoundary(t *testing.T) {
	for _, tc := range []struct {
		root, api, project, auth, firestore string
		ok                                  bool
	}{
		{"", "", "demo-fixture", "127.0.0.1:18490", "127.0.0.1:8098", true},
		{"/private/tmp/datatug-vscode-fixture", "http://127.0.0.1:12345/v0/", "demo-vscode", "127.0.0.1:23456", "127.0.0.1:34567", true},
		{"/tmp/elsewhere", "", "demo-fixture", "127.0.0.1:1", "127.0.0.1:2", false},
		{"/private/tmp/datatug-fixture/../escape", "", "demo-fixture", "127.0.0.1:1", "127.0.0.1:2", false},
		{"", "https://api.sneat.cloud/v0/", "demo-fixture", "127.0.0.1:1", "127.0.0.1:2", false},
		{"", "http://localhost:123/v0/", "demo-fixture", "127.0.0.1:1", "127.0.0.1:2", false},
		{"", "http://user@127.0.0.1:123/v0/", "demo-fixture", "127.0.0.1:1", "127.0.0.1:2", false},
		{"", "http://127.0.0.1:0/v0/", "demo-fixture", "127.0.0.1:1", "127.0.0.1:2", false},
		{"", "http://127.0.0.1:123/v0/?token=private", "demo-fixture", "127.0.0.1:1", "127.0.0.1:2", false},
		{"", "", "production", "127.0.0.1:1", "127.0.0.1:2", false},
		{"", "", "demo-", "127.0.0.1:1", "127.0.0.1:2", false},
		{"", "", "demo-BAD", "127.0.0.1:1", "127.0.0.1:2", false},
		{"", "", "demo-fixture", "localhost:123", "127.0.0.1:2", false},
		{"", "", "demo-fixture", "127.0.0.1:1", "127.0.0.1:99999", false},
	} {
		c, err := summaryBrowserConfiguration(tc.root, tc.api, tc.project, tc.auth, tc.firestore)
		if (err == nil) != tc.ok {
			t.Fatal("fixture configuration boundary mismatch")
		}
		if tc.ok && (!strings.HasPrefix(c.API, "http://127.0.0.1:") || !strings.HasPrefix(c.Root, "/private/tmp/datatug-")) {
			t.Fatal("fixture escaped owned namespace")
		}
	}
}
