package bulk

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestURL(t *testing.T) {
	if got, err := URL("https://example.test/base/"); err != nil || got != "https://example.test/base/api/v1/events/bulk" {
		t.Errorf("%s, %v", got, err)
	}
	for _, base := range []string{
		"example.test", "ftp://example.test", "http://", "http://secret@example.test", "http://user:secret@example.test",
		"http://example.test?token=secret", "http://example.test?", "http://example.test#secret",
	} {
		if _, err := URL(base); err == nil || strings.Contains(err.Error(), "secret") {
			t.Errorf("%s: %v", base, err)
		}
	}
}

func TestToken(t *testing.T) {
	for value, ok := range map[string]bool{"ABC234": true, " ABC234\r\n": true, "": false, " ": false, "secret value": false, "secret\nvalue": false, "비밀secret": false} {
		t.Setenv(TokenEnv, value)
		if token, err := Token(); (err == nil) != ok || ok && token != "ABC234" || err != nil && strings.Contains(err.Error(), "secret") {
			t.Errorf("%q = %q, %v", value, token, err)
		}
	}
}

func TestRetryAfter(t *testing.T) {
	for header, want := range map[string]time.Duration{
		"": DefaultRetryAfter, "-1": DefaultRetryAfter, "내일": DefaultRetryAfter,
		"0": time.Second, "1": time.Second, "7": 7 * time.Second, "9999999999999": time.Hour,
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Retry-After", header)
			w.WriteHeader(http.StatusServiceUnavailable)
		}))
		rep, err := Post(server.Client(), server.URL, "token", "key", []byte("{}\n"))
		server.Close()
		if err != nil || rep.RetryAfter != want {
			t.Errorf("%q: %s, %v", header, rep.RetryAfter, err)
		}
	}
}
