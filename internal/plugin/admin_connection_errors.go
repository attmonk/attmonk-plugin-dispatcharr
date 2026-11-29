package plugin

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
	"github.com/attmonk/attmonk-plugin-dispatcharr/internal/config"
	"github.com/attmonk/attmonk-plugin-dispatcharr/internal/upstream/dispatcharr"
	"github.com/attmonk/attmonk-plugin-dispatcharr/internal/upstream/httpstatus"
)

// adminConnectionError is the JSON body of a failed admin-connection save or
// test. Code and Field are stable and meant for the browser; Error is a fixed
// sentence chosen here, never the upstream's own text, so it cannot carry a
// secret, a URL, or something the upstream echoed back.
type adminConnectionError struct {
	Error string `json:"error"`
	Code  string `json:"code"`
	// Field is the form field the message belongs to (sourceMode, baseUrl,
	// username, password, apiKey, m3uUrl, epgXmlUrl). Fields lists every field
	// to mark invalid when one failure concerns several, such as a rejected
	// username and password pair; Field is then the one that shows the message.
	Field  string   `json:"field,omitempty"`
	Fields []string `json:"fields,omitempty"`
	// RetryAfter is whole seconds, 1..3600, taken from the upstream's
	// Retry-After header. Present only on a rate_limited failure that had one.
	RetryAfter int `json:"retryAfter,omitempty"`
}

// Failure codes. The browser matches on these, so keep them stable.
const (
	adminCodeInvalidPayload      = "invalid_payload"
	adminCodeFieldRequired       = "field_required"
	adminCodeURLInvalid          = "url_invalid"
	adminCodeInvalidCreds        = "invalid_credentials"
	adminCodeRateLimited         = "rate_limited"
	adminCodeNotFound            = "url_not_found"
	adminCodeNotDispatcharr      = "not_dispatcharr"
	adminCodeTimeout             = "timeout"
	adminCodeUnreachable         = "unreachable"
	adminCodeUpstreamError       = "upstream_error"
	adminCodeTestFailed          = "test_failed"
	adminCodeTestUnavailable     = "test_unavailable"
	adminCodeStorageMissing      = "storage_unavailable"
	adminCodeSaveFailed          = "save_failed"
	adminCodeSettingsUnavailable = "settings_unavailable"
)

var adminFieldRequiredMessages = map[string]string{
	config.FieldSourceMode: "Choose a login type.",
	config.FieldBaseURL:    "Enter the server URL.",
	config.FieldUsername:   "Enter the username.",
	config.FieldPassword:   "Enter the password.",
	config.FieldAPIKey:     "Enter the admin API key.",
	config.FieldM3UURL:     "Enter the M3U playlist URL.",
	config.FieldEPGXMLURL:  "Enter the XMLTV guide URL.",
}

var adminFieldURLMessages = map[string]string{
	config.FieldBaseURL:   "Enter a full server address starting with http:// or https://.",
	config.FieldM3UURL:    "Enter a full playlist address starting with http:// or https://.",
	config.FieldEPGXMLURL: "Enter a full guide address starting with http:// or https://.",
}

func (s *HTTPRoutesServer) respondAdminConnectionError(status int, body adminConnectionError) (*pluginv1.HandleHTTPResponse, error) {
	response, err := s.respondJSON(status, body)
	if err != nil {
		return nil, err
	}
	if body.RetryAfter > 0 {
		response.Headers["retry-after"] = strconv.Itoa(body.RetryAfter)
	}
	return response, nil
}

func simpleAdminError(code, message string) adminConnectionError {
	return adminConnectionError{Error: message, Code: code}
}

// classifyAdminValidationError maps a config validation failure to the field it
// is about.
func classifyAdminValidationError(err error) adminConnectionError {
	field := config.FieldOf(err)
	message, ok := adminFieldRequiredMessages[field]
	if !ok {
		return adminConnectionError{Error: "Check the connection details.", Code: adminCodeFieldRequired}
	}
	return adminConnectionError{Error: message, Code: adminCodeFieldRequired, Field: field}
}

// validateAdminConnectionURLs checks that every address the chosen source mode
// uses is an absolute http(s) URL. It reports the first bad one.
func validateAdminConnectionURLs(connection config.ConnectionSettings) (adminConnectionError, bool) {
	check := func(field, value string) (adminConnectionError, bool) {
		if strings.TrimSpace(value) == "" || validHTTPURL(value) {
			return adminConnectionError{}, false
		}
		return adminConnectionError{Error: adminFieldURLMessages[field], Code: adminCodeURLInvalid, Field: field}, true
	}
	switch connection.SourceMode {
	case config.SourceModeXtream:
		return check(config.FieldBaseURL, connection.XtreamBaseURL)
	case config.SourceModeM3UXMLTV:
		if body, bad := check(config.FieldM3UURL, connection.M3UURL); bad {
			return body, true
		}
		return check(config.FieldEPGXMLURL, connection.EPGXMLURL)
	default:
		return check(config.FieldBaseURL, connection.DispatcharrURL)
	}
}

func validHTTPURL(value string) bool {
	parsed, err := url.Parse(strings.TrimSpace(value))
	if err != nil || parsed.Hostname() == "" {
		return false
	}
	return parsed.Scheme == "http" || parsed.Scheme == "https"
}

// connectionFieldError tags a probe failure with the form field it came from,
// for source modes that probe more than one address.
type connectionFieldError struct {
	field string
	err   error
}

func (e *connectionFieldError) Error() string { return e.err.Error() }
func (e *connectionFieldError) Unwrap() error { return e.err }

// classifyConnectionTestError turns a failed probe into an HTTP status and a
// safe, field-tagged body. It never copies err's text.
func classifyConnectionTestError(mode config.SourceMode, err error) (int, adminConnectionError) {
	var tagged *connectionFieldError
	taggedField := ""
	if errors.As(err, &tagged) {
		taggedField = tagged.field
	}
	addressField := config.FieldBaseURL
	if taggedField != "" {
		addressField = taggedField
	}

	if statusErr, ok := httpstatus.As(err); ok {
		switch {
		case statusErr.Status == http.StatusTooManyRequests:
			body := adminConnectionError{Error: "Dispatcharr is rate-limiting this request.", Code: adminCodeRateLimited}
			body.RetryAfter = retryAfterSeconds(statusErr.RetryAfter)
			return http.StatusTooManyRequests, body
		case statusErr.Status == http.StatusUnauthorized || statusErr.Status == http.StatusForbidden:
			return http.StatusBadGateway, credentialsRejected(mode, taggedField)
		case statusErr.Status == http.StatusNotFound:
			return http.StatusBadGateway, adminConnectionError{Error: "Nothing answered at that address. Check the server URL.", Code: adminCodeNotFound, Field: addressField}
		case statusErr.Status >= 500:
			return http.StatusBadGateway, adminConnectionError{Error: "The server answered with an error (HTTP " + strconv.Itoa(statusErr.Status) + "). Try again shortly.", Code: adminCodeUpstreamError}
		default:
			return http.StatusBadGateway, adminConnectionError{Error: "The server refused the request (HTTP " + strconv.Itoa(statusErr.Status) + ").", Code: adminCodeTestFailed}
		}
	}
	if dispatcharr.IsUnexpectedHTML(err) {
		return http.StatusBadGateway, adminConnectionError{Error: "That address returned a web page instead of API data. Check the server URL.", Code: adminCodeNotDispatcharr, Field: addressField}
	}
	var netErr net.Error
	if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout()) {
		return http.StatusBadGateway, adminConnectionError{Error: "The server didn't answer in time. Check the server URL and that it is reachable.", Code: adminCodeTimeout, Field: addressField}
	}
	var urlErr *url.Error
	if errors.As(err, &urlErr) || errors.As(err, &netErr) {
		return http.StatusBadGateway, adminConnectionError{Error: "Can't reach that server. Check the server URL and that it is reachable.", Code: adminCodeUnreachable, Field: addressField}
	}
	return http.StatusBadGateway, adminConnectionError{Error: "The connection test failed.", Code: adminCodeTestFailed}
}

func credentialsRejected(mode config.SourceMode, taggedField string) adminConnectionError {
	switch {
	case taggedField != "":
		return adminConnectionError{Error: "The address was rejected. Check the link for a stale token.", Code: adminCodeInvalidCreds, Field: taggedField}
	case mode == config.SourceModeAPIKey:
		return adminConnectionError{Error: "Dispatcharr rejected this API key.", Code: adminCodeInvalidCreds, Field: config.FieldAPIKey}
	default:
		return adminConnectionError{Error: "The username or password was rejected.", Code: adminCodeInvalidCreds, Field: config.FieldPassword, Fields: []string{config.FieldUsername, config.FieldPassword}}
	}
}

// retryAfterSeconds rounds up to whole seconds and keeps the value in 1..3600,
// or returns 0 when the upstream gave none.
func retryAfterSeconds(wait time.Duration) int {
	if wait <= 0 {
		return 0
	}
	seconds := int((wait + time.Second - 1) / time.Second)
	if seconds < 1 {
		return 1
	}
	if limit := int(httpstatus.MaxRetryAfter / time.Second); seconds > limit {
		return limit
	}
	return seconds
}
