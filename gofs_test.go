package gofs_test

import (
	"testing"

	"github.com/asciimoth/gofs"
)

func TestName(t *testing.T) {
	if got := gofs.Name(); got != "gofs" {
		t.Errorf("Name() = %q, want %q", got, "gofs")
	}
}
