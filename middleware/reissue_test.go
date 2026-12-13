package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

func lifetimeOf(t *testing.T, token string) time.Duration {
	t.Helper()
	claims := &Claims{}
	if _, err := jwt.ParseWithClaims(token, claims, func(*jwt.Token) (interface{}, error) { return jwtSecret, nil }); err != nil {
		t.Fatalf("token does not parse: %v", err)
	}
	return time.Until(claims.ExpiresAt.Time)
}

func TestReissueTokenKeepsTheRemainingLifetime(t *testing.T) {
	old := jwtSecret
	jwtSecret = []byte("reissue-test-secret-reissue-test-secret")
	defer func() { jwtSecret = old }()

	remembered, err := GenerateTokenWithDuration(7, "student", 30*24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/x", nil)
	req.Header.Set("Authorization", "Bearer "+remembered)

	fresh, err := ReissueToken(req, 7, "coach")
	if err != nil {
		t.Fatal(err)
	}

	claims := &Claims{}
	if _, err := jwt.ParseWithClaims(fresh, claims, func(*jwt.Token) (interface{}, error) { return jwtSecret, nil }); err != nil {
		t.Fatalf("reissued token does not parse: %v", err)
	}
	if claims.UserID != 7 || claims.Role != "coach" {
		t.Fatalf("claims = %+v, want user 7 as coach", claims)
	}
	if got := lifetimeOf(t, fresh); got < 29*24*time.Hour {
		t.Fatalf("a remember-me session was cut to %v", got)
	}

	// A day-long session stays a day long.
	short, _ := GenerateTokenWithDuration(7, "student", 24*time.Hour)
	req.Header.Set("Authorization", "Bearer "+short)
	fresh, err = ReissueToken(req, 7, "coach")
	if err != nil {
		t.Fatal(err)
	}
	if got := lifetimeOf(t, fresh); got > 25*time.Hour {
		t.Fatalf("a 24h session was stretched to %v", got)
	}
}

func TestReissueTokenFallsBackToADay(t *testing.T) {
	old := jwtSecret
	jwtSecret = []byte("reissue-test-secret-reissue-test-secret")
	defer func() { jwtSecret = old }()

	req := httptest.NewRequest(http.MethodPost, "/x", nil) // no Authorization header
	fresh, err := ReissueToken(req, 3, "coach")
	if err != nil {
		t.Fatal(err)
	}
	if got := lifetimeOf(t, fresh); got < 23*time.Hour || got > 25*time.Hour {
		t.Fatalf("fallback lifetime = %v, want about 24h", got)
	}
}

func TestAllowCapsAnActionPerKey(t *testing.T) {
	key := "test-allow:" + time.Now().Format(time.RFC3339Nano)
	for i := 1; i <= 3; i++ {
		if ok, _ := Allow(key, 3, time.Hour); !ok {
			t.Fatalf("use %d of 3 was refused", i)
		}
	}
	ok, retry := Allow(key, 3, time.Hour)
	if ok {
		t.Fatal("4th use was allowed")
	}
	if retry <= 0 || retry > time.Hour {
		t.Fatalf("retry = %v, want within the hour", retry)
	}
	if ok, _ := Allow(key+"-other", 3, time.Hour); !ok {
		t.Fatal("a different key shares the counter")
	}
}
