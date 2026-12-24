package parse

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestCompareVersions(t *testing.T) {
	tests := []struct {
		a, b string
		want int
	}{
		{"2.1.326", "2.1.326", 0},
		{"2.1.99", "2.1.326", -1},
		{"2.10.0", "2.9.9", 1},
		{"0.175.0", "0.171.0", 1},
		{"2.1", "2.1.0", 0},
		{"2.5.1", "2.4.3", 1},
	}
	for _, tt := range tests {
		t.Run(tt.a+" vs "+tt.b, func(t *testing.T) {
			assert.Equal(t, tt.want, CompareVersions(tt.a, tt.b))
		})
	}
}
