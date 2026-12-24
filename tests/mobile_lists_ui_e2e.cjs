// Build web first. All API responses are local fixtures.
const assert = require('node:assert/strict');
const fs = require('node:fs');
const http = require('node:http');
const path = require('node:path');
const {chromium} = require('playwright');

const root = path.resolve(__dirname, '../web/dist');
const server = http.createServer((req, res) => {
  const pathname = new URL(req.url, 'http://localhost').pathname;
  const file = path.resolve(root, pathname.includes('.') ? '.' + pathname : 'pages/'+pathname.slice(1).replaceAll('/','_')+'.html');
  if (!file.startsWith(root + path.sep) || !fs.existsSync(file)) {
    res.writeHead(404).end();
    return;
  }
  const types = {'.html': 'text/html; charset=utf-8', '.js': 'text/javascript', '.css': 'text/css', '.svg':'image/svg+xml'};
  res.setHeader('Content-Type', types[path.extname(file)] || 'application/octet-stream');
  fs.createReadStream(file).pipe(res);
});

(async () => {
  await new Promise(resolve => server.listen(0, '127.0.0.1', resolve));
  const browser = await chromium.launch({headless: true, executablePath: process.env.NEKOPASS_BROWSER});
  try {
    const page = await browser.newPage();
    const writes = [];
    const errors = [];
    page.on('pageerror', error => errors.push(error.message));

    const out=path.resolve(process.env.NEKOPASS_E2E_ARTIFACT_DIR||'.local')
    fs.mkdirSync(out,{recursive:true})
    const now='2026-10-01T01:30:00Z'
    const account={id:1,username:'fixture@example.test',is_admin:true}
    const plan={id:4,name:'旗舰套餐',enabled:true,prices:{monthly:1000},node_group_ids:[],quota_bytes:107374182400,speed_mbps:100,max_rules:10,user_count:2}
    const ticket={id:3,username:account.username,title:'测试工单 · '+ 'abc'.repeat(16),priority:'high',status:'waiting_staff',updated_at:now}
    const order={id:2,username:account.username,order_no:'TEST2026'+'123456789'.repeat(3),kind:'recharge',status:'pending',can_pay:true,amount_cents:12800,created_at:now}
    const gateway={id:1,name:'在线支付',interface:'epay',sort_order:1,enabled:true,config:{}}
    await page.route('**/api/v1/**',route=>{
      const key=new URL(route.request().url()).pathname.slice(8)
      if(route.request().method()!=='GET') writes.push(key)
      const item=key.endsWith('tickets')?ticket:key.endsWith('orders')?order:gateway
      const data={me:account,site:{site_name:'Nekopass'},'admin/plans':[plan],'admin/node-groups':[],'admin/payment-interfaces':[{id:'epay',name:'易支付',fields:[]}],
        'admin/settings':{settings:{site_name:'Nekopass',captcha_mode:'image',agent_port:19443,agent_transport:'plain',smtp:{},telegram:{}}}}
      return route.fulfill({json:data[key]||{items:[item],total:900}})
    })
    page.setDefaultTimeout(6000)
    for(const route of ['admin/plans','admin/payment_gateways','admin/orders','orders','admin/tickets','tickets','admin/settings']){
      await page.setViewportSize({width:390,height:844})
      await page.goto('http://127.0.0.1:'+server.address().port+'/'+route)
      const settings=route==='admin/settings'
      const cards=page.locator('.list-cards article')
      await (settings?page.locator('.settings-panel'):cards.first()).waitFor()
      await page.screenshot({path:path.join(out,route.replace('/','-')+'-mobile.png'),animations:'disabled'})
      await page.setViewportSize({width:320,height:740})
      await page.waitForTimeout(180)
      assert(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth),route+' overflow')
      if(settings){
        for(const tab of await page.getByRole('tab').all()){
          await tab.click()
          assert(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth),'settings overflow')
        }
      }else{
        if(route.endsWith('plans'))assert(await cards.getByRole('button',{name:'删除'}).isDisabled())
        if(route==='orders')await cards.getByRole('button',{name:'继续支付'}).waitFor()
        if(route.endsWith('plans')||route.endsWith('gateways')){
          await cards.getByRole('button',{name:'编辑'}).click()
          const dialog=page.getByRole('dialog')
          await dialog.getByRole('textbox').first().fill('测试改名')
          await dialog.getByRole('button',{name:'取消'}).click()
          await page.getByRole('button',{name:'放弃修改'}).click()
          await dialog.first().waitFor({state:'hidden'})
        }
        await page.setViewportSize({width:1280,height:900})
        await page.locator('.el-table__body-wrapper tbody tr').first().waitFor()
        assert.equal(await cards.count(),0)
      }
      console.log('PASS',route)
    }
    assert.deepEqual(errors,[])
    assert.deepEqual(writes,[])
  }finally{await browser.close();server.close()}
})().catch(e=>{console.error(e);process.exitCode=1})
