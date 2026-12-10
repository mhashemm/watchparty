//go:build e2e

package party

import (
	"cmp"
	"os"
)

// RelayAddress is WATCHPARTY_RELAY in an e2e build, so each case reaches a relay of its own.
func RelayAddress() string { return cmp.Or(os.Getenv("WATCHPARTY_RELAY"), RelayURL) }
