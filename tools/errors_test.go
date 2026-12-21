package tools

import (
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIsResolveFeedback(t *testing.T) {
	t.Parallel()

	raw := &ErrResolveFeedback{Message: `Tool "sql_query" is not activated yet.`}
	wrapped := fmt.Errorf("resolve failed: %w", raw)

	got, ok := IsResolveFeedback(wrapped)
	require.True(t, ok)
	assert.Equal(t, `Tool "sql_query" is not activated yet.`, got.Message)
	assert.Equal(t, `Tool "sql_query" is not activated yet.`, got.Error())

	_, ok = IsResolveFeedback(errors.New("plain error"))
	assert.False(t, ok)
}
