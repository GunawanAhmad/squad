package httpx

import (
	"net"
	"net/http"
)

// LocalOnly guards an API that has no login and listens on loopback only.
// Every request must name a loopback host (a page on another domain that
// resolves to 127.0.0.1 can't talk to it), and a write must come from the
// app's own page, not from another site in the same browser. Requests
// without browser headers (curl) pass.
func LocalOnly(next http.Handler) http.Handler {
	// Sec-Fetch-Site decides when present, so a same-origin write whose Origin
	// a privacy setting turned into "null" still passes; Origin vs Host otherwise.
	writes := http.NewCrossOriginProtection().Handler(next)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !loopback(r.Host) {
			http.Error(w, "forbidden host", http.StatusForbidden)
			return
		}
		writes.ServeHTTP(w, r)
	})
}

func loopback(hostport string) bool {
	host := hostport
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		host = h
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
