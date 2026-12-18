package gate

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

func pathClean(p string) string { return path.Clean("/" + p) }

// socketPath stays in the data directory unless that would exceed the
// system's limit of about 100 bytes for socket names.
func socketPath(dataDir string) string {
	p := filepath.Join(dataDir, "gate.sock")
	if len(p) < 100 {
		return p
	}
	sum := sha256.Sum256([]byte(dataDir))
	return filepath.Join(sharedTemp(), "lpanel-"+hex.EncodeToString(sum[:6])+".sock")
}

// loadToken creates the shared secret on first use. Only accounts that can
// read the data directory can control the gate.
func loadToken(dataDir string) (string, error) {
	p := filepath.Join(dataDir, "gate.key")
	b := make([]byte, 32)
	rand.Read(b)
	f, err := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err == nil {
		_, err = f.WriteString(hex.EncodeToString(b))
		if err = errors.Join(err, f.Close()); err != nil {
			return "", err
		}
	} else if !errors.Is(err, os.ErrExist) {
		return "", err
	}
	s, err := os.ReadFile(p)
	if err == nil && len(s) != 64 {
		err = fmt.Errorf("%s 内容不完整，请删除后重试", p)
	}
	return string(s), err
}

// Client is the panel's side of the control socket.
type Client struct {
	token string
	http  *http.Client
}

func NewClient(dataDir string) (*Client, error) {
	token, err := loadToken(dataDir)
	if err != nil {
		return nil, err
	}
	p := socketPath(dataDir)
	return &Client{token, &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", p)
		},
		DisableKeepAlives: true,
	}}}, nil
}

func (c *Client) do(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, _ := json.Marshal(in)
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://gate"+path, body)
	if err != nil {
		return err
	}
	req.Header.Set(probeHeader, c.token)
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		return errors.New(strings.TrimSpace(string(b)))
	}
	if out != nil {
		return json.NewDecoder(resp.Body).Decode(out)
	}
	return nil
}

func (c *Client) Status(ctx context.Context) (s Status, err error) {
	err = c.do(ctx, "GET", "/status", nil, &s)
	return
}
func (c *Client) Set(ctx context.Context, r Route) error { return c.do(ctx, "PUT", "/route", r, nil) }
func (c *Client) Delete(ctx context.Context, id string) error {
	return c.do(ctx, "DELETE", "/route/"+id, nil, nil)
}
func (c *Client) Shutdown(ctx context.Context) error {
	return c.do(ctx, "POST", "/shutdown", nil, nil)
}

// Probe requests path through the public entry port and reports which backend
// answered, so a switch is confirmed the way clients will see it.
func (c *Client) Probe(ctx context.Context, port int, path string) (target string, status int, body []byte, err error) {
	req, err := http.NewRequestWithContext(ctx, "GET", fmt.Sprintf("http://127.0.0.1:%d%s", port, path), nil)
	if err != nil {
		return "", 0, nil, err
	}
	req.Header.Set(probeHeader, c.token)
	req.Close = true
	cl := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := cl.Do(req)
	if err != nil {
		return "", 0, nil, err
	}
	defer resp.Body.Close()
	body, err = io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	return resp.Header.Get(targetHeader), resp.StatusCode, body, err
}
