package contract

import (
	"strings"
	"testing"

	"yijie/internal/jellyfin"
)

// rm18Seasons is the fixture Seasons payload: one Season item (id must be
// referenced by every episode's SeasonId field).
func rm18Seasons() []jellyfin.BaseItemDto {
	return []jellyfin.BaseItemDto{{Id: "season-1", Type: "Season", Name: "Season 1"}}
}

func rm18Episode(id string, indexNumber *int, seasonID, seriesID, parentID string, parentIndexNumber *int) jellyfin.BaseItemDto {
	return jellyfin.BaseItemDto{
		Id:                id,
		Type:              "Episode",
		SeriesId:          seriesID,
		SeasonId:          seasonID,
		ParentId:          parentID,
		IndexNumber:       indexNumber,
		ParentIndexNumber: parentIndexNumber,
	}
}

func rm18IntPtr(v int) *int { return &v }

func rm18HappyPathEpisodes(seriesID string) []jellyfin.BaseItemDto {
	return []jellyfin.BaseItemDto{
		rm18Episode("ep-1", rm18IntPtr(1), "season-1", seriesID, "season-1", rm18IntPtr(1)),
		rm18Episode("ep-2", rm18IntPtr(2), "season-1", seriesID, "season-1", rm18IntPtr(1)),
	}
}

func rm18ViolationsByScenario(t *testing.T, name string, episodes []jellyfin.BaseItemDto, total int) []string {
	t.Helper()
	v := verifyEpisodesSeedContract(episodes, total, rm18Seasons(), "series-1")
	t.Logf("scenario %q violations: %v", name, v)
	return v
}

// TestRM18HappyPathSeedContractPasses is the control scenario: the exact seeded
// payload with correct field ownership must produce zero violations.
func TestRM18HappyPathSeedContractPasses(t *testing.T) {
	if v := rm18ViolationsByScenario(t, "happy path", rm18HappyPathEpisodes("series-1"), 2); len(v) != 0 {
		t.Fatalf("happy path must pass with zero violations, got: %v", v)
	}
}

// TestRM18DetectsMissingEpisode: an empty or partial payload must be flagged
// (this was the original R-M18 defect — a bare HTTP 200 with an empty list).
func TestRM18DetectsMissingEpisode(t *testing.T) {
	v := rm18ViolationsByScenario(t, "empty list", nil, 0)
	if len(v) == 0 {
		t.Fatal("empty Episodes payload must be flagged")
	}
	v = rm18ViolationsByScenario(t, "one episode missing", rm18HappyPathEpisodes("series-1")[:1], 1)
	if len(v) == 0 {
		t.Fatal("partial Episodes payload (1 of 2 seeded) must be flagged")
	}
}

// TestRM18DetectsDuplicateProjectionRows: duplicate Episode rows (the R-M07
// class of projection defect) must be flagged — the seed count is exact, not
// "at least N", and item ids must be unique.
func TestRM18DetectsDuplicateProjectionRows(t *testing.T) {
	eps := rm18HappyPathEpisodes("series-1")
	eps = append(eps, eps[0]) // duplicate projection row
	v := rm18ViolationsByScenario(t, "duplicate row", eps, 3)
	if len(v) == 0 {
		t.Fatal("duplicate Episode projection row must be flagged (exact seed count)")
	}
}

// TestRM18DetectsWrongSeasonOwnership: SeasonId must reference a real Season
// item returned by /Seasons; episodes split across a phantom season are a
// hierarchy-projection defect.
func TestRM18DetectsWrongSeasonOwnership(t *testing.T) {
	eps := []jellyfin.BaseItemDto{
		rm18Episode("ep-1", rm18IntPtr(1), "season-1", "series-1", "season-1", rm18IntPtr(1)),
		rm18Episode("ep-2", rm18IntPtr(2), "season-ghost", "series-1", "season-1", rm18IntPtr(1)),
	}
	v := rm18ViolationsByScenario(t, "phantom season", eps, 2)
	if len(v) == 0 {
		t.Fatal("SeasonId pointing to a non-existent Season item must be flagged")
	}
}

// TestRM18DetectsWrongEpisodeNumbers: IndexNumber must be exactly the seeded
// episode numbers {1,2} with no duplicates or gaps.
func TestRM18DetectsWrongEpisodeNumbers(t *testing.T) {
	eps := []jellyfin.BaseItemDto{
		rm18Episode("ep-1", rm18IntPtr(1), "season-1", "series-1", "season-1", rm18IntPtr(1)),
		rm18Episode("ep-2", rm18IntPtr(1), "season-1", "series-1", "season-1", rm18IntPtr(1)),
	}
	v := rm18ViolationsByScenario(t, "duplicate IndexNumber", eps, 2)
	if len(v) == 0 {
		t.Fatal("duplicate IndexNumber must be flagged")
	}

	eps = []jellyfin.BaseItemDto{
		rm18Episode("ep-1", nil, "season-1", "series-1", "season-1", rm18IntPtr(1)),
		rm18Episode("ep-2", rm18IntPtr(2), "season-1", "series-1", "season-1", rm18IntPtr(1)),
	}
	v = rm18ViolationsByScenario(t, "missing IndexNumber", eps, 2)
	if len(v) == 0 {
		t.Fatal("missing IndexNumber must be flagged")
	}
}

// TestRM18DetectsWrongSeasonNumber: ParentIndexNumber is the season number and
// must be 1 for the seeded Season 01 episodes.
func TestRM18DetectsWrongSeasonNumber(t *testing.T) {
	eps := []jellyfin.BaseItemDto{
		rm18Episode("ep-1", rm18IntPtr(1), "season-1", "series-1", "season-1", rm18IntPtr(1)),
		rm18Episode("ep-2", rm18IntPtr(2), "season-1", "series-1", "series-1", rm18IntPtr(2)),
	}
	v := rm18ViolationsByScenario(t, "wrong ParentIndexNumber", eps, 2)
	if len(v) == 0 {
		t.Fatal("ParentIndexNumber != 1 must be flagged")
	}
}

// TestRM18DetectsWrongParentAndSeriesOwnership: SeriesId must point back to
// the requested Series item, and ParentId must point to the episode's own
// Season item (Jellyfin navigates Episodes up via ParentId -> Season).
func TestRM18DetectsWrongParentAndSeriesOwnership(t *testing.T) {
	eps := []jellyfin.BaseItemDto{
		rm18Episode("ep-1", rm18IntPtr(1), "season-1", "series-1", "other-season", rm18IntPtr(1)),
		rm18Episode("ep-2", rm18IntPtr(2), "season-1", "series-1", "season-1", rm18IntPtr(1)),
	}
	v := rm18ViolationsByScenario(t, "wrong ParentId", eps, 2)
	if len(v) == 0 {
		t.Fatal("ParentId not pointing to the episode's Season item must be flagged")
	}

	eps = []jellyfin.BaseItemDto{
		rm18Episode("ep-1", rm18IntPtr(1), "season-1", "series-1", "season-1", rm18IntPtr(1)),
		rm18Episode("ep-2", rm18IntPtr(2), "season-1", "series-9", "season-1", rm18IntPtr(1)),
	}
	v = rm18ViolationsByScenario(t, "wrong SeriesId", eps, 2)
	if len(v) == 0 {
		t.Fatal("SeriesId not pointing to the Series item must be flagged")
	}
}

// TestRM18ViolationDetailIsActionable: violations must name the offending item
// and field so the detail line in the report pinpoints the defect.
func TestRM18ViolationDetailIsActionable(t *testing.T) {
	eps := []jellyfin.BaseItemDto{
		rm18Episode("ep-1", rm18IntPtr(1), "season-ghost", "series-1", "season-1", rm18IntPtr(1)),
		rm18Episode("ep-2", rm18IntPtr(2), "season-ghost", "series-1", "season-1", rm18IntPtr(1)),
	}
	v := verifyEpisodesSeedContract(eps, 2, rm18Seasons(), "series-1")
	if len(v) == 0 {
		t.Fatal("phantom season payload must be flagged")
	}
	joined := strings.Join(v, "; ")
	for _, want := range []string{"ep-1", "ep-2", "SeasonId"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("violation detail must mention %q, got: %s", want, joined)
		}
	}
}
