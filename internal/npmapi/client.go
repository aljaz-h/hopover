// Package npmapi is a minimal client for the Nginx Proxy Manager admin API.
// It only talks to a loopback address, keeps the token in memory, and never
// puts a response body into an error (bodies can echo secrets).
package npmapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Kinds of NPM objects and their API paths.
var paths = map[string]string{
	"proxy-host":       "/api/nginx/proxy-hosts",
	"redirection-host": "/api/nginx/redirection-hosts",
	"stream":           "/api/nginx/streams",
}

// Kinds lists the supported object kinds in a stable order.
var Kinds = []string{"proxy-host", "redirection-host", "stream"}

type Client struct {
	base  string
	hc    *http.Client
	token string
}

// New checks that base points at this machine and returns a client.
func New(base string, hc *http.Client) (*Client, error) {
	u, err := url.Parse(base)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("--npm-url must look like http://127.0.0.1:81")
	}
	h := u.Hostname()
	ip := net.ParseIP(h)
	if !(h == "localhost" || (ip != nil && ip.IsLoopback())) {
		return nil, fmt.Errorf("--npm-url must be a loopback address: the admin login is never sent over the network (use an SSH tunnel)")
	}
	if u.User != nil {
		return nil, errors.New("--npm-url must not contain credentials")
	}
	if hc == nil {
		hc = &http.Client{Timeout: 20 * time.Second}
	}
	// Never follow redirects: they could leave the loopback address.
	c := *hc
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &Client{base: strings.TrimRight(u.String(), "/"), hc: &c}, nil
}

func (c *Client) do(method, path string, body any, out any) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, rd)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return fmt.Errorf("Nginx Proxy Manager is not reachable at %s", c.base)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
		return fmt.Errorf("%s %s: HTTP %d", method, path, resp.StatusCode)
	}
	if out == nil {
		io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
		return nil
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 32<<20)).Decode(out)
}

// Login obtains a token. The password is not kept.
func (c *Client) Login(email, password string) error {
	var r struct {
		Token string `json:"token"`
	}
	if err := c.do("POST", "/api/tokens", map[string]string{"identity": email, "secret": password}, &r); err != nil {
		return errors.New("login to Nginx Proxy Manager failed (check the credentials)")
	}
	if r.Token == "" {
		return errors.New("login to Nginx Proxy Manager returned no token")
	}
	c.token = r.Token
	return nil
}

func path(kind string) (string, error) {
	p, ok := paths[kind]
	if !ok {
		return "", fmt.Errorf("unknown kind %q", kind)
	}
	return p, nil
}

// List returns every object of a kind as generic maps, so no field is lost.
func (c *Client) List(kind string) ([]map[string]any, error) {
	p, err := path(kind)
	if err != nil {
		return nil, err
	}
	var out []map[string]any
	return out, c.do("GET", p, nil, &out)
}

// Get returns one object.
func (c *Client) Get(kind string, id int) (map[string]any, error) {
	p, err := path(kind)
	if err != nil {
		return nil, err
	}
	var out map[string]any
	return out, c.do("GET", fmt.Sprintf("%s/%d", p, id), nil, &out)
}

// Patch changes only the given fields of one object.
func (c *Client) Patch(kind string, id int, fields map[string]any) error {
	p, err := path(kind)
	if err != nil {
		return err
	}
	return c.do("PUT", fmt.Sprintf("%s/%d", p, id), fields, nil)
}
