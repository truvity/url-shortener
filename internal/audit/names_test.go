package audit

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/truvity/audit/emitter"
)

// The emitter refuses a usage event whose product, meter or unit is not of its form, and keeps the member original_id of
// a product object to itself: the table holds to both.
func TestTheNamesOfTheTable(t *testing.T) {
	assert.True(t, emitter.ValidProductID(Product), "product %q", Product)
	require.NotEmpty(t, parsed.Actions)
	meters := 0
	for _, a := range parsed.Actions {
		assert.NotContains(t, a.Fields, "original_id", "action %s", a.Name)
		for _, m := range a.Meters {
			meters++
			assert.True(t, emitter.ValidMeter(m.Name), "meter %q", m.Name)
			assert.True(t, emitter.ValidUnit(m.Unit), "unit %q of meter %q", m.Unit, m.Name)
		}
	}
	assert.Positive(t, meters)
}
