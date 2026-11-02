package testsupport4datatug

import (
	"github.com/sneat-co/contactus/backend/contactusext"
	"testing"
)

func TestCreateNativeBusinessSpacesUsesMembershipEpochWriters(t *testing.T) {
	_ = contactusext.Extension()
	fixture := NewProtectedProject(t)
	spaces := CreateNativeBusinessSpaces(t, fixture.DB, OwnerUID, MemberUID)
	if len(spaces) != 2 || spaces[0].ID == spaces[1].ID || spaces[0].MemberContactID == "" {
		t.Fatalf("native spaces %+v", spaces)
	}
}
