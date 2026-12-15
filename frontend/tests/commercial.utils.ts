// 职责: E2E 用例用 API 准备数据的公共工具：商业模块开关、直连后端的 REST 与 GraphQL 调用、准备渠道/模型/价格/套餐/API Key、启动 mock 上游、RFC 6238 TOTP。
// 关联文件:
//   scripts/smoke/mock_upstream.py
//   scripts/e2e/e2e-test.sh
//   internal/commercial/handlers_settings.go
//   internal/commercial/handlers_plans.go
//   internal/commercial/handlers_public.go
// 遵循的 Rules:
//   .agents/rules/e2e.md
// 注意事项:
//   准备数据直接请求 AXONHUB_API_URL（默认 8099 端口的后端），不经过 vite 代理。
//   mock 上游用 --port 0 由系统分配本机端口，用完必须调用 stop()。
//   服务端不接受已经用过的 TOTP 时间步，所以 nextTotp 记住每个密钥最后用过的时间步。
//   后端缓存系统币种和路由价格 30 秒，新建模型后先轮询公开价格表，等它出现再打开页面。
//   SQLite 共享缓存模式下并发写事务会直接报 database table is locked 而不是等待；多个 worker 同时准备数据会撞上，gql 对这个错误重试几次。
import { spawn } from 'node:child_process'
import { createHmac } from 'node:crypto'
import { fileURLToPath } from 'node:url'
import { expect, type APIRequestContext } from '@playwright/test'

export const API_URL = process.env.AXONHUB_API_URL || 'http://localhost:8099'
export const OWNER_EMAIL = process.env.AXONHUB_ADMIN_EMAIL || 'my@example.com'
export const OWNER_PASSWORD = process.env.AXONHUB_ADMIN_PASSWORD || 'pwd123456'

// scripts/e2e/e2e-test.sh starts the backend with the commercial module on unless AXONHUB_COMMERCIAL_ENABLED=false.
export const commercialEnabled = process.env.AXONHUB_COMMERCIAL_ENABLED !== 'false'

export async function api<T = any>(
  request: APIRequestContext,
  method: 'GET' | 'POST' | 'PUT' | 'DELETE',
  path: string,
  token?: string,
  data?: unknown,
  expected: number[] = [200, 201]
): Promise<T> {
  const res = await request.fetch(`${API_URL}${path}`, {
    method,
    headers: token ? { Authorization: `Bearer ${token}` } : {},
    data,
  })
  const text = await res.text()
  expect(expected, `${method} ${path} -> ${res.status()} ${text.slice(0, 300)}`).toContain(res.status())
  return (text ? JSON.parse(text) : undefined) as T
}

export async function gql<T = any>(
  request: APIRequestContext,
  token: string,
  query: string,
  variables: Record<string, unknown> = {},
  projectId?: string
): Promise<T> {
  for (let attempt = 1; ; attempt++) {
    const res = await request.post(`${API_URL}/admin/graphql`, {
      headers: { Authorization: `Bearer ${token}`, ...(projectId ? { 'X-Project-ID': projectId } : {}) },
      data: { query, variables },
    })
    const json = await res.json()
    // The failed transaction rolled back, so running the same mutation again is safe.
    if (attempt < 5 && JSON.stringify(json.errors ?? '').includes('database table is locked')) {
      await new Promise((resolve) => setTimeout(resolve, 200 * attempt))
      continue
    }
    expect(json.errors, JSON.stringify(json.errors)).toBeUndefined()
    return json.data as T
  }
}

export async function signInByApi(request: APIRequestContext, email = OWNER_EMAIL, password = OWNER_PASSWORD): Promise<string> {
  return (await api<{ token: string }>(request, 'POST', '/admin/auth/signin', undefined, { email, password })).token
}

const MOCK_SCRIPT = fileURLToPath(new URL('../../scripts/smoke/mock_upstream.py', import.meta.url))

// OpenAI-compatible upstream that answers every chat call with 1000 prompt and 500 completion tokens.
export async function startMockUpstream(): Promise<{ baseURL: string; stop: () => void }> {
  const child = spawn('python3', ['-I', MOCK_SCRIPT, '--port', '0'], { stdio: ['ignore', 'pipe', 'inherit'] })
  const port = await new Promise<number>((resolve, reject) => {
    child.once('error', reject)
    child.once('exit', (code) => reject(new Error(`mock upstream exited with code ${code}`)))
    child.stdout.on('data', (chunk) => {
      const m = /127\.0\.0\.1:(\d+)/.exec(String(chunk))
      if (m) resolve(Number(m[1]))
    })
  })
  return { baseURL: `http://127.0.0.1:${port}/v1`, stop: () => child.kill() }
}

export const MOCK_PROMPT_TOKENS = 1000
export const MOCK_COMPLETION_TOKENS = 500

// A channel to the mock upstream and an enabled model routed to it, priced at 1 / 4 per 1M tokens in the system currency.
export async function seedPricedModel(
  request: APIRequestContext,
  ownerToken: string,
  upstreamBaseURL: string,
  suffix: string
): Promise<{ modelId: string; channelName: string }> {
  const modelId = `pw-chat-${suffix}`
  const channelName = `pw-mock-${suffix}`
  const { createChannel } = await gql(request, ownerToken, 'mutation($input: CreateChannelInput!) { createChannel(input: $input) { id } }', {
    input: {
      type: 'openai',
      name: channelName,
      baseURL: upstreamBaseURL,
      credentials: { apiKey: 'sk-e2e-placeholder' },
      supportedModels: [modelId],
      defaultTestModel: modelId,
    },
  })
  const channelId = Number(String(createChannel.id).split('/').pop())
  await gql(request, ownerToken, 'mutation($id: ID!) { updateChannelStatus(id: $id, status: enabled) { id } }', { id: createChannel.id })
  const { createModel } = await gql(request, ownerToken, 'mutation($input: CreateModelInput!) { createModel(input: $input) { id } }', {
    input: {
      developer: 'pw-e2e',
      modelID: modelId,
      type: 'chat',
      name: `PW Chat ${suffix}`,
      icon: 'OpenAI',
      group: 'pw-e2e',
      modelCard: {},
      settings: { associations: [{ type: 'channel_model', priority: 0, channelModel: { channelId, modelId } }] },
    },
  })
  await gql(request, ownerToken, 'mutation($id: ID!) { updateModelStatus(id: $id, status: enabled) }', { id: createModel.id })
  await gql(
    request,
    ownerToken,
    'mutation($cid: ID!, $input: [SaveChannelModelPriceInput!]!) { saveChannelModelPrices(channelId: $cid, input: $input) { id } }',
    {
      cid: createChannel.id,
      input: [
        {
          modelId,
          price: {
            items: [
              { itemCode: 'prompt_tokens', pricing: { mode: 'usage_per_unit', usagePerUnit: '1' } },
              { itemCode: 'completion_tokens', pricing: { mode: 'usage_per_unit', usagePerUnit: '4' } },
            ],
          },
        },
      ],
    }
  )
  return { modelId, channelName }
}

// An API key in the user's first project (the personal project for a self-registered tenant, Default for the owner).
export async function createAPIKey(request: APIRequestContext, token: string, name: string): Promise<string> {
  const { myProjects } = await gql<{ myProjects: { id: string }[] }>(request, token, '{ myProjects { id } }')
  const projectID = myProjects[0]?.id
  if (!projectID) throw new Error('the user has no project to create an API key in')
  const { createAPIKey } = await gql<{ createAPIKey: { key: string } }>(
    request,
    token,
    'mutation($input: CreateAPIKeyInput!) { createAPIKey(input: $input) { key } }',
    { input: { name, projectID } },
    projectID
  )
  return createAPIKey.key
}

export interface PublicModelPrice {
  model_id: string
  priced: boolean
  input_per_1m_usd: number
  output_per_1m_usd: number
}

export async function waitForPublicPrice(request: APIRequestContext, modelId: string): Promise<PublicModelPrice> {
  let found: PublicModelPrice | undefined
  await expect
    .poll(
      async () => {
        const res = await request.get(`${API_URL}/commercial/public/pricing`)
        const models: PublicModelPrice[] = (await res.json()).models ?? []
        found = models.find((m) => m.model_id === modelId)
        return found?.priced === true
      },
      { message: `${modelId} is listed as priced`, timeout: 45_000, intervals: [1_000] }
    )
    .toBe(true)
  return found!
}

// Retail charge in micro-USD of one mock call: the public prices are USD per 1M tokens, so tokens x price = micro-USD.
export function mockCallChargeMicro(price: PublicModelPrice): number {
  return Math.round(MOCK_PROMPT_TOKENS * price.input_per_1m_usd + MOCK_COMPLETION_TOKENS * price.output_per_1m_usd)
}

export async function enableSandboxPaymentAndSignUp(request: APIRequestContext, ownerToken: string) {
  const current = await api(request, 'GET', '/admin/commercial/manage/settings', ownerToken)
  delete current.locked_by_server
  await api(request, 'PUT', '/admin/commercial/manage/settings', ownerToken, {
    ...current,
    registration_mode: 'open',
    allow_self_registration: true,
    payment: { ...current.payment, sandbox_enabled: true },
  })
}

export interface Plan {
  id: number
  slug: string
  name_en: string
  name_zh: string
  price_micro: number
}

export async function createPlan(request: APIRequestContext, ownerToken: string, suffix: string): Promise<Plan> {
  return api<Plan>(request, 'POST', '/admin/commercial/manage/plans', ownerToken, {
    slug: `pw-plan-${suffix}`,
    name_zh: `E2E 套餐 ${suffix}`,
    name_en: `E2E Plan ${suffix}`,
    price_micro: 1_000_000,
    duration_days: 30,
    daily_quota_micro: 1_000_000,
    monthly_quota_micro: 5_000_000,
    allowed_models: [],
    enabled: true,
  })
}

const BASE32 = 'ABCDEFGHIJKLMNOPQRSTUVWXYZ234567'

function base32Decode(text: string): Buffer {
  let bits = 0
  let value = 0
  const out: number[] = []
  for (const c of text.replace(/[\s=]/g, '').toUpperCase()) {
    value = (value << 5) | BASE32.indexOf(c)
    bits += 5
    if (bits >= 8) {
      out.push((value >>> (bits - 8)) & 0xff)
      bits -= 8
    }
  }
  return Buffer.from(out)
}

// RFC 6238: HMAC-SHA1 over the 30-second time step, truncated to 6 digits.
export function totp(secret: string, step: number): string {
  const counter = Buffer.alloc(8)
  counter.writeBigUInt64BE(BigInt(step))
  const mac = createHmac('sha1', base32Decode(secret)).update(counter).digest()
  const offset = mac[mac.length - 1] & 0x0f
  return String((mac.readUInt32BE(offset) & 0x7fffffff) % 1_000_000).padStart(6, '0')
}

const lastStep = new Map<string, number>()

// A code for a step the server has not seen: the current one or the next (the server allows one step of skew).
export async function nextTotp(secret: string): Promise<string> {
  for (;;) {
    const now = Math.floor(Date.now() / 30_000)
    const step = Math.max(now, (lastStep.get(secret) ?? -1) + 1)
    if (step <= now + 1) {
      lastStep.set(secret, step)
      return totp(secret, step)
    }
    await new Promise((resolve) => setTimeout(resolve, 1_000))
  }
}

export const uniqueSuffix = () => `${Date.now().toString(36)}${Math.floor(Math.random() * 1e4)}`
