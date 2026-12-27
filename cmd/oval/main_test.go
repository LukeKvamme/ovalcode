package main

import (
	"testing"
)

func TestRunVersionAndHelpFlags(t *testing.T) {
	if err := run([]string{"--version"}); err != nil {
		t.Fatalf("run(--version) error: %v", err)
	}
	if err := run([]string{"help"}); err != nil {
		t.Fatalf("run(help) error: %v", err)
	}
}
