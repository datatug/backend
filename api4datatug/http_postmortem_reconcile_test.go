package api4datatug

import (
	"github.com/datatug/backend/facade4datatug"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPostmortemUnconfirmedCatalogReceiptHasActionableHTTPCode(t *testing.T) {
	w := httptest.NewRecorder()
	workError(w, facade4datatug.ErrPostmortemUnconfirmed)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), `"promotion_unconfirmed"`) {
		t.Fatalf("receipt uncertainty was presented as stale Work: %d %s", w.Code, w.Body.String())
	}
}
