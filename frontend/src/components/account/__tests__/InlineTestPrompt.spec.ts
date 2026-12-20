import { flushPromises, mount } from '@vue/test-utils'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import InlineTestPrompt from '../InlineTestPrompt.vue'

const { getTestPrompt, saveTestPrompt } = vi.hoisted(() => ({ getTestPrompt: vi.fn(), saveTestPrompt: vi.fn() }))
vi.mock('@/api/admin/customGateway', () => ({ customGatewayAPI: { getTestPrompt, saveTestPrompt } }))
vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (key: string, params?: { prompt: string }) => params ? params.prompt : key }) }))

describe('InlineTestPrompt', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    getTestPrompt.mockResolvedValue('hi')
    saveTestPrompt.mockImplementation(async value => value)
  })

  it('persists Enter edits and emits the actual outgoing default', async () => {
    const wrapper = mount(InlineTestPrompt, { global: { stubs: { Icon: true } } })
    await flushPromises()
    await wrapper.get('button').trigger('click')
    await wrapper.get('input').setValue('ciallo')
    await wrapper.get('input').trigger('keydown', { key: 'Enter' })
    await flushPromises()
    expect(saveTestPrompt).toHaveBeenCalledWith('ciallo')
    expect(wrapper.get('button').text()).toBe('ciallo')
    expect(wrapper.emitted('change')).toEqual([['hi'], ['ciallo']])
  })

  it('keeps an unsaved edit visible when persistence fails', async () => {
    saveTestPrompt.mockRejectedValue(new Error('offline'))
    const wrapper = mount(InlineTestPrompt, { global: { stubs: { Icon: true } } })
    await flushPromises()
    await wrapper.get('button').trigger('click')
    await wrapper.get('input').setValue('new prompt')
    await wrapper.get('input').trigger('keydown', { key: 'Enter' })
    await flushPromises()
    expect(wrapper.find('[role="alert"]').exists()).toBe(true)
    expect(wrapper.get('input').element.value).toBe('new prompt')
    // A failed save must not change the next account-test payload.
    expect(wrapper.emitted('change')).toEqual([['hi']])
  })

  it('cancels Escape without saving or changing the default', async () => {
    const wrapper = mount(InlineTestPrompt, { global: { stubs: { Icon: true } } })
    await flushPromises()
    await wrapper.get('button').trigger('click')
    await wrapper.get('input').setValue('discard')
    await wrapper.get('input').trigger('keydown', { key: 'Escape' })
    expect(saveTestPrompt).not.toHaveBeenCalled()
    expect(wrapper.get('button').text()).toBe('hi')
  })
})
