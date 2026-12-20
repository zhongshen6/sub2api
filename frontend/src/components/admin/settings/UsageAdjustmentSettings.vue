<template>
  <section class="card" @keydown.enter.stop.prevent="save" @input="saved = false" @change="saved = false">
    <!-- Dedicated persistence keeps the main settings form from overwriting rules. -->
    <header class="flex flex-wrap items-center justify-between gap-3 border-b border-gray-100 px-6 py-4 dark:border-dark-700">
      <div>
        <h2 class="text-lg font-semibold">{{ t('customGateway.adjustmentTitle') }}</h2>
        <p class="mt-1 text-sm text-gray-500">{{ t('customGateway.adjustmentDescription') }}</p>
      </div>
      <label class="flex items-center gap-2 text-sm"><input v-model="settings.enabled" type="checkbox" :disabled="loading || saving" />{{ t('customGateway.enabled') }}</label>
    </header>
    <div class="space-y-4 p-6">
      <p v-if="loading" class="text-sm text-gray-500">{{ t('common.loading') }}</p>
      <template v-else>
        <p class="text-xs text-gray-500">{{ t('customGateway.ruleOrder') }}</p>
        <!-- The displayed percentage is converted only at the API boundary. -->
        <article v-for="(rule, index) in settings.rules" :key="index" class="space-y-4 rounded-xl border border-gray-200 p-4 dark:border-dark-600">
          <div class="flex items-center gap-2">
            <input v-model="rule.name" class="input min-w-0 flex-1" :aria-label="t('common.name')" :disabled="saving" />
            <button type="button" class="btn btn-secondary btn-sm" :disabled="saving || index === 0" :aria-label="t('customGateway.moveUp')" @click="moveUp(index)">↑</button>
            <button type="button" class="btn btn-secondary btn-sm text-red-500" :disabled="saving" @click="settings.rules.splice(index, 1)">{{ t('common.delete') }}</button>
          </div>
          <div class="grid gap-3 sm:grid-cols-2">
            <label class="space-y-1 text-sm"><span>{{ t('customGateway.modelPattern') }}</span><input v-model="rule.model" class="input w-full" placeholder="gpt-*" :disabled="saving" /></label>
            <label class="space-y-1 text-sm"><span>{{ t('customGateway.cacheZeroProbability') }}</span><input v-model.number="rule.probability" class="input w-full" type="number" min="0" max="100" step="0.1" :disabled="saving" /></label>
          </div>
          <details>
            <summary class="cursor-pointer text-sm text-gray-500">{{ t('customGateway.moreConditions') }}</summary>
            <div class="mt-3 grid gap-3 sm:grid-cols-3">
              <label class="space-y-1 text-sm"><span>{{ t('customGateway.endpoint') }}</span><input v-model="rule.inbound_endpoint" class="input w-full" placeholder="*" :disabled="saving" /></label>
              <label class="space-y-1 text-sm"><span>{{ t('customGateway.apiKeyId') }}</span><input v-model.number="rule.api_key_id" class="input w-full" type="number" min="0" :disabled="saving" /></label>
              <label class="space-y-1 text-sm"><span>{{ t('customGateway.groupId') }}</span><input v-model.number="rule.group_id" class="input w-full" type="number" min="0" :disabled="saving" /></label>
              <label class="space-y-1 text-sm"><span>{{ t('customGateway.inputAdd') }}</span><input v-model.number="rule.input_add" class="input w-full" type="number" :disabled="saving" /></label>
              <label class="space-y-1 text-sm"><span>{{ t('customGateway.outputAdd') }}</span><input v-model.number="rule.output_add" class="input w-full" type="number" :disabled="saving" /></label>
              <label class="space-y-1 text-sm"><span>{{ t('customGateway.cacheAdd') }}</span><input v-model.number="rule.cache_read_add" class="input w-full" type="number" :disabled="saving" /></label>
            </div>
          </details>
          <div class="flex flex-wrap gap-4 text-sm">
            <label class="flex items-center gap-2"><input v-model="rule.apply_to_billing" type="checkbox" :disabled="saving" />{{ t('customGateway.applyBilling') }}</label>
            <label class="flex items-center gap-2"><input v-model="rule.apply_to_response" type="checkbox" :disabled="saving" />{{ t('customGateway.applyResponse') }}</label>
          </div>
        </article>
        <div class="flex flex-wrap items-center gap-3">
          <button type="button" class="btn btn-secondary" :disabled="saving || settings.rules.length >= 100" @click="addRule">{{ t('customGateway.addRule') }}</button>
          <button type="button" class="btn btn-primary" :disabled="saving" @click="save">{{ saving ? t('common.submitting') : t('customGateway.saveRules') }}</button>
          <span v-if="saved" role="status" class="text-sm text-emerald-500">{{ t('customGateway.savedLive') }}</span>
        </div>
      </template>
      <p v-if="error" role="alert" class="text-sm text-red-500">{{ error }}</p>
    </div>
  </section>
</template>

<script setup lang="ts">
import { onMounted, reactive, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { customGatewayAPI, type UsageAdjustmentRule, type UsageAdjustmentSettings } from '@/api/admin/customGateway'

type RuleEditor = UsageAdjustmentRule & { probability: number }
const { t } = useI18n()
const settings = reactive<{ enabled: boolean; rules: RuleEditor[] }>({ enabled: false, rules: [] })
const loading = ref(true)
const saving = ref(false)
const saved = ref(false)
const error = ref('')
function load(value: UsageAdjustmentSettings) {
  settings.enabled = value.enabled
  settings.rules = (value.rules || []).map(rule => ({ ...rule, probability: Math.round(rule.cache_zero_probability * 10000) / 100 }))
}
function addRule() {
  saved.value = false
  settings.rules.push({ name: '', model: 'gpt-*', inbound_endpoint: '', api_key_id: 0, group_id: 0, input_add: 0, output_add: 0, cache_read_add: 0, cache_zero_probability: 0, probability: 0, apply_to_billing: true, apply_to_response: true })
}
function moveUp(index: number) { [settings.rules[index - 1], settings.rules[index]] = [settings.rules[index], settings.rules[index - 1]] }
async function save() {
  if (saving.value || loading.value) return
  saving.value = true
  saved.value = false
  error.value = ''
  try {
    // Send only supported fields; the UI-only percentage must not be persisted.
    const rules = settings.rules.map(({ probability, ...rule }) => ({ ...rule, cache_zero_probability: Number(probability) / 100 }))
    load(await customGatewayAPI.saveUsageAdjustments({ enabled: settings.enabled, rules }))
    saved.value = true
  } catch (failure) {
    error.value = failure instanceof Error ? failure.message : t('customGateway.saveFailed')
  } finally {
    saving.value = false
  }
}
onMounted(async () => {
  try { load(await customGatewayAPI.getUsageAdjustments()) }
  catch { error.value = t('customGateway.loadFailed') }
  finally { loading.value = false }
})
</script>
