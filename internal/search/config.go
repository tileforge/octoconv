package search

import (
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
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
	base := getenv("SEARCH_URL")
	u, err := url.Parse(base)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil ||
		base != u.Scheme+"://"+u.Host || strings.HasSuffix(u.Host, ":") {
		return nil, errors.New("SEARCH_URL must be an HTTP or HTTPS origin")
	}
	if port := u.Port(); port != "" {
		if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
			return nil, errors.New("invalid SEARCH_URL port")
		}
	}
	dial := &net.Dialer{Timeout: 3 * time.Second}
	if u.Scheme == "http" {
		if addr, err := netip.ParseAddr(u.Hostname()); err == nil && !private(addr) {
			return nil, errors.New("HTTP SEARCH_URL must be private")
		}
		// Check the actual destination after DNS resolution, before connecting.
		dial.Control = func(_, address string, _ syscall.RawConn) error {
			addr, err := netip.ParseAddrPort(address)
			if err != nil || !private(addr.Addr()) {
				return errUnavailable
			}
			return nil
		}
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
	return newClient(base, token, &http.Transport{DialContext: dial.DialContext, DisableCompression: true,
		MaxResponseHeaderBytes: 16 << 10, MaxConnsPerHost: 8, IdleConnTimeout: time.Minute}), nil
}

func private(addr netip.Addr) bool {
	addr = addr.Unmap()
	return addr.IsPrivate() || addr.IsLoopback()
}
