// Copyright (C) 2026 the uploady authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

package api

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
	"os"
	"syscall"
	"time"
)

// Client talks to the status API of a running service over its unix socket.
type Client struct {
	socket string
	http   *http.Client
}

// ErrNotRunning is returned when no service is listening on the socket.
var ErrNotRunning = errors.New("uploady is not running (or its status socket is disabled)")

// NewClient returns a client for the service listening on socket.
func NewClient(socket string) *Client {
	return &Client{
		socket: socket,
		http: &http.Client{
			Timeout: 30 * time.Second,
			Transport: &http.Transport{
				DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
					var d net.Dialer
					return d.DialContext(ctx, "unix", socket)
				},
			},
		},
	}
}

// Get requests path and decodes the JSON response into out. It returns the
// HTTP status code.
func (c *Client) Get(path string, out any) (int, error) {
	return c.do(http.MethodGet, path, nil, out)
}

// Post sends a request that changes something.
func (c *Client) Post(path string, query url.Values, out any) (int, error) {
	return c.do(http.MethodPost, path, query, out)
}

func (c *Client) do(method, path string, query url.Values, out any) (int, error) {
	if len(query) > 0 {
		path += "?" + query.Encode()
	}
	status, body, err := c.Raw(method, path, nil)
	if err != nil {
		return status, err
	}
	if out != nil {
		if err := json.Unmarshal(body, out); err != nil {
			return status, fmt.Errorf("unexpected response: %w", err)
		}
	}
	return status, nil
}

// Send sends a request with a JSON body made from in (nil for none) and
// decodes the JSON response into out (nil to ignore it).
func (c *Client) Send(method, path string, in, out any) (int, error) {
	var body []byte
	if in != nil {
		var err error
		if body, err = json.Marshal(in); err != nil {
			return 0, err
		}
	}
	status, response, err := c.Raw(method, path, body)
	if err != nil {
		return status, err
	}
	if out != nil {
		if err := json.Unmarshal(response, out); err != nil {
			return status, fmt.Errorf("unexpected response: %w", err)
		}
	}
	return status, nil
}

// Raw sends a request with the given body and returns the status code and
// the body of the response.
func (c *Client) Raw(method, path string, body []byte) (int, []byte, error) {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, "http://uploady"+path, reader)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set(RequestHeader, "1")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ECONNREFUSED) {
			return 0, nil, fmt.Errorf("%w: %s", ErrNotRunning, c.socket)
		}
		return 0, nil, err
	}
	defer resp.Body.Close()
	response, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	return resp.StatusCode, response, err
}
