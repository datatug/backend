package facade4datatug

import (
	"context"
	"fmt"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	m "github.com/datatug/backend/models4datatug"
)

func TestCloudExplicitFolderDiscoveryRejectsInvalidSourceAndReadFailures(t *testing.T) {
	var absent *SharedProjectService
	if _, err := absent.ListSharedProjectQueryFolders(context.Background(), "actor", "space", "project"); err == nil {
		t.Fatal("missing service accepted")
	}
	for _, mode := range []string{"stranger", "project read", "too many", "invalid folder", "metadata read"} {
		t.Run(mode, func(t *testing.T) {
			db, service, _ := cloudProjectServiceFixture(t)
			ref := mustCreateCloudProject(t, service)
			ctx := context.Background()
			actor := "actor"
			r, p := m.NewSharedLinkedProjectRecord(ref.SpaceID, ref.ProjectID)
			if err := db.Get(ctx, r); err != nil {
				t.Fatal(err)
			}
			p.QueryFolders = map[string]string{"reports": "Reports"}
			switch mode {
			case "stranger":
				actor = "stranger"
			case "too many":
				for i := 0; i < 1001; i++ {
					p.QueryFolders[fmt.Sprintf("folder%d", i)] = "Folder"
				}
			case "invalid folder":
				p.QueryFolders = map[string]string{"../invalid": "Invalid"}
			}
			if err := cloudVisibilitySet(ctx, db, r); err != nil {
				t.Fatal(err)
			}
			if mode == "project read" || mode == "metadata read" {
				reads := 0
				service.db = visibilityGuardReadDB{DB: db, wrap: func(tx dal.ReadTransaction) dal.ReadTransaction {
					return visibilityGetFaultTx{ReadTransaction: tx, match: func(key *record.Key) bool {
						if mode == "metadata read" {
							return key.Collection() == projectLifecycleCollection
						}
						if key.String() == r.Key().String() {
							reads++
							return reads == 2
						}
						return false
					}, err: ErrSharedProjectQueryUnavailable}
				}}
			}
			if _, err := service.ListSharedProjectQueryFolders(ctx, actor, ref.SpaceID, ref.ProjectID); err == nil {
				t.Fatal("invalid folder discovery accepted")
			}
		})
	}
}
