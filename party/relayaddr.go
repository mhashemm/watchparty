//go:build !e2e

package party

// RelayAddress is the relay a relay party dials: only an e2e build can point it elsewhere.
func RelayAddress() string { return RelayURL }
