package loans

import (
	"testing"
	"time"
)

func TestCheckoutStopsAtTheLimit(t *testing.T) {
	var l Ledger
	for _, p := range []string{"A1", "A2", "A3", "A4", "A5", "A6"} {
		if _, err := l.Checkout("m", p, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := l.Checkout("m", "A7", time.Now()); err != ErrTooMany {
		t.Fatal("the seventh packet was lent")
	}
}
