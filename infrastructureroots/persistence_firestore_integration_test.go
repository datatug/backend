//go:build integration

package infrastructureroots

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"cloud.google.com/go/firestore"
	"github.com/dal-go/dalgo2firestore"
	firebase "github.com/sneat-co/sneat-go-core/firestorepolicy"
	"google.golang.org/api/option"
)

func TestInfrastructureRootsFirestorePersistence(t *testing.T) {
	host, project := os.Getenv("FIRESTORE_EMULATOR_HOST"), os.Getenv("GCLOUD_PROJECT")
	hostname, _, err := net.SplitHostPort(host)
	if err != nil || (hostname != "127.0.0.1" && hostname != "localhost") || !strings.HasPrefix(project, "demo-") {
		t.Fatal("owned loopback Firestore emulator and demo project required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	client, err := firestore.NewClient(ctx, fmt.Sprintf("%s-roots-%d", project, time.Now().UnixNano()), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := client.Close(); err != nil {
			t.Error(err)
		}
	}()
	db, err := firebase.ProtectRootCollections(dalgo2firestore.NewDatabase("(default)", client))
	if err != nil {
		t.Fatal(err)
	}
	infrastructurePersistenceContract(t, db)
	for _, field := range []string{"scan", "sequence", "delivery"} {
		t.Run("signed-boundary-"+field, func(t *testing.T) {
			f := setupWithDB(t, db)
			s := State{Pending: []Alert{{ID: "existing"}}}
			switch field {
			case "scan":
				s.Fence = 1<<63 - 1
			case "sequence":
				s.Sequence = 1<<63 - 1
			case "delivery":
				s.DeliveryFence = 1<<63 - 1
			}
			f.put(t, s)
			// Unlike a JSON-to-float clone, the SDK must return the exact signed maximum.
			got := f.state(t)
			if got.Fence != s.Fence || got.Sequence != s.Sequence || got.DeliveryFence != s.DeliveryFence {
				t.Fatal("SDK lost signed counter precision")
			}
			var err error
			switch field {
			case "scan":
				_, err = f.m.RunDue(ctx)
			case "sequence":
				err = f.m.CheckFreshness(ctx)
			case "delivery":
				_, err = f.m.DeliverPending(ctx)
			}
			if !errors.Is(err, ErrInvalidState) || len(f.sent) != 0 || f.calls != 0 {
				t.Fatal("counter overflow was accepted", err)
			}
			got = f.state(t)
			if got.Fence != s.Fence || got.Sequence != s.Sequence || got.DeliveryFence != s.DeliveryFence {
				t.Fatal("exhausted state mutated")
			}
		})
	}
}
