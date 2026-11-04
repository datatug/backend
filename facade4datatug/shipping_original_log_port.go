package facade4datatug

import (
	"fmt"
	"io"
	"io/fs"

	"github.com/dal-go/dalgo/dal"
)

// ErrShippingOriginalLogUnconfigured fails an original-evidence open closed
// when the composing host supplied no original-log opener. It is never
// reported as an unavailable original: a missing adapter is a host defect.
var ErrShippingOriginalLogUnconfigured = fmt.Errorf("%w: shipping original-log opener is not configured", ErrDetectiveUnavailable)

// OriginalLogSource is trusted, server-owned configuration for one JSONL log
// file inside an immutable packaged filesystem. The backend fixes every value;
// none is derived from request data. An opener must honour every field exactly.
type OriginalLogSource struct {
	// ID prefixes each entry's source_ref: "<ID>:<Collection>:<sha256>:<start>:<end>".
	ID string
	// Collection is the one DALgo collection the log is exposed as.
	Collection string
	// Path is a clean, local path of a regular file inside the filesystem.
	Path string
	// TimestampField is the one trusted top-level JSONL key holding the entry time.
	TimestampField string
	MaxFileBytes   int64
	MaxLineBytes   int
	MaxEntries     int
	MaxResults     int
}

// OriginalLogDB is a request-scoped, read-only DALgo database whose Close
// method owns the admission lifetime of the opened log.
type OriginalLogDB interface {
	dal.DB
	io.Closer
}

// OriginalLogOpener opens one JSONL log from files as a read-only DALgo
// database. The adapter alone frames entries and produces digest/span refs:
// a record keyed by the lowercase hex SHA-256 of an entry's source_ref carries
// the string fields raw, source_ref, parser ("jsonl") and parse_status
// ("parsed", "missing_timestamp", "invalid_timestamp" or "malformed"), and the
// int64 field byte_offset. files is borrowed and never closed by the opener.
type OriginalLogOpener func(files fs.FS, source OriginalLogSource) (OriginalLogDB, error)

// ConfigureShippingOriginalLogs binds the host-composed original-log adapter.
// Without it, every original-evidence read fails with
// ErrShippingOriginalLogUnconfigured.
func (s *DetectiveService) ConfigureShippingOriginalLogs(open OriginalLogOpener) error {
	if s == nil || open == nil {
		return ErrDetectiveUnavailable
	}
	s.originalLogs = open
	return nil
}
