package outbox

import (
	"context"
	"errors"
	"fmt"
	"testing"
)

func TestIsShutdown(t *testing.T) {
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	live := context.Background()

	tests := []struct {
		name   string
		parent context.Context
		err    error
		want   bool
	}{
		{"parent cancelled, canceled error", cancelled, context.Canceled, true},
		{"parent cancelled, wrapped canceled error", cancelled, fmt.Errorf("begin tx: %w", context.Canceled), true},
		{"parent cancelled, deadline exceeded", cancelled, context.DeadlineExceeded, false},
		{"parent live, batch timeout", live, context.DeadlineExceeded, false},
		{"parent live, canceled error", live, context.Canceled, false},
		{"parent cancelled, unrelated error", cancelled, errors.New("db down"), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := isShutdown(tt.parent, tt.err); got != tt.want {
				t.Fatalf("isShutdown() = %v, want %v", got, tt.want)
			}
		})
	}
}
