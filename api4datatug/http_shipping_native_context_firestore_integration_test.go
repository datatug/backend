//go:build integration

package api4datatug_test

import (
	"cloud.google.com/go/firestore"
	"context"
	"fmt"
	"github.com/dal-go/dalgo2firestore"
	"google.golang.org/api/option"
	"net"
	"os"
	"strings"
	"testing"
	"time"
)

func TestShippingNativeContextHTTPFirestoreAuthoringAndCapture(t *testing.T) {
	host, project := os.Getenv("FIRESTORE_EMULATOR_HOST"), os.Getenv("GCLOUD_PROJECT")
	if host == "" {
		t.Skip("owned loopback Firestore emulator required")
	}
	name, _, err := net.SplitHostPort(host)
	if err != nil || (name != "127.0.0.1" && name != "localhost") || !strings.HasPrefix(project, "demo-") {
		t.Fatal("owned loopback/demo project required; no ADC fallback")
	}
	project = fmt.Sprintf("%s-native-context-%d", project, time.Now().UnixNano())
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	first, err := firestore.NewClient(ctx, project, option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = first.Close() }()
	second, err := firestore.NewClient(ctx, project, option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = second.Close() }()
	testShippingNativeContextActualHTTPAuthoringAndRestart(t, dalgo2firestore.NewDatabase("(default)", first), dalgo2firestore.NewDatabase("(default)", second))
	invoice, err := firestore.NewClient(ctx, project+"-invoice", option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = invoice.Close() }()
	testShippingNativeHelperPreservesConfiguredInvoiceDispatch(t, dalgo2firestore.NewDatabase("(default)", invoice))
}
