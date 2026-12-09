// Package dnsprovider defines how One publishes its public IPv4 endpoints.
package dnsprovider

import "context"

// ARecord is a directly reachable IPv4 address for a fully qualified DNS
// name. Name has no trailing dot and can start with "*.".
type ARecord struct {
	Name string
	IPv4 string
}

// Provider manages records in the authoritative zone containing suffix.
// EnsureA creates missing records and accepts equivalent, unproxied records.
// It must preserve conflicting and unrelated records, honor cancellation,
// and be safe to retry after a partial success. Errors may reach the operator
// and must not contain credentials or raw authenticated API responses.
type Provider interface {
	EnsureA(ctx context.Context, suffix string, records []ARecord) error
}
