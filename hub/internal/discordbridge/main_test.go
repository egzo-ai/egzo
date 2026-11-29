package discordbridge_test

import (
	"os"
	"testing"

	"github.com/egzo-ai/egzo/hub/internal/auth"
)

// TestMain hashes passwords cheaply: at 64 MiB a hash, the tests that sign in would take hundreds of MB.
func TestMain(m *testing.M) {
	auth.UseCheapHashesInTests()
	os.Exit(m.Run())
}
