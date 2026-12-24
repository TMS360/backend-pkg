package eventlog

import (
	"testing"
	"time"
)

func TestNewConsumer_SetsBoundedMaxWait(t *testing.T) {
	c := NewConsumer([]string{"127.0.0.1:9092"}, "test-group", []string{"users"}, nil, nil, nil)
	defer func() { _ = c.reader.Close() }() // best-effort cleanup of unstarted reader

	cfg := c.reader.Config()
	if cfg.MaxWait != DefaultFetchMaxWait {
		t.Fatalf("MaxWait = %v, want %v", cfg.MaxWait, DefaultFetchMaxWait)
	}
	if cfg.MaxWait <= 0 || cfg.MaxWait > time.Second {
		t.Fatalf("MaxWait = %v, want within (0, 1s]", cfg.MaxWait)
	}
}
