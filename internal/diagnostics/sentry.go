// Package diagnostics emits a small, closed set of events to an optional Sentry project.
package diagnostics

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"math"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/getsentry/sentry-go"
)

type Reporter struct {
	transport            *sentry.HTTPTransport
	environment, release string
	rate                 float64
	ui                   bool
	workers              *workerReports
}

var label = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_@.+-]{0,63}$`)

// New returns nil when the host has not configured Sentry. Never log parser
// errors here: they can include the complete DSN.
func New(getenv func(string) string) (*Reporter, error) {
	dsn := strings.TrimSpace(getenv("SENTRY_DSN"))
	if dsn == "" {
		return nil, nil
	}
	if !validDSN(dsn) {
		return nil, errors.New("invalid SENTRY_DSN (expected public HTTPS DSN or loopback HTTP)")
	}
	r := &Reporter{environment: getenv("SENTRY_ENVIRONMENT"), release: getenv("SENTRY_RELEASE")}
	if r.environment == "" {
		r.environment = "production"
	}
	if !label.MatchString(r.environment) || r.environment == "None" || r.release != "" && !label.MatchString(r.release) {
		return nil, errors.New("invalid SENTRY_ENVIRONMENT or SENTRY_RELEASE")
	}
	if v := getenv("SENTRY_TRACES_SAMPLE_RATE"); v != "" {
		rate, err := strconv.ParseFloat(v, 64)
		if err != nil || math.IsNaN(rate) || rate < 0 || rate > 1 {
			return nil, errors.New("SENTRY_TRACES_SAMPLE_RATE must be between 0 and 1")
		}
		r.rate = rate
	}
	if v := getenv("SENTRY_UI_ENABLED"); v != "" {
		enabled, err := strconv.ParseBool(v)
		if err != nil {
			return nil, errors.New("invalid SENTRY_UI_ENABLED")
		}
		r.ui = enabled
	}
	if v := getenv("SENTRY_WORKERS_ENABLED"); v != "" {
		enabled, err := strconv.ParseBool(v)
		if err != nil {
			return nil, errors.New("invalid SENTRY_WORKERS_ENABLED")
		}
		if enabled {
			r.workers = &workerReports{last: make(map[string]time.Time)}
		}
	}
	// Use only the SDK's bounded asynchronous envelope transport. No global hub,
	// automatic context, hostname, source snippets, breadcrumbs or integrations.
	r.transport = sentry.NewHTTPTransport()
	r.transport.BufferSize = 64
	r.transport.Configure(sentry.ClientOptions{Dsn: dsn, HTTPClient: &http.Client{
		Transport:     &http.Transport{IdleConnTimeout: 30 * time.Second},
		Timeout:       2 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}})
	return r, nil
}

func validDSN(s string) bool {
	u, err := url.Parse(s)
	if err != nil || u.Hostname() == "" || u.User.Username() == "" || u.RawQuery != "" || u.Fragment != "" {
		return false
	}
	if _, ok := u.User.Password(); ok {
		return false
	}
	if u.Scheme != "https" && !(u.Scheme == "http" && net.ParseIP(u.Hostname()).IsLoopback()) {
		return false
	}
	_, err = sentry.NewDsn(s)
	return err == nil
}

func (r *Reporter) Close() {
	if r != nil {
		r.transport.Flush(2 * time.Second)
		r.transport.Close()
	}
}

func randomID(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func (r *Reporter) send(e *sentry.Event) {
	e.EventID = sentry.EventID(randomID(16))
	e.Sdk = sentry.SdkInfo{Name: "sentry.go", Version: sentry.SDKVersion}
	e.Environment = r.environment
	e.Release = r.release
	e.Timestamp = time.Now()
	r.transport.SendEvent(e)
}
