package googlecloudlogs4datatug

import (
	"context"
	"encoding/binary"
	"encoding/json/v2"
	"hash/crc32"
	"regexp"
	"strconv"
	"strings"
	"time"

	"cloud.google.com/go/kms/apiv1/kmspb"
	"github.com/datatug/backend/personalcloudlogs4datatug"
	"github.com/googleapis/gax-go/v2"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

var keyNamePattern = regexp.MustCompile(`^projects/[^/]+/locations/[^/]+/keyRings/[^/]+/cryptoKeys/[^/]+$`)
var crcTable = crc32.MakeTable(crc32.Castagnoli)

// KMSClient is implemented by Cloud KMS KeyManagementClient. A single service
// identity with narrow Encrypt/Decrypt permission supplies this client.
type KMSClient interface {
	Encrypt(context.Context, *kmspb.EncryptRequest, ...gax.CallOption) (*kmspb.EncryptResponse, error)
	Decrypt(context.Context, *kmspb.DecryptRequest, ...gax.CallOption) (*kmspb.DecryptResponse, error)
}

type Vault struct {
	keyName string
	kms     KMSClient
}

var _ personalcloudlogs4datatug.Vault = (*Vault)(nil)

func NewVault(keyName string, kms KMSClient) (*Vault, error) {
	if !keyNamePattern.MatchString(keyName) || kms == nil {
		return nil, personalcloudlogs4datatug.ErrInvalid
	}
	return &Vault{keyName: keyName, kms: kms}, nil
}

func grantAAD(g personalcloudlogs4datatug.Grant) ([]byte, error) {
	fields := []string{g.UID, g.OAuthProject, g.Subject, g.Generation, g.ID}
	result := []byte("datatug-personal-cloud-logs-v1")
	for _, field := range fields {
		fieldLength := len(field)
		if fieldLength < 1 || fieldLength > 4096 {
			return nil, personalcloudlogs4datatug.ErrInvalid
		}
		var length [4]byte
		binary.BigEndian.PutUint32(length[:], uint32(fieldLength))
		result = append(result, length[:]...)
		result = append(result, field...)
	}
	return result, nil
}

type sealedToken struct {
	Key        string `json:"key"`
	Ciphertext []byte `json:"ciphertext"`
}

func checksum(b []byte) *wrapperspb.Int64Value {
	return wrapperspb.Int64(int64(crc32.Checksum(b, crcTable)))
}
func matchesChecksum(b []byte, sum *wrapperspb.Int64Value) bool {
	return sum != nil && sum.Value == int64(crc32.Checksum(b, crcTable))
}

func validVersionName(keyName, versionName string) bool {
	suffix, ok := strings.CutPrefix(versionName, keyName+"/cryptoKeyVersions/")
	if !ok {
		return false
	}
	version, err := strconv.ParseUint(suffix, 10, 64)
	return err == nil && version > 0 && strconv.FormatUint(version, 10) == suffix
}

// Seal binds the refresh token to every stable grant identity field. Key
// rotation uses the KMS CryptoKey primary for new encryptions.
func (v *Vault) Seal(ctx context.Context, grant personalcloudlogs4datatug.Grant, refreshToken string) ([]byte, error) {
	if v == nil || refreshToken == "" || len(refreshToken) > 4096 {
		return nil, personalcloudlogs4datatug.ErrInvalid
	}
	aad, err := grantAAD(grant)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	request := &kmspb.EncryptRequest{Name: v.keyName, Plaintext: []byte(refreshToken), AdditionalAuthenticatedData: aad, PlaintextCrc32C: checksum([]byte(refreshToken)), AdditionalAuthenticatedDataCrc32C: checksum(aad)}
	response, err := v.kms.Encrypt(ctx, request)
	if err != nil || response == nil || len(response.Ciphertext) == 0 || len(response.Ciphertext) > 8192 || !validVersionName(v.keyName, response.Name) || !response.VerifiedPlaintextCrc32C || !response.VerifiedAdditionalAuthenticatedDataCrc32C || !matchesChecksum(response.Ciphertext, response.CiphertextCrc32C) {
		return nil, personalcloudlogs4datatug.ErrUnavailable
	}
	encoded, _ := json.Marshal(sealedToken{Key: v.keyName, Ciphertext: response.Ciphertext})
	return encoded, nil
}

// Open decrypts only with the same grant identity and key. A corrupt envelope,
// changed AAD, disabled key version or KMS failure never yields a token.
func (v *Vault) Open(ctx context.Context, grant personalcloudlogs4datatug.Grant) (string, error) {
	if v == nil || len(grant.Ciphertext) == 0 || len(grant.Ciphertext) > 16384 {
		return "", personalcloudlogs4datatug.ErrInvalid
	}
	aad, err := grantAAD(grant)
	if err != nil {
		return "", err
	}
	var sealed sealedToken
	if json.Unmarshal(grant.Ciphertext, &sealed) != nil || sealed.Key != v.keyName || len(sealed.Ciphertext) == 0 || len(sealed.Ciphertext) > 8192 {
		return "", personalcloudlogs4datatug.ErrUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	request := &kmspb.DecryptRequest{Name: v.keyName, Ciphertext: sealed.Ciphertext, AdditionalAuthenticatedData: aad, CiphertextCrc32C: checksum(sealed.Ciphertext), AdditionalAuthenticatedDataCrc32C: checksum(aad)}
	response, err := v.kms.Decrypt(ctx, request)
	if err != nil || response == nil || len(response.Plaintext) == 0 || len(response.Plaintext) > 4096 || !matchesChecksum(response.Plaintext, response.PlaintextCrc32C) {
		return "", personalcloudlogs4datatug.ErrUnavailable
	}
	return string(response.Plaintext), nil
}
