package search

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func New(getenv func(string) string) (*Client, error) {
	switch getenv("SEARCH_ENABLED") {
	case "", "false":
		return nil, nil
	case "true":
	default:
		return nil, errors.New("SEARCH_ENABLED must be true or false")
	}
	if getenv("SEARCH_VECTOR_BACKEND") != "pgvector" {
		return nil, errors.New("SEARCH_VECTOR_BACKEND must be pgvector")
	}
	transport := &http.Transport{DisableCompression: true,
		MaxResponseHeaderBytes: 16 << 10, MaxConnsPerHost: 8, IdleConnTimeout: time.Minute}
	base, err := endpoint(getenv("SEARCH_URL"), transport)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(getenv("SEARCH_TOKEN_FILE"))
	if err != nil {
		return nil, errors.New("cannot open SEARCH_TOKEN_FILE")
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, 4097))
	token := strings.TrimRight(string(b), "\r\n")
	if err != nil || len(b) > 4096 || token == "" || strings.IndexFunc(token, func(r rune) bool { return r < '!' || r > '~' }) >= 0 {
		return nil, errors.New("invalid SEARCH_TOKEN_FILE")
	}
	return newClient(base, token, transport), nil
}

func endpoint(base string, transport *http.Transport) (string, error) {
	u, err := url.Parse(base)
	dial := &net.Dialer{Timeout: 3 * time.Second}
	if err == nil && u.Scheme == "unix" {
		if !filepath.IsAbs(u.Path) || u.Path == "/" || filepath.Clean(u.Path) != u.Path || base != "unix://"+u.Path {
			return "", errors.New("SEARCH_URL must specify an absolute Unix socket path")
		}
		transport.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dial.DialContext(ctx, "unix", u.Path)
		}
		// net/http still requires an origin for the request and Host header.
		return "http://localhost", nil
	}
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil ||
		base != u.Scheme+"://"+u.Host || strings.HasSuffix(u.Host, ":") {
		return "", errors.New("SEARCH_URL must be a Unix socket, HTTPS origin or loopback HTTP origin")
	}
	if port := u.Port(); port != "" {
		if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
			return "", errors.New("invalid SEARCH_URL port")
		}
	}
	if u.Scheme == "http" {
		addr, err := netip.ParseAddr(u.Hostname())
		if !strings.EqualFold(u.Hostname(), "localhost") && (err != nil || !addr.IsLoopback()) {
			return "", errors.New("HTTP SEARCH_URL must use loopback")
		}
		// Check the actual destination after DNS resolution, before connecting.
		dial.Control = func(_, address string, _ syscall.RawConn) error {
			addr, err := netip.ParseAddrPort(address)
			if err != nil || !addr.Addr().IsLoopback() {
				return errUnavailable
			}
			return nil
		}
	}
	transport.DialContext = dial.DialContext
	return base, nil
}
