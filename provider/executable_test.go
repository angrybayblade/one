package provider

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestExecutableFailures(t *testing.T) {
	path := filepath.Join(t.TempDir(), "driver")
	d := NewExecutable(path, "external", "203.0.113.1", "/unused", false)
	for _, tc := range []struct{ name, body, want string }{
		{"incomplete", "printf '{}'", "invalid v1 response"},
		{"null inventory", `printf '{"version":1,"result":null}'`, "invalid v1 response"},
		{"failure", "echo 'runtime unavailable' >&2; exit 1", "runtime unavailable"},
		{"oversized", "dd if=/dev/zero bs=1048576 count=9 2>/dev/null", "exceeds 8 MiB"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.WriteFile(path, []byte("#!/bin/sh\n"+tc.body+"\n"), 0700); err != nil {
				t.Fatal(err)
			}
			if _, err := d.Inventory(t.Context()); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatal(err)
			}
		})
	}
	if err := os.WriteFile(path, []byte("#!/bin/sh\nsleep 60 & wait\n"), 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if _, err := d.Inventory(ctx); err != context.DeadlineExceeded {
		t.Fatal(err)
	}
}
