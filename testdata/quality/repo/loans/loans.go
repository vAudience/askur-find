// Package loans records who took seed home and what came back.
package loans

import (
	"errors"
	"time"
)

// MaxOpenLoans is how many packets one member may have out at once.
const MaxOpenLoans = 6

// A growing season: seed is due back after the harvest.
const loanPeriod = 240 * 24 * time.Hour

var (
	// ErrTooMany is returned when a member already has MaxOpenLoans out.
	ErrTooMany = errors.New("too many open loans")
	// ErrNotOnShelf is returned for a packet somebody else has.
	ErrNotOnShelf = errors.New("packet is not on the shelf")
)

// Loan is one packet out with one member.
type Loan struct {
	Packet, Member string
	Taken, Due     time.Time
	Returned       bool
	GramsBack      float64
}

// Ledger holds all loans.
type Ledger struct {
	loans []*Loan
}

// Checkout lends a packet to a member.
func (l *Ledger) Checkout(member, packet string, now time.Time) (*Loan, error) {
	open := 0
	for _, x := range l.loans {
		if x.Returned {
			continue
		}
		if x.Packet == packet {
			return nil, ErrNotOnShelf
		}
		if x.Member == member {
			open++
		}
	}
	if open >= MaxOpenLoans {
		return nil, ErrTooMany
	}
	loan := &Loan{Packet: packet, Member: member, Taken: now, Due: now.Add(loanPeriod)}
	l.loans = append(l.loans, loan)
	return loan, nil
}

// Return closes a loan with the seed the member saved from their harvest.
func (l *Ledger) Return(packet string, grams float64) bool {
	for _, x := range l.loans {
		if x.Packet == packet && !x.Returned {
			x.Returned, x.GramsBack = true, grams
			return true
		}
	}
	return false
}

// Overdue lists the loans past their due date.
func (l *Ledger) Overdue(now time.Time) []*Loan {
	var out []*Loan
	for _, x := range l.loans {
		if !x.Returned && now.After(x.Due) {
			out = append(out, x)
		}
	}
	return out
}
