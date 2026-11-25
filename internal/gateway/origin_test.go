package gateway

import (
	"net/http/httptest"
	"testing"
)

func TestOriginAllowed(t *testing.T) {
	request := httptest.NewRequest("GET", "/api/sessions/x/ws", nil)
	request.Header.Set("Origin", "https://demo.example.com")

	if !originAllowed(request, nil) {
		t.Fatal("empty allowlist should preserve development behavior")
	}
	if !originAllowed(request, []string{"*"}) {
		t.Fatal("wildcard origin was rejected")
	}
	if !originAllowed(request, []string{"https://demo.example.com"}) {
		t.Fatal("exact origin was rejected")
	}
	if !originAllowed(request, []string{"demo.example.com"}) {
		t.Fatal("host origin was rejected")
	}
	if originAllowed(request, []string{"https://other.example.com"}) {
		t.Fatal("unlisted origin was accepted")
	}
}
