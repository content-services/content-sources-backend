package dao

import (
	"context"

	"github.com/content-services/content-sources-backend/pkg/api"
	"github.com/content-services/content-sources-backend/pkg/models"
)

const coveragePercentScale = 10 // one decimal place: 100.0 is 1000 tenths

type coveragePercentCounts struct {
	exact, major, minor, patch, majorHigher, majorLower, none, noCoverage int
}

func (c coveragePercentCounts) total() int {
	return c.exact + c.major + c.minor + c.patch + c.majorHigher + c.majorLower + c.none + c.noCoverage
}

func (c *coveragePercentCounts) add(status, segment string, count int) {
	switch status {
	case models.CoverageMatchStatusExact:
		c.exact += count
	case models.CoverageMatchStatusNone:
		c.noCoverage += count
	case models.CoverageMatchStatusPartial:
		switch segment {
		case models.CoverageMatchSegmentMajor:
			c.major += count
		case models.CoverageMatchSegmentMinor:
			c.minor += count
		case models.CoverageMatchSegmentPatch:
			c.patch += count
		case models.CoverageMatchSegmentMajorHigher:
			c.majorHigher += count
		case models.CoverageMatchSegmentMajorLower:
			c.majorLower += count
		default:
			c.none += count
		}
	}
}

// coveragePercentValues converts package counts into percentages of total.
// An empty total is all zeros. When the counts cover total, rounding keeps one decimal and a sum of 100.
func coveragePercentValues(counts coveragePercentCounts, total int) api.EcosystemCoveragePercentages {
	tenths := coveragePercentTenths(
		[8]int{
			counts.exact, counts.major, counts.minor, counts.patch,
			counts.majorHigher, counts.majorLower, counts.none, counts.noCoverage,
		},
		total,
		counts.total() == total,
	)
	return api.EcosystemCoveragePercentages{
		Exact:       float64(tenths[0]) / coveragePercentScale,
		Major:       float64(tenths[1]) / coveragePercentScale,
		Minor:       float64(tenths[2]) / coveragePercentScale,
		Patch:       float64(tenths[3]) / coveragePercentScale,
		MajorHigher: float64(tenths[4]) / coveragePercentScale,
		MajorLower:  float64(tenths[5]) / coveragePercentScale,
		None:        float64(tenths[6]) / coveragePercentScale,
		NoCoverage:  float64(tenths[7]) / coveragePercentScale,
	}
}

func coverageCountValues(counts coveragePercentCounts) api.EcosystemCoverageCounts {
	return api.EcosystemCoverageCounts{
		Exact:       counts.exact,
		Major:       counts.major,
		Minor:       counts.minor,
		Patch:       counts.patch,
		MajorHigher: counts.majorHigher,
		MajorLower:  counts.majorLower,
		None:        counts.none,
		NoCoverage:  counts.noCoverage,
	}
}

// coveragePercentTenths returns each bucket in tenths of a percent.
// When distribute is set, leftover tenths go to the largest remainder so the result sums to 100.0.
// Equal remainders break toward the earlier bucket.
func coveragePercentTenths(counts [8]int, total int, distribute bool) [8]int {
	var tenths [8]int
	if total <= 0 {
		return tenths
	}
	const target = 100 * coveragePercentScale
	var remainders [8]int
	sum := 0
	for i, count := range counts {
		if count < 0 {
			count = 0
		}
		scaled := count * target
		tenths[i] = scaled / total
		remainders[i] = scaled % total
		sum += tenths[i]
	}
	if !distribute {
		return tenths
	}
	left := target - sum
	for left > 0 {
		best := 0
		for i := 1; i < len(remainders); i++ {
			if remainders[i] > remainders[best] {
				best = i
			}
		}
		tenths[best]++
		remainders[best] = -1
		left--
	}
	return tenths
}

type coveragePackageCount struct {
	Ecosystem    string
	MatchStatus  string
	MatchSegment string
	Count        int
}

type ecosystemCoverageBreakdown struct {
	percentages []api.EcosystemCoveragePercentages
	counts      []api.EcosystemCoverageCounts
}

func (d coverageReportDaoImpl) ecosystemCoverage(ctx context.Context, reportUUID string, summary models.EcosystemCoverageSummary) (ecosystemCoverageBreakdown, error) {
	var rows []coveragePackageCount
	err := d.db.WithContext(ctx).
		Model(&models.CoverageReportPackage{}).
		Select("ecosystem, match_status, match_segment, COUNT(*) AS count").
		Where("coverage_report_uuid = ?", reportUUID).
		Group("ecosystem, match_status, match_segment").
		Scan(&rows).Error
	if err != nil {
		return ecosystemCoverageBreakdown{}, d.toApiError(err)
	}

	byEcosystem := map[string]coveragePercentCounts{}
	for _, row := range rows {
		counts := byEcosystem[row.Ecosystem]
		counts.add(row.MatchStatus, row.MatchSegment, row.Count)
		byEcosystem[row.Ecosystem] = counts
	}

	percentages := make([]api.EcosystemCoveragePercentages, len(summary))
	counts := make([]api.EcosystemCoverageCounts, len(summary))
	for i, entry := range summary {
		bucket := byEcosystem[entry.Ecosystem]
		percentages[i] = coveragePercentValues(bucket, entry.Total)
		percentages[i].Ecosystem = entry.Ecosystem
		counts[i] = coverageCountValues(bucket)
		counts[i].Ecosystem = entry.Ecosystem
	}
	return ecosystemCoverageBreakdown{percentages: percentages, counts: counts}, nil
}
