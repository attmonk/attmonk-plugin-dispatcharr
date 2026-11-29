package app

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/attmonk/attmonk-plugin-dispatcharr/internal/config"
	sharedhttp "github.com/attmonk/silo-plugins/pkg/livemedia/httpclient"
)

// The M3U playlist and XMLTV guide are fetched from URLs an admin typed into
// the connection settings, and a server that answers them may redirect
// anywhere. These fetches therefore use the same dial-guarded client as the
// stream relay: loopback, private, link-local and other non-public addresses
// are refused after DNS resolution, so a redirect or a rebinding hostname
// cannot reach the Silo host's own network.
//
// Like the relay, the admin-configured source servers are exempt, because
// they are usually on the LAN. This plugin has no per-user or tenant
// sources, so no user-supplied URL ever receives that exemption.

type sourceHostsKey struct{}

// URLHosts returns the host name of each non-empty, parseable URL.
func URLHosts(rawURLs ...string) []string {
	var hosts []string
	for _, raw := range rawURLs {
		parsed, err := url.Parse(strings.TrimSpace(raw))
		if err != nil {
			continue
		}
		if host := parsed.Hostname(); host != "" {
			hosts = append(hosts, host)
		}
	}
	return hosts
}

// SourceHosts are the admin-configured source servers whose addresses may be
// private, for the source mode that is active. The stream relay uses the same
// list, so a URL left over from another mode is not exempt. Xtream and
// M3U/XMLTV modes also fetch the XMLTV guide, which is configured the same way.
func SourceHosts(settings config.Settings) []string {
	switch settings.EffectiveSourceMode() {
	case config.SourceModeDirectLogin, config.SourceModeAPIKey:
		return URLHosts(settings.DispatcharrURL)
	case config.SourceModeXtream:
		return URLHosts(settings.XtreamBaseURL, settings.EPGXMLURL)
	case config.SourceModeM3UXMLTV:
		return URLHosts(settings.M3UURL, settings.EPGXMLURL)
	default:
		return nil
	}
}

// withSourceHosts records which hosts a fetch under ctx may reach even when
// they resolve to private addresses. A context without it allows none.
func withSourceHosts(ctx context.Context, settings config.Settings) context.Context {
	return context.WithValue(ctx, sourceHostsKey{}, SourceHosts(settings))
}

func sourceHostsFrom(ctx context.Context) []string {
	hosts, _ := ctx.Value(sourceHostsKey{}).([]string)
	return hosts
}

// NewSourceClient returns the restricted client for fetching a configured
// playlist or guide. It ignores environment proxies, limits redirects and
// checks every connection address at dial time.
func NewSourceClient(timeout time.Duration, allowedHosts ...string) *http.Client {
	client := sharedhttp.NewRestricted(allowedHosts...)
	client.Timeout = timeout
	if transport, ok := client.Transport.(*http.Transport); ok {
		// One client per fetch: don't keep its connections idle afterwards.
		transport.DisableKeepAlives = true
	}
	return client
}

// SourceFetchError strips the request URL from err and replaces network
// failures with a generic message. A refused address is reported without the
// address, and a connection or lookup failure names neither the host nor where
// it resolved, so none of that reaches logs or API responses.
func SourceFetchError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, sharedhttp.ErrBlockedAddress) {
		return fmt.Errorf("request refused: %w", sharedhttp.ErrBlockedAddress)
	}
	var dnsError *net.DNSError
	if errors.As(err, &dnsError) {
		return &genericNetworkError{message: "request failed: host not found", cause: err}
	}
	var opError *net.OpError
	if errors.As(err, &opError) {
		return &genericNetworkError{message: "request failed: connection failed", cause: err}
	}
	return sharedhttp.RedactErrorURL(err)
}

// genericNetworkError prints only its message. It still unwraps to the
// original error so callers can test for timeouts and cancellation; the
// original text is never printed.
type genericNetworkError struct {
	message string
	cause   error
}

func (e *genericNetworkError) Error() string { return e.message }
func (e *genericNetworkError) Unwrap() error { return e.cause }
