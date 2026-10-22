package api4datatug

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"

	qs "github.com/datatug/backend/quicksearch4datatug"
)

// quickSearchTimingWriter receives one structured stderr record per search/status request,
// the same Cloud Run ingestion path as the other diagnostics.
var quickSearchTimingWriter io.Writer = os.Stderr

var quickSearchStages = []string{"auth", "state", "provider", "fence"}

func millis(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }

// recordQuickSearchTiming writes Server-Timing and one log line carrying the same
// durations. Neither contains query text, scope, metadata, credentials or tokens.
func recordQuickSearchTiming(w http.ResponseWriter, op string, t *qs.Timings, total time.Duration, err error) {
	header := ""
	record := map[string]any{"severity": "INFO", "event": "quick_search_timing", "op": op}
	for _, stage := range quickSearchStages {
		ms := millis(t.Stage(stage))
		header += fmt.Sprintf("%s;dur=%.1f, ", stage, ms)
		record[stage+"_ms"] = ms
	}
	header += fmt.Sprintf("total;dur=%.1f", millis(total))
	record["total_ms"] = millis(total)
	record["ok"] = err == nil
	w.Header().Set("Server-Timing", header)
	line, _ := json.Marshal(record)
	_, _ = quickSearchTimingWriter.Write(append(line, '\n'))
}
