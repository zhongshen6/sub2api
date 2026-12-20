import { flushPromises, mount } from '@vue/test-utils'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import UsageAdjustmentSettings from '../UsageAdjustmentSettings.vue'

const { getUsageAdjustments, saveUsageAdjustments } = vi.hoisted(() => ({ getUsageAdjustments: vi.fn(), saveUsageAdjustments: vi.fn() }))
vi.mock('@/api/admin/customGateway', () => ({ customGatewayAPI: { getUsageAdjustments, saveUsageAdjustments } }))
vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (key: string) => key }) }))

describe('UsageAdjustmentSettings', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    getUsageAdjustments.mockResolvedValue({ enabled: true, rules: [{ name: 'cache', model: 'gpt-*', inbound_endpoint: '', api_key_id: 0, group_id: 0, input_add: 0, output_add: 0, cache_read_add: 0, cache_zero_probability: 0.05, apply_to_billing: true, apply_to_response: true }] })
    saveUsageAdjustments.mockImplementation(async value => value)
  })

  it('converts the displayed probability into the native stored rule', async () => {
    const wrapper = mount(UsageAdjustmentSettings)
    await flushPromises()
    // The existing numeric control now configures a per-request probability.
    const probability = wrapper.findAll('input[type="number"]')[0]
    expect((probability.element as HTMLInputElement).value).toBe('5')
    await probability.setValue(10)
    await wrapper.get('button.btn-primary').trigger('click')
    await flushPromises()
    expect(saveUsageAdjustments.mock.calls[0][0].rules[0].cache_zero_probability).toBe(0.1)
    expect(saveUsageAdjustments.mock.calls[0][0].rules[0]).not.toHaveProperty('probability')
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
