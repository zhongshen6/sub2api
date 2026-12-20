import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import IntelligenceView from '../IntelligenceView.vue'

const { get, post } = vi.hoisted(() => ({ get: vi.fn(), post: vi.fn() }))
vi.mock('@/api/client', () => ({ apiClient: { get, post }, buildApiUrl: (path: string) => '/api/v1' + path }))
vi.mock('@/stores/auth', () => ({ useAuthStore: () => ({ user: { id: 1 } }) }))
vi.mock('@/components/layout/AppLayout.vue', () => ({ default: { template: '<slot />' } }))
vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (key: string) => key }) }))

interface Host { request: (path: string, options?: { method: string; body?: unknown }) => Promise<unknown> }
const host = () => (window as Window & { sub2CandyHost?: Host }).sub2CandyHost!
let wrapper: VueWrapper
describe('Native Candy host transport', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    get.mockResolvedValue({ data: { status_code: 200, body: { credentials: [] } } })
    post.mockResolvedValue({ data: { status_code: 200, body: { started: 1 } } })
    wrapper = mount(IntelligenceView, { global: { stubs: { AppLayout: { template: '<slot />' } } } })
  })
  afterEach(() => wrapper.unmount())

  it('keeps background state polling read-only and out of mutation auditing', async () => {
    await host().request('/v0/management/plugins/cpa-codex-candy-eval/state')
    expect(get).toHaveBeenCalledWith('/admin/intelligence/dispatch', expect.objectContaining({ params: { path: '/v0/management/plugins/cpa-codex-candy-eval/state' } }))
    expect(post).not.toHaveBeenCalled()
    expect(wrapper.get('iframe').attributes('src')).toBe('/api/v1/intelligence-ui')
  })

  it('preserves the original write operation and payload', async () => {
    await host().request('/v0/management/plugins/cpa-codex-candy-eval/ciallo/run', { method: 'POST', body: { credential_ids: ['1'] } })
    await flushPromises()
    expect(post).toHaveBeenCalledWith('/admin/intelligence/dispatch', { method: 'POST', path: '/v0/management/plugins/cpa-codex-candy-eval/ciallo/run', body: { credential_ids: ['1'] } }, { signal: undefined })
    expect(get).not.toHaveBeenCalled()
  })
})
