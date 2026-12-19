package hostbilling

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/tzf1003/xmesh/internal/filelock"
)

var (
	errStripe   = errors.New("Stripe request failed")
	errConflict = errors.New("billing action unavailable")
	stripeID    = regexp.MustCompile(`^[a-zA-Z0-9_]{1,255}$`)
)

type stripeClient struct {
	secret, signing, price string
	origin                 string
	live                   bool
	http                   *http.Client
}

func newStripe(issuer string) (*stripeClient, error) {
	c := &stripeClient{
		secret:  os.Getenv("XMESH_STRIPE_SECRET_KEY"),
		signing: os.Getenv("XMESH_STRIPE_WEBHOOK_SECRET"),
		price:   os.Getenv("XMESH_STRIPE_PRICE_ID"),
	}
	if c.secret == "" && c.signing == "" && c.price == "" {
		return nil, nil
	}
	if !regexp.MustCompile(`^(sk|rk)_(live|test)_[a-zA-Z0-9_]+$`).MatchString(c.secret) ||
		!validID(c.signing, "whsec_") || !validID(c.price, "price_") {
		return nil, errors.New("invalid or incomplete Stripe configuration")
	}
	c.live = strings.HasPrefix(c.secret[3:], "live_")
	u, err := url.Parse(issuer)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil ||
		strings.TrimSuffix(issuer, "/") != "https://"+u.Host || strings.HasSuffix(u.Host, ":") {
		return nil, errors.New("Stripe requires an HTTPS issuer origin")
	}
	c.origin = "https://" + strings.TrimSuffix(strings.ToLower(u.Host), ":443")
	c.http = &http.Client{
		Timeout:       8 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return c, nil
}

func validID(id, prefix string) bool {
	return strings.HasPrefix(id, prefix) && len(id) > len(prefix) && stripeID.MatchString(id)
}

// call is the sole Stripe transport. Neither API error bodies nor session URLs
// belong in logs, diagnostics or tenant state.
func (c *stripeClient) call(ctx context.Context, path string, form url.Values, idem string, dst any) error {
	method := http.MethodGet
	var body io.Reader
	if form != nil {
		method, body = http.MethodPost, strings.NewReader(form.Encode())
	}
	req, err := http.NewRequestWithContext(ctx, method, "https://api.stripe.com/v1/"+path, body)
	if err != nil {
		return errStripe
	}
	req.SetBasicAuth(c.secret, "")
	req.Header.Set("Stripe-Version", "2026-08-26.dahlia")
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if idem != "" {
		req.Header.Set("Idempotency-Key", idem)
	}
	res, err := c.http.Do(req)
	if err != nil {
		return errStripe
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return errStripe
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, (1<<20)+1))
	if err != nil || len(data) > 1<<20 || json.Unmarshal(data, dst) != nil {
		return errStripe
	}
	return nil
}

// A pending checkout can be resumed. Once consumed, its ID seeds the next
// idempotency key, so a later subscription can use a fresh Checkout Session.
type account struct {
	Tenant       string   `json:"tenant"`
	Customer     string   `json:"customer"`
	Session      string   `json:"session,omitempty"`
	Pending      bool     `json:"pending,omitempty"`
	Subscription string   `json:"subscription,omitempty"`
	Price        string   `json:"price,omitempty"`
	Until        int64    `json:"until,omitempty"`
	Events       []string `json:"events,omitempty"`
}

func (s *Store) accountPath(key string) string {
	mode := "test"
	if s.stripe.live {
		mode = "live"
	}
	return filepath.Join(s.dir, key+"-"+mode+".json")
}

func (s *Store) readAccount(key string) (account, error) {
	var a account
	if err := readJSON(s.accountPath(key), &a); errors.Is(err, os.ErrNotExist) {
		return account{Tenant: key}, nil
	} else if err != nil {
		return account{}, err
	}
	if a.Tenant != key || !validID(a.Customer, "cus_") || (a.Pending && !validID(a.Session, "cs_")) ||
		(a.Subscription != "" && !validID(a.Subscription, "sub_")) {
		return account{}, errors.New("invalid Stripe binding")
	}
	return a, nil
}

// Only payment writers serialize on this lock. Metering reads the last atomic
// publication while Stripe is in flight, even for the same tenant.
func (s *Store) withAccount(ctx context.Context, key string, fn func(*account) error) error {
	lock, err := filelock.Acquire(ctx, s.accountPath(key)+".lock")
	if err != nil {
		return err
	}
	defer lock.Close()
	a, err := s.readAccount(key)
	if err != nil {
		return err
	}
	return fn(&a)
}

type checkoutSession struct {
	ID           string `json:"id"`
	URL          string `json:"url"`
	Customer     string `json:"customer"`
	Reference    string `json:"client_reference_id"`
	Subscription string `json:"subscription"`
	Mode         string `json:"mode"`
	Status       string `json:"status"`
	Payment      string `json:"payment_status"`
}

func (cs checkoutSession) matches(a *account) bool {
	return cs.Customer == a.Customer && cs.Reference == a.Tenant && cs.Mode == "subscription"
}

func hostedURL(raw, host string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.User == nil && u.Host == host && u.Path != ""
}

func (s *Store) checkout(ctx context.Context, a *account, email string) (string, error) {
	c := s.stripe
	if a.Subscription != "" || s.unlimited[a.Tenant] {
		return "", errConflict
	}
	if a.Customer == "" {
		form := url.Values{"metadata[tenant_id]": {a.Tenant}}
		if email != "" {
			form.Set("email", email)
		}
		var customer struct {
			ID       string            `json:"id"`
			Metadata map[string]string `json:"metadata"`
		}
		idem := fmt.Sprintf("xmesh-customer-%x", sha256.Sum256([]byte(c.origin+"/"+a.Tenant)))
		if err := c.call(ctx, "customers", form, idem, &customer); err != nil {
			return "", err
		}
		if !validID(customer.ID, "cus_") || customer.Metadata["tenant_id"] != a.Tenant {
			return "", errStripe
		}
		a.Customer = customer.ID
		if err := writeJSON(s.accountPath(a.Tenant), a); err != nil {
			return "", err
		}
	}
	if a.Pending {
		var cs checkoutSession
		if err := c.call(ctx, "checkout/sessions/"+a.Session, nil, "", &cs); err != nil {
			return "", err
		}
		if cs.ID != a.Session || !cs.matches(a) {
			return "", errStripe
		}
		if cs.Status == "open" && hostedURL(cs.URL, "checkout.stripe.com") {
			return cs.URL, nil
		}
		if cs.Status != "expired" {
			return "", errConflict
		}
	}
	form := url.Values{
		"mode":                                   {"subscription"},
		"customer":                               {a.Customer},
		"client_reference_id":                    {a.Tenant},
		"subscription_data[metadata][tenant_id]": {a.Tenant},
		"line_items[0][price]":                   {c.price},
		"line_items[0][quantity]":                {"1"},
		"success_url":                            {c.origin + "/"},
		"cancel_url":                             {c.origin + "/"},
	}
	var cs checkoutSession
	idem := fmt.Sprintf("xmesh-checkout-%x", sha256.Sum256([]byte(a.Customer+"/"+c.price+"/"+a.Session)))
	if err := c.call(ctx, "checkout/sessions", form, idem, &cs); err != nil {
		return "", err
	}
	if !validID(cs.ID, "cs_") || !cs.matches(a) || cs.Status != "open" || !hostedURL(cs.URL, "checkout.stripe.com") {
		return "", errStripe
	}
	a.Session, a.Pending = cs.ID, true
	return cs.URL, writeJSON(s.accountPath(a.Tenant), a)
}

func (c *stripeClient) portal(ctx context.Context, a *account) (string, error) {
	if a.Customer == "" {
		return "", errConflict
	}
	form := url.Values{"customer": {a.Customer}, "return_url": {c.origin + "/"}}
	var portal struct {
		Customer string `json:"customer"`
		URL      string `json:"url"`
	}
	if err := c.call(ctx, "billing_portal/sessions", form, "", &portal); err != nil {
		return "", err
	}
	if portal.Customer != a.Customer || !hostedURL(portal.URL, "billing.stripe.com") {
		return "", errStripe
	}
	return portal.URL, nil
}
