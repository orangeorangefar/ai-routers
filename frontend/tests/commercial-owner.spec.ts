// 职责: 商业运营后台 (/commercial) 的 Owner 流程：查看租户订单、登记线下部分退款、编辑套餐，并在审计日志里看到这两次操作。
// 关联文件:
//   frontend/tests/commercial.utils.ts
//   frontend/src/features/commercial/admin/orders-tab.tsx
//   frontend/src/features/commercial/admin/refund-dialog.tsx
//   frontend/src/features/commercial/admin/plans-tab.tsx
//   frontend/src/features/commercial/admin/audit-tab.tsx
// 遵循的 Rules:
//   .agents/rules/e2e.md
// 注意事项:
//   租户和已付款订单用 API 准备：租户注册后用沙箱渠道充值，Owner 只在界面上操作。
import { test, expect } from '@playwright/test'
import { gotoAndEnsureAuth } from './auth.utils'
import { api, commercialEnabled, createPlan, enableSandboxPaymentAndSignUp, signInByApi, uniqueSuffix, type Plan } from './commercial.utils'

test.describe('Commercial operations console', () => {
  test.skip(!commercialEnabled, 'The commercial module is off (AXONHUB_COMMERCIAL_ENABLED=false).')

  const suffix = uniqueSuffix()
  let orderNo = ''
  let plan: Plan

  test.beforeAll(async ({ request }) => {
    const owner = await signInByApi(request)
    await enableSandboxPaymentAndSignUp(request, owner)
    const { token } = await api<{ token: string }>(request, 'POST', '/commercial/auth/register', undefined, {
      email: `pw-buyer-${suffix}@example.com`,
      password: `Pw-${suffix}-secret9`,
      firstName: 'Playwright',
    })
    const order = await api<{ order_no: string }>(request, 'POST', '/admin/commercial/orders', token, {
      order_type: 'topup',
      amount_usd: 5,
      provider: 'sandbox',
    })
    orderNo = order.order_no
    await api(request, 'POST', `/admin/commercial/orders/${orderNo}/sandbox-pay`, token)
    plan = await createPlan(request, owner, suffix)
  })

  test('refunds part of an order offline, edits a plan and audits both', async ({ page }) => {
    await test.step('books an offline partial refund from the order detail', async () => {
      await gotoAndEnsureAuth(page, '/commercial?tab=orders')
      const row = page.getByRole('row').filter({ hasText: orderNo })
      await expect(row).toContainText('Paid')
      await row.getByRole('button', { name: orderNo }).click()

      const detail = page.getByRole('dialog').filter({ hasText: orderNo }).first()
      await detail.getByRole('button', { name: 'Refund', exact: true }).click()
      const refund = page.getByRole('dialog', { name: `Refund · ${orderNo}` })
      await refund.locator('#refund-partial').click()
      await refund.locator('#refund-amount').fill('1')
      await refund.locator('#refund-reason').fill('Playwright offline refund')
      await refund.locator('#refund-offline').click()
      await refund.getByRole('button', { name: 'Book refund $1.00' }).click()
      await expect(refund).toBeHidden()

      await expect(detail.locator('[data-slot="dialog-title"]')).toContainText('Partly refunded')
      await expect(detail.getByRole('row').filter({ hasText: 'Playwright offline refund' })).toContainText('offline')
      await page.keyboard.press('Escape')
      await expect(row).toContainText('Partly refunded')
      await expect(row).toContainText('$1.00')
    })

    await test.step('edits a plan', async () => {
      const renamed = `${plan.name_en} edited`
      await page.getByTestId('commercial-tab-plans').click()
      const card = page.locator('[data-slot="card"]').filter({ hasText: plan.slug })
      await card.getByRole('button', { name: 'Edit' }).click()
      const dialog = page.getByRole('dialog', { name: `Edit plan ${plan.slug}` })
      await dialog.locator('#plan-name_en').fill(renamed)
      await dialog.getByRole('button', { name: 'Save' }).click()
      await expect(dialog).toBeHidden()
      await expect(card).toContainText(renamed)
    })

    await test.step('the audit log lists the refund and the plan edit', async () => {
      await page.getByTestId('commercial-tab-audit').click()
      const rows = page.getByRole('row')
      await expect(rows.filter({ hasText: 'refund.create' }).filter({ hasText: `order:${orderNo}` })).toBeVisible()
      await expect(rows.filter({ hasText: 'plan.update' }).filter({ hasText: `plan:${plan.id}` })).toBeVisible()
    })

    await test.step('payment settings render the NOWPayments crypto card', async () => {
      await page.getByTestId('commercial-tab-settings').click()
      await expect(page.getByRole('heading', { name: 'NOWPayments (Crypto)' })).toBeVisible()
      await expect(page.locator('#setting-payment-nowpayments_api_key')).toBeVisible()
      await expect(page.locator('#setting-payment-nowpayments_ipn_secret')).toBeVisible()
      await expect(page.locator('#setting-payment-nowpayments_base_url')).toBeVisible()
    })
  })
})
