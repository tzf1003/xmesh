package hostbilling

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strings"
	"time"
)

// Register derives the tenant exclusively from the server's authenticated session.
// Webhooks use Stripe signatures independently of the browser session.
func (s *Store) Register(mux *http.ServeMux, current func(*http.Request) (tenantID, email string, ok bool)) {
	session := func(w http.ResponseWriter, r *http.Request) {
		id, email, ok := current(r)
		key := tenantKey(id)
		if !ok || key == "" {
			reject(w, http.StatusUnauthorized, "login_required")
			return
		}
		if s.stripe == nil {
			reject(w, http.StatusServiceUnavailable, "billing_disabled")
			return
		}
		origin := strings.TrimSuffix(strings.ToLower(r.Header.Get("Origin")), ":443")
		host := strings.TrimSuffix(strings.ToLower(r.Host), ":443")
		if r.TLS == nil || len(r.Header.Values("Origin")) != 1 || origin != s.stripe.origin || "https://"+host != origin {
			reject(w, http.StatusForbidden, "invalid_origin")
			return
		}
		media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || media != "application/json" {
			reject(w, http.StatusUnsupportedMediaType, "json_required")
			return
		}
		var input map[string]json.RawMessage
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1024))
		if err != nil || r.URL.RawQuery != "" || json.Unmarshal(body, &input) != nil || input == nil || len(input) != 0 {
			reject(w, http.StatusBadRequest, "empty_object_required")
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		var link string
		err = s.withAccount(ctx, key, func(a *account) error {
			var e error
			if r.URL.Path == "/v1/billing/portal" {
				link, e = s.stripe.portal(ctx, a)
			} else {
				link, e = s.checkout(ctx, a, email)
			}
			return e
		})
		if err != nil {
			billingError(w, err)
			return
		}
		respond(w, http.StatusOK, map[string]string{"url": link})
	}
	mux.HandleFunc("POST /v1/billing/checkout", session)
	mux.HandleFunc("POST /v1/billing/portal", session)
	mux.HandleFunc("POST /v1/billing/webhook", s.webhook)
}

func billingError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errConflict):
		reject(w, http.StatusConflict, "billing_unavailable")
	case errors.Is(err, errStripe):
		reject(w, http.StatusBadGateway, "billing_unavailable")
	default:
		reject(w, http.StatusInternalServerError, "storage_unavailable")
	}
}

func reject(w http.ResponseWriter, status int, code string) {
	respond(w, status, map[string]string{"error": code})
}

func respond(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(data)
}
