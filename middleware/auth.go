package middleware

import (
	"context"
	"errors"
	"fmt"
	"log"
	"main/database"
	"main/entity"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

type contextKey string

const (
	UserIDKey contextKey = "userID"
	RoleKey   contextKey = "role"
)

var jwtSecret []byte

// devFallbackSecret is the value this package used to fall back to silently
// when JWT_SECRET was unset. It is public in the source, so a server running
// with it lets anyone mint an admin token.
const devFallbackSecret = "judo-dev-secret-change-in-production"

func init() {
	jwtSecret = []byte(os.Getenv("JWT_SECRET"))
}

// CheckConfig must be called at startup. It refuses to run without a real
// signing secret instead of quietly using a guessable one. It is not done in
// init() so tests that import this package keep working without JWT_SECRET.
func CheckConfig() error {
	if len(jwtSecret) == 0 {
		return errors.New("JWT_SECRET is not set; refusing to start (tokens would be signed with no secret)")
	}
	if string(jwtSecret) == devFallbackSecret {
		return errors.New("JWT_SECRET is the public development default; refusing to start")
	}
	if len(jwtSecret) < 32 {
		log.Printf("WARNING: JWT_SECRET is only %d characters; use at least 32 random characters", len(jwtSecret))
	}
	return nil
}

type Claims struct {
	UserID uint   `json:"user_id"`
	Role   string `json:"role"`
	jwt.RegisteredClaims
}

func GenerateToken(userID uint, role string) (string, error) {
	return GenerateTokenWithDuration(userID, role, 24*time.Hour)
}

func GenerateTokenWithDuration(userID uint, role string, duration time.Duration) (string, error) {
	claims := Claims{
		UserID: userID,
		Role:   role,
		RegisteredClaims: jwt.RegisteredClaims{
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(duration)),
			IssuedAt:  jwt.NewNumericDate(time.Now()),
		},
	}

	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	return token.SignedString(jwtSecret)
}

// ReissueToken signs a new token for a user whose role just changed, so they
// don't have to sign in again. It keeps the lifetime the caller's current token
// has left: someone who ticked "remember me" stays signed in for the 30 days
// they asked for, instead of being cut back to a day. Only call it on a request
// that AuthMiddleware has already accepted.
func ReissueToken(r *http.Request, userID uint, role string) (string, error) {
	duration := 24 * time.Hour
	if parts := strings.SplitN(r.Header.Get("Authorization"), " ", 2); len(parts) == 2 {
		claims := &Claims{}
		if _, err := jwt.ParseWithClaims(parts[1], claims, func(*jwt.Token) (interface{}, error) {
			return jwtSecret, nil
		}); err == nil && claims.ExpiresAt != nil {
			if left := time.Until(claims.ExpiresAt.Time); left > 0 {
				duration = left
			}
		}
	}
	return GenerateTokenWithDuration(userID, role, duration)
}

func AuthMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authHeader := r.Header.Get("Authorization")
		if authHeader == "" {
			http.Error(w, `{"error":"Authorization header required"}`, http.StatusUnauthorized)
			return
		}

		parts := strings.SplitN(authHeader, " ", 2)
		if len(parts) != 2 || parts[0] != "Bearer" {
			http.Error(w, `{"error":"Invalid authorization format"}`, http.StatusUnauthorized)
			return
		}

		claims := &Claims{}
		token, err := jwt.ParseWithClaims(parts[1], claims, func(token *jwt.Token) (interface{}, error) {
			if _, ok := token.Method.(*jwt.SigningMethodHMAC); !ok {
				return nil, fmt.Errorf("unexpected signing method: %v", token.Header["alg"])
			}
			return jwtSecret, nil
		})

		if err != nil || !token.Valid {
			http.Error(w, `{"error":"Invalid or expired token"}`, http.StatusUnauthorized)
			return
		}

		TouchLastSeen(claims.UserID)

		ctx := context.WithValue(r.Context(), UserIDKey, claims.UserID)
		ctx = context.WithValue(ctx, RoleKey, claims.Role)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// Sessions last 24h (30 days with "remember me"), so a returning user restores
// their token without ever posting to /login again. Stamping last_seen_at on
// every authenticated request is what makes the admin activity stats reflect
// real usage rather than how often people were forced to re-enter a password.
const lastSeenInterval = 15 * time.Minute

var (
	lastSeenMu    sync.Mutex
	lastSeenCache = make(map[uint]time.Time)
)

// TouchLastSeen records that a user is active, writing to the DB at most once
// per lastSeenInterval per user so a busy page doesn't turn into a write storm.
func TouchLastSeen(userID uint) {
	if userID == 0 || database.Connector == nil {
		return
	}

	now := time.Now()

	lastSeenMu.Lock()
	if seen, ok := lastSeenCache[userID]; ok && now.Sub(seen) < lastSeenInterval {
		lastSeenMu.Unlock()
		return
	}
	// Keep the throttle map from growing without bound on a long-running server.
	if len(lastSeenCache) > 10000 {
		lastSeenCache = make(map[uint]time.Time)
	}
	lastSeenCache[userID] = now
	lastSeenMu.Unlock()

	// UpdateColumn skips callbacks so this doesn't churn users.updated_at.
	database.Connector.Model(&entity.User{}).Where("id = ?", userID).UpdateColumn("last_seen_at", now)
}

func RequireRole(roles ...string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			role := GetUserRoleFromContext(r)
			for _, allowed := range roles {
				if role == allowed {
					next.ServeHTTP(w, r)
					return
				}
			}
			http.Error(w, `{"error":"Insufficient permissions"}`, http.StatusForbidden)
		})
	}
}

func GetUserIDFromContext(r *http.Request) uint {
	if id, ok := r.Context().Value(UserIDKey).(uint); ok {
		return id
	}
	return 0
}

func GetUserRoleFromContext(r *http.Request) string {
	if role, ok := r.Context().Value(RoleKey).(string); ok {
		return role
	}
	return ""
}
