package saasupdate

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

const testFeed = "https://github.com/tzf1003/xmesh/releases.atom"

func releaseEntry(tag string) string {
	return fmt.Sprintf(`<entry><id>tag:github.com,2008:Repository/1420272171/%[1]s</id><link rel="alternate" href="https://github.com/tzf1003/xmesh/releases/tag/%[1]s"/></entry>`, tag)
}

func atom(entries string) string {
	return `<feed xmlns="http://www.w3.org/2005/Atom">` + entries + "</feed>"
}

func discoveryResponse(code int, body string) *http.Response {
	return &http.Response{StatusCode: code, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}
}

func TestRateLimitedDiscovery(t *testing.T) {
	key, sign := publisher(t)
	raw := metadata(t)
	sig := sign(raw, namespace)
	for _, tc := range []struct {
		name     string
		status   int
		header   string
		value    string
		body     string
		fallback bool
	}{
		{"primary", 403, "X-RateLimit-Remaining", "0", "", true},
		{"secondary header", 403, "Retry-After", "60", "", true},
		{"secondary body", 403, "", "", `{"message":"You have exceeded a secondary rate limit."}`, true},
		{"throttled", 429, "", "", "", true},
		{"access denied", 403, "", "", `{"message":"Resource not accessible by integration"}`, false},
		{"ordinary error", 502, "", "", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, err := newSource("", githubRoot)
			if err != nil {
				t.Fatal(err)
			}
			var calls int
			s.http.Transport = roundTrip(func(req *http.Request) (*http.Response, error) {
				calls++
				switch u := req.URL.String(); u {
				case githubAPI + "?per_page=100&page=1":
					if calls != 1 {
						t.Fatal("retried the rate-limited API")
					}
					res := discoveryResponse(tc.status, tc.body)
					if tc.header != "" {
						res.Header.Set(tc.header, tc.value)
					}
					return res, nil
				case testFeed:
					return discoveryResponse(200, atom(releaseEntry("v99.0.0")+releaseEntry("saas-"+release))), nil
				case githubRoot + "/saas-" + release + "/" + manifestFile:
					return discoveryResponse(200, string(raw)), nil
				case githubRoot + "/saas-" + release + "/" + manifestFile + ".sig":
					return discoveryResponse(200, string(sig)), nil
				default:
					t.Fatalf("unexpected source %s", u)
					return nil, nil
				}
			})
			m, err := s.resolve(t.Context(), "", key)
			if tc.fallback {
				if err != nil || m.Version != release || calls != 4 {
					t.Fatal(m.Version, calls, err)
				}
			} else if err == nil || calls != 1 {
				t.Fatal(calls, err)
			}
		})
	}
}

func TestFeedOnlyProvidesVersionHints(t *testing.T) {
	entry := releaseEntry("saas-" + release)
	second := releaseEntry("saas-v0.1.0-saas.10")
	for _, tc := range []struct{ name, xml, want string }{
		{"numeric selection", atom(entry + second + releaseEntry("saas-v0.1.0-saas.2")), "v0.1.0-saas.10"},
		{"foreign link", atom(strings.Replace(entry, "tzf1003/xmesh", "other/project", 1)), ""},
		{"unrelated content", atom("<entry><content>" + second + "</content></entry>"), ""},
		{"wrong tag", atom(strings.Replace(entry, release, "v0.1.0-saas.2", 1)), ""},
		{"invalid version", atom(releaseEntry("saas-" + release + "?other")), ""},
		{"wrong namespace", "<feed>" + entry + "</feed>", ""},
		{"partial XML", atom(entry + "<entry>"), ""},
		{"large feed", atom(entry + strings.Repeat(" ", (2<<20))), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := newSource("", githubRoot)
			s.http.Transport = roundTrip(func(req *http.Request) (*http.Response, error) {
				if req.URL.String() == testFeed {
					return discoveryResponse(200, tc.xml), nil
				}
				return discoveryResponse(429, ""), nil
			})
			v, err := s.newest(t.Context())
			if v != tc.want || (err == nil) != (tc.want != "") {
				t.Fatal(v, err)
			}
		})
	}
}

func TestFeedCannotReplaceSignature(t *testing.T) {
	key, sign := publisher(t)
	data := metadata(t)
	s, _ := newSource("", githubRoot)
	s.http.Transport = roundTrip(func(req *http.Request) (*http.Response, error) {
		switch req.URL.String() {
		case githubAPI + "?per_page=100&page=1":
			return discoveryResponse(429, ""), nil
		case testFeed:
			return discoveryResponse(200, atom(releaseEntry("saas-"+release))), nil
		case githubRoot + "/saas-" + release + "/" + manifestFile:
			return discoveryResponse(200, string(data)), nil
		case githubRoot + "/saas-" + release + "/" + manifestFile + ".sig":
			return discoveryResponse(200, string(sign(bytes.TrimSuffix(data, []byte("}")), namespace))), nil
		default:
			t.Fatal("unexpected request")
			return nil, nil
		}
	})
	if _, err := s.resolve(t.Context(), "", key); !errors.Is(err, errSignature) {
		t.Fatal(err)
	}
}

func TestLimitOnLaterPageKeepsNewerVersion(t *testing.T) {
	s, _ := newSource("", githubRoot)
	s.http.Transport = roundTrip(func(req *http.Request) (*http.Response, error) {
		switch req.URL.String() {
		case githubAPI + "?per_page=100&page=1":
			page := `[` + strings.Repeat(`{},`, 99) + `{"tag_name":"saas-v0.1.0-saas.10","prerelease":true}]`
			return discoveryResponse(200, page), nil
		case githubAPI + "?per_page=100&page=2":
			return discoveryResponse(429, ""), nil
		case testFeed:
			return discoveryResponse(200, atom(releaseEntry("saas-"+release))), nil
		default:
			t.Fatal("unexpected request")
			return nil, nil
		}
	})
	if v, err := s.newest(t.Context()); err != nil || v != "v0.1.0-saas.10" {
		t.Fatal(v, err)
	}
}
