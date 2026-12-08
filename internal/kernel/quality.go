package kernel

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"
)

// QualityRules specifies deterministic candidate scoring preferences and hard acceptance gates.
type QualityRules struct {
	PreferredResolutions []string `json:"preferred_resolutions,omitempty"`
	MinResolution        string   `json:"min_resolution,omitempty"`
	PreferredHDR         []string `json:"preferred_hdr,omitempty"`
	RequireHDR           bool     `json:"require_hdr,omitempty"`
	PreferHDR            bool     `json:"prefer_hdr,omitempty"`
	PreferredCodecs      []string `json:"preferred_codecs,omitempty"`
	PreferredSubtitles   []string `json:"preferred_subtitles,omitempty"`
	RequireSubtitles     bool     `json:"require_subtitles,omitempty"`
	MinSizeBytes         int64    `json:"min_size_bytes,omitempty"`
	MaxSizeBytes         int64    `json:"max_size_bytes,omitempty"`
	MinConfidence        float64  `json:"min_confidence,omitempty"`
	MinScore             float64  `json:"min_score,omitempty"`
	ExcludeKeywords      []string `json:"exclude_keywords,omitempty"`
}

// QualityProfile is a named scoring policy stored in quality_profiles.
type QualityProfile struct {
	ID          string       `json:"id"`
	Name        string       `json:"name"`
	Description string       `json:"description,omitempty"`
	Rules       QualityRules `json:"rules"`
	IsDefault   bool         `json:"is_default"`
	CreatedAt   string       `json:"created_at,omitempty"`
	UpdatedAt   string       `json:"updated_at,omitempty"`
}

// Candidate is a normalized external acquisition candidate returned by a CandidateResolver.
type Candidate struct {
	CandidateID      string         `json:"candidate_id"`
	ResolverPluginID string         `json:"resolver_plugin_id,omitempty"`
	Title            string         `json:"title"`
	Resolution       string         `json:"resolution,omitempty"`
	Codec            string         `json:"codec,omitempty"`
	HDR              string         `json:"hdr,omitempty"`
	SubtitleTags     []string       `json:"subtitle_tags,omitempty"`
	SizeBytes        int64          `json:"size_bytes,omitempty"`
	Confidence       float64        `json:"confidence"`
	ResourceToken    string         `json:"resource_token"`
	ProviderHint     string         `json:"provider_hint,omitempty"`
	Extra            map[string]any `json:"extra,omitempty"`
}

// ScoreBreakdown exposes individual deterministic scoring components for auditability.
type ScoreBreakdown struct {
	Resolution float64 `json:"resolution"`
	HDR        float64 `json:"hdr"`
	Codec      float64 `json:"codec"`
	Subtitle   float64 `json:"subtitle"`
	Size       float64 `json:"size"`
	Confidence float64 `json:"confidence"`
}

// ScoredCandidate combines a Candidate with its deterministic score and eligibility verdict.
type ScoredCandidate struct {
	Candidate     Candidate      `json:"candidate"`
	Score         float64        `json:"score"`
	Eligible      bool           `json:"eligible"`
	RejectReasons []string       `json:"reject_reasons,omitempty"`
	Breakdown     ScoreBreakdown `json:"breakdown"`
}

// DefaultQualityProfile returns the built-in balanced 1080p profile.
func DefaultQualityProfile() QualityProfile {
	return QualityProfile{
		ID:          "balanced_1080p",
		Name:        "Balanced 1080p",
		Description: "Prefer 1080p HEVC/H264 with Chinese subtitles and moderate file size.",
		IsDefault:   true,
		Rules: QualityRules{
			PreferredResolutions: []string{"1080p", "2160p", "720p"},
			MinResolution:        "720p",
			PreferredHDR:         []string{"hdr10", "dv", "sdr"},
			PreferredCodecs:      []string{"hevc", "h265", "av1", "h264"},
			PreferredSubtitles:   []string{"zh", "chs", "cht", "chinese"},
			MinSizeBytes:         100 * 1024 * 1024,
			MaxSizeBytes:         20 * 1024 * 1024 * 1024,
			MinConfidence:        0.75,
			MinScore:             50,
		},
	}
}

// ScoreCandidate deterministically evaluates cand against profile.
func ScoreCandidate(profile QualityProfile, cand Candidate) ScoredCandidate {
	rules := profile.Rules
	var reasons []string
	var bd ScoreBreakdown

	titleLower := strings.ToLower(cand.Title)
	for _, kw := range rules.ExcludeKeywords {
		k := strings.ToLower(strings.TrimSpace(kw))
		if k != "" && strings.Contains(titleLower, k) {
			reasons = append(reasons, fmt.Sprintf("excluded_keyword:%s", k))
		}
	}

	// 1. Resolution (up to 35 pts)
	res := normalizeResolution(cand.Resolution)
	resRank := resolutionRank(res)
	minRes := normalizeResolution(rules.MinResolution)
	minRank := resolutionRank(minRes)
	if minRank > 0 && resRank < minRank {
		reasons = append(reasons, fmt.Sprintf("below_min_resolution:%s<%s", res, minRes))
	}
	bd.Resolution = scorePreference(res, rules.PreferredResolutions, normalizeResolution, 35, 10, 8)

	// 2. HDR (up to 15 pts)
	hdr := normalizeHDR(cand.HDR)
	isHDR := hdr != "" && hdr != "sdr"
	if rules.RequireHDR && !isHDR {
		reasons = append(reasons, "missing_required_hdr")
	}
	prefHDR := rules.PreferredHDR
	if len(prefHDR) == 0 && rules.PreferHDR {
		prefHDR = []string{"dv", "hdr10+", "hdr10", "hlg"}
	}
	bd.HDR = scorePreference(hdr, prefHDR, normalizeHDR, 15, 4, 3)

	// 3. Codec (up to 15 pts)
	codec := normalizeCodec(cand.Codec)
	bd.Codec = scorePreference(codec, rules.PreferredCodecs, normalizeCodec, 15, 4, 3)

	// 4. Subtitle tags (up to 15 pts)
	subMatched := matchSubtitleTags(cand.SubtitleTags, rules.PreferredSubtitles)
	if subMatched {
		bd.Subtitle = 15
	} else if len(cand.SubtitleTags) > 0 && len(rules.PreferredSubtitles) == 0 {
		bd.Subtitle = 10
	}
	if rules.RequireSubtitles && !subMatched {
		reasons = append(reasons, "missing_required_subtitles")
	}

	// 5. Size limits (up to 10 pts)
	sizeOK := true
	if rules.MinSizeBytes > 0 && cand.SizeBytes > 0 && cand.SizeBytes < rules.MinSizeBytes {
		reasons = append(reasons, "below_min_size")
		sizeOK = false
	}
	if rules.MaxSizeBytes > 0 && cand.SizeBytes > rules.MaxSizeBytes {
		reasons = append(reasons, "exceeds_max_size")
		sizeOK = false
	}
	if sizeOK && cand.SizeBytes > 0 {
		bd.Size = 10
	} else if sizeOK {
		bd.Size = 5
	}

	// 6. Confidence (up to 10 pts)
	conf := clamp(cand.Confidence, 0, 1)
	if rules.MinConfidence > 0 && conf < rules.MinConfidence {
		reasons = append(reasons, fmt.Sprintf("low_confidence:%.2f<%.2f", conf, rules.MinConfidence))
	}
	bd.Confidence = math.Round(conf*100) / 10 // 0.0 .. 10.0

	total := math.Round((bd.Resolution+bd.HDR+bd.Codec+bd.Subtitle+bd.Size+bd.Confidence)*100) / 100
	if rules.MinScore > 0 && total < rules.MinScore {
		reasons = append(reasons, fmt.Sprintf("below_min_score:%.1f<%.1f", total, rules.MinScore))
	}

	return ScoredCandidate{
		Candidate:     cand,
		Score:         total,
		Eligible:      len(reasons) == 0,
		RejectReasons: reasons,
		Breakdown:     bd,
	}
}

// RankCandidates scores and deterministically sorts candidates best-first.
func RankCandidates(profile QualityProfile, candidates []Candidate) []ScoredCandidate {
	scored := make([]ScoredCandidate, 0, len(candidates))
	for _, c := range candidates {
		scored = append(scored, ScoreCandidate(profile, c))
	}
	sort.SliceStable(scored, func(i, j int) bool {
		a, b := scored[i], scored[j]
		if a.Eligible != b.Eligible {
			return a.Eligible
		}
		if a.Score != b.Score {
			return a.Score > b.Score
		}
		if a.Candidate.Confidence != b.Candidate.Confidence {
			return a.Candidate.Confidence > b.Candidate.Confidence
		}
		if a.Candidate.SizeBytes > 0 && b.Candidate.SizeBytes > 0 && a.Candidate.SizeBytes != b.Candidate.SizeBytes {
			return a.Candidate.SizeBytes < b.Candidate.SizeBytes
		}
		if a.Candidate.CandidateID != b.Candidate.CandidateID {
			return a.Candidate.CandidateID < b.Candidate.CandidateID
		}
		return a.Candidate.Title < b.Candidate.Title
	})
	return scored
}

func scorePreference(val string, preferred []string, norm func(string) string, topPts, stepPts, fallbackPts float64) float64 {
	if val == "" {
		return 0
	}
	if len(preferred) == 0 {
		return topPts
	}
	for idx, p := range preferred {
		if norm(p) == val {
			pts := topPts - float64(idx)*stepPts
			if pts < fallbackPts {
				return fallbackPts
			}
			return pts
		}
	}
	return fallbackPts
}

func normalizeResolution(s string) string {
	v := strings.ToLower(strings.TrimSpace(s))
	switch v {
	case "2160p", "4k", "uhd", "3840x2160":
		return "2160p"
	case "1440p", "2k", "qhd":
		return "1440p"
	case "1080p", "fhd", "1920x1080":
		return "1080p"
	case "720p", "hd", "1280x720":
		return "720p"
	case "480p", "sd", "576p":
		return "480p"
	default:
		return v
	}
}

func resolutionRank(res string) int {
	switch normalizeResolution(res) {
	case "2160p":
		return 5
	case "1440p":
		return 4
	case "1080p":
		return 3
	case "720p":
		return 2
	case "480p":
		return 1
	default:
		return 0
	}
}

func normalizeCodec(s string) string {
	v := strings.ToLower(strings.TrimSpace(s))
	switch v {
	case "hevc", "h265", "h.265", "x265":
		return "hevc"
	case "h264", "h.264", "x264", "avc":
		return "h264"
	case "av1":
		return "av1"
	case "vp9":
		return "vp9"
	default:
		return v
	}
}

func normalizeHDR(s string) string {
	v := strings.ToLower(strings.TrimSpace(s))
	switch v {
	case "", "sdr", "none":
		return "sdr"
	case "dv", "dovi", "dolby vision", "dolby_vision", "dolbyvision":
		return "dv"
	case "hdr10+", "hdr10plus":
		return "hdr10+"
	case "hdr", "hdr10":
		return "hdr10"
	case "hlg":
		return "hlg"
	default:
		return v
	}
}

func normalizeSubtitleTag(s string) string {
	v := strings.ToLower(strings.TrimSpace(s))
	switch v {
	case "zh", "zh-cn", "zh-tw", "zh-hk", "zh-hans", "zh-hant", "chs", "cht", "chinese", "chi", "zho", "简体", "繁体", "中字", "中英", "双语":
		return "zh"
	case "en", "eng", "english":
		return "en"
	case "ja", "jp", "jpn", "japanese":
		return "ja"
	default:
		return v
	}
}

func matchSubtitleTags(candidateTags, preferred []string) bool {
	if len(candidateTags) == 0 || len(preferred) == 0 {
		return false
	}
	prefSet := make(map[string]struct{}, len(preferred)*2)
	for _, p := range preferred {
		raw := strings.ToLower(strings.TrimSpace(p))
		if raw != "" {
			prefSet[raw] = struct{}{}
			prefSet[normalizeSubtitleTag(raw)] = struct{}{}
		}
	}
	for _, t := range candidateTags {
		raw := strings.ToLower(strings.TrimSpace(t))
		if raw == "" {
			continue
		}
		if _, ok := prefSet[raw]; ok {
			return true
		}
		if _, ok := prefSet[normalizeSubtitleTag(raw)]; ok {
			return true
		}
	}
	return false
}

func clamp(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// GetQualityProfile loads a QualityProfile by ID (falling back to the default profile when id is empty).
func GetQualityProfile(ctx context.Context, db *sql.DB, id string) (*QualityProfile, error) {
	var row *sql.Row
	if strings.TrimSpace(id) == "" {
		row = db.QueryRowContext(ctx, `
			SELECT id, name, description, rules_json, is_default, created_at, updated_at
			FROM quality_profiles ORDER BY is_default DESC, created_at ASC LIMIT 1
		`)
	} else {
		row = db.QueryRowContext(ctx, `
			SELECT id, name, description, rules_json, is_default, created_at, updated_at
			FROM quality_profiles WHERE id = ?
		`, id)
	}
	var p QualityProfile
	var rulesJSON string
	var isDef int
	if err := row.Scan(&p.ID, &p.Name, &p.Description, &rulesJSON, &isDef, &p.CreatedAt, &p.UpdatedAt); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			if strings.TrimSpace(id) == "" {
				def := DefaultQualityProfile()
				return &def, nil
			}
			return nil, fmt.Errorf("%w: quality profile %s", ErrNotFound, id)
		}
		return nil, err
	}
	p.IsDefault = isDef != 0
	if err := json.Unmarshal([]byte(rulesJSON), &p.Rules); err != nil {
		return nil, fmt.Errorf("parse quality profile %s rules: %w", p.ID, err)
	}
	return &p, nil
}

// ValidateQualityProfile validates profile metadata and scoring rule invariants.
func ValidateQualityProfile(p QualityProfile) error {
	if strings.TrimSpace(p.Name) == "" {
		return fmt.Errorf("%w: profile name is required", ErrInvalidInput)
	}
	r := p.Rules
	if r.MinResolution != "" && resolutionRank(r.MinResolution) == 0 {
		return fmt.Errorf("%w: unrecognized min_resolution %q", ErrInvalidInput, r.MinResolution)
	}
	for _, res := range r.PreferredResolutions {
		if strings.TrimSpace(res) != "" && resolutionRank(res) == 0 {
			return fmt.Errorf("%w: unrecognized preferred resolution %q", ErrInvalidInput, res)
		}
	}
	if r.MinSizeBytes < 0 || r.MaxSizeBytes < 0 {
		return fmt.Errorf("%w: size bounds must be non-negative", ErrInvalidInput)
	}
	if r.MinSizeBytes > 0 && r.MaxSizeBytes > 0 && r.MinSizeBytes > r.MaxSizeBytes {
		return fmt.Errorf("%w: min_size_bytes cannot exceed max_size_bytes", ErrInvalidInput)
	}
	if r.MinConfidence < 0 || r.MinConfidence > 1 {
		return fmt.Errorf("%w: min_confidence must be between 0 and 1", ErrInvalidInput)
	}
	if r.MinScore < 0 || r.MinScore > 100 {
		return fmt.Errorf("%w: min_score must be between 0 and 100", ErrInvalidInput)
	}
	return nil
}

// UpsertQualityProfile validates and creates or updates a QualityProfile in SQLite.
func UpsertQualityProfile(ctx context.Context, db *sql.DB, p QualityProfile) (*QualityProfile, error) {
	if err := ValidateQualityProfile(p); err != nil {
		return nil, err
	}
	p.Name = strings.TrimSpace(p.Name)
	if strings.TrimSpace(p.ID) == "" {
		p.ID = newKernelID("qp")
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	rulesJSON, err := json.Marshal(p.Rules)
	if err != nil {
		return nil, err
	}
	isDef := 0
	if p.IsDefault {
		isDef = 1
	}

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	if p.IsDefault {
		if _, err := tx.ExecContext(ctx, `UPDATE quality_profiles SET is_default = 0 WHERE id != ? AND is_default = 1`, p.ID); err != nil {
			return nil, err
		}
	}
	_, err = tx.ExecContext(ctx, `
		INSERT INTO quality_profiles(id, name, description, rules_json, is_default, created_at, updated_at)
		VALUES(?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			name = excluded.name,
			description = excluded.description,
			rules_json = excluded.rules_json,
			is_default = excluded.is_default,
			updated_at = excluded.updated_at
	`, p.ID, p.Name, p.Description, string(rulesJSON), isDef, now, now)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return GetQualityProfile(ctx, db, p.ID)
}

// DeleteQualityProfile safely deletes a non-default QualityProfile that is not referenced by any WorkIntent.
func DeleteQualityProfile(ctx context.Context, db *sql.DB, id string) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return fmt.Errorf("%w: quality profile id is required", ErrInvalidInput)
	}
	var isDef int
	if err := db.QueryRowContext(ctx, `SELECT is_default FROM quality_profiles WHERE id = ?`, id).Scan(&isDef); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: quality profile %s", ErrNotFound, id)
		}
		return err
	}
	if isDef != 0 {
		return fmt.Errorf("%w: cannot delete default quality profile %q", ErrInvalidInput, id)
	}
	var refCount int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(1) FROM work_intents WHERE quality_profile_id = ?`, id).Scan(&refCount); err != nil {
		return err
	}
	if refCount > 0 {
		return fmt.Errorf("%w: quality profile %q is referenced by %d work intent(s)", ErrInvalidInput, id, refCount)
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM quality_profiles WHERE id = ?`, id); err != nil {
		return err
	}
	return nil
}

// ListQualityProfiles returns all configured quality profiles with the default profile first.
func ListQualityProfiles(ctx context.Context, db *sql.DB) ([]QualityProfile, error) {
	rows, err := db.QueryContext(ctx, `
		SELECT id, name, description, rules_json, is_default, created_at, updated_at
		FROM quality_profiles ORDER BY is_default DESC, name ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []QualityProfile
	for rows.Next() {
		var p QualityProfile
		var rulesJSON string
		var isDef int
		if err := rows.Scan(&p.ID, &p.Name, &p.Description, &rulesJSON, &isDef, &p.CreatedAt, &p.UpdatedAt); err != nil {
			return nil, err
		}
		p.IsDefault = isDef != 0
		_ = json.Unmarshal([]byte(rulesJSON), &p.Rules)
		out = append(out, p)
	}
	return out, rows.Err()
}
