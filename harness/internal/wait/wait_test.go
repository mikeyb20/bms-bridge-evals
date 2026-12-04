package wait

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestWithinSucceedsWhenCondBecomesTrue(t *testing.T) {
	n := 0
	err := Within(context.Background(), time.Second, 10*time.Millisecond, "x", func(context.Context) (bool, string) {
		n++
		return n >= 3, "n too small"
	})
	if err != nil || n != 3 {
		t.Fatalf("err %v n %d", err, n)
	}
}

func TestWithinReportsLastObservation(t *testing.T) {
	start := time.Now()
	err := Within(context.Background(), 50*time.Millisecond, 10*time.Millisecond, "1 open WO", func(context.Context) (bool, string) {
		return false, "2 open WOs"
	})
	if err == nil || !strings.Contains(err.Error(), "2 open WOs") || !strings.Contains(err.Error(), "1 open WO") {
		t.Fatalf("err %v", err)
	}
	if time.Since(start) > 500*time.Millisecond {
		t.Error("overran budget")
	}
}

func TestHoldsFailsOnFirstBreak(t *testing.T) {
	n := 0
	err := Holds(context.Background(), time.Second, 5*time.Millisecond, "0 WOs", func(context.Context) (bool, string) {
		n++
		return n < 4, "1 WO appeared"
	})
	if err == nil || !strings.Contains(err.Error(), "1 WO appeared") || n != 4 {
		t.Fatalf("err %v n %d", err, n)
	}
	if Holds(context.Background(), 30*time.Millisecond, 5*time.Millisecond, "ok", func(context.Context) (bool, string) { return true, "" }) != nil {
		t.Error("always-true cond should hold")
	}
}

func TestBudget(t *testing.T) {
	if got := Budget(15*time.Second, 2*time.Second, 5*time.Second); got != 26*time.Second {
		t.Errorf("got %s", got)
	}
}
