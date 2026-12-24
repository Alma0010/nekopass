<script setup lang="ts" generic="T extends {id:number}">
defineProps<{rows:T[];empty:string}>()
</script>
<template>
 <div class="resource-cards list-cards">
  <article v-for="row in rows" :key="row.id">
   <header><strong><slot name="title" :row="row"/></strong><span><slot name="state" :row="row"/></span></header>
   <slot :row="row"/>
   <footer v-if="$slots.actions"><slot name="actions" :row="row"/></footer>
  </article>
  <el-empty v-if="!rows.length" :description="empty" :image-size="72"/>
 </div>
</template>
<style scoped>
.list-cards article { padding-bottom:12px; overflow-wrap:anywhere; min-width:0 }
.list-cards header {align-items:flex-start;gap:12px}
article :deep(.el-button.is-link) { white-space:normal; text-align:left; height:auto; min-height:24px; padding:0; line-height:1.5; overflow-wrap:anywhere }
footer { display:flex; gap:8px; padding-top:10px; border-top:1px solid var(--border) }
footer :deep(.el-button) { flex:1; margin:0; min-height:40px }
footer:empty {display:none}
</style>
