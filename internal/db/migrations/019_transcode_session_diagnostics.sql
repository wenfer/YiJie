ALTER TABLE transcode_sessions ADD COLUMN device_path TEXT NOT NULL DEFAULT '';
ALTER TABLE transcode_sessions ADD COLUMN source_video_codec TEXT NOT NULL DEFAULT '';
ALTER TABLE transcode_sessions ADD COLUMN target_video_codec TEXT NOT NULL DEFAULT '';
ALTER TABLE transcode_sessions ADD COLUMN video_bitrate INTEGER NOT NULL DEFAULT 0;
ALTER TABLE transcode_sessions ADD COLUMN audio_bitrate INTEGER NOT NULL DEFAULT 0;
ALTER TABLE transcode_sessions ADD COLUMN target_width INTEGER NOT NULL DEFAULT 0;
ALTER TABLE transcode_sessions ADD COLUMN target_height INTEGER NOT NULL DEFAULT 0;
ALTER TABLE transcode_sessions ADD COLUMN ffmpeg_command TEXT NOT NULL DEFAULT '';
ALTER TABLE transcode_sessions ADD COLUMN exit_code INTEGER;
ALTER TABLE transcode_sessions ADD COLUMN stderr_tail TEXT NOT NULL DEFAULT '';
ALTER TABLE transcode_sessions ADD COLUMN stage_history_json TEXT NOT NULL DEFAULT '[]';

DELETE FROM transcode_sessions
WHERE status != 'running'
  AND id NOT IN (SELECT id FROM transcode_sessions ORDER BY started_at DESC LIMIT 5);
