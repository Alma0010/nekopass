import { onUnmounted, ref, watch, type Ref } from 'vue'
import { ElMessage, ElMessageBox } from 'element-plus'
import { copyText } from './clipboard'

export function useCards() {
 const query = matchMedia('(max-width: 760px)')
 const cards = ref(query.matches)
 const resize = () => { cards.value = query.matches }
 query.addEventListener('change', resize)
 onUnmounted(() => query.removeEventListener('change', resize))
 return cards
}

// Only persist filters within this tab, scoped to the signed-in user.
export function rememberFilters(key: string, fields: Ref<any>[]) {
 try {
  const values = JSON.parse(sessionStorage.getItem(key) || '[]')
  fields.forEach((field,i) => {
   const value = values?.[i]
   if (Array.isArray(field.value) ? Array.isArray(value) && value.every(x => typeof x === 'string') :
       typeof value === typeof field.value) field.value = value
  })
 } catch { /* Storage may be unavailable. */ }
 watch(fields, values => {
  try { sessionStorage.setItem(key, JSON.stringify(values)) } catch { /* Optional preference */ }
 })
}

export function guardEditor(open: Ref<boolean>, snapshot: () => unknown) {
 let original = ''
 const markSaved = () => { original = JSON.stringify(snapshot()) }
 watch(open, value => { if (value) markSaved() }, { flush: 'post' })
 const close = async () => {
  if (JSON.stringify(snapshot()) !== original) {
   try {
    await ElMessageBox.confirm('尚有未保存的修改，确定放弃吗？','放弃修改', {
     confirmButtonText:'放弃修改', cancelButtonText:'继续编辑', type:'warning'
    })
   } catch { return }
  }
  open.value = false
 }
 return Object.assign(close, { markSaved })
}

export async function copyValue(value:string) {
 try { await copyText(value); ElMessage.success('已复制') }
 catch { ElMessage.error('复制失败，请手动复制') }
}

export type Shortcut = { label:string; hint:string; keywords?:string; run?:()=>void; href?:string }
const sources = new Set<() => Shortcut[]>()
export function useShortcuts(source: () => Shortcut[]) {
 sources.add(source)
 onUnmounted(() => sources.delete(source))
}
export function currentShortcuts() {
 return [...sources].flatMap(source => source())
}


export function openRequested<T extends {id:number}>(items:T[], edit:(item:T)=>void) {
 const url = new URL(location.href)
 if (!url.searchParams.has('edit')) return
 const id = Number(url.searchParams.get('edit'))
 url.searchParams.delete('edit')
 history.replaceState(history.state, '', url)
 const row = items.find(item => item.id === id)
 if (row) edit(row)
 else ElMessage.warning('记录已不存在或无权访问')
}
