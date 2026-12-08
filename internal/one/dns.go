package one

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

type Cloudflare struct {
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

func (c Cloudflare) call(ctx context.Context, method, path string, input, out any) error {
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
func (c Cloudflare) Zone(ctx context.Context, domain string) (string, error) {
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
func (c Cloudflare) Ensure(ctx context.Context, domain, ip string) error {
	if !ValidDomain(domain) || !ValidIP(ip) {
		return errors.New("invalid DNS domain or IPv4")
	}
	zone, e := c.Zone(ctx, domain)
	if e != nil {
		return e
	}
	for _, name := range []string{"one." + domain, "*." + domain} {
		var existing []dnsRecord
		path := "/zones/" + zone + "/dns_records"
		if e = c.call(ctx, "GET", path+"?name="+url.QueryEscape(name), nil, &existing); e != nil {
			return e
		}
		matched := false
		for _, r := range existing {
			if r.Type == "A" && r.Content == ip && !r.Proxied {
				matched = true
				continue
			}
			return fmt.Errorf("DNS conflict at %s; existing records were left unchanged", name)
		}
		if !matched {
			r := dnsRecord{Type: "A", Name: name, Content: ip, TTL: 120, Comment: "Managed by One"}
			if e = c.call(ctx, "POST", path, r, nil); e != nil {
				return e
			}
		}
	}
	return nil
}

// The installed host reconciles its owned DNS defaults using its protected credential.
func (e *Engine) reconcileDNS(ctx context.Context) {
	if e.Config.DNSFile == "" || e.Config.Demo {
		return
	}
	b, err := os.ReadFile(e.Config.DNSFile)
	if err == nil {
		job, cancel := context.WithTimeout(ctx, time.Minute)
		err = (Cloudflare{Token: strings.TrimSpace(string(b))}).Ensure(job, e.Config.Domain, e.Config.PublicIP)
		cancel()
	}
	status := map[string]any{"checked_at": time.Now().UTC(), "provider": "cloudflare", "error": ""}
	if err != nil {
		status["error"] = err.Error()
	}
	if err = e.Store.Put("settings", "dns_status", status); err != nil {
		log.Print("DNS status persistence failed: ", err)
	}
}
