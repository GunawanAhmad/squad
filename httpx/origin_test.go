package httpx

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestLocalOnly(t *testing.T) {
	h := LocalOnly(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	cases := []struct {
		name, method, host string
		headers            map[string]string
		want               int
	}{
		{"same-origin post", "POST", "127.0.0.1:8080", map[string]string{"Origin": "http://127.0.0.1:8080", "Sec-Fetch-Site": "same-origin"}, 204},
		{"curl post, no browser headers", "POST", "localhost:8080", nil, 204},
		{"get from anywhere", "GET", "127.0.0.1:8080", map[string]string{"Sec-Fetch-Site": "cross-site"}, 204},
		{"cross-site post", "POST", "127.0.0.1:8080", map[string]string{"Origin": "https://evil.example", "Sec-Fetch-Site": "cross-site"}, 403},
		{"cross-site post, old browser", "POST", "127.0.0.1:8080", map[string]string{"Origin": "https://evil.example"}, 403},
		{"same-site other port", "DELETE", "127.0.0.1:8080", map[string]string{"Origin": "http://127.0.0.1:9999", "Sec-Fetch-Site": "same-site"}, 403},
		{"same-origin post, referrer stripped", "POST", "127.0.0.1:8080", map[string]string{"Origin": "null", "Sec-Fetch-Site": "same-origin"}, 204},
		{"sandboxed frame on another site", "POST", "127.0.0.1:8080", map[string]string{"Origin": "null", "Sec-Fetch-Site": "cross-site"}, 403},
		{"opaque origin, old browser", "POST", "127.0.0.1:8080", map[string]string{"Origin": "null"}, 403},
		{"dns rebinding", "GET", "evil.example:8080", nil, 403},
		{"ipv6 loopback", "GET", "[::1]:8080", nil, 204},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(tc.method, "/api/coding/approvals/1", nil)
			r.Host = tc.host
			for k, v := range tc.headers {
				r.Header.Set(k, v)
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != tc.want {
				t.Fatalf("status %d, want %d", w.Code, tc.want)
			}
		})
	}
}
