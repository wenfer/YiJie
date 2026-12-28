-- R-M09 (B2-4): converge legacy user_item_data into authoritative user_work_state,
-- then make user_item_data a strict read-only projection of user_work_state.

INSERT INTO user_work_state(user_id, work_id, position_ticks, played, play_count, is_favorite, last_played_at, updated_at)
SELECT u.user_id, m.work_id,
       MAX(COALESCE(u.position_ticks, 0)),
       MAX(COALESCE(u.played, 0)),
       MAX(COALESCE(u.play_count, 0)),
       MAX(COALESCE(u.is_favorite, 0)),
       MAX(COALESCE(u.last_played_at, '')),
       MAX(COALESCE(u.updated_at, ''))
FROM user_item_data u
JOIN media_items m ON m.id = u.item_id
JOIN media_works mw ON mw.id = m.work_id
JOIN users usr ON usr.id = u.user_id
WHERE COALESCE(m.work_id, '') != ''
GROUP BY u.user_id, m.work_id
ON CONFLICT(user_id, work_id) DO UPDATE SET
    position_ticks = MAX(user_work_state.position_ticks, excluded.position_ticks),
    played = MAX(user_work_state.played, excluded.played),
    play_count = MAX(user_work_state.play_count, excluded.play_count),
    is_favorite = MAX(user_work_state.is_favorite, excluded.is_favorite),
    last_played_at = CASE WHEN excluded.last_played_at > COALESCE(user_work_state.last_played_at, '')
                          THEN excluded.last_played_at ELSE user_work_state.last_played_at END,
    updated_at = MAX(user_work_state.updated_at, excluded.updated_at);

UPDATE user_item_data
SET position_ticks = (
        SELECT COALESCE(w.position_ticks, 0) FROM user_work_state w
        JOIN media_items m ON m.work_id = w.work_id
        WHERE m.id = user_item_data.item_id AND w.user_id = user_item_data.user_id LIMIT 1
    ),
    played = (
        SELECT COALESCE(w.played, 0) FROM user_work_state w
        JOIN media_items m ON m.work_id = w.work_id
        WHERE m.id = user_item_data.item_id AND w.user_id = user_item_data.user_id LIMIT 1
    ),
    play_count = (
        SELECT COALESCE(w.play_count, 0) FROM user_work_state w
        JOIN media_items m ON m.work_id = w.work_id
        WHERE m.id = user_item_data.item_id AND w.user_id = user_item_data.user_id LIMIT 1
    ),
    is_favorite = (
        SELECT COALESCE(w.is_favorite, 0) FROM user_work_state w
        JOIN media_items m ON m.work_id = w.work_id
        WHERE m.id = user_item_data.item_id AND w.user_id = user_item_data.user_id LIMIT 1
    ),
    last_played_at = (
        SELECT COALESCE(w.last_played_at, '') FROM user_work_state w
        JOIN media_items m ON m.work_id = w.work_id
        WHERE m.id = user_item_data.item_id AND w.user_id = user_item_data.user_id LIMIT 1
    ),
    updated_at = (
        SELECT COALESCE(w.updated_at, '') FROM user_work_state w
        JOIN media_items m ON m.work_id = w.work_id
        WHERE m.id = user_item_data.item_id AND w.user_id = user_item_data.user_id LIMIT 1
    )
WHERE EXISTS (
    SELECT 1 FROM media_items m
    JOIN user_work_state w ON w.work_id = m.work_id AND w.user_id = user_item_data.user_id
    WHERE m.id = user_item_data.item_id
);
