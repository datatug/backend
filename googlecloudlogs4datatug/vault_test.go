package googlecloudlogs4datatug

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"strings"
	"testing"

	"cloud.google.com/go/kms/apiv1/kmspb"
	"github.com/datatug/backend/personalcloudlogs4datatug"
	"github.com/googleapis/gax-go/v2"
)

const testKey = "projects/kms-test/locations/global/keyRings/logs/cryptoKeys/personal"

type fakeKMS struct {
	version      int
	sealed       map[string]struct{ plaintext, aad []byte }
	fail         error
	badChecksum  bool
	badVerified  bool
	nameOverride *string
}

func (f *fakeKMS) Encrypt(ctx context.Context, req *kmspb.EncryptRequest, _ ...gax.CallOption) (*kmspb.EncryptResponse, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if f.fail != nil {
		return nil, f.fail
	}
	if req.Name != testKey || !matchesChecksum(req.Plaintext, req.PlaintextCrc32C) || !matchesChecksum(req.AdditionalAuthenticatedData, req.AdditionalAuthenticatedDataCrc32C) {
		return nil, errors.New("invalid request")
	}
	if f.sealed == nil {
		f.sealed = make(map[string]struct{ plaintext, aad []byte })
	}
	value := []byte(fmt.Sprintf("ciphertext-v%d-%d", f.version, len(f.sealed)))
	f.sealed[string(value)] = struct{ plaintext, aad []byte }{bytes.Clone(req.Plaintext), bytes.Clone(req.AdditionalAuthenticatedData)}
	name := fmt.Sprintf("%s/cryptoKeyVersions/%d", testKey, f.version)
	if f.nameOverride != nil {
		name = *f.nameOverride
	}
	return &kmspb.EncryptResponse{Name: name, Ciphertext: value, CiphertextCrc32C: checksum(value), VerifiedPlaintextCrc32C: !f.badVerified, VerifiedAdditionalAuthenticatedDataCrc32C: !f.badVerified}, nil
}

func (f *fakeKMS) Decrypt(ctx context.Context, req *kmspb.DecryptRequest, _ ...gax.CallOption) (*kmspb.DecryptResponse, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if f.fail != nil {
		return nil, f.fail
	}
	if req.Name != testKey || !matchesChecksum(req.Ciphertext, req.CiphertextCrc32C) || !matchesChecksum(req.AdditionalAuthenticatedData, req.AdditionalAuthenticatedDataCrc32C) {
		return nil, errors.New("invalid request")
	}
	item, ok := f.sealed[string(req.Ciphertext)]
	if !ok || !bytes.Equal(item.aad, req.AdditionalAuthenticatedData) {
		return nil, errors.New("provider-secret-error")
	}
	sum := checksum(item.plaintext)
	if f.badChecksum {
		sum.Value++
	}
	return &kmspb.DecryptResponse{Plaintext: bytes.Clone(item.plaintext), PlaintextCrc32C: sum}, nil
}

func testGrant() personalcloudlogs4datatug.Grant {
	return personalcloudlogs4datatug.Grant{ID: "grant-a", UID: "uid-a", OAuthProject: "isolated-project", Subject: "google-sub", Generation: "generation-a"}
}

func TestVaultSealOpenRotationAndBinding(t *testing.T) {
	kms := &fakeKMS{version: 1}
	v, err := NewVault(testKey, kms)
	if err != nil {
		t.Fatal(err)
	}
	grant := testGrant()
	grant.Ciphertext, err = v.Seal(context.Background(), grant, "refresh-secret")
	if err != nil || bytes.Contains(grant.Ciphertext, []byte("refresh-secret")) {
		t.Fatalf("seal: %v", err)
	}
	kms.version = 2
	newGrant := testGrant()
	newGrant.ID = "grant-b"
	newGrant.Ciphertext, err = v.Seal(context.Background(), newGrant, "new-refresh-secret")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		grant personalcloudlogs4datatug.Grant
		want  string
	}{{grant, "refresh-secret"}, {newGrant, "new-refresh-secret"}} {
		got, err := v.Open(context.Background(), tc.grant)
		if err != nil || got != tc.want {
			t.Fatalf("open: %q %v", got, err)
		}
	}
	mutations := []func(*personalcloudlogs4datatug.Grant){
		func(g *personalcloudlogs4datatug.Grant) { g.UID = "other" },
		func(g *personalcloudlogs4datatug.Grant) { g.OAuthProject = "other" },
		func(g *personalcloudlogs4datatug.Grant) { g.Subject = "other" },
		func(g *personalcloudlogs4datatug.Grant) { g.Generation = "other" },
		func(g *personalcloudlogs4datatug.Grant) { g.ID = "other" },
	}
	for _, change := range mutations {
		wrong := grant
		change(&wrong)
		if got, err := v.Open(context.Background(), wrong); got != "" || err == nil || strings.Contains(err.Error(), "provider-secret") {
			t.Fatalf("AAD accepted/leaked: %q %v", got, err)
		}
	}
	corrupt := grant
	corrupt.Ciphertext = []byte("not-json-refresh-secret")
	if _, err := v.Open(context.Background(), corrupt); !errors.Is(err, personalcloudlogs4datatug.ErrUnavailable) {
		t.Fatal(err)
	}
	var envelope sealedToken
	if err := json.Unmarshal(grant.Ciphertext, &envelope); err != nil {
		t.Fatal(err)
	}
	envelope.Key = "projects/other/locations/global/keyRings/x/cryptoKeys/y"
	corrupt.Ciphertext, _ = json.Marshal(envelope)
	if _, err := v.Open(context.Background(), corrupt); !errors.Is(err, personalcloudlogs4datatug.ErrUnavailable) {
		t.Fatal(err)
	}
}

func TestVaultValidationFailuresAndCancellation(t *testing.T) {
	if _, err := NewVault("bad", &fakeKMS{}); !errors.Is(err, personalcloudlogs4datatug.ErrInvalid) {
		t.Fatal(err)
	}
	if _, err := NewVault(testKey, nil); !errors.Is(err, personalcloudlogs4datatug.ErrInvalid) {
		t.Fatal(err)
	}
	kms := &fakeKMS{version: 1}
	v, _ := NewVault(testKey, kms)
	if _, err := v.Seal(context.Background(), testGrant(), ""); !errors.Is(err, personalcloudlogs4datatug.ErrInvalid) {
		t.Fatal(err)
	}
	bad := testGrant()
	bad.UID = ""
	if _, err := v.Seal(context.Background(), bad, "refresh-secret"); !errors.Is(err, personalcloudlogs4datatug.ErrInvalid) {
		t.Fatal(err)
	}
	if _, err := v.Open(context.Background(), bad); !errors.Is(err, personalcloudlogs4datatug.ErrInvalid) {
		t.Fatal(err)
	}
	bad.Ciphertext = []byte(`{"key":"x","ciphertext":"YQ=="}`)
	if _, err := v.Open(context.Background(), bad); !errors.Is(err, personalcloudlogs4datatug.ErrInvalid) {
		t.Fatal(err)
	}
	kms.fail = errors.New("kms-secret-error")
	if _, err := v.Seal(context.Background(), testGrant(), "refresh-secret"); !errors.Is(err, personalcloudlogs4datatug.ErrUnavailable) || strings.Contains(err.Error(), "secret") {
		t.Fatal(err)
	}
	kms.fail = nil
	kms.badVerified = true
	if _, err := v.Seal(context.Background(), testGrant(), "refresh-secret"); !errors.Is(err, personalcloudlogs4datatug.ErrUnavailable) {
		t.Fatal(err)
	}
	kms.badVerified = false
	grant := testGrant()
	grant.Ciphertext, _ = v.Seal(context.Background(), grant, "refresh-secret")
	kms.fail = errors.New("kms-secret-error")
	if _, err := v.Open(context.Background(), grant); !errors.Is(err, personalcloudlogs4datatug.ErrUnavailable) || strings.Contains(err.Error(), "secret") {
		t.Fatal(err)
	}
	kms.fail = nil
	kms.badChecksum = true
	if _, err := v.Open(context.Background(), grant); !errors.Is(err, personalcloudlogs4datatug.ErrUnavailable) {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := v.Seal(ctx, testGrant(), "refresh-secret"); !errors.Is(err, personalcloudlogs4datatug.ErrUnavailable) {
		t.Fatal(err)
	}
	if _, err := v.Open(ctx, grant); !errors.Is(err, personalcloudlogs4datatug.ErrUnavailable) {
		t.Fatal(err)
	}
}

func TestVaultRejectsUnexpectedKeyVersion(t *testing.T) {
	for _, name := range []string{"", "projects/other/locations/global/keyRings/logs/cryptoKeys/personal/cryptoKeyVersions/1", testKey + "/cryptoKeyVersions/", testKey + "/cryptoKeyVersions/x", testKey + "/cryptoKeyVersions/0", testKey + "/cryptoKeyVersions/+1", testKey + "/cryptoKeyVersions/01", testKey + "/cryptoKeyVersions/1/extra"} {
		t.Run(name, func(t *testing.T) {
			kms := &fakeKMS{version: 1, nameOverride: &name}
			v, _ := NewVault(testKey, kms)
			sealed, err := v.Seal(context.Background(), testGrant(), "refresh-secret")
			if len(sealed) != 0 || !errors.Is(err, personalcloudlogs4datatug.ErrUnavailable) {
				t.Fatalf("accepted key version %q: %v", name, err)
			}
		})
	}
}

func TestGrantAADRejectsOversizeIdentityFieldsBeforeEncoding(t *testing.T) {
	for _, field := range []string{"uid", "project", "subject", "generation", "grant"} {
		for _, size := range []int{0, 4096, 4097} {
			grant := testGrant()
			value := strings.Repeat("x", size)
			switch field {
			case "uid":
				grant.UID = value
			case "project":
				grant.OAuthProject = value
			case "subject":
				grant.Subject = value
			case "generation":
				grant.Generation = value
			case "grant":
				grant.ID = value
			}
			aad, err := grantAAD(grant)
			if size == 4096 {
				if err != nil || !strings.Contains(string(aad), value) {
					t.Fatalf("%s at allowed bound: %v", field, err)
				}
			} else if !errors.Is(err, personalcloudlogs4datatug.ErrInvalid) || aad != nil {
				t.Fatalf("%s with length %d accepted", field, size)
			}
		}
	}
}
