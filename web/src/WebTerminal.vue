<script setup lang="ts">
import {ref,onBeforeUnmount, onMounted} from 'vue'
import {Terminal} from '@xterm/xterm'
import {FitAddon} from '@xterm/addon-fit'
import '@xterm/xterm/css/xterm.css'

const props=defineProps<{id:number,name:string}>()
const screen=ref<HTMLElement>()
const status=ref('请验证面板管理员密码')
const password=ref('')
const connected=ref(false)
let socket:WebSocket|undefined
let term:Terminal|undefined
let observer:ResizeObserver|undefined
let heartbeat:number|undefined
function disconnect(){
 const old=socket
 socket=undefined
 old?.close()
 window.clearInterval(heartbeat)
 observer?.disconnect()
 term?.dispose()
 term=undefined
 connected.value=false
 password.value=''
 status.value='连接已关闭'
}
onMounted(()=>window.addEventListener('pagehide',disconnect))
onBeforeUnmount(()=>{window.removeEventListener('pagehide',disconnect);disconnect()})
function connect(){
 if(socket||!password.value)return
 if(location.protocol!=='https:'){status.value='请通过 HTTPS 打开面板';return}
 const ws=new WebSocket('wss://'+location.host+'/api/v1/admin/nodes/'+props.id+'/terminal')
 socket=ws
 ws.binaryType='arraybuffer'
 status.value='正在连接…'
 connected.value=true
 ws.onclose=e=>{
 if(ws!==socket)return
 disconnect()
 status.value=({4401:'管理员密码错误',4403:'主控未授权此节点',4404:'请检查 Agent 授权、SSH 公钥和主机指纹',4429:'终端已达上限'} as Record<number,string>)[e.code]??'连接已结束，请检查授权、HTTPS 和反向代理'
 }
 ws.onopen=()=>{
 if(ws!==socket||!screen.value){ws.close();return}
 ws.send(password.value)
 password.value=''
 const t=new Terminal({cursorBlink:true,scrollback:1500,fontSize:14,theme:{background:'#11151b'},allowProposedApi:false})
 term=t
 const fit=new FitAddon()
 t.loadAddon(fit)
 t.open(screen.value)
 // Never expose local clipboard or run links sent by the host.
 t.parser.registerOscHandler(52,()=>true)
 t.parser.registerOscHandler(8,()=>true)
 function send(bytes:Uint8Array<ArrayBuffer>){
 if(ws.readyState!==1)return
 if(ws.bufferedAmount>524288){disconnect();return}
 ws.send(bytes)
 }
 t.onData(data=>{
 const bytes=new TextEncoder().encode(data)
 for(let i=0;i<bytes.length;i+=16384){
 const part=bytes.subarray(i,i+16384),frame=new Uint8Array(part.length+1)
 frame.set(part,1);send(frame)
 }
 })
 t.onResize(({rows,cols})=>{const f=new Uint8Array(5),v=new DataView(f.buffer);f[0]=1;v.setUint16(1,Math.min(rows,300));v.setUint16(3,Math.min(cols,600));send(f)})
 observer=new ResizeObserver(()=>{if(screen.value?.clientWidth)fit.fit()})
 observer.observe(screen.value)
 fit.fit()
 t.focus()
 heartbeat=window.setInterval(()=>send(new Uint8Array([2])),20000)
 let pending=0
 ws.onmessage=e=>{
 if(ws!==socket)return
 pending+=e.data.byteLength
 if(pending>4194304){disconnect();return}
 status.value='已连接'
 t.write(new Uint8Array(e.data),()=>{pending-=e.data.byteLength})
 }
 }
}
</script>
<template>
 <div class="ssh-bar"><strong>root · {{ name }}</strong><span role="status">{{status}}</span>
 <el-button v-if="connected" type="danger" plain size="small" @click="disconnect">断开</el-button></div>
 <form v-if="!connected" class="ssh-login" @submit.prevent="connect">
 <p>使用此节点专用的 SSH 密钥登录 root。闲置 10 分钟或连接满 30 分钟将自动断开。</p>
 <el-input v-model="password" type="password" autocomplete="off" aria-label="面板管理员密码" placeholder="面板管理员密码" />
 <el-button native-type="submit" type="primary" :disabled="!password">验证并连接</el-button>
 </form>
 <div v-show="connected" ref="screen" class="ssh-screen"></div>
</template>
<style scoped>
.ssh-bar{display:flex;gap:12px;align-items:center;flex-wrap:wrap;margin-bottom:12px;overflow-wrap:anywhere}
.ssh-bar span,.ssh-login p{color:var(--el-text-color-secondary);font-size:13px}
.ssh-login{display:grid;gap:16px;margin:4vh auto;max-width:390px;line-height:1.7}
.ssh-screen{background:#11151b;padding:10px;border-radius:8px;height:60dvh;overflow:hidden}
</style>
