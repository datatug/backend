package models4datatug

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestAccessExactPolicyDomainSerializationAndLogsStayPrivate(t *testing.T) {
	private := "PRIVATE-TABLE-NAME"
	capsule := AccessExactReadPolicy{Version: 1, Generation: 9, CoarseRevision: 2, WriterRevision: 3, SnapshotJSON: &private}
	body, err := json.Marshal(capsule)
	require.NoError(t, err)
	require.Equal(t, "{}", string(body))
	record := AccessProtection{ProjectID: "p", ExactRead: &capsule}
	body, err = json.Marshal(record)
	require.NoError(t, err)
	require.NotContains(t, string(body), private)
	require.NotContains(t, string(body), "exactRead")
	for _, format := range []string{"%v", "%+v", "%#v", "%d", "%s", "%p"} {
		for _, value := range []any{capsule, &capsule, record, &record} {
			require.NotContains(t, fmt.Sprintf(format, value), private)
		}
	}
	require.NotContains(t, capsule.LogValue().String(), private)
}

func TestAccessProtectionStorageCodecHydratesReturnedPointerAndRedactsViews(t *testing.T) {
	raw := "PRIVATE-SNAPSHOT-TABLE"
	r, p := NewAccessProtectionRecord("space", "id")
	p.ProjectID = "p"
	p.ExactRead = &AccessExactReadPolicy{Version: 1, Generation: 3, CoarseRevision: 2, WriterRevision: 1, SnapshotJSON: &raw}
	storage, err := json.Marshal(r.Data())
	require.NoError(t, err)
	require.Contains(t, string(storage), raw)
	next, domain := NewAccessProtectionRecord("space", "id")
	require.NoError(t, json.Unmarshal(storage, next.Data()))
	require.Equal(t, p, domain)
	view, err := json.Marshal(domain)
	require.NoError(t, err)
	require.NotContains(t, string(view), raw)
	require.NotContains(t, string(view), "exactRead")
	private := next.Data().(*accessProtectionStorage)
	for _, format := range []string{"%v", "%+v", "%#v", "%d", "%p"} {
		require.NotContains(t, fmt.Sprintf(format, *private), raw)
		require.NotContains(t, fmt.Sprintf(format, private), raw)
	}
	require.NotContains(t, private.LogValue().String(), raw)
	// Legacy storage remains readable and removes any old private decoded value.
	require.NoError(t, json.Unmarshal([]byte(`{"projectId":"legacy"}`), next.Data()))
	require.Nil(t, domain.ExactRead)
	for _, data := range []string{`null`, `{`, `{} {}`, `{"unexpected":"PRIVATE"}`, `{"exactRead":{"unexpected":true}}`} {
		require.Error(t, json.Unmarshal([]byte(data), next.Data()))
		require.ErrorContains(t, private.UnmarshalJSON([]byte(data)), "invalid private protection storage")
	}
}
