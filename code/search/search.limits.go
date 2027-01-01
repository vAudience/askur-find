// SPDX-License-Identifier: AGPL-3.0-only

package search

import "fmt"

// Limits on what one call may ask, the same for the command line and the MCP
// server: the caller may be a program that passes on whatever it was told.
const (
	MaxBudget   = 20_000 // tokens of one answer
	MaxQueries  = 10
	MaxRefs     = 20
	MaxArgBytes = 1000 // one query, reference, path or filter
	maxWords    = 32   // words of a query that are ranked
	maxRanges   = 20   // line ranges of one reference
	maxWithheld = 10   // secret files named in one answer
)

func checkArgs(what string, most int, args []string) error {
	if len(args) > most {
		return fmt.Errorf("at most %d %s in one call", most, what)
	}
	for _, a := range args {
		if len(a) > MaxArgBytes {
			return fmt.Errorf("one of the %s is longer than %d bytes", what, MaxArgBytes)
		}
	}
	return nil
}
