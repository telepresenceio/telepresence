package dns

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

// The letter patterns are pure logic that a cluster cannot exercise case by case.
func TestCaseMark(t *testing.T) {
	m := caseMark{1, 2, 3}
	tests := []struct {
		name     string
		query    string
		markable bool
	}{
		{"no letters", "10.1-2.", false},
		{"one letter", "a.1.", false},
		{"two letters", "db.", true},
		{"typical", "nosuch.tptest.", true},
		{"more than 256 letters", strings.Repeat("abcdefghij.", 30), true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			marked, ok := m.apply(tt.query)
			assert.Equal(t, tt.markable, ok)
			assert.True(t, strings.EqualFold(tt.query, marked))
			if tt.markable {
				assert.NotEqual(t, strings.ToLower(tt.query), marked, "lower case")
				assert.NotEqual(t, strings.ToUpper(tt.query), marked, "upper case")
			} else {
				assert.Equal(t, tt.query, marked)
			}

			again, _ := m.apply(strings.ToUpper(tt.query))
			if tt.markable {
				assert.Equal(t, marked, again)
			}
		})
	}

	t.Run("letters past the hash are lower case", func(t *testing.T) {
		marked, ok := m.apply(strings.Repeat("a", 300))
		assert.True(t, ok)
		assert.NotEqual(t, strings.ToLower(marked[:256]), marked[:256])
		assert.Equal(t, strings.Repeat("a", 44), marked[256:])
	})

	t.Run("depends on the key", func(t *testing.T) {
		const name = "a-name-with-plenty-of-letters.in-some-suffix."
		other := caseMark{4, 5, 6}
		marked, _ := m.apply(name)
		otherMarked, _ := other.apply(name)
		assert.NotEqual(t, marked, otherMarked)
	})
}
