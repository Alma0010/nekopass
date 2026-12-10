<script setup lang="ts">
import { reactive, ref, watch } from 'vue'
import { ElMessage } from 'element-plus'
import { api } from './api'

type Config = {
  enabled: boolean; provider: string; record_name: string; zone_id: string; token: string
  ipv4: boolean; ipv6: boolean; interval_seconds: number; ttl: number
  ip_source: string; use_for_ingress: boolean; use_for_egress: boolean
}
type Member = {
  id: number; name: string; enabled: boolean; online: boolean; protocol_version: number
  ipv4: string; ipv6: string; synced_ipv4: string; synced_ipv6: string
}
type Result = { node_id: number; family: string; state: string; error?: string }
type Details = {
  group_name: string; minimum_protocol: number; config: Config; members: Member[]
  status: { state?: string; checked_unix?: number; results?: Result[] }
}
const props = defineProps<{ groupId: number }>()
const emit = defineEmits<{ close: [] }>()
const data = ref<Details | null>(null)
const busy = ref(false), loading = ref(false)
const form = reactive<Config>({
  enabled: false, provider: 'cloudflare', record_name: '', zone_id: '', token: '',
  ipv4: true, ipv6: false, interval_seconds: 300, ttl: 300, ip_source: 'api',
  use_for_ingress: false, use_for_egress: false,
})
const states: Record<string, string> = { disabled: '已关闭', pending: '等待同步', ok: '已同步', partial: '部分同步', error: '更新失败' }
let sequence = 0
async function refresh(id: number, initialize = false) {
  const result = await api<Details>(`admin/node-groups/${id}/ddns`)
  if (id !== props.groupId) return
  data.value = result
  if (initialize) Object.assign(form, result.config)
}
watch(() => props.groupId, async (id, _old, onCleanup) => {
  const current = ++sequence
  let timer: ReturnType<typeof setInterval> | undefined
  onCleanup(() => { if (timer) clearInterval(timer) })
  data.value = null
  if (!id) return
  loading.value = true
  try {
    await refresh(id, true)
    if (current === sequence) timer = setInterval(() => { void refresh(id).catch(() => {}) }, 5000)
  } catch (e) {
    if (current === sequence) ElMessage.error((e as Error).message)
  } finally {
    if (current === sequence) loading.value = false
  }
})
async function save() {
  busy.value = true
  try {
    await api(`admin/node-groups/${props.groupId}/ddns`, 'PUT', form)
    await refresh(props.groupId)
    ElMessage.success('节点组 DDNS 已保存')
  } catch (e) { ElMessage.error((e as Error).message) } finally { busy.value = false }
}
async function update() {
  busy.value = true
  try {
    await api(`admin/node-groups/${props.groupId}/ddns/run`, 'POST', {})
    await refresh(props.groupId)
    ElMessage.success('已安排检查')
  } catch (e) { ElMessage.error((e as Error).message) } finally { busy.value = false }
}
function nodeState(member: Member) {
  if (!member.enabled) return '已停用'
  if (!member.online) return '离线，保留原记录'
  if (data.value && member.protocol_version < data.value.minimum_protocol) return '需升级节点 Agent'
  const results = data.value?.status.results?.filter(r => r.node_id === member.id) || []
  if (!results.length) return '等待同步'
  const errors = results.filter(r => r.error).map(r => `${r.family}：${r.error}`)
  return errors.length ? errors.join('；') : '已同步'
}
</script>

<template>
 <el-dialog :model-value="groupId > 0" :title="`${data?.group_name || '节点组'} · DDNS`" width="780px" top="4vh" class="managed-form-dialog group-ddns-dialog" @update:model-value="emit('close')">
  <div v-loading="loading" class="layout-stack">
   <el-alert title="每个节点单独对应一条记录；IP 相同的节点共用记录。离线节点的记录会保留。" type="info" :closable="false" />
   <el-form v-if="data" label-position="top" @submit.prevent="save">
    <el-form-item label="启用节点组 DDNS"><el-switch v-model="form.enabled" /></el-form-item>
    <el-form-item label="记录域名"><el-input v-model="form.record_name" placeholder="nodes.example.com" /></el-form-item>
    <el-form-item label="Cloudflare API Token"><el-input v-model="form.token" type="password" show-password autocomplete="off" placeholder="对应区域的 DNS 编辑 Token" /></el-form-item>
    <el-form-item label="Zone ID"><el-input v-model="form.zone_id" placeholder="留空自动识别，需要 Zone 读取权限" /></el-form-item>
    <el-form-item label="IP 类型"><el-checkbox v-model="form.ipv4">IPv4 / A</el-checkbox><el-checkbox v-model="form.ipv6">IPv6 / AAAA</el-checkbox></el-form-item>
    <div class="form-grid">
     <el-form-item label="检查间隔 / 秒"><el-input-number v-model="form.interval_seconds" :min="60" :max="86400" /></el-form-item>
     <el-form-item label="新记录 TTL / 秒"><el-input-number v-model="form.ttl" :min="1" :max="86400" /><span class="field-tip">1 为自动；其余为 60–86400。已有记录的 TTL 不变。</span></el-form-item>
    </div>
    <p class="field-tip">节点通过公网 API 获取 IP，仅管理 DNS 记录，不修改节点公网地址。停用或移出节点不会自动删除解析记录。</p>
   </el-form>
   <div v-if="data" class="status-heading">
    <strong>同步状态：{{states[data.status.state || 'disabled'] || '等待同步'}}</strong>
    <el-button :loading="busy" :disabled="!data.config.enabled" @click="update">立即检查</el-button>
   </div>
   <el-table v-if="data" :data="data.members" class="resource-table" empty-text="此节点组暂无成员">
    <el-table-column prop="name" label="节点" min-width="130" />
    <el-table-column label="已同步 IP" min-width="160"><template #default="{row}"><span>{{[row.synced_ipv4,row.synced_ipv6].filter(Boolean).join(' / ') || '—'}}</span></template></el-table-column>
    <el-table-column label="状态" min-width="180"><template #default="{row}">{{nodeState(row)}}</template></el-table-column>
   </el-table>
  </div>
  <template #footer><el-button @click="emit('close')">关闭</el-button><el-button type="primary" :loading="busy" :disabled="!data" @click="save">保存</el-button></template>
 </el-dialog>
</template>

<style scoped>
.group-ddns-dialog { max-width: calc(100vw - 24px); }
.status-heading { display: flex; align-items: center; justify-content: space-between; gap: 12px; }
</style>
