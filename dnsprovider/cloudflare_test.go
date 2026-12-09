package dnsprovider

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

func TestCloudflareIdempotenceAndConflicts(t *testing.T) {
	for _, conflict := range []bool{false, true} {
		t.Run(fmt.Sprint(conflict), func(t *testing.T) {
			var mu sync.Mutex
			records := []dnsRecord{}
			if conflict {
				records = append(records, dnsRecord{Type: "A", Name: "one.example.com", Content: "192.0.2.5"})
			}
			creates := 0
			failWildcardOnce := !conflict
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				if r.Header.Get("Authorization") != "Bearer secret" {
					t.Error("missing authorization")
				}
				if r.URL.Path == "/zones" {
					json.NewEncoder(w).Encode(map[string]any{"success": true, "result": []map[string]string{{"id": "zone1", "name": "example.com", "status": "active"}}})
					return
				}
				if r.Method == "GET" {
					out := []dnsRecord{}
					for _, record := range records {
						if record.Name == r.URL.Query().Get("name") {
							out = append(out, record)
						}
					}
					json.NewEncoder(w).Encode(map[string]any{"success": true, "result": out})
					return
				}
				var record dnsRecord
				if err := json.NewDecoder(r.Body).Decode(&record); err != nil {
					t.Error(err)
					return
				}
				if record.Name == "*.example.com" && failWildcardOnce {
					failWildcardOnce = false
					http.Error(w, "temporarily unavailable", http.StatusServiceUnavailable)
					return
				}
				if record.Proxied {
					t.Error("DNS was proxied")
				}
				records = append(records, record)
				creates++
				json.NewEncoder(w).Encode(map[string]any{"success": true, "result": record})
			}))
			defer srv.Close()
			c := cloudflare{Token: "secret", BaseURL: srv.URL}
			want := []ARecord{{Name: "one.example.com", IPv4: "203.0.113.10"}, {Name: "*.example.com", IPv4: "203.0.113.10"}}
			err := c.EnsureA(context.Background(), "example.com", want)
			if conflict {
				if err == nil || creates != 0 {
					t.Fatal("conflict overwritten")
				}
				return
			}
			if err == nil || creates != 1 {
				t.Fatal("expected the first pass to stop after one successful write")
			}
			if err = c.EnsureA(context.Background(), "example.com", want); err != nil {
				t.Fatal(err)
			}
			if err = c.EnsureA(context.Background(), "example.com", want); err != nil {
				t.Fatal(err)
			}
			if creates != 2 {
				t.Fatalf("expected two records total, got %d", creates)
			}
		})
	}
}
