/** 后端枚举值统一中文映射 */

export function mediaTypeLabel(t?: string): string {
  switch (t) {
    case 'movie':
    case 'Movie':
      return '电影'
    case 'series':
    case 'Series':
      return '剧集'
    case 'Season':
      return '季'
    case 'Episode':
      return '分集'
    case 'Video':
    case 'other':
      return '其他视频'
    default:
      return t || '-'
  }
}

export function scanStatusLabel(s?: string): string {
  switch (s) {
    case 'idle':
      return '空闲'
    case 'scanning':
      return '扫描中'
    case 'completed':
      return '已完成'
    case 'failed':
      return '失败'
    default:
      return s || '未知'
  }
}

export function scrapeStatusLabel(s?: string): string {
  switch (s) {
    case 'completed':
      return '已刮削'
    case 'partial_failed':
      return '部分失败'
    case 'scraping':
      return '刮削中'
    case 'unscraped':
      return '未刮削'
    case 'pending':
      return '待刮削'
    case 'failed':
      return '失败'
    case 'skipped':
      return '已跳过'
    default:
      return s || '未知'
  }
}

export function syncStatusLabel(s?: string): string {
  switch (s) {
    case 'ok':
    case 'synced':
      return '已同步'
    case 'syncing':
      return '同步中'
    case 'error':
    case 'failed':
      return '同步失败'
    case 'idle':
    case '':
    case undefined:
      return '空闲'
    default:
      return s
  }
}

export function organizeStatusLabel(s?: string): string {
  switch (s) {
    case 'pending':
      return '待执行'
    case 'needs_confirm':
      return '待确认'
    case 'completed':
      return '已完成'
    case 'failed':
      return '失败'
    case 'rolled_back':
      return '已撤销'
    default:
      return s || '未知'
  }
}

export function organizeModeLabel(m?: string): string {
  switch (m) {
    case 'hardlink':
      return '硬链接'
    case 'move':
      return '移动'
    case 'copy':
      return '复制'
    default:
      return m || '-'
  }
}

export function watchStatusLabel(s?: string): string {
  switch (s) {
    case 'active':
      return '监控中'
    case 'paused':
      return '已暂停'
    case 'error':
      return '异常'
    default:
      return s || '未知'
  }
}

export function pluginStatusLabel(s?: string): string {
  switch (s) {
    case 'running':
      return '运行中'
    case 'disabled':
      return '已停用'
    case 'stopped':
      return '已停止'
    case 'error':
      return '异常'
    default:
      return s || '未知'
  }
}

export function taskStatusLabel(s?: string): string {
  switch (s) {
    case 'running':
      return '运行中'
    case 'completed':
      return '已完成'
    case 'failed':
      return '失败'
    case 'pending':
      return '排队中'
    default:
      return s || '未知'
  }
}

export function userRoleLabel(r?: string): string {
  switch (r) {
    case 'admin':
      return '超级管理员'
    case 'manager':
      return '媒体管理员'
    case 'user':
      return '普通成员'
    case 'kids':
      return '儿童 / 访客'
    default:
      return r || '-'
  }
}

export function intentStateLabel(s?: string): string {
  switch (s) {
    case 'wanted':
    case 'resolving':
      return '待入库'
    case 'awaiting_confirm':
      return '待确认'
    case 'acquiring':
      return '入库中'
    case 'fulfilled':
      return '已可播'
    case 'failed':
      return '入库失败'
    default:
      return s || '未知'
  }
}

export function intentStateTagClass(s?: string): string {
  switch (s) {
    case 'fulfilled':
      return 'tag ok'
    case 'awaiting_confirm':
    case 'acquiring':
      return 'tag warn'
    case 'failed':
      return 'tag err'
    default:
      return 'tag'
  }
}

export function acquisitionStateLabel(s?: string): string {
  switch (s) {
    case 'pending':
      return '排队中'
    case 'running':
      return '执行中'
    case 'completed':
      return '已完成'
    case 'failed':
      return '失败'
    case 'cancelled':
      return '已取消'
    default:
      return s || '未知'
  }
}

export function playMethodLabel(m?: string): string {
  switch (m) {
    case 'DirectPlay':
      return '原画直放'
    case 'Transcode':
      return '实时转码'
    case 'DirectStream':
      return '直链播放'
    default:
      return m || '-'
  }
}

export function sourceKindLabel(k?: string): string {
  switch (k) {
    case 'local':
      return '本地'
    case 'live':
      return '直播'
    case 'virtual':
    case 'virtual_strm':
      return '网盘'
    case 'http_strm':
      return '外链'
    default:
      return k || '-'
  }
}

export function probeStatusLabel(s?: string): string {
  switch (s) {
    case 'ok':
    case 'completed':
      return '已检测'
    case 'pending':
      return '待检测'
    case 'failed':
    case 'error':
      return '失败'
    case 'skipped':
      return '已跳过'
    default:
      return s || '-'
  }
}

export function transcodeSessionStatusLabel(s?: string): string {
  switch (s) {
    case 'running':
      return '运行中'
    case 'stopped':
      return '已停止'
    case 'completed':
      return '已完成'
    case 'failed':
      return '失败'
    default:
      return s || '未知'
  }
}

export function opsTaskKindLabel(kind?: string): string {
  switch (kind) {
    case 'library_scan':
      return '媒体库扫描'
    case 'library_scrape':
      return '媒体库刮削'
    case 'auto_scrape':
      return '自动刮削'
    case 'enrichment':
      return '补全媒体信息'
    case 'backup':
      return '数据库备份'
    case 'plugin_install':
      return '插件安装'
    case 'plugin_upgrade':
      return '插件升级'
    case 'plugin_enable':
      return '插件启用'
    default:
      return kind || '-'
  }
}
