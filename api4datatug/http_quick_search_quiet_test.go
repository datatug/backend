package api4datatug

import "io"

// Timing records and throttling have dedicated tests; other tests run unthrottled and quiet.
func init() {
	quickSearchTimingWriter = io.Discard
	quickSearchLimits = newQuickSearchLimiter()
	quickSearchLimits.ipRate, quickSearchLimits.scope = 1e6, 1e6
}
