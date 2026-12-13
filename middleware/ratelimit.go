package middleware

import (
	"bytes"
	"encoding/json"
	"io"
	"math"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Rate limiting for the public auth endpoints (login, register, resend,
// forgot-password, token links). Without it anyone could guess passwords all
// day, or script thousands of "verify your email" mails: that floods a victim's
// inbox and burns the email provider's daily quota, so real users stop getting
// their verification links.
//
// Counters are fixed windows held in memory. That is enough for a single
// backend instance; a restart resets them.

type rlBucket struct {
	count   int
	resetAt time.Time
}

var (
	rlMu        sync.Mutex
	rlBuckets   = make(map[string]*rlBucket)
	rlLastSweep = time.Now()
)

// rlMaxKeys bounds memory if someone floods the endpoints with unique keys.
const rlMaxKeys = 200000

// rateAllow counts one hit for key and reports whether it is still within
// limit hits per window. When it is not, it returns how long until the window
// resets.
func rateAllow(key string, limit int, window time.Duration) (bool, time.Duration) {
	now := time.Now()

	rlMu.Lock()
	defer rlMu.Unlock()

	if now.Sub(rlLastSweep) > time.Minute || len(rlBuckets) > rlMaxKeys {
		for k, b := range rlBuckets {
			if now.After(b.resetAt) {
				delete(rlBuckets, k)
			}
		}
		rlLastSweep = now
		if len(rlBuckets) > rlMaxKeys {
			rlBuckets = make(map[string]*rlBucket)
		}
	}

	b, ok := rlBuckets[key]
	if !ok || now.After(b.resetAt) {
		b = &rlBucket{resetAt: now.Add(window)}
		rlBuckets[key] = b
	}
	b.count++
	if b.count > limit {
		return false, b.resetAt.Sub(now)
	}
	return true, 0
}

// Allow counts one use of key and reports whether it is still within limit uses
// per window. Handlers use it to cap an action that isn't a request on its own
// route, such as sending invitation mail. The key should name the action and
// the actor, for example "invite:42".
func Allow(key string, limit int, window time.Duration) (bool, time.Duration) {
	return rateAllow("act:"+key, limit, window)
}

func tooManyRequests(w http.ResponseWriter, retryAfter time.Duration) {
	secs := int(math.Ceil(retryAfter.Seconds()))
	if secs < 1 {
		secs = 1
	}
	w.Header().Set("Retry-After", strconv.Itoa(secs))
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusTooManyRequests)
	w.Write([]byte(`{"error":"Too many attempts. Please wait a few minutes and try again."}`))
}

// clientIP returns the caller's address. X-Real-IP is set by our nginx, so it
// is only believed when the request actually arrived from a private or
// loopback address (the proxy). Anyone reaching the port directly could
// otherwise send a fake header to dodge the limit.
func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	if ip := net.ParseIP(host); ip != nil && (ip.IsLoopback() || ip.IsPrivate()) {
		if real := strings.TrimSpace(r.Header.Get("X-Real-IP")); real != "" && net.ParseIP(real) != nil {
			return real
		}
	}
	return host
}

// LimitByIP allows at most limit requests per window from one client address.
// name keeps the counters of different route groups apart.
func LimitByIP(name string, limit int, window time.Duration) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if ok, retry := rateAllow("ip:"+name+":"+clientIP(r), limit, window); !ok {
				tooManyRequests(w, retry)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// LimitByEmail allows at most limit requests per window for the address in the
// JSON body's "email" field. With perIP the counter is per (address, client)
// pair, so a stranger hammering someone's login cannot lock that person out;
// without it the address is limited globally, which is what protects an inbox
// from being flooded with mail. Requests without a readable email pass
// through untouched for the handler to reject.
func LimitByEmail(name string, limit int, window time.Duration, perIP bool) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Body != nil && r.Body != http.NoBody {
				r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
				data, err := io.ReadAll(r.Body)
				if err != nil {
					http.Error(w, `{"error":"Request body too large"}`, http.StatusRequestEntityTooLarge)
					return
				}
				r.Body = io.NopCloser(bytes.NewReader(data))

				var p struct {
					Email string `json:"email"`
				}
				if json.Unmarshal(data, &p) == nil {
					if e := strings.ToLower(strings.TrimSpace(p.Email)); e != "" {
						key := "email:" + name + ":" + e
						if perIP {
							key += "|" + clientIP(r)
						}
						if ok, retry := rateAllow(key, limit, window); !ok {
							tooManyRequests(w, retry)
							return
						}
					}
				}
			}
			next.ServeHTTP(w, r)
		})
	}
}
