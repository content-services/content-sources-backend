package backfill

import (
	"errors"
	"fmt"
	"path"
	"strings"
)

const (
	packagesHost  = "https://packages.redhat.com/"
	defaultAPIURL = "https://console.redhat.com/api/lightwell/v0.1"
)

// forbiddenTokens are refused in operator paths, operator URLs, and unknown
// repository names. demo=false does not match these tokens.
var forbiddenTokens = []string{
	"predisclosure",
	"-demo",
	"/demo",
	"demo=true",
	"/remediations",
}

type catalogRow struct {
	Repository string
	Ecosystem  string
	Channel    string
	OSVPath    string
}

func (r catalogRow) artifactBase() string {
	return packagesHost + r.Repository
}

func (r catalogRow) osvBase() string {
	if r.OSVPath == "" {
		return ""
	}
	return packagesHost + r.OSVPath
}

func (r catalogRow) vexBase() string {
	if r.OSVPath == "" {
		return ""
	}
	return packagesHost + strings.Replace(r.OSVPath, "/osv/", "/vex/", 1)
}

// enabledCatalog is the repository table for this version.
// Names come from pkg/external_repos/lightwell_repos.json.
// Predisclosure rows and demo rows are omitted.
var enabledCatalog = map[string]catalogRow{
	"lightwell/java/remediated": {
		Repository: "lightwell/java/remediated",
		Ecosystem:  "maven",
		Channel:    "remediated",
		OSVPath:    "lightwell/osv/java/remediated",
	},
	"lightwell/java/validated": {
		Repository: "lightwell/java/validated",
		Ecosystem:  "maven",
		Channel:    "validated",
	},
	"lightwell/python/remediated": {
		Repository: "lightwell/python/remediated",
		Ecosystem:  "python",
		Channel:    "remediated",
		OSVPath:    "lightwell/osv/python/remediated",
	},
	"lightwell/python/validated": {
		Repository: "lightwell/python/validated",
		Ecosystem:  "python",
		Channel:    "validated",
	},
	"lightwell/javascript/remediated": {
		Repository: "lightwell/javascript/remediated",
		Ecosystem:  "npm",
		Channel:    "remediated",
		OSVPath:    "lightwell/osv/javascript/remediated",
	},
	"lightwell/javascript/validated": {
		Repository: "lightwell/javascript/validated",
		Ecosystem:  "npm",
		Channel:    "validated",
	},
}

// disabledCatalog names the channels this version knows and does not run.
var disabledCatalog = map[string]catalogRow{
	"lightwell/java/predisclosure": {
		Repository: "lightwell/java/predisclosure",
		Ecosystem:  "maven",
		Channel:    "predisclosure",
	},
	"lightwell/python/predisclosure": {
		Repository: "lightwell/python/predisclosure",
		Ecosystem:  "python",
		Channel:    "predisclosure",
	},
}

var channelRules = map[string]channelRule{
	"validated":  {},
	"remediated": {RequireSBOM: true, RequireVEX: true, ReadVEX: true},
}

type channelRule struct {
	RequireSBOM bool
	RequireVEX  bool
	ReadVEX     bool
}

func selectRepository(name string) (catalogRow, error) {
	if row, ok := disabledCatalog[name]; ok {
		return catalogRow{}, fmt.Errorf("%s is not enabled", row.Channel)
	}
	row, ok := enabledCatalog[name]
	if !ok {
		if err := refuseOperator("repository", name); err != nil {
			return catalogRow{}, err
		}
		if path.Base(name) == "predisclosure" {
			return catalogRow{}, fmt.Errorf("%s is not enabled", "predisclosure")
		}
		return catalogRow{}, fmt.Errorf("unknown repository %q", name)
	}
	if _, ok := sourceBuilders[row.Ecosystem]; !ok {
		return catalogRow{}, errors.New("ecosystem is not enabled")
	}
	if _, ok := channelRules[row.Channel]; !ok {
		return catalogRow{}, fmt.Errorf("%s is not enabled", row.Channel)
	}
	return row, nil
}

func refuseOperator(label, value string) error {
	if value == "" {
		return nil
	}
	for _, token := range forbiddenTokens {
		if strings.Contains(value, token) {
			return fmt.Errorf("refused %s containing %q", label, token)
		}
	}
	return nil
}
