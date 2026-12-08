package security

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	jwt "github.com/golang-jwt/jwt/v5"
)

// MinKeyBytes is the teaching contract's minimum HS256 key length.
const MinKeyBytes = 32

// MaxBearerBytes bounds the Authorization value before any parsing.
const MaxBearerBytes = 8 << 10

const (
	RoleReader = "reader"
	RoleWriter = "writer"
)

type Claims struct {
	Role string `json:"role"`
	jwt.RegisteredClaims
}
type TokenValidator struct {
	Key              []byte
	Issuer, Audience string
	Now              func() time.Time
}

// allows reports whether a token role satisfies the required role.
// writer may read and write; reader may only read; anything else is denied.
func allows(have, required string) bool {
	switch required {
	case RoleReader:
		return have == RoleReader || have == RoleWriter
	case RoleWriter:
		return have == RoleWriter
	}
	return false
}

// Validate checks configuration, then signature (HS256 only, key chosen by the
// server, never by the token), then exp/nbf/iss/aud, then sub and role.
// Invalid credentials return ErrUnauthenticated; a valid token with an
// insufficient role returns ErrForbidden.
func (v TokenValidator) Validate(raw, requiredRole string) (Claims, error) {
	if len(v.Key) < MinKeyBytes || v.Issuer == "" || v.Audience == "" {
		return Claims{}, fmt.Errorf("%w: validator misconfigured", ErrUnauthenticated)
	}
	if requiredRole != RoleReader && requiredRole != RoleWriter {
		return Claims{}, fmt.Errorf("%w: unsupported required role", ErrForbidden)
	}
	if raw == "" || len(raw) > MaxBearerBytes {
		return Claims{}, fmt.Errorf("%w: missing or oversize token", ErrUnauthenticated)
	}
	now := v.Now
	if now == nil {
		now = time.Now
	}
	var c Claims
	tok, err := jwt.ParseWithClaims(raw, &c,
		func(*jwt.Token) (any, error) { return v.Key, nil },
		jwt.WithValidMethods([]string{"HS256"}),
		jwt.WithIssuer(v.Issuer),
		jwt.WithAudience(v.Audience),
		jwt.WithExpirationRequired(),
		jwt.WithNotBeforeRequired(),
		jwt.WithTimeFunc(now),
		jwt.WithLeeway(0),
	)
	if err != nil || tok == nil || !tok.Valid {
		return Claims{}, fmt.Errorf("%w: %s", ErrUnauthenticated, reason(err))
	}
	if c.Subject == "" {
		return Claims{}, fmt.Errorf("%w: missing subject", ErrUnauthenticated)
	}
	if c.Role != RoleReader && c.Role != RoleWriter {
		return Claims{}, fmt.Errorf("%w: unsupported role", ErrUnauthenticated)
	}
	if !allows(c.Role, requiredRole) {
		return Claims{}, fmt.Errorf("%w: role %s cannot %s", ErrForbidden, c.Role, requiredRole)
	}
	return c, nil
}

// reason turns a jwt error into a short category, safe to log (never the token).
func reason(err error) string {
	switch {
	case err == nil:
		return "invalid token"
	case errors.Is(err, jwt.ErrTokenMalformed):
		return "malformed"
	case errors.Is(err, jwt.ErrTokenSignatureInvalid):
		return "bad signature"
	case errors.Is(err, jwt.ErrTokenUnverifiable):
		return "unverifiable (algorithm)"
	case errors.Is(err, jwt.ErrTokenExpired):
		return "expired"
	case errors.Is(err, jwt.ErrTokenNotValidYet):
		return "not valid yet"
	case errors.Is(err, jwt.ErrTokenRequiredClaimMissing):
		return "required claim missing"
	case errors.Is(err, jwt.ErrTokenInvalidIssuer):
		return "wrong issuer"
	case errors.Is(err, jwt.ErrTokenInvalidAudience):
		return "wrong audience"
	}
	return "invalid token"
}

// BearerToken extracts exactly one well-formed "Authorization: Bearer <t>".
func BearerToken(h http.Header) (string, error) {
	vals := h.Values("Authorization")
	if len(vals) != 1 {
		return "", fmt.Errorf("%w: need exactly one Authorization header", ErrUnauthenticated)
	}
	v := vals[0]
	if len(v) > MaxBearerBytes+7 {
		return "", fmt.Errorf("%w: oversize header", ErrUnauthenticated)
	}
	scheme, tok, ok := strings.Cut(v, " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") || tok == "" || strings.ContainsAny(tok, " \t") {
		return "", fmt.Errorf("%w: malformed bearer credential", ErrUnauthenticated)
	}
	return tok, nil
}

// WithClaims installs verified claims (used by Require and the gRPC interceptor).
func WithClaims(ctx context.Context, c Claims) context.Context {
	return context.WithValue(ctx, privateContextKey{}, c)
}

// Require runs next ONLY after a valid token with a sufficient role. Missing or
// invalid credentials get 401 + WWW-Authenticate; a valid but insufficient
// role gets 403. The token string is never logged.
func Require(v TokenValidator, requiredRole string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := BearerToken(r.Header)
		var c Claims
		if err == nil {
			c, err = v.Validate(raw, requiredRole)
		}
		if err != nil {
			code, label := http.StatusUnauthorized, "unauthenticated"
			if errors.Is(err, ErrForbidden) {
				code, label = http.StatusForbidden, "forbidden"
			} else {
				w.Header().Set("WWW-Authenticate", `Bearer realm="cw2-api"`)
			}
			log.Printf("auth reject method=%s path=%s status=%d reason=%q", r.Method, r.URL.Path, code, err.Error())
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(code)
			_, _ = fmt.Fprintf(w, "{\"error\":%q}\n", label)
			return
		}
		next.ServeHTTP(w, r.WithContext(WithClaims(r.Context(), c)))
	})
}
