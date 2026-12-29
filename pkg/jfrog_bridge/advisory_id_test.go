package jfrog_bridge

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMurmur3x64128_MatchesReference(t *testing.T) {
	// Lower 64 bits from the Python reference (lightwell_ids.py), seed 42,
	// covering the empty input, a tail only, one block, and a block plus tail.
	tests := map[string]string{
		"":                  "f02aa77dfa1b8523",
		"a":                 "28259ca4fdf626b0",
		"0123456789abcdef":  "818ea26bed3cb2a4",
		"0123456789abcdefg": "d7144105f707cb7c",
	}
	for in, want := range tests {
		h1, _ := murmur3x64128([]byte(in), advisoryIDSeed)
		assert.Equal(t, want, fmt.Sprintf("%016x", h1), "input %q", in)
	}
}

func TestModuleAdvisoryHash(t *testing.T) {
	assert.Equal(t, "96c39dd0741c8cda", moduleAdvisoryHash("org.jsoup", "jsoup", "1.7.2.rhlw-00003"))
	assert.Equal(t, "f5559edbddf93cd6", moduleAdvisoryHash("io.netty", "netty-handler", "4.2.13.Final-rhlw-00013"))
}

func TestModuleAdvisoryID(t *testing.T) {
	records := []OSVRecord{
		{ID: "RHLW-2026-0000000000000001", CVEID: "CVE-2022-1"},
		{ID: "RHLW-2026-96c39dd0741c8cda", CVEID: "CVE-2022-36033"},
		{ID: "RHLW-2026-96c39dd0741c8cda", CVEID: "CVE-2022-36034"},
	}
	id, err := moduleAdvisoryID(records, "org.jsoup", "jsoup", "1.7.2.rhlw-00003")
	require.NoError(t, err)
	assert.Equal(t, "RHLW-2026-96c39dd0741c8cda", id)
}

func TestModuleAdvisoryID_NotFound(t *testing.T) {
	_, err := moduleAdvisoryID([]OSVRecord{{ID: "RHLW-2026-0000000000000001"}}, "org.jsoup", "jsoup", "1.7.2.rhlw-00003")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no OSV record RHLW-<year>-96c39dd0741c8cda")
}

func TestModuleAdvisoryID_Ambiguous(t *testing.T) {
	records := []OSVRecord{
		{ID: "RHLW-2026-96c39dd0741c8cda"},
		{ID: "RHLW-2027-96c39dd0741c8cda"},
	}
	_, err := moduleAdvisoryID(records, "org.jsoup", "jsoup", "1.7.2.rhlw-00003")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "several OSV records")
}
