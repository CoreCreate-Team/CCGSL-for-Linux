// 账户状态与接口封装:未登录时前端只渲染登录页,后端也会拒绝一切数据请求。
import { computed, reactive } from 'vue'

export interface AuthUser {
  id: string
  username: string
  role: string
  created_at: string
  disabled: boolean
}

export const authState = reactive({
  loading: true,
  initialized: false,
  authenticated: false,
  user: null as AuthUser | null,
  error: '',
  notice: '',
})

// 策略:普通用户(role=user)是只读的 —— 任何写操作都需要管理员。
// 这是**唯一**一处写权限判定:页面据此决定渲染哪些控件,不得各页自造标志位。
// 它只是提示性的,真正的权威判定在后端(普通用户写接口一律 403 «需要管理员权限»),
// 也见 api.ts 的 403 兜底分支。
export const canWrite = computed(() => authState.user?.role === 'admin')

async function readError(resp: Response): Promise<string> {
  try {
    const body = await resp.json()
    return (body && (body.error as string)) || `HTTP ${resp.status}`
  } catch {
    return `HTTP ${resp.status}`
  }
}

export async function refreshAuth(): Promise<void> {
  authState.loading = true
  try {
    const resp = await fetch('/api/auth/state')
    if (resp.ok) {
      const body = (await resp.json()) as {
        initialized: boolean
        authenticated: boolean
        user?: AuthUser
        reason?: string
        notice?: string
      }
      authState.initialized = !!body.initialized
      authState.authenticated = !!body.authenticated
      authState.user = body.user ?? null
      // 后端在会话被拒时会带上可读原因(如「检测到不同的访问地址,请重新登录」)。
      authState.notice = body.authenticated ? '' : (body.notice ?? '')
    }
  } catch {
    // 后端不可达:保持未登录状态,登录页会显示错误。
  } finally {
    authState.loading = false
  }
}

export async function setupAccount(username: string, password: string): Promise<boolean> {
  authState.error = ''
  authState.notice = ''
  const resp = await fetch('/api/auth/setup', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json', 'X-CCGSL-Client': 'web' },
    body: JSON.stringify({ username, password }),
  })
  if (!resp.ok) {
    authState.error = await readError(resp)
    return false
  }
  const body = (await resp.json()) as { user: AuthUser }
  authState.user = body.user
  authState.authenticated = true
  authState.initialized = true
  return true
}

export async function login(username: string, password: string): Promise<boolean> {
  authState.error = ''
  authState.notice = ''
  const resp = await fetch('/api/auth/login', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json', 'X-CCGSL-Client': 'web' },
    body: JSON.stringify({ username, password }),
  })
  if (!resp.ok) {
    authState.error = await readError(resp)
    return false
  }
  const body = (await resp.json()) as { user: AuthUser }
  authState.user = body.user
  authState.authenticated = true
  return true
}

export async function logout(): Promise<void> {
  try {
    await fetch('/api/auth/logout', {
      method: 'POST',
      headers: { 'X-CCGSL-Client': 'web' },
    })
  } catch {
  }
  authState.authenticated = false
  authState.user = null
  authState.notice = ''
}

export async function changePassword(current: string, next: string): Promise<string> {
  const resp = await fetch('/api/auth/password', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json', 'X-CCGSL-Client': 'web' },
    body: JSON.stringify({ current, next }),
  })
  if (!resp.ok) return await readError(resp)
  return ''
}

export interface UserRecord {
  id: string
  username: string
  role: string
  created_at: string
  disabled: boolean
}

export async function listUsers(): Promise<UserRecord[]> {
  const resp = await fetch('/api/auth/users')
  if (!resp.ok) throw new Error(await readError(resp))
  const body = (await resp.json()) as { users: UserRecord[] }
  return body.users ?? []
}

export async function createUser(username: string, password: string, role: string): Promise<string> {
  const resp = await fetch('/api/auth/users', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json', 'X-CCGSL-Client': 'web' },
    body: JSON.stringify({ username, password, role }),
  })
  if (!resp.ok) return await readError(resp)
  return ''
}

export async function setUserDisabled(id: string, disabled: boolean): Promise<string> {
  const resp = await fetch(`/api/auth/users/${encodeURIComponent(id)}/disabled`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json', 'X-CCGSL-Client': 'web' },
    body: JSON.stringify({ disabled }),
  })
  if (!resp.ok) return await readError(resp)
  return ''
}

export async function deleteUser(id: string): Promise<string> {
  const resp = await fetch(`/api/auth/users/${encodeURIComponent(id)}`, {
    method: 'DELETE',
    headers: { 'X-CCGSL-Client': 'web' },
  })
  if (!resp.ok) return await readError(resp)
  return ''
}
