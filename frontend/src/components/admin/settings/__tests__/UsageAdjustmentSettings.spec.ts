import { flushPromises, mount } from '@vue/test-utils'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import UsageAdjustmentSettings from '../UsageAdjustmentSettings.vue'

const { getUsageAdjustments, saveUsageAdjustments } = vi.hoisted(() => ({ getUsageAdjustments: vi.fn(), saveUsageAdjustments: vi.fn() }))
vi.mock('@/api/admin/customGateway', () => ({ customGatewayAPI: { getUsageAdjustments, saveUsageAdjustments } }))
vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (key: string) => key }) }))

describe('UsageAdjustmentSettings', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    getUsageAdjustments.mockResolvedValue({ enabled: true, rules: [{ name: 'cache', model: 'gpt-*', inbound_endpoint: '', api_key_id: 0, group_id: 0, input_add: 0, output_add: 0, cache_read_add: 0, cache_hit_rate_delta: -0.02, apply_to_billing: true, apply_to_response: true }] })
    saveUsageAdjustments.mockImplementation(async value => value)
  })

  it('converts displayed percentage points into the native stored rule', async () => {
    const wrapper = mount(UsageAdjustmentSettings)
    await flushPromises()
    // The first numeric input is the editable reduction, displayed as 2 points.
    const reduction = wrapper.findAll('input[type="number"]')[0]
    expect((reduction.element as HTMLInputElement).value).toBe('2')
    await reduction.setValue(3)
    await wrapper.get('button.btn-primary').trigger('click')
    await flushPromises()
    expect(saveUsageAdjustments.mock.calls[0][0].rules[0].cache_hit_rate_delta).toBe(-0.03)
    expect(saveUsageAdjustments.mock.calls[0][0].rules[0]).not.toHaveProperty('reduction')
    expect(wrapper.find('[role="status"]').exists()).toBe(true)
  })

  it('allows disabling all adjustments without recreating a default rule', async () => {
    getUsageAdjustments.mockResolvedValue({ enabled: false, rules: [] })
    const wrapper = mount(UsageAdjustmentSettings)
    await flushPromises()
    await wrapper.get('button.btn-primary').trigger('click')
    await flushPromises()
    expect(saveUsageAdjustments).toHaveBeenCalledWith({ enabled: false, rules: [] })
  })
})
