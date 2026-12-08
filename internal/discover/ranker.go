package discover

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"time"
	"unicode"
)

type scoredCandidate struct {
	Card           DiscoverCard
	GenreSlugs     []string
	VoteCount      int
	Popularity     float64
	OriginalLang   string
	SeedScore      float64
	SeedCount      int
	SeedTitle      string
	SeedKey        string
	BaseScore      float64
	PrimaryGenre   string
	NormalizedName string
}

// rankAndDiversify computes explainable scores and runs MMR re-ranking with consecutive-window diversity constraints.
func rankAndDiversify(cands []*scoredCandidate, prof *UserProfile, exclude map[string]bool, limit int, now time.Time) []DiscoverCard {
	if limit <= 0 {
		limit = 20
	}
	filtered := make([]*scoredCandidate, 0, len(cands))
	for _, c := range cands {
		if c == nil || c.Card.CanonicalKey == "" {
			continue
		}
		if exclude[c.Card.CanonicalKey] {
			continue
		}
		if prof != nil && prof.NotInterestedKeys[c.Card.CanonicalKey] {
			continue
		}
		c.BaseScore = computeBaseScore(c, prof, now)
		if len(c.GenreSlugs) > 0 {
			c.PrimaryGenre = c.GenreSlugs[0]
		}
		c.NormalizedName = normalizeTitlePrefix(c.Card.Title)
		filtered = append(filtered, c)
	}

	sort.SliceStable(filtered, func(i, j int) bool {
		if filtered[i].BaseScore == filtered[j].BaseScore {
			return filtered[i].Card.Rating > filtered[j].Card.Rating
		}
		return filtered[i].BaseScore > filtered[j].BaseScore
	})

	// Take Top-60 into MMR pool.
	pool := filtered
	if len(pool) > 60 {
		pool = pool[:60]
	}

	selected := make([]*scoredCandidate, 0, minInt(limit, len(pool)))
	used := make([]bool, len(pool))
	const lambdaMMR = 0.72

	for len(selected) < limit && len(selected) < len(pool) {
		bestIdx := -1
		bestVal := -math.MaxFloat64

		// First pass enforces consecutive-6-card diversity caps; fallback pass relaxes if pool is narrow.
		for pass := 0; pass < 2 && bestIdx == -1; pass++ {
			enforceWindow := pass == 0
			for i, cand := range pool {
				if used[i] {
					continue
				}
				if enforceWindow && violatesWindowCap(selected, cand) {
					continue
				}
				maxSim := 0.0
				for _, s := range selected {
					if sim := candidateSimilarity(cand, s); sim > maxSim {
						maxSim = sim
					}
				}
				mmr := lambdaMMR*cand.BaseScore - (1.0-lambdaMMR)*maxSim
				if mmr > bestVal {
					bestVal = mmr
					bestIdx = i
				}
			}
		}
		if bestIdx == -1 {
			break
		}
		used[bestIdx] = true
		selected = append(selected, pool[bestIdx])
	}

	out := make([]DiscoverCard, 0, len(selected))
	for _, s := range selected {
		card := s.Card
		if card.Reason == "" {
			card.Reason = buildCardReason(s, prof)
		}
		if card.Genres == nil {
			card.Genres = []string{}
		}
		out = append(out, card)
	}
	return out
}

func computeBaseScore(c *scoredCandidate, prof *UserProfile, now time.Time) float64 {
	// 1. Genre cosine similarity (0.38)
	sGenre := 0.5
	if prof != nil && len(prof.GenreWeights) > 0 && len(c.GenreSlugs) > 0 {
		var dot float64
		for _, slug := range c.GenreSlugs {
			dot += prof.GenreWeights[slug]
		}
		sGenre = clampFloat(dot/math.Sqrt(float64(len(c.GenreSlugs))), 0, 1)
	}

	// 2. Seed co-occurrence score (0.16)
	sSeed := clampFloat(c.SeedScore, 0, 1)
	if c.SeedCount > 1 {
		sSeed = math.Min(1.0, sSeed+0.15)
	}

	// 3. Bayesian rating quality (0.22): m=200, C=6.8
	votes := float64(c.VoteCount)
	if votes <= 0 {
		if c.Card.Provider == "douban" && c.Card.Rating > 0 {
			votes = 300
		} else {
			votes = 50
		}
	}
	rating := c.Card.Rating
	if rating <= 0 {
		rating = 6.5
	}
	rBayes := (votes*rating + 200.0*6.8) / (votes + 200.0)
	sQuality := clampFloat((rBayes-4.0)/5.5, 0, 1)
	if prof != nil && rating < prof.MinRating {
		sQuality *= 0.8
	}

	// 4. Era match (0.10)
	sEra := 0.5
	if c.Card.Year > 0 {
		if prof != nil && prof.MeanYear > 0 {
			sigma := math.Max(prof.StdYear, 8.0)
			diff := float64(c.Card.Year) - prof.MeanYear
			sEra = math.Exp(-(diff * diff) / (2.0 * sigma * sigma))
		} else {
			age := math.Max(0, float64(now.Year()-c.Card.Year))
			sEra = math.Exp(-age / 12.0)
		}
	}

	// 5. Freshness & popularity (0.08)
	ageYears := 5.0
	if c.Card.Year > 0 {
		ageYears = math.Max(0, float64(now.Year()-c.Card.Year))
	}
	fresh := math.Exp(-ageYears / 6.0)
	pop := 0.4
	if c.Popularity > 0 {
		pop = math.Min(1.0, math.Log1p(c.Popularity)/math.Log(500.0))
	}
	sFresh := 0.5*fresh + 0.5*pop

	// 6. Language match (0.06)
	sLang := 0.3
	if prof != nil && len(prof.LangWeights) > 0 && c.OriginalLang != "" {
		if w, ok := prof.LangWeights[c.OriginalLang]; ok {
			sLang = clampFloat(w, 0.2, 1.0)
		}
	}

	// 7. Feedback genre soft penalty
	penalty := 0.0
	if prof != nil && len(c.GenreSlugs) > 0 {
		if p, ok := prof.GenrePenalties[c.GenreSlugs[0]]; ok {
			penalty = p
		}
	}

	score := 0.38*sGenre + 0.16*sSeed + 0.22*sQuality + 0.10*sEra + 0.08*sFresh + 0.06*sLang - penalty
	if c.Card.InLibrary {
		score *= 0.85
	}
	return clampFloat(score, 0, 1)
}

func candidateSimilarity(a, b *scoredCandidate) float64 {
	sim := 0.60 * genreJaccard(a.GenreSlugs, b.GenreSlugs)
	if a.NormalizedName != "" && b.NormalizedName != "" && sharesFranchisePrefix(a.NormalizedName, b.NormalizedName) {
		sim += 0.25
	}
	if a.SeedKey != "" && a.SeedKey == b.SeedKey && a.Card.Year > 0 && a.Card.Year == b.Card.Year {
		sim += 0.15
	}
	return clampFloat(sim, 0, 1)
}

func genreJaccard(a, b []string) float64 {
	if len(a) == 0 || len(b) == 0 {
		return 0
	}
	setA := make(map[string]bool, len(a))
	for _, g := range a {
		setA[g] = true
	}
	inter := 0
	union := len(setA)
	for _, g := range b {
		if setA[g] {
			inter++
		} else {
			union++
		}
	}
	if union == 0 {
		return 0
	}
	return float64(inter) / float64(union)
}

func violatesWindowCap(selected []*scoredCandidate, cand *scoredCandidate) bool {
	if len(selected) == 0 {
		return false
	}
	start := len(selected) - 5
	if start < 0 {
		start = 0
	}
	window := selected[start:]
	if cand.PrimaryGenre != "" {
		gCount := 0
		for _, s := range window {
			if s.PrimaryGenre == cand.PrimaryGenre {
				gCount++
			}
		}
		if gCount >= 3 {
			return true
		}
	}
	if cand.SeedKey != "" {
		sCount := 0
		for _, s := range window {
			if s.SeedKey == cand.SeedKey {
				sCount++
			}
		}
		if sCount >= 2 {
			return true
		}
	}
	return false
}

func normalizeTitlePrefix(title string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(title)) {
		if unicode.IsLetter(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func sharesFranchisePrefix(a, b string) bool {
	if a == b {
		return true
	}
	ra, rb := []rune(a), []rune(b)
	minLen := len(ra)
	if len(rb) < minLen {
		minLen = len(rb)
	}
	if minLen < 3 {
		return false
	}
	prefixLen := 0
	for prefixLen < minLen && ra[prefixLen] == rb[prefixLen] {
		prefixLen++
	}
	return prefixLen >= 4 || (prefixLen == minLen && prefixLen >= 3)
}

func buildCardReason(c *scoredCandidate, prof *UserProfile) string {
	if prof == nil || !prof.HasHistory {
		return ""
	}
	if c.SeedTitle != "" {
		return fmt.Sprintf("因为看过《%s》", c.SeedTitle)
	}
	if len(prof.TopGenres) > 0 && len(c.GenreSlugs) > 0 {
		topLimit := minInt(2, len(prof.TopGenres))
		for _, slug := range c.GenreSlugs {
			for _, tg := range prof.TopGenres[:topLimit] {
				if slug == tg {
					return "你常看" + GenreName(slug)
				}
			}
		}
	}
	return ""
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
