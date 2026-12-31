package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"time"

	"github.com/alan-turing-gmbh/pforte/internal/api"
)

// Client talks to the admin API of a running Pforte.
type Client struct {
	http *http.Client
}

// Dial makes a client for the socket at path.
func Dial(path string) *Client {
	tr := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", path)
		},
	}
	return &Client{http: &http.Client{Transport: tr, Timeout: 30 * time.Second}}
}

// APIError is an answer of the admin API other than 2xx.
type APIError struct {
	Status  int
	Message string
	Fields  map[string]string
}

func (e *APIError) Error() string { return e.Message }

func (c *Client) do(ctx context.Context, method, path string, body, out any) error {
	var r io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return err
		}
		r = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://pforte"+path, r)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("the Pforte does not answer (is `pforte serve` running?): %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		var body api.Error
		e := &APIError{Status: resp.StatusCode, Message: resp.Status}
		if json.NewDecoder(resp.Body).Decode(&body) == nil && body.Error != "" {
			e.Message, e.Fields = body.Error, body.Fields
		}
		return e
	}
	if out == nil {
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// Status reads the status.
func (c *Client) Status(ctx context.Context) (api.Status, error) {
	var st api.Status
	err := c.do(ctx, http.MethodGet, "/v1/status", nil, &st)
	return st, err
}

// Clients lists the clients.
func (c *Client) Clients(ctx context.Context) ([]api.Client, error) {
	var out []api.Client
	err := c.do(ctx, http.MethodGet, "/v1/clients", nil, &out)
	return out, err
}

// CreateClient adds a client; the answer holds its key.
func (c *Client) CreateClient(ctx context.Context, req api.NewClient) (api.ClientWithKey, error) {
	var out api.ClientWithKey
	err := c.do(ctx, http.MethodPost, "/v1/clients", req, &out)
	return out, err
}

// UpdateClient changes a client.
func (c *Client) UpdateClient(ctx context.Context, name string, p api.ClientPatch) (api.Client, error) {
	var out api.Client
	err := c.do(ctx, http.MethodPatch, "/v1/clients/"+url.PathEscape(name), p, &out)
	return out, err
}

// RenewKey gives a client a new key.
func (c *Client) RenewKey(ctx context.Context, name string) (api.ClientWithKey, error) {
	var out api.ClientWithKey
	err := c.do(ctx, http.MethodPost, "/v1/clients/"+url.PathEscape(name)+"/key", nil, &out)
	return out, err
}

// DeleteClient removes a client.
func (c *Client) DeleteClient(ctx context.Context, name string) error {
	return c.do(ctx, http.MethodDelete, "/v1/clients/"+url.PathEscape(name), nil, nil)
}

// Lease asks to hold a model loaded.
func (c *Client) Lease(ctx context.Context, req api.NewLease) (api.Lease, error) {
	var out api.Lease
	err := c.do(ctx, http.MethodPost, "/v1/leases", req, &out)
	return out, err
}

// LeaseState reads a lease and keeps it alive.
func (c *Client) LeaseState(ctx context.Context, id uint64) (api.Lease, error) {
	var out api.Lease
	err := c.do(ctx, http.MethodGet, fmt.Sprintf("/v1/leases/%d", id), nil, &out)
	return out, err
}

// ReleaseLease gives a lease back.
func (c *Client) ReleaseLease(ctx context.Context, id uint64) error {
	return c.do(ctx, http.MethodDelete, fmt.Sprintf("/v1/leases/%d", id), nil, nil)
}

// Unload stops the model unless someone uses it.
func (c *Client) Unload(ctx context.Context) error {
	return c.do(ctx, http.MethodPost, "/v1/unload", nil, nil)
}
