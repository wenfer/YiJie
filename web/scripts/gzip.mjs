#!/usr/bin/env node
/**
 * 构建后预压缩：为 dist 内文本资源生成 .gz 副本（gzip level 9）。
 * Go 端 web/embed.go 检测 Accept-Encoding 后优先返回预压缩产物，
 * NAS 低功耗设备无需实时压缩即可获得 gzip 传输体积。
 * 已压缩格式（图片/字体/视频等）跳过；小于 1KB 的文件跳过。
 */
import { createGzip } from 'node:zlib'
import { pipeline } from 'node:stream/promises'
import { createReadStream, createWriteStream } from 'node:fs'
import { readdir, stat, rm } from 'node:fs/promises'
import { join, extname } from 'node:path'

import { fileURLToPath } from 'node:url'

const DIST = fileURLToPath(new URL('../dist', import.meta.url))

const TEXT_EXTS = new Set([
  '.html', '.js', '.mjs', '.css', '.json', '.svg', '.txt', '.xml', '.map'
])

async function walk(dir) {
  const out = []
  for (const entry of await readdir(dir, { withFileTypes: true })) {
    const p = join(dir, entry.name)
    if (entry.isDirectory()) out.push(...(await walk(p)))
    else out.push(p)
  }
  return out
}

async function main() {
  const files = await walk(DIST)
  let count = 0
  let rawTotal = 0
  let gzTotal = 0

  for (const file of files) {
    if (file.endsWith('.gz')) {
      await rm(file) // 清理上次构建残留，保证与当前产物一一对应
      continue
    }
    if (!TEXT_EXTS.has(extname(file))) continue
    const info = await stat(file)
    if (info.size < 1024) continue

    const gzFile = file + '.gz'
    await pipeline(
      createReadStream(file),
      createGzip({ level: 9 }),
      createWriteStream(gzFile)
    )
    const gzSize = (await stat(gzFile)).size
    rawTotal += info.size
    gzTotal += gzSize
    count++
  }

  const pct = rawTotal > 0 ? ((1 - gzTotal / rawTotal) * 100).toFixed(1) : 0
  console.log(`[gzip] precompressed ${count} files: ${(rawTotal / 1024).toFixed(1)} KB -> ${(gzTotal / 1024).toFixed(1)} KB (-${pct}%)`)
}

main().catch((e) => {
  console.error('[gzip] failed:', e)
  process.exit(1)
})
