package testsupport4datatug

import "testing"

func TestCreateNativeBusinessSpacesUsesMembershipEpochWriters(t *testing.T) {
	EnsureNativeContactusComposition()
	EnsureNativeContactusComposition()
	fixture := NewProtectedProject(t)
	spaces := CreateNativeBusinessSpaces(t, fixture.DB, OwnerUID, MemberUID)
	if len(spaces) != 2 || spaces[0].ID == spaces[1].ID || spaces[0].MemberContactID == "" {
		t.Fatalf("native spaces %+v", spaces)
	}
}
