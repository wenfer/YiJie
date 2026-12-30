package kernel

import (
	"context"
	"database/sql"
	"time"
)

// PlaybackProgressPolicy configures played/resume thresholds when recording playback progress.
type PlaybackProgressPolicy struct {
	PlayedThresholdPct  float64
	ResumeMinPct        float64
	ResumeMinRemMinutes float64
}

// RecordPlaybackProgress computes played/resume state and persists it to user_work_state
// (single authoritative source per R-M09) when work_id is bound, or falls back to
// user_item_data for unlinked items. Callers must hold their playback mutex.
func RecordPlaybackProgress(
	ctx context.Context,
	db *sql.DB,
	wg *WorkGraph,
	userID, itemID string,
	positionTicks int64,
	isStop bool,
	policy PlaybackProgressPolicy,
) {
	if db == nil || userID == "" || itemID == "" {
		return
	}
	var runtimeTicks int64
	var workID string
	_ = db.QueryRowContext(ctx, `SELECT runtime_ticks, COALESCE(work_id, '') FROM media_items WHERE id = ?`, itemID).Scan(&runtimeTicks, &workID)

	playedPct := policy.PlayedThresholdPct
	if playedPct <= 0 {
		playedPct = 90
	}
	resumeMinPct := policy.ResumeMinPct
	if resumeMinPct <= 0 {
		resumeMinPct = 5
	}
	resumeMinRemTicks := int64(policy.ResumeMinRemMinutes * 60 * 10_000_000)
	if resumeMinRemTicks <= 0 {
		resumeMinRemTicks = 5 * 60 * 10_000_000
	}

	var curPlayed, curPlayCount, curFav int
	if workID != "" && wg != nil {
		// Single authoritative source: user_work_state (R-M09); never merge with stale projection.
		if st, wErr := wg.GetUserWorkState(ctx, userID, workID); wErr == nil && st != nil {
			if st.Played {
				curPlayed = 1
			}
			curPlayCount = st.PlayCount
			if st.IsFavorite {
				curFav = 1
			}
		}
	} else {
		_ = db.QueryRowContext(ctx, `SELECT played, play_count, is_favorite FROM user_item_data WHERE user_id = ? AND item_id = ?`, userID, itemID).
			Scan(&curPlayed, &curPlayCount, &curFav)
	}

	savedPos := positionTicks
	played := curPlayed
	playCount := curPlayCount

	if runtimeTicks > 0 && positionTicks > 0 {
		pct := float64(positionTicks) / float64(runtimeTicks) * 100
		remTicks := runtimeTicks - positionTicks
		if pct >= playedPct {
			played = 1
			if isStop {
				savedPos = 0
				playCount++
			}
		} else if isStop && pct <= resumeMinPct && remTicks > resumeMinRemTicks {
			// FR-44: <=5% and remaining >5min -> do not store resume point.
			savedPos = 0
		}
	} else if runtimeTicks == 0 && isStop && positionTicks > 0 && positionTicks < 30*10_000_000 {
		// Ignore fleeting accidental opens on unprobed STRM items (<30s).
		savedPos = 0
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	if workID != "" && wg != nil {
		playedBool := played != 0
		_, _ = wg.PatchUserWorkState(ctx, UserWorkStatePatch{
			UserID: userID, WorkID: workID,
			PositionTicks: &savedPos,
			Played:        &playedBool,
			PlayCount:     &playCount,
			LastPlayedAt:  &now,
		})
		return
	}
	_, _ = db.ExecContext(ctx, `
		INSERT INTO user_item_data(user_id, item_id, position_ticks, played, play_count, is_favorite, last_played_at, updated_at)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(user_id, item_id) DO UPDATE SET
			position_ticks = excluded.position_ticks,
			played = excluded.played,
			play_count = excluded.play_count,
			is_favorite = excluded.is_favorite,
			last_played_at = excluded.last_played_at,
			updated_at = excluded.updated_at
	`, userID, itemID, savedPos, played, playCount, curFav, now, now)
}
