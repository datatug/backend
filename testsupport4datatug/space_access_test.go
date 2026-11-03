package testsupport4datatug

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/sneat-co/contactus/backend/dal4contactus"
	"github.com/sneat-co/sneat-core-modules/userus/dbo4userus"
	"github.com/sneat-co/sneat-go-core/coretypes"
)

func TestCreateNativeBusinessSpacesUsesMembershipEpochWriters(t *testing.T) {
	EnsureNativeContactusComposition()
	EnsureNativeContactusComposition()
	fixture := NewProtectedProject(t)
	spaces := CreateNativeBusinessSpaces(t, fixture.DB, OwnerUID, MemberUID)
	if len(spaces) != 2 || spaces[0].ID == spaces[1].ID || spaces[0].MemberContactID == "" {
		t.Fatalf("native spaces %+v", spaces)
	}
}

// spaceAccessFatal stops the helper at the same boundary *testing.T would and
// panics with the guard message so a test can assert it. It reuses the
// panic-on-Fatal recorder helper from the protected-project fixture tests and
// adds Fatalf, which the native canonical-proof guard uses.
type spaceAccessFatal struct{ accessFixtureFatal }

func (*spaceAccessFatal) Fatal(args ...any) { panic(fmt.Sprint(args...)) }

func (*spaceAccessFatal) Fatalf(format string, args ...any) {
	panic(fmt.Sprintf(format, args...))
}

// nativeSetupFailure runs the helper with a recorder that stops setup on the
// first Fatal/Fatalf, then reports exactly what the guard said.
func nativeSetupFailure(t *testing.T, db dal.DB) (message string) {
	t.Helper()
	recorder := &spaceAccessFatal{accessFixtureFatal{t}}
	func() {
		defer func() {
			if recovered := recover(); recovered != nil {
				message = fmt.Sprint(recovered)
			}
		}()
		_ = CreateNativeBusinessSpaces(recorder, db, OwnerUID, MemberUID)
	}()
	if message == "" {
		t.Fatal("native setup failure was not fatal")
	}
	return message
}

func replaceMemberAuthority(t *testing.T, next func() (dal4contactus.MemberAuthority, error)) (calls *int) {
	t.Helper()
	original := readCurrentMemberAuthority
	t.Cleanup(func() { readCurrentMemberAuthority = original })
	count := 0
	readCurrentMemberAuthority = func(context.Context, dal.ReadTransaction, coretypes.SpaceID, string, string) (dal4contactus.MemberAuthority, error) {
		count++
		return next()
	}
	return &count
}

func TestCreateNativeBusinessSpacesStopsWhenCreatorBriefIsMissing(t *testing.T) {
	EnsureNativeContactusComposition()
	fixture := NewProtectedProject(t)
	original := ownerSpaceBrief
	t.Cleanup(func() { ownerSpaceBrief = original })
	calls := 0
	ownerSpaceBrief = func(*dbo4userus.UserDbo, string) *dbo4userus.UserSpaceBrief {
		calls++
		return nil
	}
	message := nativeSetupFailure(t, fixture.DB)
	if message != "native Space creator membership missing" {
		t.Fatalf("message = %q", message)
	}
	if calls != 1 {
		t.Fatalf("brief lookups = %d, want setup to stop after the first", calls)
	}
}

func TestCreateNativeBusinessSpacesStopsWhenAuthorityEpochsAreMissing(t *testing.T) {
	EnsureNativeContactusComposition()
	fixture := NewProtectedProject(t)
	original := getNativeContact
	t.Cleanup(func() { getNativeContact = original })
	calls := 0
	getNativeContact = func(ctx context.Context, db dal.DB, entry dal4contactus.ContactEntry) error {
		if err := db.Get(ctx, entry.Record); err != nil {
			return err
		}
		entry.Data.MembershipGeneration = ""
		entry.Data.BindingGeneration = ""
		calls++
		return nil
	}
	message := nativeSetupFailure(t, fixture.DB)
	if message != "native membership writer did not establish authority epochs" {
		t.Fatalf("message = %q", message)
	}
	if calls != 1 {
		t.Fatalf("native contact reads = %d, want setup to stop after the first", calls)
	}
}

func TestCreateNativeBusinessSpacesReportsCanonicalReaderFailure(t *testing.T) {
	EnsureNativeContactusComposition()
	fixture := NewProtectedProject(t)
	readerFailure := errors.New("canonical membership reader unavailable")
	calls := replaceMemberAuthority(t, func() (dal4contactus.MemberAuthority, error) {
		return dal4contactus.MemberAuthority{}, readerFailure
	})
	message := nativeSetupFailure(t, fixture.DB)
	if !strings.Contains(message, "is unavailable") || !strings.Contains(message, readerFailure.Error()) {
		t.Fatalf("message = %q, want the canonical reader failure", message)
	}
	if *calls != 1 {
		t.Fatalf("canonical reads = %d, want setup to stop after the first", *calls)
	}
}

func TestCreateNativeBusinessSpacesRejectsEnrollmentPendingAuthority(t *testing.T) {
	EnsureNativeContactusComposition()
	fixture := NewProtectedProject(t)
	calls := replaceMemberAuthority(t, func() (dal4contactus.MemberAuthority, error) {
		return dal4contactus.MemberAuthority{NeedsEnrollment: true}, nil
	})
	message := nativeSetupFailure(t, fixture.DB)
	if !strings.Contains(message, "canonical authority still needs enrollment") {
		t.Fatalf("message = %q, want the enrollment-pending guard", message)
	}
	if *calls != 1 {
		t.Fatalf("canonical reads = %d, want setup to stop after the first", *calls)
	}
}

func TestCreateNativeBusinessSpacesRejectsIdentityMismatch(t *testing.T) {
	EnsureNativeContactusComposition()
	fixture := NewProtectedProject(t)
	calls := replaceMemberAuthority(t, func() (dal4contactus.MemberAuthority, error) {
		return dal4contactus.MemberAuthority{SpaceID: "other_space", ContactID: "other_contact", UserID: "other_user"}, nil
	})
	message := nativeSetupFailure(t, fixture.DB)
	if !strings.Contains(message, "canonical authority identity mismatch") {
		t.Fatalf("message = %q, want the identity-mismatch guard", message)
	}
	if *calls != 1 {
		t.Fatalf("canonical reads = %d, want setup to stop after the first", *calls)
	}
}
