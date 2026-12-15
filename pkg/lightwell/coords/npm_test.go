package coords

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestNpmPackageNameIdentityAndValidation(t *testing.T) {
	for _, tc := range []struct{ scope, name, want string }{
		{"-", "fixture", "fixture"}, {"@one", "fixture", "@one/fixture"}, {"@two", "fixture", "@two/fixture"},
		{"@Legacy", "Mixed_Case", "@Legacy/Mixed_Case"}, {"@-scope", "-legacy", "@-scope/-legacy"},
		{"", "fixture", ""}, {"one", "fixture", ""}, {"@one/other", "fixture", ""},
		{"@one", "fixture/other", ""}, {"@one", "fixture%2Fother", ""}, {"@one", "..", ""},
		{"@..", "fixture", ""}, {"@one", "bad\\name", ""}, {"@one", "bad\nname", ""},
		{"-", strings.Repeat("a", 215), ""},
	} {
		t.Run(tc.scope+"/"+tc.name, func(t *testing.T) {
			got, ok := NpmPackageName(tc.scope, tc.name)
			assert.Equal(t, tc.want, got)
			assert.Equal(t, tc.want != "", ok)
		})
	}
}
