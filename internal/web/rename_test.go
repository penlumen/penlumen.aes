package web

import (
	"net/http"
	"strings"
	"testing"
)

// Schools set <base>/webhooks/ams as their webhook in Penlumen School before
// Exams was renamed from AMS to AES. That address reaches the same handler
// as the new /webhooks/aes: an unsigned delivery is refused the same way,
// not answered with "not found".
func TestWebhookAddressFromBeforeTheRename(t *testing.T) {
	h := newHarness(t)
	status := map[string]int{}
	for _, path := range []string{"/webhooks/aes", "/webhooks/ams"} {
		res, err := http.Post(h.srv.URL+path, "application/json", strings.NewReader(`{"event":"ping"}`))
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		status[path] = res.StatusCode
	}
	if status["/webhooks/aes"] == http.StatusNotFound || status["/webhooks/ams"] != status["/webhooks/aes"] {
		t.Errorf("statuses %v", status)
	}
}
