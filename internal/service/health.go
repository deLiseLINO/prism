package service

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/deLiseLINO/prism/internal/management"
)

const (
	healthPath    = "/api/v1/health"
	healthTimeout = 2 * time.Second
)

func Probe(ctx context.Context, reg Registration) bool {
	if reg.ID == "" || reg.URL == "" {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, healthTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(reg.URL, "/")+healthPath, nil)
	if err != nil {
		return false
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	var body management.HealthResponse
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&body) != nil {
		return false
	}
	return body.Status == "ok" && body.ID == reg.ID
}

// Probe the exact listener, without a proxy, redirects or credentials. A slow
// daemon can still finish starting, and its identity need not match our file.
func foreignHolder(ctx context.Context, addr string) bool {
	ctx, cancel := context.WithTimeout(ctx, healthTimeout)
	defer cancel()
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", addr)
	if err != nil {
		return false
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	req := &http.Request{Method: http.MethodGet, Host: addr, URL: &url.URL{Path: healthPath}, Close: true}
	if err := req.Write(conn); err != nil {
		return false
	}
	resp, err := http.ReadResponse(bufio.NewReader(io.LimitReader(conn, 1<<16)), req)
	if err != nil {
		return ctx.Err() == nil
	}
	defer resp.Body.Close()
	var body management.HealthResponse
	err = json.NewDecoder(resp.Body).Decode(&body)
	return ctx.Err() == nil && (err != nil || body.Status != "ok" || body.ID == "")
}
