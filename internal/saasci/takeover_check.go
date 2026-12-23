package saasci

import (
	"context"
	"errors"
	"net/http"
	"runtime"
)

var (
	errSourceUnauthorized  = errors.New("GitHub authentication failed")
	errSourceForbidden     = errors.New("GitHub runner access denied")
	errRegistrationMissing = errors.New("GitHub runner registration not found")
	errRunnerMismatch      = errors.New("GitHub runner identity changed")
	errProviderLimited     = errors.New("GitHub request limit reached")
)

// A private repository and a removed runner can both return 404. Only a
// successful read of that same repository's runner collection distinguishes
// them. Keep the diagnostic scoped to the selected credential and origin.
func (f *fleet) runnerAccessError(ctx context.Context, in request, ext external, err error) error {
	var denied *providerRejection
	if !errors.As(err, &denied) {
		return err
	}
	if denied.status == http.StatusNotFound {
		var page struct {
			Count   *int                 `json:"total_count"`
			Runners []struct{ ID int64 } `json:"runners"`
		}
		err = f.api(ctx, in.Source, http.MethodGet, "/repos/"+ext.Repo+"/actions/runners?per_page=1", nil, &page)
		if err == nil {
			if page.Count == nil || *page.Count < 0 || page.Runners == nil || len(page.Runners) != min(*page.Count, 1) {
				return ErrUnavailable
			}
			if len(page.Runners) == 1 && (page.Runners[0].ID <= 0 || page.Runners[0].ID == ext.agentID) {
				return ErrUnavailable
			}
			return errRegistrationMissing
		}
		if !errors.As(err, &denied) {
			return err
		}
	}
	if denied.limited {
		return errProviderLimited
	}
	switch denied.status {
	case http.StatusUnauthorized:
		return errSourceUnauthorized
	case http.StatusForbidden, http.StatusNotFound:
		return errSourceForbidden
	default:
		return ErrUnavailable
	}
}

func (f *fleet) takeoverCandidate(ctx context.Context, in request) (external, string) {
	ext, ok := f.findContext(ctx, in.ID)
	if ctx.Err() != nil {
		return external{}, ciCode(ctx.Err())
	}
	if !ok {
		return external{}, "ci_runner_unverified"
	}
	if !matches(ext, in) {
		return external{}, "ci_source_mismatch"
	}
	return ext, ""
}

// Preview uses the locally discovered identity. It never claims a lease,
// starts a listener, requests a registration token or changes a service.
// Admission repeats these checks because either end can change before submit.
func (f *fleet) checkTakeover(ctx context.Context, in request) string {
	if f.items[in.ID] != nil {
		return "ci_takeover_pending"
	}
	ext, code := f.takeoverCandidate(ctx, in)
	if code != "" {
		return code
	}
	public := takeoverRequest(in, ext)
	public.Source.Secret = ""
	if code := f.checkCapacity(public); code != "" {
		return code
	}
	if f.classic != nil {
		if _, err := f.classic.probe(ctx, ext, 0); err != nil {
			return ciCode(err)
		}
	}
	remote, err := f.externalActivity(ctx, in, ext)
	if err != nil {
		return ciCode(err)
	}
	if remote.Busy {
		return "ci_busy"
	}
	var old handoff
	if ext.service || runtime.GOOS == "darwin" {
		old, err = f.service(ctx, ext, "")
		if err != nil {
			return ciCode(err)
		}
	}
	if f.classic == nil {
		active, err := f.running(ctx, ext.dir, old.stop != nil)
		if err != nil {
			return "ci_runner_unverified"
		}
		if active {
			return "ci_busy"
		}
	}
	if old.stop == nil && remote.Status != "offline" || old.state == "standalone" && remote.Status != "online" {
		return "ci_runner_unverified"
	}
	return ciCode(ctx.Err())
}
