import { apiClient } from '../client'

export interface UsageAdjustmentRule {
  name: string
  model: string
  inbound_endpoint: string
  api_key_id: number
  group_id: number
  input_add: number
  output_add: number
  cache_read_add: number
  cache_zero_probability: number
  apply_to_billing: boolean
  apply_to_response: boolean
}

export interface UsageAdjustmentSettings {
  enabled: boolean
  rules: UsageAdjustmentRule[]
}


export const customGatewayAPI = {
  async getTestPrompt(): Promise<string> {
    const { data } = await apiClient.get<{ prompt: string }>('/admin/settings/account-test-prompt')
    return data.prompt
  },
  async saveTestPrompt(prompt: string): Promise<string> {
    const { data } = await apiClient.put<{ prompt: string }>('/admin/settings/account-test-prompt', { prompt })
    return data.prompt
  },
  async getUsageAdjustments(): Promise<UsageAdjustmentSettings> {
    const { data } = await apiClient.get<UsageAdjustmentSettings>('/admin/settings/usage-adjustments')
    return data
  },
  async saveUsageAdjustments(value: UsageAdjustmentSettings): Promise<UsageAdjustmentSettings> {
    const { data } = await apiClient.put<UsageAdjustmentSettings>('/admin/settings/usage-adjustments', value)
    return data
  }
}
