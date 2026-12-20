<template>
  <AppLayout>
    <!-- Host the original four-tab application; controls and results remain its own. -->
    <iframe
      :src="frameURL"
      :title="t('customGateway.intelligenceTitle')"
      class="min-h-[760px] w-full rounded-2xl border-0"
      style="height: calc(100vh - 7rem)"
      sandbox="allow-scripts allow-same-origin allow-downloads"
    />
  </AppLayout>
</template>

<script setup lang="ts">
import { onBeforeUnmount } from 'vue'
import { useI18n } from 'vue-i18n'
import AppLayout from '@/components/layout/AppLayout.vue'
import { apiClient, buildApiUrl } from '@/api/client'
import { useAuthStore } from '@/stores/auth'

interface NativeOptions { method?: string; body?: unknown; signal?: AbortSignal }
interface NativeReply { status_code: number; body: Record<string, unknown> }
interface NativeHost {
  sessionID: string
  request: (path: string, options?: NativeOptions) => Promise<Record<string, unknown>>
}
const { t } = useI18n()
const auth = useAuthStore()
const frameURL = buildApiUrl('/intelligence-ui')
const hostWindow = window as Window & { sub2CandyHost?: NativeHost }

// Only the host boundary changes: native login refresh and admin authorization
// stay with apiClient; the embedded application never receives a bearer token.
const host: NativeHost = {
  sessionID: `sub2api-admin-${auth.user?.id || 0}`,
  async request(path, options = {}) {
    // Preserve read semantics so background polling is not audited as a write.
    const method = options.method || 'GET'
    const request = method === 'GET'
      ? apiClient.get<NativeReply>('/admin/intelligence/dispatch', { params: { path }, signal: options.signal })
      : apiClient.post<NativeReply>('/admin/intelligence/dispatch', { method, path, body: options.body }, { signal: options.signal })
    const { data } = await request
    if (data.status_code >= 400) {
      const detail = data.body.error
      throw Object.assign(new Error(typeof detail === 'string' ? detail : `HTTP ${data.status_code}`), { status: data.status_code })
    }
    return data.body
  }
}
hostWindow.sub2CandyHost = host
onBeforeUnmount(() => {
  if (hostWindow.sub2CandyHost === host) delete hostWindow.sub2CandyHost
})
</script>
