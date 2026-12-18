package hostaccount

import (
	"bytes"
	"encoding/json/v2"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

func hostKey(host string) string {
	return strings.TrimSuffix(strings.ToLower(host), ":443")
}

func originHost(origin string) string {
	u, err := url.Parse(origin)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || origin != "https://"+u.Host || strings.HasSuffix(u.Host, ":") {
		return ""
	}
	if port := u.Port(); port != "" {
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil || n == 0 {
			return ""
		}
	}
	return hostKey(u.Host)
}

// Register installs the four console endpoints on a same-origin ServeMux.
// Preserve the public Host when terminating TLS at a reverse proxy.
func (s *Store) Register(mux *http.ServeMux) {
	for _, path := range []string{"/v1/signup", "/v1/login", "/v1/logout", "/v1/me"} {
		mux.HandleFunc(path, s.serve)
	}
}

type credentialsRequest struct {
	Email      string `json:"email"`
	Password   string `json:"password"`
	SignupCode string `json:"signup_code"`
}

func (s *Store) serve(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	method := http.MethodPost
	if r.URL.Path == "/v1/me" {
		method = http.MethodGet
	}
	if r.Method != method {
		w.Header().Set("Allow", method)
		failure(w, http.StatusMethodNotAllowed, "method_not_allowed")
		return
	}
	if hostKey(r.Host) != s.host {
		failure(w, http.StatusMisdirectedRequest, "misdirected_request")
		return
	}
	origins := r.Header.Values("Origin")
	if method == http.MethodPost || len(origins) > 0 {
		if len(origins) != 1 || originHost(origins[0]) != s.host {
			failure(w, http.StatusForbidden, "invalid_origin")
			return
		}
	}
	if method == http.MethodGet {
		a, ok := s.Current(r)
		if !ok {
			failure(w, http.StatusUnauthorized, "unauthenticated")
			return
		}
		respond(w, http.StatusOK, a)
		return
	}
	if r.URL.Path == "/v1/logout" {
		if readJSON(w, r, &struct{}{}) {
			s.logout(w, r)
		}
		return
	}
	signup := r.URL.Path == "/v1/signup"
	count, window := 30, time.Minute
	if signup {
		count, window = 5, time.Hour
	}
	if err := s.limits.take(s.now(), r.URL.Path+":"+peerIP(r.RemoteAddr), count, window); err != nil {
		authFailure(w, err)
		return
	}
	var body credentialsRequest
	if !readJSON(w, r, &body) {
		return
	}
	email := normalizeEmail(body.Email)
	var a Account
	var credentialToAdd *credential
	var err error
	if signup {
		if !s.acceptsCode(body.SignupCode) {
			failure(w, http.StatusForbidden, "invalid_signup_code")
			return
		}
		if email == "" || !validPassword(body.Password) {
			failure(w, http.StatusBadRequest, "invalid_email_or_password")
			return
		}
		credentialToAdd, err = newCredential(r.Context(), body.Password)
		if err != nil {
			authFailure(w, err)
			return
		}
		a = Account{TenantID: credentialToAdd.TenantID, Email: email}
	} else {
		a, err = s.authenticate(r.Context(), email, body.Password)
		if err != nil {
			authFailure(w, err)
			return
		}
	}
	cookie, err := s.issue(r, a, credentialToAdd)
	if err != nil {
		authFailure(w, err)
		return
	}
	http.SetCookie(w, cookie)
	respond(w, http.StatusOK, a)
}

func (s *Store) logout(w http.ResponseWriter, r *http.Request) {
	if key := s.requestKey(r); key != "" {
		d, err := s.snapshot()
		if err != nil {
			authFailure(w, err)
			return
		}
		if _, exists := d.Sessions[key]; exists {
			err = s.update(r.Context(), func(d *state) error {
				delete(d.Sessions, key)
				return nil
			})
			if err != nil {
				authFailure(w, err)
				return
			}
		}
	}
	http.SetCookie(w, sessionCookie("", time.Unix(1, 0).UTC(), -1))
	respond(w, http.StatusOK, map[string]bool{"ok": true})
}

func readJSON(w http.ResponseWriter, r *http.Request, dst any) bool {
	media, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || len(r.Header.Values("Content-Type")) != 1 || media != "application/json" || (params["charset"] != "" && !strings.EqualFold(params["charset"], "utf-8")) {
		failure(w, http.StatusUnsupportedMediaType, "json_required")
		return false
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 8192))
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		failure(w, http.StatusRequestEntityTooLarge, "request_too_large")
		return false
	}
	if err != nil || !bytes.HasPrefix(bytes.TrimSpace(raw), []byte("{")) || json.Unmarshal(raw, dst, json.RejectUnknownMembers(true)) != nil {
		failure(w, http.StatusBadRequest, "invalid_json")
		return false
	}
	return true
}

func authFailure(w http.ResponseWriter, err error) {
	if delay, ok := err.(retryAfter); ok {
		seconds := (time.Duration(delay) + time.Second - 1) / time.Second
		w.Header().Set("Retry-After", strconv.Itoa(max(1, int(seconds))))
		failure(w, http.StatusTooManyRequests, "rate_limited")
		return
	}
	switch err {
	case errInvalidCredentials:
		failure(w, http.StatusUnauthorized, err.Error())
	case errEmailTaken:
		failure(w, http.StatusConflict, err.Error())
	default:
		failure(w, http.StatusInternalServerError, "internal_error")
	}
}

func failure(w http.ResponseWriter, status int, code string) {
	respond(w, status, map[string]string{"error": code})
}

func respond(w http.ResponseWriter, status int, body any) {
	w.WriteHeader(status)
	_ = json.MarshalWrite(w, body)
}
