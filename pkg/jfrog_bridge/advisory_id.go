package jfrog_bridge

import (
	"encoding/binary"
	"fmt"
	"math/bits"
	"regexp"
)

// advisoryIDSeed is the MurmurHash3 seed of Lightwell advisory IDs.
const advisoryIDSeed = 42

// moduleAdvisoryHash returns the hash part of a Maven module's advisory ID:
// RHLW-<year>-<lower 64 bits of MurmurHash3-x64-128("Maven::<g>:<a>::<v>", seed 42)>.
// The year is the build's year, which neither the SBOM nor the VEX states
// reliably, so callers match the full ID on this hash.
func moduleAdvisoryHash(groupID, artifactID, version string) string {
	key := fmt.Sprintf("Maven::%s:%s::%s", groupID, artifactID, version)
	h1, _ := murmur3x64128([]byte(key), advisoryIDSeed)
	return fmt.Sprintf("%016x", h1)
}

// moduleAdvisoryID picks the module's advisory ID from its OSV records: the
// record ID RHLW-<year>-<hash> whose hash belongs to these coordinates.
func moduleAdvisoryID(records []OSVRecord, groupID, artifactID, version string) (string, error) {
	hash := moduleAdvisoryHash(groupID, artifactID, version)
	re := regexp.MustCompile(`^RHLW-\d{4}-` + hash + `$`)
	var found []string
	seen := map[string]struct{}{}
	for _, rec := range records {
		if !re.MatchString(rec.ID) {
			continue
		}
		if _, dup := seen[rec.ID]; dup {
			continue
		}
		seen[rec.ID] = struct{}{}
		found = append(found, rec.ID)
	}
	switch len(found) {
	case 1:
		return found[0], nil
	case 0:
		return "", fmt.Errorf("no OSV record RHLW-<year>-%s for %s:%s:%s", hash, groupID, artifactID, version)
	default:
		return "", fmt.Errorf("several OSV records %v for %s:%s:%s", found, groupID, artifactID, version)
	}
}

// murmur3x64128 is MurmurHash3 x64 128-bit; it returns (h1, h2), where h1 is
// the lower 64 bits of the Python mmh3.hash128 value.
func murmur3x64128(data []byte, seed uint64) (uint64, uint64) {
	const (
		c1 = 0x87c37b91114253d5
		c2 = 0x4cf5ad432745937f
	)
	h1, h2 := seed, seed
	nblocks := len(data) / 16
	for i := 0; i < nblocks; i++ {
		k1 := binary.LittleEndian.Uint64(data[i*16:])
		k2 := binary.LittleEndian.Uint64(data[i*16+8:])

		k1 *= c1
		k1 = bits.RotateLeft64(k1, 31)
		k1 *= c2
		h1 ^= k1
		h1 = bits.RotateLeft64(h1, 27)
		h1 += h2
		h1 = h1*5 + 0x52dce729

		k2 *= c2
		k2 = bits.RotateLeft64(k2, 33)
		k2 *= c1
		h2 ^= k2
		h2 = bits.RotateLeft64(h2, 31)
		h2 += h1
		h2 = h2*5 + 0x38495ab5
	}

	tail := data[nblocks*16:]
	var k1, k2 uint64
	if len(tail) > 8 {
		for i := len(tail) - 1; i >= 8; i-- {
			k2 = k2<<8 | uint64(tail[i])
		}
		k2 *= c2
		k2 = bits.RotateLeft64(k2, 33)
		k2 *= c1
		h2 ^= k2
	}
	if len(tail) > 0 {
		end := min(len(tail), 8)
		for i := end - 1; i >= 0; i-- {
			k1 = k1<<8 | uint64(tail[i])
		}
		k1 *= c1
		k1 = bits.RotateLeft64(k1, 31)
		k1 *= c2
		h1 ^= k1
	}

	length := uint64(len(data))
	h1 ^= length
	h2 ^= length
	h1 += h2
	h2 += h1
	h1 = fmix64(h1)
	h2 = fmix64(h2)
	h1 += h2
	h2 += h1
	return h1, h2
}

func fmix64(k uint64) uint64 {
	k ^= k >> 33
	k *= 0xff51afd7ed558ccd
	k ^= k >> 33
	k *= 0xc4ceb9fe1a85ec53
	k ^= k >> 33
	return k
}
