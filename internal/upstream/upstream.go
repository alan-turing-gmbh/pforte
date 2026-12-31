// Package upstream makes HTTP clients for model servers, on TCP or on a
// Unix socket (unix:///path/server.sock).
package upstream

import (
	"context"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Client reaches one model server.
type Client struct {
	// Base is the URL the paths are appended to.
	Base string
	HTTP *http.Client
}

// New makes a client for an upstream URL. headerTimeout limits the wait
// for the first byte of an answer (0: none).
func New(upstream string, headerTimeout time.Duration) (*Client, error) {
	u, err := url.Parse(upstream)
	if err != nil {
		return nil, err
	}
	tr := &http.Transport{
		Proxy:                 nil,
		MaxIdleConns:          32,
		MaxIdleConnsPerHost:   32,
		IdleConnTimeout:       90 * time.Second,
		ResponseHeaderTimeout: headerTimeout,
		// pass the bodies on as they come
		DisableCompression: true,
	}
	base := strings.TrimRight(upstream, "/")
	if u.Scheme == "unix" {
		socket := u.Path
		tr.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", socket)
		}
		base = "http://model-server"
	} else {
		tr.DialContext = (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext
	}
	return &Client{Base: base, HTTP: &http.Client{Transport: tr}}, nil
}

// URL is the base URL with a path.
func (c *Client) URL(path string) string { return c.Base + path }
