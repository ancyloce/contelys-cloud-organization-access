//go:build contract

// Package contract holds the tests of the target contract-test, which check Organization Access's
// contract and event schemas against the three versions of ADR 0032 and ADR 0057 (Organization
// Access ADR 0003, "Targets"). Ticket T17 adds them.
package contract

// The tests read the contracts module, at the version that go.mod requires, from which the stubs,
// the clients and the scenarios' fake Identity are generated. Until T17 adds them, this import
// alone keeps the module required.
import _ "github.com/ancyloce/contelys-cloud-contracts"
