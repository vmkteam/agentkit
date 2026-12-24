package testkit

import (
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestTB(t *testing.T) {
	t.Setenv("AGENTKIT_EXAMPLE", "before")
	tb := NewTB()
	var order []string
	tb.Cleanup(func() { order = append(order, "first") })
	tb.Cleanup(func() { order = append(order, "second") })
	dir := tb.TempDir()
	assert.DirExists(t, dir)
	tb.Setenv("AGENTKIT_EXAMPLE", "during")
	assert.Equal(t, "during", os.Getenv("AGENTKIT_EXAMPLE"))

	tb.Close()
	assert.Equal(t, []string{"second", "first"}, order)
	assert.NoDirExists(t, dir)
	assert.Equal(t, "before", os.Getenv("AGENTKIT_EXAMPLE"))
	assert.Panics(t, func() { tb.Fatal("no") })
	assert.Panics(t, func() { tb.Errorf("%d", 1) })
}
