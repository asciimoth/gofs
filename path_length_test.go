package gofs

import (
	"math"
	"testing"
)

func TestAppendedLen(t *testing.T) {
	for _, tc := range []struct{ prefix, name, want int }{
		{0, math.MaxInt - 1, math.MaxInt},
		{0, math.MaxInt, -1},
		{math.MaxInt - 2, 1, math.MaxInt},
		{math.MaxInt - 1, 1, -1},
		{-1, 1, -1},
	} {
		if got := appendedLen(tc.prefix, tc.name); got != tc.want {
			t.Errorf("appendedLen(%d, %d) = %d, want %d", tc.prefix, tc.name, got, tc.want)
		}
	}
}
