package view

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
)

// Client reads the server through the filter's socket. It is the only way
// Beacon looks at Docker.
type Client struct {
	http *http.Client
}

// NewClient returns a client for the filter listening at socket.
func NewClient(socket string) *Client {
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", socket)
		},
	}
	return &Client{http: &http.Client{Transport: transport}}
}

func (c *Client) do(ctx context.Context, method, path string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, "http://filter"+path, nil)
	if err != nil {
		return nil, err
	}
	return c.http.Do(req)
}

// Containers lists every container on the server, stopped ones included.
func (c *Client) Containers(ctx context.Context) ([]Container, error) {
	resp, err := c.do(ctx, http.MethodGet, "/containers")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("the filter answered %d to /containers", resp.StatusCode)
	}
	var containers []Container
	if err := json.NewDecoder(resp.Body).Decode(&containers); err != nil {
		return nil, fmt.Errorf("reading the container list: %w", err)
	}
	return containers, nil
}

// Stream is an open event stream. Close it when done.
type Stream struct {
	body io.ReadCloser
	dec  *json.Decoder
}

// Events opens the event stream. With since above zero, events Docker still
// remembers from that second on are sent first. Docker remembers very few, so
// a caller that was away must compare the container list as well.
func (c *Client) Events(ctx context.Context, since int64) (*Stream, error) {
	path := "/events"
	if since > 0 {
		path += "?since=" + strconv.FormatInt(since, 10)
	}
	resp, err := c.do(ctx, http.MethodGet, path)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, fmt.Errorf("the filter answered %d to /events", resp.StatusCode)
	}
	return &Stream{body: resp.Body, dec: json.NewDecoder(resp.Body)}, nil
}

// Next waits for the next event. It returns an error when the stream ends.
func (s *Stream) Next() (Event, error) {
	var e Event
	err := s.dec.Decode(&e)
	return e, err
}

// Close ends the stream.
func (s *Stream) Close() error { return s.body.Close() }

// Answer is how whatever listens on the socket answered one request.
type Answer struct {
	Status int
	// Server is the Server header: ServerName when the filter answered.
	Server string
}

// Ask sends one request and reports how it was answered. It is for checking
// what is on the other end of the socket, not for reading the server.
func (c *Client) Ask(ctx context.Context, method, path string) (Answer, error) {
	resp, err := c.do(ctx, method, path)
	if err != nil {
		return Answer{}, err
	}
	defer resp.Body.Close()
	return Answer{Status: resp.StatusCode, Server: resp.Header.Get("Server")}, nil
}
