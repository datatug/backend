package host4datatug

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
	"github.com/sneat-co/sneat-go-core/sneatauth"
)

type portsAccountDB struct {
	dal.DB
	depth, reads, nested int
}

func (db *portsAccountDB) RunReadonlyTransaction(ctx context.Context, work dal.ROTxWorker, opts ...dal.TransactionOption) error {
	if db.depth != 0 {
		db.nested++
		return errors.New("nested account transaction forbidden")
	}
	db.depth++
	db.reads++
	defer func() { db.depth-- }()
	return db.DB.RunReadonlyTransaction(ctx, work, opts...)
}

type portsAccountMount struct{ database dal.DB }

func (m portsAccountMount) DB() dal.DB { return m.database }
func (portsAccountMount) ID() string   { return "ports-account-native" }

type portsAccountIDs struct{}

func (portsAccountIDs) NewID(context.Context) (string, error) { return "unused-id", nil }

func TestPortsActiveAccountUsesExactSourceOwnerTransactionWithoutGrantingProjectAccess(t *testing.T) {
	base, ctx := projectContactFixture(t)
	db := &portsAccountDB{DB: base}
	providerReads := 0
	checker, err := NewActiveAccountChecker(db, func(context.Context, string) (*sneatauth.AuthUserInfo, error) {
		providerReads++
		return &sneatauth.AuthUserInfo{AuthProviderUserInfo: &sneatauth.AuthProviderUserInfo{UID: projectActorTestID}}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	contacts := ProjectContacts()
	project, err := facade4datatug.NewDetectiveSharedProjectService(db, portsAccountIDs{}, time.Now, &facade4datatug.PaidProjectOwnerLinksOptions{Roles: facade4datatug.ProjectRoleCatalog{Version: "ports-1", Roles: []string{"owner"}, OwnerRole: "owner"}, Owner: contacts, Contacts: contacts})
	if err != nil {
		t.Fatal(err)
	}
	detective, err := facade4datatug.NewDetectiveService(project, nil)
	if err != nil {
		t.Fatal(err)
	}
	bridge, err := facade4datatug.NewHostedSessionDetectiveService(facade4datatug.HostedSessionDetectiveOptions{Mounted: portsAccountMount{db}, Detective: detective, Enabled: true, ActiveAccount: checker, AuthorizeContent: func(context.Context, string, facade4datatug.SessionOperationScope, *sessioncontext.Scope) error {
		return facade4datatug.ErrDetectiveUnauthorized
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err = detective.ConfigureShippingSessionContext(bridge); err != nil {
		t.Fatal(err)
	}
	// A real protected source lookup binds its own reader. Active account is checked
	// there without a nested transaction, but an absent project still releases no list.
	result, err := detective.ShippingSourceOperations(ctx, projectActorTestID, projectSpaceTestID, "absent-project", "demo")
	if err == nil || result.Operations != nil {
		t.Fatal("account activation granted nonexistent project metadata", result, err)
	}
	if providerReads != 1 || db.reads != 1 || db.nested != 0 {
		t.Fatalf("source owner/account transaction reuse: provider=%d readonly=%d nested=%d", providerReads, db.reads, db.nested)
	}
}
