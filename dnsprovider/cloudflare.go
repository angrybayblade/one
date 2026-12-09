package dnsprovider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// NewCloudflare opens the DNS-only Cloudflare adapter using a zone-scoped API token.
func NewCloudflare(credential []byte) (Provider, error) {
	token := strings.TrimSpace(string(credential))
	if token == "" {
		return nil, errors.New("Cloudflare DNS requires an API token with Zone Read and DNS Edit permissions")
	}
	return cloudflare{Token: token}, nil
}

type cloudflare struct {
	Token   string
	BaseURL string
	Client  *http.Client
}
type dnsRecord struct {
	ID      string `json:"id,omitempty"`
	Type    string `json:"type"`
	Name    string `json:"name"`
	Content string `json:"content"`
	TTL     int    `json:"ttl"`
	Proxied bool   `json:"proxied"`
	Comment string `json:"comment,omitempty"`
}

func (c cloudflare) call(ctx context.Context, method, path string, input, out any) error {
	base := c.BaseURL
	if base == "" {
		base = "https://api.cloudflare.com/client/v4"
	}
	var body io.Reader
	if input != nil {
		b, e := json.Marshal(input)
		if e != nil {
			return e
		}
		body = bytes.NewReader(b)
	}
	req, e := http.NewRequestWithContext(ctx, method, base+path, body)
	if e != nil {
		return e
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	req.Header.Set("Content-Type", "application/json")
	client := c.Client
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	res, e := client.Do(req)
	if e != nil {
		return fmt.Errorf("Cloudflare request failed: %w", e)
	}
	defer res.Body.Close()
	var envelope struct {
		Success bool            `json:"success"`
		Result  json.RawMessage `json:"result"`
		Errors  []struct {
			Code int `json:"code"`
		} `json:"errors"`
	}
	if e = json.NewDecoder(io.LimitReader(res.Body, 2<<20)).Decode(&envelope); e != nil {
		return fmt.Errorf("Cloudflare returned an invalid response (HTTP %d)", res.StatusCode)
	}
	if res.StatusCode >= 300 || !envelope.Success {
		return fmt.Errorf("Cloudflare API rejected request (HTTP %d); check zone DNS edit and zone read permissions", res.StatusCode)
	}
	if out != nil {
		return json.Unmarshal(envelope.Result, out)
	}
	return nil
}
func (c cloudflare) zone(ctx context.Context, domain string) (string, error) {
	parts := strings.Split(domain, ".")
	for i := 0; i < len(parts)-1; i++ {
		var zones []struct {
			ID     string `json:"id"`
			Name   string `json:"name"`
			Status string `json:"status"`
		}
		if e := c.call(ctx, "GET", "/zones?name="+url.QueryEscape(strings.Join(parts[i:], ".")), nil, &zones); e != nil {
			return "", e
		}
		for _, z := range zones {
			if z.Status != "active" {
				return "", errors.New("Cloudflare zone is not active; delegate its nameservers first")
			}
			return z.ID, nil
		}
	}
	return "", errors.New("no accessible Cloudflare zone found for domain")
}
func (c cloudflare) EnsureA(ctx context.Context, suffix string, records []ARecord) error {
	zone, e := c.zone(ctx, suffix)
	if e != nil {
		return e
	}
	for _, record := range records {
		var existing []dnsRecord
		path := "/zones/" + zone + "/dns_records"
		if e = c.call(ctx, "GET", path+"?name="+url.QueryEscape(record.Name), nil, &existing); e != nil {
			return e
		}
		matched := false
		for _, r := range existing {
			if r.Type == "A" && r.Content == record.IPv4 && !r.Proxied {
				matched = true
				continue
			}
			return fmt.Errorf("DNS conflict at %s; existing records were left unchanged", record.Name)
		}
		if !matched {
			r := dnsRecord{Type: "A", Name: record.Name, Content: record.IPv4, TTL: 120, Comment: "Managed by One"}
			if e = c.call(ctx, "POST", path, r, nil); e != nil {
				return e
			}
		}
	}
	return nil
}
