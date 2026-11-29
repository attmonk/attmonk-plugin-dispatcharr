// Package samehost builds the HTTP client the Xtream and Dispatcharr API
// clients use. The configured server may be on the LAN, so the client does not
// block private addresses (and keeps Go's HTTP_PROXY behaviour), but it only
// follows a redirect that stays on that server. Otherwise a hostile provider
// could answer player_api.php with a redirect to a link-local or private
// address and have the Silo host fetch it.
package samehost

import (
	"errors"
	"net"
	"net/http"
	"net/url"
	"strings"

	sharedhttp "github.com/attmonk/silo-plugins/pkg/livemedia/httpclient"
)

// ErrCrossHostRedirect is returned when a response redirects to another host.
// It carries neither URL.
var ErrCrossHostRedirect = errors.New("redirect to a different host refused")

const maxRedirects = 10

// NewClient returns the shared client with a CheckRedirect that refuses any
// redirect to a host other than the one in baseURL.
func NewClient(baseURL string) *http.Client {
	client := sharedhttp.New()
	configured := normalizeHost(hostOf(baseURL))
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= maxRedirects {
			return errors.New("stopped after too many redirects")
		}
		if configured == "" || normalizeHost(req.URL.Hostname()) != configured {
			return ErrCrossHostRedirect
		}
		return nil
	}
	return client
}

func hostOf(raw string) string {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return ""
	}
	return parsed.Hostname()
}

// normalizeHost compares host names without regard to case, a trailing dot
// or IPv6 brackets.
func normalizeHost(host string) string {
	host = strings.TrimSpace(host)
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.TrimSuffix(strings.Trim(host, "[]"), ".")
	return strings.ToLower(host)
}
