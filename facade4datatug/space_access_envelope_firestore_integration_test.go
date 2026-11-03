//go:build integration

package facade4datatug_test

import (
	"cloud.google.com/go/firestore"
	"context"
	"fmt"
	"github.com/dal-go/dalgo2firestore"
	"net"
	"os"
	"testing"
	"time"
)

func TestNativeSpaceActive400EnvelopeFirestore(t *testing.T) {
	host := os.Getenv("FIRESTORE_EMULATOR_HOST")
	if host == "" {
		t.Skip("requires owned Firestore emulator")
	}
	address, _, err := net.SplitHostPort(host)
	if err != nil || address != "127.0.0.1" && address != "localhost" {
		t.Fatal("integration test requires explicit loopback emulator")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	project := fmt.Sprintf("demo-space-envelope-%d", time.Now().UnixNano())
	client, err := firestore.NewClient(ctx, project)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	nativeSpaceAdmissionEnvelopeJourney(t, dalgo2firestore.NewDatabase(project, client))
}
