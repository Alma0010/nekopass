<script setup lang="ts">
import { computed, onUnmounted, watch } from 'vue'
import { pendingTicketCount } from './ticket-badge'
import type { Me } from './api'
const props = defineProps<{ me: Me | null; loading: boolean; error: string; active: string; admin?: boolean; pendingTickets?: number }>()
const allowed = computed(() => !!props.me && (!props.admin || props.me.is_admin))
watch(() => props.pendingTickets, value => { if (value !== undefined) pendingTicketCount.value = value }, { immediate: true })
onUnmounted(() => { if (props.pendingTickets !== undefined) pendingTicketCount.value = 0 })
</script>
<template>
 <div class="page-content" tabindex="-1" :aria-busy="loading">
  <el-alert v-if="error && allowed" class="page-load-alert" :title="error" type="error" :closable="false" />
  <div v-if="loading" class="page-content-loading surface" role="status" aria-live="polite"><el-skeleton animated>
   <template #template>
    <div class="loading-title"><el-skeleton-item variant="h1"/><el-skeleton-item variant="button"/></div>
    <el-skeleton-item v-for="i in 4" :key="i" variant="text"/>
   </template>
  </el-skeleton><p>正在加载…</p></div>
  <div v-else-if="!allowed" class="page-load-error surface"><h2>暂时无法加载页面</h2><p>{{ error || '当前账号无法访问此页面' }}</p><a href="/login">返回登录页</a></div>
  <slot v-else />
 </div>
</template>
