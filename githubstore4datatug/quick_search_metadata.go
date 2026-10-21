package githubstore4datatug

// ValidateQuickSearchAsset uses the same current source decoder as the serving
// GitHub asset reader, without returning SQL/configuration to the search engine.
func ValidateQuickSearchAsset(kind, id string, body []byte) error {
	switch kind {
	case "dashboard":
		_, e := decodeBoard(body, id)
		return e
	case "entity":
		_, _, e := decodeEntityDocument(body, id)
		return e
	}
	return nil
}
