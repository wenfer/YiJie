import React, { useState } from 'react'

interface FileDropzoneProps {
  accept?: string
  file: File | null
  title: React.ReactNode
  subtitle?: React.ReactNode
  formatSize?: (bytes: number) => string
  onFileSelect: (file: File | null) => void
}

function defaultFormatSize(bytes: number): string {
  if (!Number.isFinite(bytes) || bytes <= 0) return '0 B'
  if (bytes < 1024) return `${bytes} B`
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`
  return `${(bytes / (1024 * 1024)).toFixed(1)} MB`
}

/**
 * 可键盘聚焦并支持拖拽的文件选择区。
 */
export default function FileDropzone({
  accept,
  file,
  title,
  subtitle,
  formatSize = defaultFormatSize,
  onFileSelect
}: FileDropzoneProps) {
  const [dragging, setDragging] = useState(false)

  return (
    <label
      className={`upload-dropzone${dragging ? ' dragging' : ''}`}
      onDragOver={(e) => {
        e.preventDefault()
        setDragging(true)
      }}
      onDragLeave={() => setDragging(false)}
      onDrop={(e) => {
        e.preventDefault()
        setDragging(false)
        const f = e.dataTransfer.files?.[0] || null
        onFileSelect(f)
      }}
    >
      <input
        type="file"
        accept={accept}
        className="upload-dropzone-input"
        onChange={(e) => onFileSelect(e.target.files?.[0] || null)}
      />
      {file ? (
        <>
          <span className="upload-dropzone-title">{file.name}</span>
          <span className="upload-dropzone-sub">{formatSize(file.size)} · 点击或拖拽更换</span>
        </>
      ) : (
        <>
          <span className="upload-dropzone-title">{title}</span>
          {subtitle && <span className="upload-dropzone-sub">{subtitle}</span>}
        </>
      )}
    </label>
  )
}
