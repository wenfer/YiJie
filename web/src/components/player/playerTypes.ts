export interface PlayerSource {
  id: string
  label: string
  kind: string
  source_kind?: 'local' | 'virtual' | 'live'
  provider_id?: string
  resolution?: string
  hdr?: boolean
  health_state?: string
  container: string
  video_codec: string
  audio_codec: string
  width: number
  height: number
  bitrate: number
  size_bytes: number
  runtime_sec: number
  is_strm_live?: boolean
}

export interface PlayerAudioTrack {
  index: number
  relative_index: number
  codec: string
  channels: number
  channel_layout?: string
  language?: string
  title?: string
  label: string
  is_default: boolean
}

export interface PlayerSubtitleTrack {
  id: string
  source_id: string
  index: number
  relative_index: number
  codec: string
  language?: string
  title?: string
  label: string
  is_external: boolean
  is_default: boolean
  is_bitmap: boolean
  is_ass: boolean
  can_burn_in: boolean
  vtt_url?: string
}

export interface PlayerChapter {
  title?: string
  start_sec: number
  end_sec: number
  is_intro: boolean
}

export interface PlayerThumbnail {
  index: number
  timestamp_ms: number
  url: string
}

export interface PlayerQualityPreset {
  id: string
  label: string
  width?: number
  height?: number
  max_bitrate?: number
}

export interface PlayerEpisodeItem {
  id: string
  title: string
  season_number: number
  episode_number: number
  runtime_sec: number
  position_sec: number
  played: boolean
  has_poster: boolean
}

export interface PlayerSeason {
  season_number: number
  episodes: PlayerEpisodeItem[]
}

export interface PlayerSessionData {
  play_session_id: string
  item_id: string
  library_id: string
  type: string
  title: string
  series_id?: string
  series_title?: string
  season_number?: number
  episode_number?: number
  runtime_sec: number
  resume_sec: number
  has_poster: boolean
  has_backdrop: boolean
  active_source_id: string
  active_container: string
  active_video_codec: string
  active_audio_codec: string
  active_width: number
  active_height: number
  active_bitrate: number
  dynamic_range?: string
  transcode_allowed: boolean
  sources: PlayerSource[]
  audio_tracks: PlayerAudioTrack[]
  subtitle_tracks: PlayerSubtitleTrack[]
  chapters: PlayerChapter[]
  thumbnails: PlayerThumbnail[]
  quality_presets: PlayerQualityPreset[]
  seasons?: PlayerSeason[]
  prev_episode_id?: string
  next_episode_id?: string
  stream_url: string
}

export interface PlayerTranscodeStatus {
  active: boolean
  id?: string
  actual_backend?: string
  requested_backend?: string
  bitrate?: number
  video_bitrate?: number
  target_width?: number
  target_height?: number
  buffered_ahead_sec?: number
  throttled?: boolean
  status?: string
}
