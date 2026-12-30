import type {RuleNode,RuleEgressGroup} from './api'
export type EgressOption={value:string;name:string;kind:'node'|'group'|'direct';hint?:string}
export const egressValue=(node=0,group=0)=>group?`group:${group}`:`node:${node}`
export function splitEgress(value:string){const [kind,id]=value.split(':');return {egress_node_id:kind==='node'?Number(id)||0:0,egress_group_id:kind==='group'?Number(id)||0:0}}
export function egressChoices(nodes:RuleNode[],groups:RuleEgressGroup[],ingress:number,protocol:string,existing?:{node_id:number;egress_node_id?:number;egress_group_id?:number}):EgressOption[]{
 const entry=nodes.find(n=>n.id===ingress)
 const multiplier=(n:RuleNode)=>Math.round((Number(entry?.ingress_multiplier??1)+Number(n.egress_multiplier??0))*10000)/10000
 const available=nodes.filter(n=>n.id!==ingress&&n.tunnel_exit_enabled&&n.allowed_ingress_ids.includes(ingress)&&(!n.tunnel_protocol.endsWith('_udp')||protocol==='udp'))
 const ids=new Set(available.filter(n=>!n.maintenance).map(n=>n.id))
 return [
  ...(entry?.allow_direct?[{value:'node:0',name:'#0 不使用隧道，直接转发',kind:'direct' as const,hint:entry.ingress_multiplier!=null?`${Number(entry.ingress_multiplier)} 倍`:undefined}]:[]),
  ...available.filter(n=>!n.maintenance||existing?.node_id===ingress&&existing.egress_node_id===n.id).map(n=>({value:egressValue(n.id),name:n.name,kind:'node' as const,hint:n.egress_multiplier!=null?`${multiplier(n)} 倍`:undefined})),
  ...groups.filter(g=>g.node_ids.some(id=>ids.has(id))||existing?.node_id===ingress&&existing.egress_group_id===g.id).map(g=>{
   const peers=available.filter(n=>g.node_ids.includes(n.id)&&(!n.maintenance||existing?.node_id===ingress&&existing.egress_group_id===g.id))
   const rates=peers.map(multiplier),low=Math.min(...rates),high=Math.max(...rates)
   const hint=peers.length&&peers.every(n=>n.egress_multiplier!=null)?`${low===high?low:`${low}–${high}`} 倍（按实际出口）`:undefined
   return {value:egressValue(0,g.id),name:g.name,kind:'group' as const,hint}
  }),
 ]
}

export function commonEgressChoices(nodes:RuleNode[],groups:RuleEgressGroup[],ingresses:{id:number;allow_direct:boolean}[],protocol:string,existing?:Parameters<typeof egressChoices>[4]):EgressOption[]{
 if(!ingresses.length)return []
 const choices=ingresses.map(i=>egressChoices(nodes,groups,i.id,protocol,existing))
 // Only a fixed exit can be local. Exit pools still need a real peer per ingress.
 const result=nodes.flatMap(n=>{
  const value=egressValue(n.id)
  const remote=choices.map(c=>c.find(o=>o.value===value))
  const option=remote.find(o=>o!==undefined)
  if(!option || !ingresses.every((i,k)=>remote[k] || (i.id===n.id && i.allow_direct)))return []
  return [ingresses.some(i=>i.id===n.id)?{...option,hint:[option.hint,'本机直转，其他入口走隧道'].filter(Boolean).join(' · ')}:option]
 })
 result.push(...choices[0]!.filter(o=>o.kind==='group'&&choices.every(c=>c.some(v=>v.value===o.value))))
 if(ingresses.every(i=>i.allow_direct))result.unshift({value:'node:0',name:'#0 不使用隧道，直接转发',kind:'direct'})
 return result
}
