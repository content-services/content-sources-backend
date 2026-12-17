package coords

import (
	"regexp"
	"strings"
)

var npmNamePart = regexp.MustCompile(`^[A-Za-z0-9._~-]+$`)

// NpmPackageName preserves the exact scoped or unscoped identity used by Pulp.
// Routes use @scope for scoped packages and - for unscoped packages. Historical
// uppercase names remain addressable; Python name normalization does not apply.
func NpmPackageName(scope, name string) (string, bool) {
	if !validNpmNamePart(name) {
		return "", false
	}
	fullName := name
	if scope != "-" {
		if !strings.HasPrefix(scope, "@") || !validNpmNamePart(strings.TrimPrefix(scope, "@")) {
			return "", false
		}
		fullName = scope + "/" + name
	}
	if len(fullName) > 214 {
		return "", false
	}
	return fullName, true
}

func validNpmNamePart(value string) bool {
	return value != "." && value != ".." && npmNamePart.MatchString(value)
}
