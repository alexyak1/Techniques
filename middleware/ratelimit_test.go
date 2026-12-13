package middleware

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// do sends one request through h as if it came from remote (the TCP peer, which
// in production is our nginx container) with X-Real-IP set to realIP.
func do(h http.Handler, method, remote, realIP, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "/x", strings.NewReader(body))
	req.RemoteAddr = remote
	if realIP != "" {
		req.Header.Set("X-Real-IP", realIP)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

var ok401 = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
	http.Error(w, "nope", http.StatusUnauthorized)
})

const proxy = "172.18.0.1:45428" // what the backend sees for requests relayed by nginx

func TestClientIP(t *testing.T) {
	cases := []struct {
		name, remote, header, want string
	}{
		{"behind nginx: trust X-Real-IP", proxy, "203.0.113.7", "203.0.113.7"},
		{"loopback proxy: trust X-Real-IP", "127.0.0.1:5000", "203.0.113.7", "203.0.113.7"},
		{"ipv6 loopback proxy: trust X-Real-IP", "[::1]:5000", "203.0.113.7", "203.0.113.7"},
		{"direct from the internet: ignore a spoofed header", "198.51.100.9:5000", "203.0.113.7", "198.51.100.9"},
		{"garbage header is ignored", proxy, "not-an-ip", "172.18.0.1"},
		{"no header falls back to the peer", proxy, "", "172.18.0.1"},
	}
	for _, c := range cases {
		req := httptest.NewRequest("GET", "/", nil)
		req.RemoteAddr = c.remote
		if c.header != "" {
			req.Header.Set("X-Real-IP", c.header)
		}
		if got := clientIP(req); got != c.want {
			t.Errorf("%s: clientIP = %q, want %q", c.name, got, c.want)
		}
	}
}

func TestLoginLimitsPerAddressAndClient(t *testing.T) {
	h := LimitByIP("t-login", 60, time.Minute)(LimitByEmail("t-login", 8, time.Minute, true)(ok401))
	body := func(e string) string { return `{"email":"` + e + `","password":"x"}` }

	for i := 1; i <= 8; i++ {
		if c := do(h, "POST", proxy, "203.0.113.1", body("victim@example.com")).Code; c != 401 {
			t.Fatalf("attempt %d reached the handler? got %d, want 401", i, c)
		}
	}
	rec := do(h, "POST", proxy, "203.0.113.1", body("victim@example.com"))
	if rec.Code != 429 {
		t.Fatalf("9th attempt = %d, want 429", rec.Code)
	}
	if rec.Header().Get("Retry-After") == "" || !strings.Contains(rec.Body.String(), "Too many") {
		t.Errorf("429 should carry Retry-After and the friendly JSON error, got %v %q", rec.Header(), rec.Body.String())
	}
	if c := do(h, "POST", proxy, "203.0.113.1", body("someone-else@example.com")).Code; c != 401 {
		t.Errorf("same client, other address = %d, want 401", c)
	}
	// The point of keying on the pair: a stranger cannot lock the owner out.
	if c := do(h, "POST", proxy, "203.0.113.2", body("victim@example.com")).Code; c != 401 {
		t.Errorf("owner from another client = %d, want 401 (must not be locked out)", c)
	}
	// Address matching is case/space-insensitive so it cannot be dodged.
	if c := do(h, "POST", proxy, "203.0.113.1", body("  VICTIM@Example.com ")).Code; c != 429 {
		t.Errorf("same address with different case = %d, want 429", c)
	}
}

func TestPerIPLimit(t *testing.T) {
	h := LimitByIP("t-ip", 3, time.Minute)(ok401)
	for i := 0; i < 3; i++ {
		if c := do(h, "GET", proxy, "203.0.113.10", "").Code; c != 401 {
			t.Fatalf("request %d = %d, want 401", i+1, c)
		}
	}
	if c := do(h, "GET", proxy, "203.0.113.10", "").Code; c != 429 {
		t.Errorf("4th request = %d, want 429", c)
	}
	if c := do(h, "GET", proxy, "203.0.113.11", "").Code; c != 401 {
		t.Errorf("different client = %d, want 401", c)
	}
}

func TestSpoofedHeaderCannotDodgeLimit(t *testing.T) {
	h := LimitByIP("t-spoof", 2, time.Minute)(ok401)
	direct := "198.51.100.50:6000" // reaches the port directly, not via nginx
	do(h, "GET", direct, "1.1.1.1", "")
	do(h, "GET", direct, "2.2.2.2", "")
	if c := do(h, "GET", direct, "3.3.3.3", "").Code; c != 429 {
		t.Errorf("rotating X-Real-IP from a public peer = %d, want 429", c)
	}
}

func TestMailLimitIsPerAddressAcrossClients(t *testing.T) {
	h := LimitByEmail("t-mail", 5, time.Minute, false)(ok401)
	b := `{"email":"inbox@example.com"}`
	for i := 0; i < 5; i++ {
		if c := do(h, "POST", proxy, "203.0.113."+string(rune('1'+i)), b).Code; c != 401 {
			t.Fatalf("mail %d = %d, want 401", i+1, c)
		}
	}
	if c := do(h, "POST", proxy, "198.18.0.1", b).Code; c != 429 {
		t.Errorf("6th mail from a brand-new client = %d, want 429", c)
	}
}

func TestBodyIsRestoredAndOddInputPasses(t *testing.T) {
	var seen string
	h := LimitByEmail("t-body", 5, time.Minute, false)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		buf := new(strings.Builder)
		b := make([]byte, 256)
		for {
			n, err := r.Body.Read(b)
			buf.Write(b[:n])
			if err != nil {
				break
			}
		}
		seen = buf.String()
		w.WriteHeader(200)
	}))
	payload := `{"email":"keep@example.com","name":"Kept"}`
	if c := do(h, "POST", proxy, "203.0.113.30", payload).Code; c != 200 || seen != payload {
		t.Errorf("handler must still receive the full body: code=%d seen=%q", c, seen)
	}
	for _, odd := range []string{"", "not json", `{"email":""}`, `{"name":"no email"}`} {
		for i := 0; i < 10; i++ { // never limited: there is no address to count
			if c := do(h, "POST", proxy, "203.0.113.31", odd).Code; c != 200 {
				t.Fatalf("body %q was limited (%d)", odd, c)
			}
		}
	}
}

func TestOversizedBodyIsRefused(t *testing.T) {
	h := LimitByEmail("t-big", 5, time.Minute, false)(ok401)
	big := `{"email":"big@example.com","pad":"` + strings.Repeat("a", 2<<20) + `"}`
	if c := do(h, "POST", proxy, "203.0.113.40", big).Code; c != http.StatusRequestEntityTooLarge {
		t.Errorf("2 MB body = %d, want 413", c)
	}
}

func TestWindowResets(t *testing.T) {
	if ok, _ := rateAllow("t-window", 1, 40*time.Millisecond); !ok {
		t.Fatal("first hit must be allowed")
	}
	if ok, retry := rateAllow("t-window", 1, 40*time.Millisecond); ok || retry <= 0 {
		t.Fatalf("second hit must be blocked with a positive retry, got ok=%v retry=%v", ok, retry)
	}
	time.Sleep(60 * time.Millisecond)
	if ok, _ := rateAllow("t-window", 1, 40*time.Millisecond); !ok {
		t.Error("after the window expires the key must be allowed again")
	}
}
