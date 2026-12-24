<script setup lang="ts">
import {computed,nextTick,onMounted,onUnmounted,ref,watch} from 'vue'
import {api} from './api'
import Icon from './Icon.vue'
import {currentShortcuts,type Shortcut} from './workspace'
const props=defineProps<{admin:boolean;links:{label:string;path:string}[]}>()
const open=ref(false), query=ref(''), index=ref(0)
const list=ref<HTMLElement>(), input=ref<HTMLInputElement>()
type Hit = {kind:'node'|'user'|'rule';id:number;owner?:number;name:string;detail?:string}
const remote=ref<Shortcut[]>([])
const status=ref('')
function shortcutFor(hit:Hit):Shortcut {
 const path=hit.kind==='node'?'/admin/nodes':hit.kind==='user'?'/admin/users':
  props.admin?`/admin/users/${hit.owner}/forward_rules`:'/forward_rules'
 const type={node:'节点',user:'用户',rule:'规则'}[hit.kind]
 return {label:hit.name,hint:[type,hit.detail].filter(Boolean).join(' · '),href:path+'?edit='+hit.id}
}
watch([open,query,()=>props.admin],([visible,text,admin],_,cleanup)=>{
 remote.value=[]
 status.value=''
 const q=text.trim()
 if(!visible||Array.from(q).length<2||(!admin&&location.pathname==='/forward_rules'))return
 const controller=new AbortController()
 status.value='正在搜索…'
 const timer=setTimeout(async()=>{
  try {
   const hits=await api<Hit[]>('search','POST',{query:q,admin},controller.signal)
   if(controller.signal.aborted)return
   remote.value=hits.map(shortcutFor).filter(item=>item.href?.split('?')[0]!==location.pathname)
   status.value=''
  } catch {
   if(!controller.signal.aborted)status.value='跨页搜索暂时不可用，仍可使用当前页操作'
  }
 },280)
 cleanup(()=>{clearTimeout(timer);controller.abort()})
})
const results=computed<Shortcut[]>(()=>{
 if(!open.value)return []
 const q=query.value.trim().toLowerCase()
 const pages=props.links.map(item=>({label:item.label,hint:'页面',href:item.path}))
 const local=[...pages,...currentShortcuts()].filter(item=>
  [item.label,item.hint,'keywords' in item ? item.keywords : ''].join(' ').toLowerCase().includes(q)
 ).slice(0,50)
 return [...local,...remote.value].slice(0,50)
})
watch(query,()=>{index.value=0;if(list.value)list.value.scrollTop=0})
const shortcut = /Mac|iPhone|iPad/.test(navigator.platform) ? '⌘ K' : 'Ctrl K'
function show(){
 if(document.querySelector('.el-overlay:not([style*="display: none"])'))return
 query.value=''
 index.value=0
 open.value=true
}
function key(e:KeyboardEvent){
 if((e.ctrlKey||e.metaKey)&&e.key.toLowerCase()==='k'){
  e.preventDefault()
  if(open.value)open.value=false
  else show()
 }
}
function move(step:number){
 const n=results.value.length
 if(!n)return
 index.value=(index.value+step+n)%n
 list.value?.children[index.value]?.scrollIntoView({block:'nearest'})
}
function choose(row?:Shortcut){
 if(!row)return
 open.value=false
 if(row.href)location.assign(row.href)
 else void nextTick(()=>row.run?.())
}
onMounted(()=>window.addEventListener('keydown',key))
onUnmounted(()=>window.removeEventListener('keydown',key))
</script>
<template>
 <button class="quick-trigger" aria-label="快捷搜索" @click="show"><Icon name="search"/><span>搜索</span><kbd>{{ shortcut }}</kbd></button>
 <el-dialog v-model="open" append-to-body width="530px" class="quick-dialog" top="12vh" title="快捷搜索" :show-close="false" @open-auto-focus="input?.focus()">
  <div class="quick-input"><Icon name="search"/><input ref="input" v-model="query" type="search" aria-label="快捷搜索内容" maxlength="100" :placeholder="admin?'搜索页面、节点、用户、规则':'搜索页面、规则或操作'"  role="combobox" aria-expanded="true" aria-controls="quick-results" :aria-activedescendant="results.length?'quick-'+index:undefined" @keydown.down.prevent="move(1)" @keydown.up.prevent="move(-1)" @keydown.enter.prevent="!$event.isComposing && choose(results[index])"/><kbd>Esc</kbd></div>
  <div ref="list" id="quick-results" role="listbox" class="quick-results">
   <button v-for="(row,i) in results" :id="'quick-'+i" :key="i" role="option" :aria-selected="index===i" tabindex="-1" @mousemove="index=i" @click="choose(row)"><span>{{row.label}}</span><small>{{row.hint}}</small></button>
   </div>
  <div class="quick-foot" role="status">{{ status || (!results.length?'没有匹配的结果':query.trim().length<2?'输入至少两个字符可跨页搜索':'↑ ↓ 选择 · Enter 打开') }}
  </div>
 </el-dialog>
</template>
<style>
.quick-foot{color:var(--muted);font-size:12px;border-top:1px solid var(--border);padding-top:10px;margin-top:8px}
.quick-results button small{max-width:46%;overflow:hidden;text-overflow:ellipsis}
.quick-results button span{min-width:0}

.quick-trigger,.quick-input,.quick-results button{display:flex;align-items:center;gap:8px;color:inherit;background:transparent;border:none;font:inherit}
.quick-trigger{height:32px;border:1px solid var(--border);border-radius:8px;padding:0 10px;font-size:13px}
.quick-trigger:hover,.quick-results button[aria-selected=true]{background:var(--el-fill-color)}
.quick-trigger kbd,.quick-input kbd,.quick-results small{color:var(--muted);font-size:12px;white-space:nowrap}
.quick-dialog .el-dialog__header{position:absolute;clip-path:inset(50%)}
.quick-input{padding:4px 8px 14px;border-bottom:1px solid var(--border)}
.quick-input input{min-width:0;flex:1;font-size:16px;color:inherit;background:transparent;outline:none;border:0}
.quick-results{max-height:50dvh;overflow:auto;padding-top:8px}
.quick-results button{justify-content:space-between;width:100%;padding:12px;border-radius:7px;text-align:left}
.quick-results button span{overflow-wrap:anywhere}
@media(max-width:900px){.quick-trigger span,.quick-trigger kbd{display:none}.quick-trigger{border:none;padding:6px}}
</style>