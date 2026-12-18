<script setup lang="ts">
import {ref,onBeforeUnmount, onMounted} from 'vue'
import {Terminal} from '@xterm/xterm'
import {FitAddon} from '@xterm/addon-fit'
import '@xterm/xterm/css/xterm.css'

import {api} from './api'
const props=defineProps<{id:number}>()
const name=ref('节点 '+props.id),ready=ref(false),verified=ref(false)
async function prepare(){
 if(location.protocol!=='https:'){status.value='请通过 HTTPS 打开面板';return}
 try{
 const state=await api<{name:string,verified:boolean,reason:string}>(`admin/nodes/${props.id}/terminal/status`,'POST',{})
 if(!screen.value)return
 name.value=state.name
 document.title=state.name+' · WebSSH'
 if(state.reason){status.value=state.reason;return}
 ready.value=true
 verified.value=state.verified
 status.value='请验证面板管理员密码'
 if(verified.value)connect()
 }catch{status.value='无法检查节点授权，请确认管理员登录状态'}
}
const screen=ref<HTMLElement>()
const status=ref('正在检查节点授权…')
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
onMounted(()=>{window.addEventListener('pagehide',disconnect);void prepare()})
onBeforeUnmount(()=>{window.removeEventListener('pagehide',disconnect);disconnect()})
function connect(){
 if(socket||(!verified.value&&!password.value))return
 if(location.protocol!=='https:'){status.value='请通过 HTTPS 打开面板';return}
 const ws=new WebSocket('wss://'+location.host+'/api/v1/admin/nodes/'+props.id+'/terminal')
 socket=ws
 ws.binaryType='arraybuffer'
 status.value='正在连接…'
 connected.value=true
 ws.onclose=e=>{
 if(ws!==socket)return
 disconnect()
 if(e.code===4401){verified.value=false;status.value='请重新验证管理员密码';return}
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
 verified.value=true;status.value='已连接'
 t.write(new Uint8Array(e.data),()=>{pending-=e.data.byteLength})
 }
 }
}
</script>
<template>
 <main class="terminal-page">
 <div class="ssh-bar"><strong>root · {{ name }}</strong><span role="status">{{status}}</span>
 <el-button v-if="connected" type="danger" plain size="small" @click="disconnect">断开</el-button></div>
 <form v-if="ready&&!connected" class="ssh-login" @submit.prevent="connect">
 <p>使用此节点专用的 SSH 密钥登录 root。闲置 10 分钟或连接满 30 分钟将自动断开。</p>
 <p v-if="!verified">验证成功后，同一登录会话内 15 分钟免重复输入。</p>
 <el-input v-if="!verified" v-model="password" type="password" autocomplete="off" aria-label="面板管理员密码" placeholder="面板管理员密码" />
 <el-button native-type="submit" type="primary" :disabled="!verified&&!password">{{verified?'重新连接':'验证并连接'}}</el-button>
 </form>
 <div v-show="connected" ref="screen" class="ssh-screen"></div>
</main>
</template>
<style scoped>
.terminal-page{box-sizing:border-box;display:flex;flex-direction:column;height:100dvh;padding:12px}
.ssh-bar{display:flex;gap:12px;align-items:center;flex-wrap:wrap;margin-bottom:12px;overflow-wrap:anywhere}
.ssh-bar span,.ssh-login p{color:var(--el-text-color-secondary);font-size:13px}
.ssh-login{display:grid;gap:16px;margin:4vh auto;max-width:390px;line-height:1.7}
.ssh-screen{background:#11151b;padding:10px;border-radius:8px;flex:1;min-height:0;overflow:hidden}
</style>
