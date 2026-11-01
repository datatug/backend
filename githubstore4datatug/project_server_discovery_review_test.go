package githubstore4datatug

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/datatug/datatug-core/pkg/datatug"
)

type astraDiscoveryCountingClient struct {
	scopedReadClient
	calls int
	bytes int
}

func (c *astraDiscoveryCountingClient) GetBlob(ctx context.Context, oid string) ([]byte, error) {
	body, err := c.scopedReadClient.GetBlob(ctx, oid)
	c.calls++
	c.bytes += len(body)
	return body, err
}

func TestAstraDiscoveryBudgetBeforeFetching(t *testing.T) {
	files := map[string][]byte{"datatug-project.json": []byte(`{"id":"project","title":"Project","access":"private"}`)}
	for i := 0; i < 3; i++ {
		files[fmt.Sprintf("dbs/postgres/server%d.dbserver.json", i)] = []byte(fmt.Sprintf(`{"id":"server%d","padding":"%s"}`, i, strings.Repeat("x", 3<<20)))
	}
	snapshot := visibilitySnapshotFiles(files)
	snapshot.ArchivedItems = map[datatug.ProjectObjectRef]bool{}
	counter := &astraDiscoveryCountingClient{scopedReadClient: snapshot.client}
	snapshot.client = counter
	refs, err := snapshot.ServerDiscoveryRefs(t.Context())
	if err == nil || refs != nil {
		t.Fatalf("oversize source admitted: %v %v", refs, err)
	}
	t.Logf("sourceBytesFetched=%d calls=%d; budget=%d; refs=%v err=%v", counter.bytes, counter.calls, 8<<20, refs, err)
	if counter.bytes > 8<<20 {
		t.Fatalf("8 MiB source budget enforced only after fetching and retaining %d bytes", counter.bytes)
	}
}
