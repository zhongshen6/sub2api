<template>
  <span class="inline-flex min-w-0 items-center gap-1.5 text-xs">
    <Icon name="chat" size="sm" class="shrink-0" />
    <template v-if="editing">
      <input
        ref="input"
        v-model="draft"
        class="input h-8 w-48 max-w-full px-2 text-xs"
        :aria-label="t('customGateway.defaultPrompt')"
        :disabled="saving"
        maxlength="4096"
        @keydown.enter.stop.prevent="save"
        @keydown.esc.stop.prevent="editing = false"
      />
      <span class="text-gray-400">{{ t('customGateway.enterSave') }}</span>
    </template>
    <button
      v-else
      type="button"
      class="max-w-64 truncate rounded px-1 py-1 text-left hover:bg-gray-100 hover:text-primary-500 dark:hover:bg-dark-600"
      :disabled="disabled || loading"
      :title="t('customGateway.editPrompt')"
      @click="edit"
    >
      {{ t('customGateway.promptValue', { prompt }) }}
    </button>
    <span v-if="error" role="alert" class="text-red-500">{{ error }}</span>
  </span>
</template>

<script setup lang="ts">
import { nextTick, onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { Icon } from '@/components/icons'
import { customGatewayAPI } from '@/api/admin/customGateway'

defineProps<{ disabled?: boolean }>()
const emit = defineEmits<{ change: [prompt: string] }>()
const { t } = useI18n()
const prompt = ref('hi')
const draft = ref('')
const editing = ref(false)
const saving = ref(false)
const loading = ref(true)
const error = ref('')
const input = ref<HTMLInputElement>()

onMounted(async () => {
  try {
    prompt.value = await customGatewayAPI.getTestPrompt()
    emit('change', prompt.value)
  } catch {
    error.value = t('customGateway.loadFailed')
  } finally {
    loading.value = false
  }
})

async function edit() {
  draft.value = prompt.value
  error.value = ''
  editing.value = true
  await nextTick()
  input.value?.focus()
  input.value?.select()
}

async function save() {
  if (saving.value) return
  if (!draft.value.trim()) {
    error.value = t('customGateway.promptRequired')
    return
  }
  saving.value = true
  error.value = ''
  try {
    // Update the displayed and outgoing default only after durable save succeeds.
    prompt.value = await customGatewayAPI.saveTestPrompt(draft.value.trim())
    emit('change', prompt.value)
    editing.value = false
  } catch {
    error.value = t('customGateway.saveFailed')
  } finally {
    saving.value = false
  }
}
</script>
