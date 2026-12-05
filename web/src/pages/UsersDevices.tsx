import React, { useEffect, useMemo, useState } from 'react'
import { api } from '../lib/api'
import { useToast } from '../hooks/useToast'
import { useConfirm } from '../hooks/useConfirm'
import { userRoleLabel } from '../lib/labels'
import Modal from '../components/Modal'

interface PermissionDef {
  key: string
  group: 'admin' | 'media'
  label: string
  description: string
}

interface RoleDef {
  id: string
  name: string
  description: string
  is_system: boolean
  permissions: string[]
  user_count: number
}

interface UserRecord {
  id: string
  username: string
  role: string
  role_id: string
  role_name: string
  permissions: string[]
  disabled: boolean
  can_delete: boolean
  allow_all_libraries: boolean
  allowed_library_ids: string[]
  max_active_sessions: number
  expires_at?: string
  remark?: string
  created_at: string
}

interface LibraryItem {
  id: string
  name: string
  type: string
}

interface UsersDevicesProps {
  currentUserId?: string
}

function isUserExpired(u: UserRecord): boolean {
  if (!u.expires_at) return false
  const ts = Date.parse(u.expires_at)
  return !Number.isNaN(ts) && ts <= Date.now()
}

function toDateInputValue(raw?: string): string {
  if (!raw) return ''
  const m = raw.match(/^(\d{4}-\d{2}-\d{2})/)
  return m ? m[1] : ''
}

export default function UsersDevices({ currentUserId }: UsersDevicesProps) {
  const toast = useToast()
  const confirm = useConfirm()

  const [tab, setTab] = useState<'users' | 'roles' | 'devices'>('users')
  const [users, setUsers] = useState<UserRecord[]>([])
  const [roles, setRoles] = useState<RoleDef[]>([])
  const [permissions, setPermissions] = useState<PermissionDef[]>([])
  const [libraries, setLibraries] = useState<LibraryItem[]>([])
  const [devices, setDevices] = useState<any[]>([])
  const [deviceUserFilter, setDeviceUserFilter] = useState('')

  // Unified Create / Edit User Authz modal
  const [userModalOpen, setUserModalOpen] = useState(false)
  const [editingUser, setEditingUser] = useState<UserRecord | null>(null)
  const [uName, setUName] = useState('')
  const [uPassword, setUPassword] = useState('')
  const [uRoleId, setURoleId] = useState('user')
  const [uAllowAllLibs, setUAllowAllLibs] = useState(true)
  const [uLibIds, setULibIds] = useState<string[]>([])
  const [uCanDelete, setUCanDelete] = useState(false)
  const [uMaxSessions, setUMaxSessions] = useState(0)
  const [uExpiresDate, setUExpiresDate] = useState('')
  const [uRemark, setURemark] = useState('')
  const [uSaving, setUSaving] = useState(false)
  const [uModalErr, setUModalErr] = useState('')

  // Change password modal
  const [pwUser, setPwUser] = useState<UserRecord | null>(null)
  const [newPassword, setNewPassword] = useState('')
  const [pwSaving, setPwSaving] = useState(false)
  const [pwErr, setPwErr] = useState('')

  // Role modal
  const [roleModalOpen, setRoleModalOpen] = useState(false)
  const [editingRole, setEditingRole] = useState<RoleDef | null>(null)
  const [rName, setRName] = useState('')
  const [rDesc, setRDesc] = useState('')
  const [rPerms, setRPerms] = useState<string[]>([])
  const [rSaving, setRSaving] = useState(false)
  const [rModalErr, setRModalErr] = useState('')

  // QuickConnect
  const [qcCode, setQcCode] = useState('')
  const [qcUserId, setQcUserId] = useState('')
  const [qcBusy, setQcBusy] = useState(false)

  const load = async () => {
    try {
      const [u, r, p, l, d] = await Promise.all([
        api<UserRecord[]>('/api/v1/users'),
        api<RoleDef[]>('/api/v1/roles'),
        api<PermissionDef[]>('/api/v1/permissions'),
        api<LibraryItem[]>('/api/v1/libraries'),
        api<any[]>('/api/v1/devices')
      ])
      setUsers(u || [])
      setRoles(r || [])
      setPermissions(p || [])
      setLibraries(l || [])
      setDevices(d || [])
      if (!qcUserId && Array.isArray(u)) {
        const active = u.find((it) => !it.disabled && !isUserExpired(it))
        if (active) setQcUserId(active.id)
      }
    } catch (e: any) {
      toast.err(e.message)
    }
  }

  useEffect(() => {
    load()
  }, [])

  const roleMap = useMemo(() => {
    const m = new Map<string, RoleDef>()
    roles.forEach((r) => m.set(r.id, r))
    return m
  }, [roles])

  const permMap = useMemo(() => {
    const m = new Map<string, PermissionDef>()
    permissions.forEach((p) => m.set(p.key, p))
    return m
  }, [permissions])

  const libMap = useMemo(() => {
    const m = new Map<string, LibraryItem>()
    libraries.forEach((l) => m.set(l.id, l))
    return m
  }, [libraries])

  const adminPerms = useMemo(() => permissions.filter((p) => p.group === 'admin'), [permissions])
  const mediaPerms = useMemo(() => permissions.filter((p) => p.group === 'media'), [permissions])

  const openCreateUserModal = () => {
    const defaultRole = roleMap.get('user') || roles[0]
    setEditingUser(null)
    setUName('')
    setUPassword('')
    setURoleId(defaultRole?.id || 'user')
    setUAllowAllLibs(true)
    setULibIds([])
    setUCanDelete(Boolean(defaultRole?.permissions.includes('media.delete')))
    setUMaxSessions(0)
    setUExpiresDate('')
    setURemark('')
    setUModalErr('')
    setUserModalOpen(true)
  }

  const openEditUserModal = (u: UserRecord) => {
    setEditingUser(u)
    setUName(u.username)
    setUPassword('')
    setURoleId(u.role_id || u.role || 'user')
    setUAllowAllLibs(u.role_id === 'admin' || u.role === 'admin' ? true : Boolean(u.allow_all_libraries))
    setULibIds(Array.isArray(u.allowed_library_ids) ? [...u.allowed_library_ids] : [])
    setUCanDelete(Boolean(u.can_delete))
    setUMaxSessions(u.max_active_sessions || 0)
    setUExpiresDate(toDateInputValue(u.expires_at))
    setURemark(u.remark || '')
    setUModalErr('')
    setUserModalOpen(true)
  }

  const handleSelectRoleForUser = (nextRoleId: string) => {
    setURoleId(nextRoleId)
    const r = roleMap.get(nextRoleId)
    if (nextRoleId === 'admin') {
      setUAllowAllLibs(true)
      setUCanDelete(true)
    } else if (r) {
      setUCanDelete(r.permissions.includes('media.delete'))
    }
  }

  const toggleUserLib = (libId: string) => {
    setULibIds((prev) => (prev.includes(libId) ? prev.filter((id) => id !== libId) : [...prev, libId]))
  }

  const saveUserModal = async (e: React.FormEvent) => {
    e.preventDefault()
    setUModalErr('')
    setUSaving(true)
    const isAdminRole = uRoleId === 'admin'
    try {
      if (editingUser) {
        await api(`/api/v1/users/${editingUser.id}`, {
          method: 'PUT',
          body: JSON.stringify({
            role_id: uRoleId,
            allow_all_libraries: isAdminRole ? true : uAllowAllLibs,
            allowed_library_ids: isAdminRole || uAllowAllLibs ? [] : uLibIds,
            can_delete: isAdminRole ? true : uCanDelete,
            max_active_sessions: Math.max(0, Number(uMaxSessions) || 0),
            expires_at: uExpiresDate.trim(),
            remark: uRemark.trim()
          })
        })
        toast.ok(`已更新「${editingUser.username}」的授权配置`)
      } else {
        await api('/api/v1/users', {
          method: 'POST',
          body: JSON.stringify({
            username: uName.trim(),
            password: uPassword,
            role_id: uRoleId,
            allow_all_libraries: isAdminRole ? true : uAllowAllLibs,
            allowed_library_ids: isAdminRole || uAllowAllLibs ? [] : uLibIds,
            can_delete: isAdminRole ? true : uCanDelete,
            max_active_sessions: Math.max(0, Number(uMaxSessions) || 0),
            expires_at: uExpiresDate.trim(),
            remark: uRemark.trim()
          })
        })
        toast.ok('用户创建成功')
      }
      setUserModalOpen(false)
      await load()
    } catch (err: any) {
      setUModalErr(err.message)
    } finally {
      setUSaving(false)
    }
  }

  const submitPassword = async (e: React.FormEvent) => {
    e.preventDefault()
    if (!pwUser) return
    setPwErr('')
    setPwSaving(true)
    try {
      await api(`/api/v1/users/${pwUser.id}/password`, {
        method: 'POST',
        body: JSON.stringify({ password: newPassword })
      })
      toast.ok(`已更新「${pwUser.username}」的密码（原有会话已失效）`)
      setPwUser(null)
      load()
    } catch (e: any) {
      setPwErr(e.message)
    } finally {
      setPwSaving(false)
    }
  }

  const toggleDisableUser = async (u: UserRecord) => {
    try {
      await api(`/api/v1/users/${u.id}/disable`, {
        method: 'POST',
        body: JSON.stringify({ disabled: !u.disabled })
      })
      toast.ok(u.disabled ? `已启用用户「${u.username}」` : `已禁用用户「${u.username}」`)
      load()
    } catch (e: any) {
      toast.err(e.message)
    }
  }

  const revokeUserSessions = async (u: UserRecord) => {
    const ok = await confirm({
      title: `注销「${u.username}」的所有会话`,
      message: '该用户当前所有端登录状态将立即失效，需重新登录。',
      confirmLabel: '全部下线',
      destructive: true
    })
    if (!ok) return
    try {
      await api(`/api/v1/users/${u.id}/revoke-sessions`, { method: 'POST' })
      toast.ok(`已清空「${u.username}」的所有登录会话`)
      load()
    } catch (e: any) {
      toast.err(e.message)
    }
  }

  const deleteUser = async (u: UserRecord) => {
    const ok = await confirm({
      title: `删除用户「${u.username}」`,
      message: '该操作不可撤销，相关会话与个人播放记录授权将被清除。',
      confirmLabel: '删除用户',
      destructive: true
    })
    if (!ok) return
    try {
      await api(`/api/v1/users/${u.id}`, { method: 'DELETE' })
      toast.ok(`已删除用户「${u.username}」`)
      load()
    } catch (e: any) {
      toast.err(e.message)
    }
  }

  // Role modal actions
  const openCreateRoleModal = (cloneFrom?: RoleDef) => {
    setEditingRole(null)
    setRName(cloneFrom ? `${cloneFrom.name}（副本）` : '')
    setRDesc(cloneFrom ? cloneFrom.description : '')
    setRPerms(cloneFrom ? [...cloneFrom.permissions] : ['media.play'])
    setRModalErr('')
    setRoleModalOpen(true)
  }

  const openEditRoleModal = (r: RoleDef) => {
    setEditingRole(r)
    setRName(r.name)
    setRDesc(r.description || '')
    setRPerms([...(r.permissions || [])])
    setRModalErr('')
    setRoleModalOpen(true)
  }

  const toggleRolePerm = (key: string) => {
    if (editingRole?.id === 'admin') return
    setRPerms((prev) => {
      const has = prev.includes(key)
      let next: string[]
      if (has) {
        if (key === 'admin.access') {
          next = prev.filter((p) => !p.startsWith('admin.'))
        } else {
          next = prev.filter((p) => p !== key)
        }
      } else {
        next = [...prev, key]
        if (key.startsWith('admin.') && !next.includes('admin.access')) {
          next.push('admin.access')
        }
      }
      return next
    })
  }

  const saveRoleModal = async (e: React.FormEvent) => {
    e.preventDefault()
    setRModalErr('')
    setRSaving(true)
    const payload = {
      name: rName.trim(),
      description: rDesc.trim(),
      permissions: rPerms
    }
    try {
      if (editingRole) {
        await api(`/api/v1/roles/${editingRole.id}`, {
          method: 'PUT',
          body: JSON.stringify(payload)
        })
        toast.ok(`角色「${payload.name}」已更新`)
      } else {
        await api('/api/v1/roles', {
          method: 'POST',
          body: JSON.stringify(payload)
        })
        toast.ok(`角色「${payload.name}」已创建`)
      }
      setRoleModalOpen(false)
      await load()
    } catch (err: any) {
      setRModalErr(err.message)
    } finally {
      setRSaving(false)
    }
  }

  const deleteRole = async (r: RoleDef) => {
    const ok = await confirm({
      title: `删除自定义角色「${r.name}」`,
      confirmLabel: '删除角色',
      destructive: true
    })
    if (!ok) return
    try {
      await api(`/api/v1/roles/${r.id}`, { method: 'DELETE' })
      toast.ok(`已删除角色「${r.name}」`)
      load()
    } catch (e: any) {
      toast.err(e.message)
    }
  }

  const revokeDevice = async (d: any) => {
    const ok = await confirm({
      title: `强制下线设备「${d.device_name || d.client_name || d.username}」`,
      message: '该设备当前播放或管理令牌将立即失效。',
      confirmLabel: '强制下线',
      destructive: true
    })
    if (!ok) return
    try {
      await api(`/api/v1/devices/${d.id}/revoke`, { method: 'POST' })
      toast.ok('设备会话已注销')
      load()
    } catch (e: any) {
      toast.err(e.message)
    }
  }

  const authorizeQuickConnect = async (e: React.FormEvent) => {
    e.preventDefault()
    if (!qcCode.trim()) return
    setQcBusy(true)
    try {
      await api('/api/v1/quick-connect/authorize', {
        method: 'POST',
        body: JSON.stringify({ code: qcCode.trim(), user_id: qcUserId })
      })
      toast.ok('QuickConnect 授权成功，客户端即将自动登录')
      setQcCode('')
      setTimeout(load, 1000)
    } catch (e: any) {
      toast.err(e.message)
    } finally {
      setQcBusy(false)
    }
  }

  const selectedRoleForUser = roleMap.get(uRoleId)
  const filteredDevices = useMemo(() => {
    if (!deviceUserFilter) return devices
    return devices.filter((d) => d.user_id === deviceUserFilter)
  }, [devices, deviceUserFilter])

  return (
    <div>
      <div className="page-header">
        <div>
          <h1 style={{ margin: 0 }}>用户与设备</h1>
          <p className="page-subtitle">多用户角色权限（RBAC）、媒体库授权范围、有效期与设备会话管控。</p>
        </div>
        <div className="row" style={{ flexShrink: 0, gap: 8 }}>
          <button type="button" onClick={load}>刷新</button>
          {tab === 'roles' ? (
            <button type="button" className="primary" onClick={() => openCreateRoleModal()}>+ 新建角色</button>
          ) : (
            <button type="button" className="primary" onClick={openCreateUserModal}>+ 新增用户</button>
          )}
        </div>
      </div>

      <div className="row" style={{ justifyContent: 'space-between', marginBottom: 14, flexWrap: 'wrap', gap: 10 }}>
        <div className="segmented-inline" role="tablist" aria-label="用户管理视图切换">
          <button type="button" role="tab" aria-selected={tab === 'users'} className={tab === 'users' ? 'active' : ''} onClick={() => setTab('users')}>
            用户管理 ({users.length})
          </button>
          <button type="button" role="tab" aria-selected={tab === 'roles'} className={tab === 'roles' ? 'active' : ''} onClick={() => setTab('roles')}>
            角色管理 ({roles.length})
          </button>
          <button type="button" role="tab" aria-selected={tab === 'devices'} className={tab === 'devices' ? 'active' : ''} onClick={() => setTab('devices')}>
            设备与会话 ({devices.length})
          </button>
        </div>
      </div>

      {tab === 'users' && (
        <div className="card">
          <div className="card-header">
            <h2 style={{ margin: 0 }}>用户列表</h2>
            <span className="tag">{users.length} 人</span>
          </div>
          <div className="table-scroll">
            <table>
              <thead>
                <tr>
                  <th className="col-title">用户名</th>
                  <th className="col-nowrap">角色</th>
                  <th className="col-text">媒体库授权</th>
                  <th className="col-tags">能力与限制</th>
                  <th className="col-nowrap">状态</th>
                  <th className="col-actions">操作</th>
                </tr>
              </thead>
              <tbody>
                {users.map((u) => {
                  const isAdminUser = u.role === 'admin' || u.role_id === 'admin'
                  const expired = isUserExpired(u)
                  const effPerms = new Set(u.permissions || [])
                  if (u.can_delete) effPerms.add('media.delete')
                  const allowsAllLibs = isAdminUser || u.allow_all_libraries
                  const allowedNames = (u.allowed_library_ids || []).map((id) => libMap.get(id)?.name || id)

                  return (
                    <tr key={u.id}>
                      <td data-label="用户名" className="col-title">
                        <div className="row" style={{ gap: 6 }}>
                          <strong>{u.username}</strong>
                          {u.id === currentUserId && <span className="tag ok">当前账号</span>}
                        </div>
                        {u.remark && <div className="muted" style={{ fontSize: 12, marginTop: 2 }}>{u.remark}</div>}
                      </td>
                      <td data-label="角色" className="col-nowrap">
                        <span className={`tag ${isAdminUser ? 'ok' : ''}`}>
                          {u.role_name || userRoleLabel(u.role_id || u.role)}
                        </span>
                      </td>
                      <td data-label="媒体库授权" className="col-text">
                        {allowsAllLibs ? (
                          <span className="tag ok">全部媒体库</span>
                        ) : allowedNames.length === 0 ? (
                          <span className="tag err">未授权任何库</span>
                        ) : (
                          <div>
                            <span className="tag">限 {allowedNames.length} 个库</span>
                            <div className="muted" style={{ fontSize: 12, marginTop: 2 }}>
                              {allowedNames.join('、')}
                            </div>
                          </div>
                        )}
                      </td>
                      <td data-label="能力与限制" className="col-tags">
                        <div className="row" style={{ gap: 4, flexWrap: 'wrap' }}>
                          {isAdminUser ? (
                            <span className="tag ok">全权限</span>
                          ) : (
                            <>
                              {effPerms.has('admin.access') && <span className="tag ok">管理后台</span>}
                              {effPerms.has('media.play') ? <span className="tag">可播放</span> : <span className="tag err">禁播放</span>}
                              {effPerms.has('media.transcode') && <span className="tag">可转码</span>}
                              {effPerms.has('media.download') && <span className="tag">可下载</span>}
                              {effPerms.has('media.livetv') && <span className="tag">直播</span>}
                              {effPerms.has('media.delete') && <span className="tag ok">可删片</span>}
                            </>
                          )}
                          {u.max_active_sessions > 0 && <span className="tag">上限 {u.max_active_sessions} 台</span>}
                          {u.expires_at && <span className="tag">到期 {toDateInputValue(u.expires_at)}</span>}
                        </div>
                      </td>
                      <td data-label="状态" className="col-nowrap">
                        {u.disabled ? (
                          <span className="tag err">已禁用</span>
                        ) : expired ? (
                          <span className="tag err">已过期</span>
                        ) : (
                          <span className="tag ok">正常</span>
                        )}
                      </td>
                      <td data-label="操作" className="col-actions">
                        <div className="table-actions wrap-compact">
                          <button type="button" className="tinted" onClick={() => openEditUserModal(u)}>授权配置</button>
                          <button
                            type="button"
                            onClick={() => {
                              setPwUser(u)
                              setNewPassword('')
                              setPwErr('')
                            }}
                          >
                            改密
                          </button>
                          <button type="button" disabled={u.id === currentUserId} onClick={() => toggleDisableUser(u)}>
                            {u.disabled ? '启用' : '禁用'}
                          </button>
                          <button type="button" onClick={() => revokeUserSessions(u)}>踢下线</button>
                          <button type="button" className="danger" disabled={u.id === currentUserId} onClick={() => deleteUser(u)}>
                            删除
                          </button>
                        </div>
                      </td>
                    </tr>
                  )
                })}
              </tbody>
            </table>
          </div>
        </div>
      )}

      {tab === 'roles' && (
        <div className="card">
          <div className="card-header">
            <div>
              <h2 style={{ margin: 0 }}>角色与权限矩阵</h2>
              <div className="muted" style={{ fontSize: 12 }}>内置角色不可删除；可按需新建或复制自定义角色精细分配后台与观影权限。</div>
            </div>
            <span className="tag">{roles.length} 个角色</span>
          </div>
          <div className="table-scroll">
            <table>
              <thead>
                <tr>
                  <th className="col-title">角色名称</th>
                  <th className="col-nowrap">类型</th>
                  <th className="col-nowrap">成员数</th>
                  <th className="col-wide">权限明细</th>
                  <th className="col-actions">操作</th>
                </tr>
              </thead>
              <tbody>
                {roles.map((r) => (
                  <tr key={r.id}>
                    <td data-label="角色名称" className="col-title">
                      <strong>{r.name}</strong>
                      {r.description && <div className="muted" style={{ fontSize: 12, marginTop: 2 }}>{r.description}</div>}
                    </td>
                    <td data-label="类型" className="col-nowrap">
                      <span className={`tag ${r.is_system ? 'ok' : ''}`}>{r.is_system ? '系统内置' : '自定义'}</span>
                    </td>
                    <td data-label="成员数" className="col-nowrap">{r.user_count} 人</td>
                    <td data-label="权限明细" className="col-wide">
                      <div className="row" style={{ gap: 4, flexWrap: 'wrap' }}>
                        {(r.permissions || []).map((k) => {
                          const def = permMap.get(k)
                          return (
                            <span key={k} className={`tag ${k.startsWith('admin.') ? 'ok' : ''}`} title={def?.description || k}>
                              {def?.label || k}
                            </span>
                          )
                        })}
                        {(!r.permissions || r.permissions.length === 0) && <span className="muted">无任何权限</span>}
                      </div>
                    </td>
                    <td data-label="操作" className="col-actions">
                      <div className="table-actions">
                        <button type="button" className="tinted" onClick={() => openEditRoleModal(r)}>
                          {r.id === 'admin' ? '查看权限' : '编辑权限'}
                        </button>
                        <button type="button" onClick={() => openCreateRoleModal(r)}>复制</button>
                        {!r.is_system && (
                          <button type="button" className="danger" disabled={r.user_count > 0} onClick={() => deleteRole(r)}>
                            删除
                          </button>
                        )}
                      </div>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </div>
      )}

      {tab === 'devices' && (
        <>
          <div className="card">
            <div className="card-header">
              <div>
                <h2>快速连接授权（QuickConnect）</h2>
                <div className="muted" style={{ fontSize: 12 }}>输入电视或客户端显示的 6 位授权码完成免密登录</div>
              </div>
            </div>
            <form onSubmit={authorizeQuickConnect} className="row" style={{ gap: 8, flexWrap: 'wrap' }}>
              <input
                value={qcCode}
                onChange={(e) => setQcCode(e.target.value)}
                placeholder="6 位授权码（如 123456）"
                maxLength={12}
                style={{ width: 200 }}
                required
              />
              <select value={qcUserId} onChange={(e) => setQcUserId(e.target.value)} style={{ width: 220 }}>
                {users
                  .filter((u) => !u.disabled && !isUserExpired(u))
                  .map((u) => (
                    <option key={u.id} value={u.id}>
                      {u.username} ({u.role_name || userRoleLabel(u.role_id || u.role)})
                    </option>
                  ))}
              </select>
              <button type="submit" className="primary" disabled={qcBusy}>
                {qcBusy ? '授权中...' : '授权登录'}
              </button>
            </form>
          </div>

          <div className="card">
            <div className="card-header" style={{ flexWrap: 'wrap', gap: 8 }}>
              <h2 style={{ margin: 0 }}>已连接客户端与会话</h2>
              <div className="row" style={{ gap: 8 }}>
                <select value={deviceUserFilter} onChange={(e) => setDeviceUserFilter(e.target.value)}>
                  <option value="">全部用户</option>
                  {users.map((u) => (
                    <option key={u.id} value={u.id}>{u.username}</option>
                  ))}
                </select>
                <button type="button" onClick={load}>刷新</button>
              </div>
            </div>
            {filteredDevices.length === 0 ? (
              <div className="empty-state">暂无活跃客户端会话</div>
            ) : (
              <div className="table-scroll">
                <table>
                  <thead>
                    <tr>
                      <th className="col-nowrap">用户</th>
                      <th className="col-title">客户端</th>
                      <th className="col-title">设备</th>
                      <th className="col-nowrap">IP</th>
                      <th className="col-nowrap">最近活跃</th>
                      <th className="col-actions">操作</th>
                    </tr>
                  </thead>
                  <tbody>
                    {filteredDevices.map((d) => (
                      <tr key={d.id}>
                        <td data-label="用户" className="col-nowrap">{d.username}</td>
                        <td data-label="客户端" className="col-title">{d.client_name || d.token_kind} {d.client_version}</td>
                        <td data-label="设备" className="col-title">{d.device_name || '-'}</td>
                        <td data-label="IP" className="col-nowrap">{d.remote_ip || '-'}</td>
                        <td data-label="最近活跃" className="col-nowrap">{d.last_active_at}</td>
                        <td data-label="操作" className="col-actions">
                          <div className="table-actions">
                            <button type="button" className="danger" onClick={() => revokeDevice(d)}>强制下线</button>
                          </div>
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            )}
          </div>
        </>
      )}

      <Modal
        open={userModalOpen}
        title={editingUser ? `授权配置 · ${editingUser.username}` : '新增用户'}
        width="min(640px, 100%)"
        maxHeight="90vh"
        dismissOnBackdrop={uName.trim() === '' && uRemark.trim() === '' && !editingUser}
        onClose={() => setUserModalOpen(false)}
      >
        {uModalErr && <div className="alert err" style={{ marginBottom: 0 }}>{uModalErr}</div>}

        <form onSubmit={saveUserModal} className="config-fields" style={{ gap: 14 }}>
          <div className="settings-fields-2col">
            <label>
              用户名
              <input
                value={uName}
                onChange={(e) => setUName(e.target.value)}
                disabled={Boolean(editingUser)}
                required
              />
            </label>
            {editingUser ? (
              <label>
                备注说明（可选）
                <input
                  value={uRemark}
                  onChange={(e) => setURemark(e.target.value)}
                  placeholder="如：客厅电视 / 朋友临时账号"
                />
              </label>
            ) : (
              <label>
                初始密码（至少 4 位）
                <input
                  type="password"
                  value={uPassword}
                  onChange={(e) => setUPassword(e.target.value)}
                  minLength={4}
                  required
                />
              </label>
            )}
          </div>

          {!editingUser && (
            <label>
              备注说明（可选）
              <input
                value={uRemark}
                onChange={(e) => setURemark(e.target.value)}
                placeholder="如：客厅电视 / 朋友临时账号"
              />
            </label>
          )}

          <div>
            <label>
              所属角色
              <select
                value={uRoleId}
                disabled={Boolean(editingUser && editingUser.id === currentUserId)}
                onChange={(e) => handleSelectRoleForUser(e.target.value)}
              >
                {roles.map((r) => (
                  <option key={r.id} value={r.id}>{r.name}</option>
                ))}
              </select>
            </label>
            {editingUser?.id === currentUserId && (
              <div className="muted" style={{ fontSize: 12, marginTop: 4 }}>当前登录账号不能修改自身角色。</div>
            )}
            {selectedRoleForUser && (
              <div className="row" style={{ gap: 4, flexWrap: 'wrap', marginTop: 8 }}>
                {(selectedRoleForUser.permissions || []).map((k) => (
                  <span key={k} className={`tag ${k.startsWith('admin.') ? 'ok' : ''}`}>
                    {permMap.get(k)?.label || k}
                  </span>
                ))}
              </div>
            )}
          </div>

          <div>
            <div className="row" style={{ justifyContent: 'space-between', marginBottom: 6 }}>
              <span style={{ fontSize: 13, fontWeight: 500 }}>媒体库访问授权</span>
              <div className="segmented-inline">
                <button
                  type="button"
                  className={uAllowAllLibs ? 'active' : ''}
                  onClick={() => setUAllowAllLibs(true)}
                >
                  全部媒体库
                </button>
                <button
                  type="button"
                  disabled={uRoleId === 'admin'}
                  className={!uAllowAllLibs ? 'active' : ''}
                  onClick={() => setUAllowAllLibs(false)}
                >
                  仅限指定媒体库
                </button>
              </div>
            </div>

            {!uAllowAllLibs && uRoleId !== 'admin' && (
              <div className="card" style={{ padding: 12, marginBottom: 0 }}>
                {libraries.length === 0 ? (
                  <div className="muted" style={{ fontSize: 13 }}>当前尚未创建任何媒体库。</div>
                ) : (
                  <>
                    <div className="row" style={{ justifyContent: 'space-between', marginBottom: 8 }}>
                      <span className="muted" style={{ fontSize: 12 }}>已选择 {uLibIds.length} / {libraries.length} 个媒体库</span>
                      <div className="row" style={{ gap: 6 }}>
                        <button type="button" onClick={() => setULibIds(libraries.map((l) => l.id))}>全选</button>
                        <button type="button" onClick={() => setULibIds([])}>清空</button>
                      </div>
                    </div>
                    <div style={{ display: 'grid', gridTemplateColumns: 'repeat(auto-fill, minmax(170px, 1fr))', gap: 8 }}>
                      {libraries.map((lib) => (
                        <label key={lib.id} className="row" style={{ gap: 6, fontSize: 13, cursor: 'pointer' }}>
                          <input
                            type="checkbox"
                            checked={uLibIds.includes(lib.id)}
                            onChange={() => toggleUserLib(lib.id)}
                          />
                          <span>{lib.name}</span>
                        </label>
                      ))}
                    </div>
                  </>
                )}
              </div>
            )}
          </div>

          <div className="settings-fields-2col">
            <label>
              同时在线设备上限（0 表示不限制）
              <input
                type="number"
                min={0}
                max={100}
                value={uMaxSessions}
                onChange={(e) => setUMaxSessions(Number(e.target.value))}
              />
            </label>
            <label>
              账号有效期至（留空永久有效）
              <div className="input-action-row">
                <input
                  type="date"
                  value={uExpiresDate}
                  onChange={(e) => setUExpiresDate(e.target.value)}
                />
                {uExpiresDate && (
                  <button type="button" onClick={() => setUExpiresDate('')}>清除</button>
                )}
              </div>
            </label>
          </div>

          <label className="toggle-card" style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', padding: '10px 12px' }}>
            <span>允许在客户端删除媒体文件与目录</span>
            <input
              type="checkbox"
              className="switch-input"
              checked={uRoleId === 'admin' ? true : uCanDelete}
              disabled={uRoleId === 'admin'}
              onChange={(e) => setUCanDelete(e.target.checked)}
            />
          </label>

          <div className="modal-footer">
            <button type="button" onClick={() => setUserModalOpen(false)}>取消</button>
            <button type="submit" className="primary" disabled={uSaving}>
              {uSaving ? '保存中...' : (editingUser ? '保存授权配置' : '确认创建')}
            </button>
          </div>
        </form>
      </Modal>

      <Modal
        open={roleModalOpen}
        title={editingRole ? `角色权限 · ${editingRole.name}` : '新建自定义角色'}
        width="min(660px, 100%)"
        maxHeight="90vh"
        dismissOnBackdrop={rName.trim() === '' && rDesc.trim() === '' && !editingRole}
        onClose={() => setRoleModalOpen(false)}
      >
        {rModalErr && <div className="alert err" style={{ marginBottom: 0 }}>{rModalErr}</div>}

        <form onSubmit={saveRoleModal} className="config-fields" style={{ gap: 14 }}>
          <div className="settings-fields-2col">
            <label>
              角色名称
              <input
                value={rName}
                onChange={(e) => setRName(e.target.value)}
                disabled={editingRole?.id === 'admin'}
                required
              />
            </label>
            <label>
              角色说明
              <input
                value={rDesc}
                onChange={(e) => setRDesc(e.target.value)}
                placeholder="简述该角色的定位"
              />
            </label>
          </div>

          {editingRole?.id === 'admin' && (
            <div className="alert">超级管理员固定拥有系统全部权限，不可削减。</div>
          )}

          <div>
            <div style={{ fontSize: 13, fontWeight: 600, marginBottom: 8 }}>Web 管理端权限</div>
            <div style={{ display: 'grid', gridTemplateColumns: 'repeat(auto-fill, minmax(260px, 1fr))', gap: 8 }}>
              {adminPerms.map((p) => (
                <label
                  key={p.key}
                  className="toggle-card"
                  style={{ display: 'flex', gap: 8, alignItems: 'flex-start', padding: '8px 10px', cursor: editingRole?.id === 'admin' ? 'default' : 'pointer' }}
                >
                  <input
                    type="checkbox"
                    checked={rPerms.includes(p.key)}
                    disabled={editingRole?.id === 'admin'}
                    onChange={() => toggleRolePerm(p.key)}
                    style={{ marginTop: 3 }}
                  />
                  <div>
                    <div style={{ fontSize: 13, fontWeight: 500 }}>{p.label}</div>
                    <div className="muted" style={{ fontSize: 'var(--text-xs)' }}>{p.description}</div>
                  </div>
                </label>
              ))}
            </div>
          </div>

          <div>
            <div style={{ fontSize: 13, fontWeight: 600, marginBottom: 8 }}>媒体与客户端权限</div>
            <div style={{ display: 'grid', gridTemplateColumns: 'repeat(auto-fill, minmax(260px, 1fr))', gap: 8 }}>
              {mediaPerms.map((p) => (
                <label
                  key={p.key}
                  className="toggle-card"
                  style={{ display: 'flex', gap: 8, alignItems: 'flex-start', padding: '8px 10px', cursor: editingRole?.id === 'admin' ? 'default' : 'pointer' }}
                >
                  <input
                    type="checkbox"
                    checked={rPerms.includes(p.key)}
                    disabled={editingRole?.id === 'admin'}
                    onChange={() => toggleRolePerm(p.key)}
                    style={{ marginTop: 3 }}
                  />
                  <div>
                    <div style={{ fontSize: 13, fontWeight: 500 }}>{p.label}</div>
                    <div className="muted" style={{ fontSize: 'var(--text-xs)' }}>{p.description}</div>
                  </div>
                </label>
              ))}
            </div>
          </div>

          <div className="modal-footer">
            <button type="button" onClick={() => setRoleModalOpen(false)}>取消</button>
            <button type="submit" className="primary" disabled={rSaving}>
              {rSaving ? '保存中...' : (editingRole ? '保存角色权限' : '创建角色')}
            </button>
          </div>
        </form>
      </Modal>

      <Modal
        open={Boolean(pwUser)}
        title={pwUser ? `修改密码 · ${pwUser.username}` : '修改密码'}
        width="min(440px, 100%)"
        onClose={() => setPwUser(null)}
      >
        {pwUser && (
          <>
            {pwErr && <div className="alert err" style={{ marginBottom: 0 }}>{pwErr}</div>}
            <form onSubmit={submitPassword} className="config-fields" style={{ gap: 14 }}>
              <label>
                新密码（至少 4 位）
                <input
                  type="password"
                  value={newPassword}
                  onChange={(e) => setNewPassword(e.target.value)}
                  minLength={4}
                  required
                />
              </label>
              <div className="modal-footer">
                <button type="button" onClick={() => setPwUser(null)}>取消</button>
                <button type="submit" className="primary" disabled={pwSaving}>
                  {pwSaving ? '保存中...' : '确认修改'}
                </button>
              </div>
            </form>
          </>
        )}
      </Modal>
    </div>
  )
}
