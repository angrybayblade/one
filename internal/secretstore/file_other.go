//go:build !unix

package secretstore

import (
	"errors"
	"os"
)

// Workstation CLI commands can run independently of a Unix controller.
func ownedByController(os.FileInfo) bool { return false }
func openPrivateKey(string) (*os.File, error) {
	return nil, errors.New("egress key storage requires a Unix controller")
}
