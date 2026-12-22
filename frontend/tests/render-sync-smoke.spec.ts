// 职责: 冒烟点一遍把 effect 同步改成渲染期同步的页面：请求/追踪/会话的抽屉与详情、渠道批量标签与批量检测、模型编辑与关联、系统设置各 tab 与回填、Playground 的渠道与模型选择。
// 关联文件:
//   frontend/tests/commercial.utils.ts
//   frontend/src/features/requests/components/request-body-drawer.tsx
//   frontend/src/features/channels/components/channels-bulk-test-dialog.tsx
//   frontend/src/features/system/components/tabs.tsx
//   frontend/src/features/playground/index.tsx
// 遵循的 Rules:
//   .agents/rules/e2e.md
// 注意事项:
//   数据用 API 准备：Owner 建一个指向 mock 上游的渠道和模型，再用 Default 项目的 API Key 带 trace 和 thread 头调用一次网关。
//   渲染期 setState 写错会抛 Too many re-renders，所以每个用例结束时断言页面没有未捕获的异常。
import { test, expect, type Page } from '@playwright/test'
import { gotoAndEnsureAuth, openRowMenu } from './auth.utils'
import { API_URL, createAPIKey, seedPricedModel, signInByApi, startMockUpstream, uniqueSuffix } from './commercial.utils'

const SYSTEM_TABS: [path: string, tabs: [key: string, label: string][]][] = [
  ['/system', [['general', 'General'], ['security', 'Security'], ['brand', 'Brand'], ['about', 'About']]],
  ['/system/requests', [['retry', 'Retry'], ['forwarding', 'Forwarding'], ['proxy', 'Proxy'], ['quota', 'Quota']]],
  ['/system/integrations', [['webhook', 'Webhook'], ['claude-code', 'Claude Code'], ['codex', 'Codex']]],
  ['/system/operations', [['storage', 'Storage'], ['diagnostics', 'Diagnostics'], ['backup', 'Backup']]],
]

test.describe('Pages that sync state during render', () => {
  // One worker runs the tests in order, so the data from beforeAll is created once.
  test.describe.configure({ mode: 'default' })

  const suffix = uniqueSuffix()
  const traceId = `pw-trace-${suffix}`
  const threadId = `pw-thread-${suffix}`
  let mock: Awaited<ReturnType<typeof startMockUpstream>> | undefined
  let modelId = ''
  let channelName = ''
  let pageErrors: string[] = []

  test.beforeAll(async ({ request }) => {
    test.setTimeout(90_000)
    const ownerToken = await signInByApi(request)
    mock = await startMockUpstream()
    const seeded = await seedPricedModel(request, ownerToken, mock.baseURL, suffix)
    modelId = seeded.modelId
    channelName = seeded.channelName
    const key = await createAPIKey(request, ownerToken, `pw-smoke-${suffix}`)
    // The router may take a moment to pick up the new channel and model.
    await expect(async () => {
      const res = await request.post(`${API_URL}/v1/chat/completions`, {
        headers: { Authorization: `Bearer ${key}`, 'AH-Trace-Id': traceId, 'AH-Thread-Id': threadId },
        data: { model: modelId, messages: [{ role: 'user', content: `ping ${suffix}` }] },
      })
      expect(res.status(), await res.text()).toBe(200)
    }).toPass({ timeout: 60_000 })
  })

  test.afterAll(() => mock?.stop())

  test.beforeEach(async ({ page }) => {
    pageErrors = []
    page.on('pageerror', (error) => pageErrors.push(error.message))
    // Keep the onboarding tours out of the way without changing the shared server state.
    await page.route('**/admin/graphql', async (route) => {
      if (route.request().postDataJSON()?.operationName !== 'OnboardingInfo') return route.fallback()
      const onboardingInfo = { onboarded: true, systemModelSetting: { onboarded: true }, autoDisableChannel: { onboarded: true } }
      return route.fulfill({ json: { data: { onboardingInfo } } })
    })
  })

  test.afterEach(() => {
    expect(pageErrors, 'uncaught page errors').toEqual([])
  })

  test('request drawer and detail, trace detail, thread detail and its trace drawer', async ({ page }) => {
    await gotoAndEnsureAuth(page, '/project/requests')
    const requestRow = page.getByTestId('requests-table').locator('tbody tr').filter({ hasText: modelId })
    await requestRow.getByRole('button', { name: /^#\d+$/ }).first().click()
    const drawer = page.getByRole('dialog')
    await expect(drawer).toContainText(`ping ${suffix}`)
    await drawer.getByRole('tab', { name: 'Response' }).click()
    await expect(drawer).toContainText('pong from the smoke mock')
    await drawer.getByRole('button', { name: 'View Detail' }).click()
    await expect(page).toHaveURL(/\/project\/requests\/[^/?]+/)
    await expect(page.getByRole('heading', { name: /^Request Details #\d+/ })).toBeVisible()

    await page.goto('/project/traces')
    const traceRow = page.getByTestId('traces-table').locator('tbody tr').filter({ hasText: traceId })
    await traceRow.getByRole('button', { name: /^#\d+$/ }).first().click()
    await expect(page).toHaveURL(/\/project\/traces\/[^/?]+/)
    await expect(page.getByRole('heading', { name: /^Trace Details #\d+/ }).first()).toBeVisible()

    await page.goto('/project/threads')
    const threadRow = page.getByTestId('threads-table').locator('tbody tr').filter({ hasText: threadId })
    await threadRow.getByRole('button', { name: /^#\d+$/ }).first().click()
    await expect(page).toHaveURL(/\/project\/threads\/[^/?]+/)
    await expect(page.getByRole('heading', { name: /^Thread Details #\d+/ })).toBeVisible()
    await page.getByRole('button', { name: 'View trace' }).first().click()
    await expect(page.getByRole('dialog').getByText('Trace Details')).toBeVisible()
  })

  test('channel bulk tag and bulk health check dialogs', async ({ page }) => {
    const tag = `pw-tag-${suffix}`
    await gotoAndEnsureAuth(page, '/channels')
    await filterList(page, 'Search by name', channelName)
    const row = page.getByTestId('channels-table').locator('tbody tr').filter({ hasText: channelName })
    const selectRow = row.getByRole('checkbox', { name: 'Select row' })
    await selectRow.click()

    await page.getByRole('button', { name: 'Bulk Manage Tags' }).click()
    const tagsDialog = page.getByRole('dialog', { name: 'Bulk Manage Tags' })
    await tagsDialog.getByRole('textbox').fill(tag)
    await tagsDialog.getByRole('textbox').press('Enter')
    await tagsDialog.getByRole('button', { name: 'Save Tags' }).click()
    await expect(tagsDialog).toBeHidden()

    // Saving clears the selection; reopening for the same channel loads its saved tags.
    await expect(selectRow).not.toBeChecked()
    await selectRow.click()
    await page.getByRole('button', { name: 'Bulk Manage Tags' }).click()
    await expect(tagsDialog).toContainText(tag)
    await tagsDialog.getByRole('button', { name: 'Cancel' }).click()
    await expect(tagsDialog).toBeHidden()

    if (!(await selectRow.isChecked())) await selectRow.click()
    await page.getByRole('button', { name: 'Health Check' }).click()
    const testDialog = page.getByRole('dialog', { name: 'Batch Health Check' })
    await expect(testDialog.getByRole('row').filter({ hasText: channelName })).toContainText('Pending')
    await testDialog.getByRole('button', { name: 'Check 1 channels' }).click()
    await expect(testDialog.getByRole('row').filter({ hasText: channelName })).toContainText('Healthy', { timeout: 20_000 })
    await page.keyboard.press('Escape')
    await expect(testDialog).toBeHidden()
  })

  test('model edit dialog is filled in and the association dialog previews the channel', async ({ page }) => {
    await gotoAndEnsureAuth(page, '/models')
    await filterList(page, 'Filter by name or model ID...', modelId)
    const row = page.getByTestId('models-table').locator('tbody tr').filter({ hasText: modelId })

    await row.getByTestId('row-edit-button').click()
    const editDialog = page.getByRole('dialog', { name: 'Edit Model' })
    await expect(editDialog.getByLabel('Name', { exact: true })).toHaveValue(`PW Chat ${suffix}`)
    await editDialog.getByRole('button', { name: 'Cancel' }).click()
    await expect(editDialog).toBeHidden()

    await (await openRowMenu(page, row.getByTestId('row-actions'))).getByRole('menuitem', { name: 'Manage Association' }).click()
    const associationDialog = page.getByRole('dialog', { name: 'Model Association' })
    await expect(associationDialog).toContainText(channelName)
    await associationDialog.getByRole('button', { name: 'Cancel' }).click()
    await expect(associationDialog).toBeHidden()
  })

  test('system settings open on the requested tab and fill in saved values', async ({ page }) => {
    test.setTimeout(90_000)
    await gotoAndEnsureAuth(page, '/system')
    for (const [path, tabs] of SYSTEM_TABS) {
      // Open each page on its last tab, then click through all of them.
      const [lastKey, lastLabel] = tabs[tabs.length - 1]
      await page.goto(`${path}?tab=${lastKey}`)
      await expect(page.getByRole('tab', { name: lastLabel, exact: true })).toHaveAttribute('aria-selected', 'true')
      for (const [, label] of tabs) {
        const tab = page.getByRole('tab', { name: label, exact: true })
        await tab.click()
        await expect(tab).toHaveAttribute('aria-selected', 'true')
        await expect(page.getByRole('tabpanel').first()).toBeVisible()
      }
    }

    // setup.spec names the brand; the field starts empty until the saved settings fill it in.
    await page.goto('/system?tab=brand')
    await expect(page.getByLabel('Brand Name')).not.toHaveValue('')

    // A saved retry delay must come back after a reload; the form starts from built-in defaults.
    await page.goto('/system/requests?tab=retry')
    const delay = page.locator('#retry-delay')
    const original = await delay.inputValue()
    const changed = original === '1200' ? '1300' : '1200'
    await saveRetryDelay(page, changed)
    await page.reload()
    await expect(delay).toHaveValue(changed)
    await saveRetryDelay(page, original)
  })

  test('playground sends through the picked channel and model and restores the pick', async ({ page }) => {
    await gotoAndEnsureAuth(page, '/project/playground')
    await page.getByRole('tab', { name: 'Channel', exact: true }).click()
    const channelInput = page.getByPlaceholder('Select a channel')
    const modelInput = page.getByPlaceholder('Select a model')
    await channelInput.click()
    await channelInput.fill(channelName)
    await page.getByRole('option', { name: channelName }).click()
    await expect(channelInput).toHaveValue(channelName)
    await modelInput.click()
    await page.getByRole('option', { name: modelId }).click()
    await expect(modelInput).toHaveValue(modelId)

    await page.getByPlaceholder('Type a message...').fill(`hello ${suffix}`)
    await page.getByPlaceholder('Type a message...').press('Enter')
    await expect(page.getByText('pong from the smoke mock')).toBeVisible({ timeout: 20_000 })

    await page.reload()
    await expect(channelInput).toHaveValue(channelName)
    await expect(modelInput).toHaveValue(modelId)
  })
})

// Both lists filter on the server; wait for the filtered page so clicks do not land on rows about to re-render.
async function filterList(page: Page, placeholder: string, text: string) {
  const filtered = page.waitForResponse((res) => res.url().includes('/admin/graphql') && (res.request().postData() ?? '').includes(text))
  await page.getByPlaceholder(placeholder).fill(text)
  await filtered
}

async function saveRetryDelay(page: Page, value: string) {
  await page.locator('#retry-delay').fill(value)
  const saved = page.waitForResponse(
    (res) => res.url().includes('/admin/graphql') && res.request().postDataJSON()?.operationName === 'UpdateRetryPolicy' && res.ok()
  )
  await page.getByRole('button', { name: 'Save', exact: true }).click()
  await saved
}
