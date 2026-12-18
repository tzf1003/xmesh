package hostbilling

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

func verifySignature(header string, raw []byte, secret string, now int64) bool {
	var timestamp string
	var signatures []string
	for part := range strings.SplitSeq(header, ",") {
		name, value, _ := strings.Cut(strings.TrimSpace(part), "=")
		switch name {
		case "t":
			if timestamp != "" {
				return false
			}
			timestamp = value
		case "v1":
			signatures = append(signatures, value)
		}
	}
	seconds, err := strconv.ParseInt(timestamp, 10, 64)
	if err != nil || seconds < now-300 || seconds > now+300 {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	io.WriteString(mac, timestamp+".")
	mac.Write(raw)
	expected := mac.Sum(nil)
	for _, v := range signatures {
		sig, err := hex.DecodeString(v)
		if err == nil && hmac.Equal(expected, sig) {
			return true
		}
	}
	return false
}

type stripeEvent struct {
	ID   string `json:"id"`
	Type string `json:"type"`
	Live bool   `json:"livemode"`
	Data struct {
		Object struct {
			checkoutSession
			Metadata map[string]string `json:"metadata"`
		} `json:"object"`
	} `json:"data"`
}

func (s *Store) webhook(w http.ResponseWriter, r *http.Request) {
	if s.stripe == nil {
		reject(w, http.StatusServiceUnavailable, "billing_disabled")
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil {
		reject(w, http.StatusBadRequest, "invalid_payload")
		return
	}
	if len(r.Header.Values("Stripe-Signature")) != 1 ||
		!verifySignature(r.Header.Get("Stripe-Signature"), raw, s.stripe.signing, s.now().Unix()) {
		reject(w, http.StatusBadRequest, "invalid_signature")
		return
	}
	var event stripeEvent
	if json.Unmarshal(raw, &event) != nil || !validID(event.ID, "evt_") || event.Type == "" || event.Live != s.stripe.live {
		reject(w, http.StatusBadRequest, "invalid_event")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()
	if err := s.applyEvent(ctx, event); err != nil {
		billingError(w, err)
		return
	}
	respond(w, http.StatusOK, map[string]bool{"received": true})
}

var tenantDigest = regexp.MustCompile(`^[a-f0-9]{64}$`)

func (s *Store) applyEvent(ctx context.Context, event stripeEvent) error {
	obj := event.Data.Object
	var key string
	switch event.Type {
	case "checkout.session.completed", "checkout.session.async_payment_succeeded",
		"checkout.session.expired", "checkout.session.async_payment_failed":
		key = obj.Reference
	case "customer.subscription.created", "customer.subscription.updated", "customer.subscription.deleted",
		"customer.subscription.paused", "customer.subscription.resumed":
		key = obj.Metadata["tenant_id"]
	default:
		return nil
	}
	// Metadata only routes the event. The local customer and pending session or
	// bound subscription must also match, including on cancellation.
	if !tenantDigest.MatchString(key) {
		return nil
	}
	return s.withAccount(ctx, key, func(a *account) error {
		if a.Customer == "" || obj.Customer != a.Customer || slices.Contains(a.Events, event.ID) {
			return nil
		}
		if strings.HasPrefix(event.Type, "checkout.") {
			if !a.Pending || obj.ID != a.Session || !obj.matches(a) {
				return nil
			}
			if event.Type == "checkout.session.completed" || event.Type == "checkout.session.async_payment_succeeded" {
				if obj.Status != "complete" || (obj.Payment != "paid" && obj.Payment != "no_payment_required") || !validID(obj.Subscription, "sub_") {
					return nil
				}
				a.Subscription = obj.Subscription
				if err := s.stripe.refresh(ctx, a); err != nil {
					return err
				}
			}
			a.Pending = false
		} else {
			if a.Subscription == "" || obj.ID != a.Subscription {
				return nil
			}
			if event.Type == "customer.subscription.deleted" {
				a.Subscription, a.Price, a.Until = "", "", 0
			} else if err := s.stripe.refresh(ctx, a); err != nil {
				return err
			}
		}
		// Commit event ID and entitlement together. Older replays remain safe:
		// consumed sessions cannot bind again, updates fetch current state.
		a.Events = append(a.Events, event.ID)
		if len(a.Events) > 64 {
			a.Events = a.Events[len(a.Events)-64:]
		}
		return writeJSON(s.accountPath(key), a)
	})
}

// refresh uses Stripe's current subscription instead of event creation order.
// The initial subscription.created can arrive before checkout.session.completed.
func (c *stripeClient) refresh(ctx context.Context, a *account) error {
	var sub struct {
		ID              string            `json:"id"`
		Customer        string            `json:"customer"`
		Metadata        map[string]string `json:"metadata"`
		Live            bool              `json:"livemode"`
		Status          string            `json:"status"`
		PauseCollection *struct{}         `json:"pause_collection"`
		CancelAt        int64             `json:"cancel_at"`
		Items           struct {
			Data []struct {
				Price struct {
					ID string `json:"id"`
				} `json:"price"`
				End int64 `json:"current_period_end"`
			} `json:"data"`
			HasMore bool `json:"has_more"`
		} `json:"items"`
	}
	if err := c.call(ctx, "subscriptions/"+a.Subscription, nil, "", &sub); err != nil {
		return err
	}
	if sub.ID != a.Subscription || sub.Customer != a.Customer || sub.Metadata["tenant_id"] != a.Tenant || sub.Live != c.live {
		return errStripe
	}
	a.Price, a.Until = "", 0
	switch sub.Status {
	case "canceled", "incomplete_expired":
		a.Subscription = ""
	case "active":
		if sub.PauseCollection == nil && !sub.Items.HasMore && len(sub.Items.Data) == 1 {
			item := sub.Items.Data[0]
			if item.Price.ID == c.price {
				a.Price, a.Until = c.price, item.End
				if sub.CancelAt > 0 {
					a.Until = min(a.Until, sub.CancelAt)
				}
			}
		}
	}
	return nil
}
