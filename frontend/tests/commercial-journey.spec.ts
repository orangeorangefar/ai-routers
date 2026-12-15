// 职责: 商业租户主流程：访客从 / 进入官网看价格表，注册，沙箱充值，用余额买套餐，调用网关后在请求页和账单页核对零售扣费，开启两步验证并带验证码重新登录。
// 关联文件:
//   frontend/tests/commercial.utils.ts
//   frontend/src/features/commercial/billing/index.tsx
//   frontend/src/features/commercial/account/mfa-section.tsx
//   frontend/src/features/requests/components/requests-columns.tsx
//   frontend/src/components/auth-guard.tsx
// 遵循的 Rules:
//   .agents/rules/e2e.md
// 注意事项:
//   整条流程是一个用例里的多个步骤：后面的步骤依赖前面注册的租户、钱包余额和两步验证密钥。
//   开启两步验证后用密码登录 API 也要验证码，所以 API Key 在开启之前创建。
import { test, expect, type APIRequestContext, type Page } from '@playwright/test'
import {
  API_URL,
  commercialEnabled,
  createPlan,
  enableSandboxPaymentAndSignUp,
  gql,
  mockCallChargeMicro,
  nextTotp,
  seedPricedModel,
  signInByApi,
  startMockUpstream,
  uniqueSuffix,
  waitForPublicPrice,
  type Plan,
} from './commercial.utils'

// What the requests page and the charges tab print for a micro-USD amount under $1.
const usd6 = (micro: number) => `$${(micro / 1_000_000).toFixed(6)}`

async function tenantToken(page: Page) {
  const token = await page.evaluate(() => localStorage.getItem('axonhub_access_token'))
  expect(token, 'the sign-up stored a session token').toBeTruthy()
  return token!
}

async function createTenantAPIKey(request: APIRequestContext, token: string, suffix: string) {
  const { myProjects } = await gql<{ myProjects: { id: string }[] }>(request, token, '{ myProjects { id } }')
  expect(myProjects, 'sign-up provisions a personal project').toHaveLength(1)
  const projectID = myProjects[0].id
  const { createAPIKey } = await gql<{ createAPIKey: { key: string } }>(
    request,
    token,
    'mutation($input: CreateAPIKeyInput!) { createAPIKey(input: $input) { key } }',
    { input: { name: `pw-key-${suffix}`, projectID } },
    projectID
  )
  return createAPIKey.key
}

test.describe('Commercial tenant journey', () => {
  test.skip(!commercialEnabled, 'The commercial module is off (AXONHUB_COMMERCIAL_ENABLED=false).')

  const suffix = uniqueSuffix()
  let mock: Awaited<ReturnType<typeof startMockUpstream>> | undefined
  let modelId = ''
  let chargeMicro = 0
  let plan: Plan

  test.beforeAll(async ({ request }) => {
    // The backend caches route prices for 30 seconds before the new model is listed as priced.
    test.setTimeout(120_000)
    const owner = await signInByApi(request)
    await enableSandboxPaymentAndSignUp(request, owner)
    mock = await startMockUpstream()
    modelId = await seedPricedModel(request, owner, mock.baseURL, suffix)
    chargeMicro = mockCallChargeMicro(await waitForPublicPrice(request, modelId))
    plan = await createPlan(request, owner, suffix)
  })

  test.afterAll(() => mock?.stop())

  test('a visitor signs up, pays, is charged for a call and secures the account', async ({ page, request }) => {
    test.setTimeout(180_000)
    const email = `pw-tenant-${suffix}@example.com`
    const password = `Pw-${suffix}-secret9`
    let apiKey = ''
    let secret = ''

    await test.step('a visitor at / lands on the storefront and sees the pricing table', async () => {
      await page.goto('/')
      await expect(page).toHaveURL(/\/portal/)
      await expect(page.getByTestId('pricing-table').locator('tr').filter({ hasText: modelId })).toBeVisible()
    })

    await test.step('signs up and lands on billing with an empty wallet', async () => {
      await page.goto('/sign-up')
      await page.getByTestId('sign-up-email').fill(email)
      await page.getByLabel('First Name').fill('Playwright')
      await page.getByLabel('Last Name').fill('Tenant')
      await page.getByLabel('Password', { exact: true }).fill(password)
      await page.getByLabel('Confirm Password').fill(password)
      await page.getByTestId('sign-up-submit').click()
      await expect(page).toHaveURL(/\/billing/)
      await expect(page.getByTestId('wallet-available')).toHaveText('$0.0000')
      apiKey = await createTenantAPIKey(request, await tenantToken(page), suffix)
    })

    await test.step('tops up $10 through the sandbox gateway', async () => {
      await page.getByTestId('topup-amount').fill('10')
      await page.getByTestId('topup-submit').click()
      await page.getByTestId('order-sandbox-pay').click()
      await expect(page.getByTestId('order-panel').getByTestId('order-status')).toHaveText('Paid')
      await expect(page.getByTestId('wallet-available')).toHaveText('$10.00')
    })

    await test.step('buys a plan from the balance after confirming', async () => {
      await page.getByRole('tab', { name: 'Plans' }).click()
      const card = page.getByTestId('plan-card').filter({ hasText: plan.name_en })
      await card.getByTestId('plan-buy').click()
      const confirm = page.getByRole('alertdialog')
      await expect(confirm).toContainText('Buy this plan?')
      await expect(confirm).toContainText(plan.name_en)
      await confirm.getByRole('button', { name: 'Pay from balance' }).click()
      await expect(confirm).toBeHidden()
      await expect(card.getByText('Current plan')).toBeVisible()
      await expect(page.getByTestId('wallet-summary')).toContainText(plan.name_en)
      await expect(page.getByTestId('wallet-available')).toHaveText('$9.00')
    })

    await test.step('a gateway call is charged at the retail price', async () => {
      const res = await request.post(`${API_URL}/v1/chat/completions`, {
        headers: { Authorization: `Bearer ${apiKey}` },
        data: { model: modelId, messages: [{ role: 'user', content: 'ping' }] },
      })
      expect(res.status(), await res.text()).toBe(200)

      await page.goto('/project/requests')
      const table = page.locator('table')
      await expect(table.getByRole('columnheader').filter({ hasText: /^Charge$/ })).toBeVisible()
      await expect(table.getByRole('columnheader').filter({ hasText: /^Cost$/ })).toHaveCount(0)
      await expect(table.locator('tbody tr').filter({ hasText: modelId })).toContainText(usd6(chargeMicro))

      await page.goto('/billing')
      await page.getByRole('tab', { name: 'API charges' }).click()
      await expect(page.getByTestId('charge-row').filter({ hasText: modelId })).toContainText(usd6(chargeMicro))
    })

    await test.step('the tenant sidebar has no dashboard or analytics', async () => {
      const sidebar = page.locator('[data-sidebar="sidebar"]')
      await expect(sidebar.getByRole('link', { name: 'Billing & Wallet' })).toBeVisible()
      await expect(sidebar.getByRole('link', { name: 'Dashboard' })).toHaveCount(0)
      await expect(sidebar.locator('a[href="/analytics"]')).toHaveCount(0)
    })

    await test.step('turns on two-step sign-in; the recovery codes are shown once', async () => {
      await page.goto('/account')
      await page.getByTestId('mfa-start').click()
      await page.locator('#mfa-password').fill(password)
      await page.getByTestId('mfa-password-submit').click()
      secret = (await page.getByTestId('mfa-secret').textContent())!.replace(/\s/g, '')
      await page.getByTestId('mfa-enable-code').fill(await nextTotp(secret))
      await page.getByTestId('mfa-enable-submit').click()

      const codes = page.getByTestId('mfa-recovery-codes').locator('li')
      await expect(codes.first()).toBeVisible()
      const firstCode = (await codes.first().textContent())!
      await page.getByTestId('mfa-codes-saved').click()
      await page.getByTestId('mfa-codes-done').click()
      await expect(page.getByTestId('mfa-on')).toBeVisible()

      await page.reload()
      await expect(page.getByTestId('mfa-on')).toBeVisible()
      await expect(page.getByTestId('mfa-recovery-codes')).toHaveCount(0)
      await expect(page.getByText(firstCode)).toHaveCount(0)
    })

    await test.step('signs out, and signing in again asks for the second step', async () => {
      await page.getByRole('button', { name: new RegExp(email) }).click()
      await page.getByRole('menuitem', { name: 'Log out' }).click()
      await expect(page).toHaveURL(/\/sign-in/)

      await page.getByTestId('sign-in-email').fill(email)
      await page.getByTestId('sign-in-password').fill(password)
      await page.getByTestId('sign-in-submit').click()
      await page.getByTestId('sign-in-mfa-code').fill(await nextTotp(secret))
      await page.getByTestId('sign-in-mfa-submit').click()
      await expect(page).toHaveURL(/\/billing/)
      await expect(page.getByTestId('wallet-available')).toBeVisible()
    })
  })
})
