-- R-M06 / R-M07 (B2-1, B2-2): derive episode-local LocalKey and repair two-level
-- Series->Episode projection hierarchy for existing databases.

UPDATE media_works
SET local_key = (
        SELECT CASE
            WHEN COALESCE(p.local_key, '') != ''
                THEN p.local_key || ':S' || printf('%02d', COALESCE(media_works.season_number, 0)) || 'E' || printf('%02d', COALESCE(media_works.episode_number, 0))
            ELSE 'series:' || lower(COALESCE(NULLIF(p.original_title, ''), p.title, ''))
                || ':S' || printf('%02d', COALESCE(media_works.season_number, 0)) || 'E' || printf('%02d', COALESCE(media_works.episode_number, 0))
        END
        FROM media_works p WHERE p.id = media_works.parent_work_id
    ),
    canonical_keys_json = CASE
        WHEN json_valid(COALESCE(media_works.canonical_keys_json, '{}')) THEN json_set(
            media_works.canonical_keys_json, '$.local_key',
            (SELECT CASE
                WHEN COALESCE(p.local_key, '') != ''
                    THEN p.local_key || ':S' || printf('%02d', COALESCE(media_works.season_number, 0)) || 'E' || printf('%02d', COALESCE(media_works.episode_number, 0))
                ELSE 'series:' || lower(COALESCE(NULLIF(p.original_title, ''), p.title, ''))
                    || ':S' || printf('%02d', COALESCE(media_works.season_number, 0)) || 'E' || printf('%02d', COALESCE(media_works.episode_number, 0))
            END
            FROM media_works p WHERE p.id = media_works.parent_work_id)
        )
        ELSE media_works.canonical_keys_json
    END
WHERE kind = 'episode'
  AND COALESCE(parent_work_id, '') != ''
  AND EXISTS (SELECT 1 FROM media_works p WHERE p.id = media_works.parent_work_id)
  AND episode_number > 0
  AND (
      COALESCE(local_key, '') = (SELECT COALESCE(p.local_key, '') FROM media_works p WHERE p.id = media_works.parent_work_id)
      OR COALESCE(local_key, '') NOT LIKE ('%:S' || printf('%02d', COALESCE(media_works.season_number, 0)) || 'E' || printf('%02d', COALESCE(media_works.episode_number, 0)))
  );

-- Repair projected Episode media_items hierarchy: series_id must reference the Series item,
-- never the library ID, and two-level contract leaves season_id NULL (R-M07).
UPDATE media_items
SET series_id = (
        SELECT si.id FROM media_items si
        JOIN media_works pw ON pw.id = si.work_id
        WHERE pw.id = (SELECT w.parent_work_id FROM media_works w WHERE w.id = media_items.work_id)
          AND si.library_id = media_items.library_id
        LIMIT 1
    ),
    parent_id = (
        SELECT si.id FROM media_items si
        JOIN media_works pw ON pw.id = si.work_id
        WHERE pw.id = (SELECT w.parent_work_id FROM media_works w WHERE w.id = media_items.work_id)
          AND si.library_id = media_items.library_id
        LIMIT 1
    ),
    season_id = NULL
WHERE type = 'Episode'
  AND COALESCE(work_id, '') != ''
  AND EXISTS (SELECT 1 FROM media_works w WHERE w.id = media_items.work_id AND w.kind = 'episode' AND w.parent_work_id != '')
  AND EXISTS (
      SELECT 1 FROM media_items si
      JOIN media_works pw ON pw.id = si.work_id
      WHERE pw.id = (SELECT w.parent_work_id FROM media_works w WHERE w.id = media_items.work_id)
        AND si.library_id = media_items.library_id
  );
