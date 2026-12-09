package dao

import (
	"context"
	"testing"

	"github.com/content-services/content-sources-backend/pkg/db"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLightwellPythonNameNormalization(t *testing.T) {
	for _, tc := range []struct {
		name  string
		input *string
		want  *string
	}{
		{name: "mixed case", input: ptr("Simple123"), want: ptr("simple123")},
		{name: "mixed separators", input: ptr("FOO...__--Bar"), want: ptr("foo-bar")},
		{name: "edge separators", input: ptr("._-Foo-_."), want: ptr("-foo-")},
		{name: "normalized", input: ptr("foo-bar"), want: ptr("foo-bar")},
		{name: "preserve whitespace", input: ptr(" Some.Library_v2 "), want: ptr(" some-library-v2 ")},
		{name: "empty", input: ptr(""), want: ptr("")},
		{name: "null"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got *string
			err := db.LightwellPool().QueryRow(context.Background(),
				"SELECT lightwell_normalize_python_name($1::text)", tc.input).Scan(&got)
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}
