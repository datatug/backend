package infrastructureroots

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"

	"cloud.google.com/go/firestore"
	"github.com/dal-go/record"
	"google.golang.org/api/option"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
)

// DocumentRef.Set calls newSetWrites (the real SDK encoder) before commit1.
// A canceled context therefore distinguishes encodable metadata from a rejected
// Go type. The connection has no network-capable dialer, credentials, or listener.
func TestInfrastructureRootsNativeSDKEncoding(t *testing.T) {
	conn, err := grpc.NewClient("passthrough:///sdk-encoding-no-network",
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return nil, errors.New("test network disabled") }))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	client, err := firestore.NewClient(context.Background(), "demo-root-monitor-encoding", option.WithoutAuthentication(), option.WithGRPCConn(conn))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := client.Close(); err != nil {
			t.Error(err)
		}
	}()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	document := client.Doc("ext/datatug/infrastructureWatchState/sdk-encoding-probe")
	// This control is essential: if Set ever checks cancellation before encoding,
	// both shapes would return Canceled and the probe must fail rather than pass.
	_, err = document.Set(ctx, struct{ Fence uint64 }{Fence: 1})
	if err == nil || status.Code(err) == codes.Canceled || !strings.Contains(err.Error(), "cannot convert type uint64") {
		t.Fatal("SDK encoder control did not reject unsigned counter", err)
	}
	f := setup(t)
	f.names = []string{"unapproved-test-root"}
	f.run(t)
	f.errorSend = errors.New("test provider unavailable")
	if sent, err := f.m.DeliverPending(context.Background()); !sent || err == nil {
		t.Fatal("failed delivery fixture unavailable", err)
	}
	state := f.state(t)
	var evidence Evidence
	key := record.NewKeyWithParentAndID(rootKey(), "infrastructureEvidence", "roots-1")
	if err := f.m.o.DB.Get(context.Background(), record.NewRecordWithData(key, &evidence)); err != nil {
		t.Fatal(err)
	}
	if len(state.Pending) != 1 || evidence.Run == nil {
		t.Fatal("populated persistence shapes required")
	}
	for _, tc := range []struct {
		name  string
		value any
	}{
		{"initial-state", State{}},
		{"pending-alert-state", &state},
		{"alert", &state.Pending[0]},
		{"evidence", &evidence},
		{"core-check-run", evidence.Run},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := document.Set(ctx, tc.value); status.Code(err) != codes.Canceled {
				t.Fatalf("metadata must encode before canceled commit: %v", err)
			}
		})
	}
}
