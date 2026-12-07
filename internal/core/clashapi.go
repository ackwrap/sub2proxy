package core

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
	"strconv"
	"strings"
	"time"

	"github.com/gorilla/websocket"

	"sub2proxy/internal/model"
)

const (
	defaultClashDelayTimeoutMS = 5000
	maxClashDelayTimeoutMS     = 30000 // sing-box parses timeout as int16 (max 32767)
)

// ClashClient communicates with sing-box's Clash API HTTP & WebSocket endpoints.
type ClashClient struct {
	addr       string
	secret     string
	httpClient *http.Client
}

// NewClashClient creates a Clash API client for addr (e.g. "127.0.0.1:9090") with optional Bearer secret.
func NewClashClient(addr, secret string) *ClashClient {
	return &ClashClient{
		addr:   strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(addr), "http://"), "https://"),
		secret: secret,
		httpClient: &http.Client{
			Timeout: 15 * time.Second,
		},
	}
}

func (c *ClashClient) Addr() string   { return c.addr }
func (c *ClashClient) Secret() string { return c.secret }

func (c *ClashClient) baseURL() string {
	return "http://" + c.addr
}

func (c *ClashClient) newRequest(ctx context.Context, method, path string, body io.Reader) (*http.Request, error) {
	if c.addr == "" {
		return nil, errors.New("clash api address is empty")
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL()+path, body)
	if err != nil {
		return nil, err
	}
	if c.secret != "" {
		req.Header.Set("Authorization", "Bearer "+c.secret)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return req, nil
}

// Version queries GET /version on the Clash API.
func (c *ClashClient) Version(ctx context.Context) (string, error) {
	req, err := c.newRequest(ctx, http.MethodGet, "/version", nil)
	if err != nil {
		return "", err
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", readClashHTTPError(resp)
	}
	var payload struct {
		Version string `json:"version"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return "", fmt.Errorf("decode clash version: %w", err)
	}
	return payload.Version, nil
}

// SelectProxy switches the selected outbound of a selector group via PUT /proxies/{groupTag}.
func (c *ClashClient) SelectProxy(ctx context.Context, groupTag, outboundTag string) error {
	body, err := json.Marshal(map[string]string{"name": outboundTag})
	if err != nil {
		return err
	}
	path := "/proxies/" + url.PathEscape(groupTag)
	req, err := c.newRequest(ctx, http.MethodPut, path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return readClashHTTPError(resp)
	}
	return nil
}

// DelayTest runs a real-proxy URL delay test via GET /proxies/{tag}/delay?url=...&timeout=...
func (c *ClashClient) DelayTest(ctx context.Context, outboundTag, testURL string, timeoutMS int) (int, error) {
	if strings.TrimSpace(testURL) == "" {
		testURL = defaultProbeTestURL
	}
	if timeoutMS <= 0 {
		timeoutMS = defaultClashDelayTimeoutMS
	}
	if timeoutMS > maxClashDelayTimeoutMS {
		timeoutMS = maxClashDelayTimeoutMS
	}

	q := url.Values{}
	q.Set("url", testURL)
	q.Set("timeout", strconv.Itoa(timeoutMS))
	path := "/proxies/" + url.PathEscape(outboundTag) + "/delay?" + q.Encode()

	req, err := c.newRequest(ctx, http.MethodGet, path, nil)
	if err != nil {
		return 0, err
	}

	// Ensure the HTTP client allows at least timeoutMS + grace period.
	client := c.httpClient
	minHTTPTimeout := time.Duration(timeoutMS)*time.Millisecond + 5*time.Second
	if client.Timeout > 0 && client.Timeout < minHTTPTimeout {
		client = &http.Client{Timeout: minHTTPTimeout}
	}

	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return 0, readClashHTTPError(resp)
	}
	var payload struct {
		Delay int `json:"delay"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return 0, fmt.Errorf("decode delay response: %w", err)
	}
	return payload.Delay, nil
}

// GetConnections retrieves active connections via GET /connections.
func (c *ClashClient) GetConnections(ctx context.Context) ([]model.ConnectionInfo, error) {
	req, err := c.newRequest(ctx, http.MethodGet, "/connections", nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, readClashHTTPError(resp)
	}

	var payload struct {
		Connections []struct {
			ID       string   `json:"id"`
			Upload   int64    `json:"upload"`
			Download int64    `json:"download"`
			Start    string   `json:"start"`
			Chains   []string `json:"chains"`
			Metadata struct {
				Network         string `json:"network"`
				Type            string `json:"type"`
				SourceIP        string `json:"sourceIP"`
				SourcePort      string `json:"sourcePort"`
				DestinationIP   string `json:"destinationIP"`
				DestinationPort string `json:"destinationPort"`
				Host            string `json:"host"`
			} `json:"metadata"`
		} `json:"connections"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return nil, fmt.Errorf("decode connections: %w", err)
	}

	result := make([]model.ConnectionInfo, 0, len(payload.Connections))
	for _, item := range payload.Connections {
		src := formatHostPort(item.Metadata.SourceIP, item.Metadata.SourcePort)
		dstHost := item.Metadata.Host
		if dstHost == "" {
			dstHost = item.Metadata.DestinationIP
		}
		dst := formatHostPort(dstHost, item.Metadata.DestinationPort)

		result = append(result, model.ConnectionInfo{
			ID:          item.ID,
			Source:      src,
			Destination: dst,
			Network:     item.Metadata.Network,
			Inbound:     item.Metadata.Type,
			Chains:      item.Chains,
			Upload:      item.Upload,
			Download:    item.Download,
			Start:       item.Start,
		})
	}
	return result, nil
}

// CloseConnection closes a single active connection via DELETE /connections/{id}.
func (c *ClashClient) CloseConnection(ctx context.Context, id string) error {
	path := "/connections/" + url.PathEscape(id)
	req, err := c.newRequest(ctx, http.MethodDelete, path, nil)
	if err != nil {
		return err
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return readClashHTTPError(resp)
	}
	return nil
}

// CloseAllConnections closes all active connections via DELETE /connections.
func (c *ClashClient) CloseAllConnections(ctx context.Context) error {
	req, err := c.newRequest(ctx, http.MethodDelete, "/connections", nil)
	if err != nil {
		return err
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return readClashHTTPError(resp)
	}
	return nil
}

// StreamTraffic connects to ws://{addr}/traffic?token={secret} and invokes onTick
// for each per-second upload/download tick until ctx is cancelled or the stream closes.
func (c *ClashClient) StreamTraffic(ctx context.Context, onTick func(up, down int64)) error {
	if c.addr == "" {
		return errors.New("clash api address is empty")
	}

	wsURL := url.URL{
		Scheme: "ws",
		Host:   c.addr,
		Path:   "/traffic",
	}
	headers := http.Header{}
	if c.secret != "" {
		q := wsURL.Query()
		q.Set("token", c.secret)
		wsURL.RawQuery = q.Encode()
		headers.Set("Authorization", "Bearer "+c.secret)
	}

	dialer := websocket.Dialer{
		HandshakeTimeout: 5 * time.Second,
	}
	conn, resp, err := dialer.DialContext(ctx, wsURL.String(), headers)
	if err != nil {
		if resp != nil {
			defer resp.Body.Close()
			return fmt.Errorf("clash traffic ws handshake (status %d): %w", resp.StatusCode, err)
		}
		return fmt.Errorf("clash traffic ws dial: %w", err)
	}
	defer conn.Close()

	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			_ = conn.Close()
		case <-done:
		}
	}()

	var tick struct {
		Up   int64 `json:"up"`
		Down int64 `json:"down"`
	}
	for {
		if err := conn.ReadJSON(&tick); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return err
		}
		if onTick != nil {
			onTick(tick.Up, tick.Down)
		}
	}
}

func formatHostPort(host, port string) string {
	host = strings.TrimSpace(host)
	port = strings.TrimSpace(port)
	if host == "" {
		return ""
	}
	if port == "" || port == "0" {
		return host
	}
	return net.JoinHostPort(host, port)
}

func readClashHTTPError(resp *http.Response) error {
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	msg := strings.TrimSpace(string(body))
	if msg != "" {
		var parsed struct {
			Message string `json:"message"`
		}
		if json.Unmarshal(body, &parsed) == nil && parsed.Message != "" {
			msg = parsed.Message
		}
	}
	if msg == "" {
		return fmt.Errorf("clash api status %d", resp.StatusCode)
	}
	return fmt.Errorf("clash api status %d: %s", resp.StatusCode, msg)
}
