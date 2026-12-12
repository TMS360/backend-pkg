package eventlog

import (
	"context"
	"testing"
	"time"
)

type ctxKey struct{}

func TestCommitContextSurvivesParentCancel(t *testing.T) {
	parent, cancelParent := context.WithCancel(context.WithValue(context.Background(), ctxKey{}, "v"))
	cancelParent()

	ctx, cancel := commitContext(parent)
	defer cancel()

	if err := ctx.Err(); err != nil {
		t.Fatalf("commit context should not inherit parent cancellation, got %v", err)
	}
	if got := ctx.Value(ctxKey{}); got != "v" {
		t.Fatalf("commit context should keep parent values, got %v", got)
	}
	deadline, ok := ctx.Deadline()
	if !ok {
		t.Fatal("commit context should have a deadline")
	}
	if d := time.Until(deadline); d <= 0 || d > commitTimeout {
		t.Fatalf("unexpected deadline distance %v", d)
	}
}
