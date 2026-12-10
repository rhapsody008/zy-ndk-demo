// Package kube is a minimal in-cluster Kubernetes API client built on the
// standard library only. It reads the service-account token on every request,
// because projected tokens are rotated by the kubelet.
package kube

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"time"
)

const (
	// serviceAccountDir is where Kubernetes projects the service account.
	serviceAccountDir = "/var/run/secrets/kubernetes.io/serviceaccount"
	// caFile is the cluster CA bundle used to verify the API server.
	caFile = serviceAccountDir + "/ca.crt"
	// tokenFile holds the bearer token for the service account.
	tokenFile = serviceAccountDir + "/token"
)

// Client talks to the Kubernetes API server. The fields are exported so tests
// can point it at an httptest server with a temporary token file.
type Client struct {
	BaseURL   string
	TokenFile string
	HTTP      *http.Client
}

// InCluster builds a client for the API server of the cluster the pod runs in.
func InCluster() (*Client, error) {
	host, port := os.Getenv("KUBERNETES_SERVICE_HOST"), os.Getenv("KUBERNETES_SERVICE_PORT")
	if host == "" || port == "" {
		return nil, fmt.Errorf("not running in a cluster: KUBERNETES_SERVICE_HOST/PORT are not set")
	}
	caPEM, err := os.ReadFile(caFile)
	if err != nil {
		return nil, fmt.Errorf("read cluster CA: %w", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(caPEM) {
		return nil, fmt.Errorf("parse cluster CA %s: no certificates found", caFile)
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	return &Client{
		BaseURL:   "https://" + net.JoinHostPort(host, port),
		TokenFile: tokenFile,
		HTTP:      &http.Client{Transport: tr, Timeout: 5 * time.Second},
	}, nil
}

// Get reads path from the API server and decodes the JSON body into out.
func (c *Client) Get(ctx context.Context, path string, out any) error {
	token, err := os.ReadFile(c.TokenFile)
	if err != nil {
		return fmt.Errorf("read service-account token: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(c.BaseURL, "/")+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(token)))
	req.Header.Set("Accept", "application/json")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("Kubernetes API unreachable: %w", err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return fmt.Errorf("read Kubernetes API response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("Kubernetes API returned HTTP %d for %s: %s", resp.StatusCode, path, short(data))
	}
	return json.Unmarshal(data, out)
}

// short extracts a readable message from an error response body.
func short(b []byte) string {
	var e struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(b, &e) == nil && e.Message != "" {
		return e.Message
	}
	s := strings.TrimSpace(string(b))
	if len(s) > 200 {
		s = s[:200] + "…"
	}
	if s == "" {
		return "(empty body)"
	}
	return s
}
