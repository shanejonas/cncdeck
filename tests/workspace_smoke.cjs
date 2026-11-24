// Real browser checks against an owned simulator. No hardware URL is accepted.
const {chromium}=require(process.env.CNCDECK_PLAYWRIGHT_MODULE||process.env.CARVERA_PLAYWRIGHT_MODULE||'playwright');
const fs=require('node:fs'),os=require('node:os'),path=require('node:path');
const {spawn}=require('node:child_process');
const assert=require('node:assert/strict');

async function main(){
  const root=path.resolve(__dirname,'..'),dir=fs.mkdtempSync(path.join(os.tmpdir(),'cncdeck-workspace-test-'));
  const env={...process.env,CNCDECK_API_TOKEN:'workspace-browser-test'};
  delete env.CARVERA_API_TOKEN;delete env.CNCDECK_DATA_DIR;
  const proc=spawn(path.join(root,'bin/cncdeck'),['serve','--require-api-token','--listen','127.0.0.1:0','--db',path.join(dir,'state.db')],{cwd:dir,env,stdio:['ignore','ignore','pipe']});
  let browser;
  try{
    const base=await new Promise((resolve,reject)=>{let text='';const timer=setTimeout(()=>reject(Error('Daemon startup timed out')),15000);proc.stderr.on('data',b=>{text+=b;const m=text.match(/http:\/\/127\.0\.0\.1:\d+/);if(m){clearTimeout(timer);resolve(m[0])}});proc.on('error',reject)});
    const executablePath=process.env.CNCDECK_TEST_BROWSER||process.env.CARVERA_TEST_BROWSER;
    browser=await chromium.launch(executablePath?{executablePath}:{});
    const page=await browser.newPage({viewport:{width:1600,height:1100}}),errors=[],requests=[];
    page.on('pageerror',e=>errors.push(String(e)));page.on('console',m=>{if(m.type()==='error')errors.push(m.text())});page.on('request',r=>requests.push({method:r.method(),url:r.url()}));
    await page.goto(base+'/#workspace');await page.locator('#token').fill(env.CNCDECK_API_TOKEN);await page.locator('#login-form button[type="submit"]').click();await page.locator('.ws-canvas canvas').waitFor();
    assert.equal(await page.title(),'CNCdeck · Workspace');assert((await page.getByRole('link',{name:'CNCdeck home'}).textContent()).includes('CNCdeck'));
    await page.locator('[data-jaw-anchor]').selectOption('M6-X073-Y171');await page.waitForFunction(()=>document.querySelector('.ws-mount').classList.contains('valid'));
    await page.getByRole('button',{name:'Save setup',exact:true}).click();await page.waitForFunction(()=>document.querySelector('#ws-revision').textContent==='Revision 1');
    await page.locator('[data-step="stock"]').click();await page.locator('[data-path="stock.size.0"]').fill('124');await page.locator('[data-path="stock.size.0"]').blur();await page.waitForFunction(()=>document.querySelector('#ws-stock-size').textContent.startsWith('124.00'));
    await page.locator('.ws-record-tools>summary').click();await page.getByRole('button',{name:'Discard edits'}).click();await page.waitForFunction(()=>document.querySelector('#ws-stock-size').textContent.startsWith('120.00'));
    await page.locator('#ws-next').click();await page.locator('[data-candidate-adjustable]').waitFor();await page.locator('[data-candidate-adjustable]').click();await page.waitForFunction(()=>document.querySelector('#ws-revision').textContent.includes('Unsaved'));await page.locator('#ws-next').click();await page.locator('#ws-sim-clamp').click();await page.waitForFunction(()=>document.querySelector('.ws-review').textContent.includes('simulated'));
    const sideResponse=page.waitForResponse(r=>r.url()===base+'/workspace/plans'&&r.request().method()==='POST');await page.getByRole('button',{name:'Sides + top',exact:true}).click();const sidePlan=await(await sideResponse).json();await page.waitForFunction(()=>document.querySelector('#ws-simulate')&&!document.querySelector('[data-plan=rectangle]').disabled);assert.equal(sidePlan.simulation_allowed,true,JSON.stringify(sidePlan.problems));await page.locator('#ws-simulate').click();await page.waitForFunction(()=>document.querySelector('#ws-plan-result').textContent.includes('SIMULATED · completed'));
    await page.getByRole('button',{name:'Top plane',exact:true}).click();await page.locator('#ws-fault').selectOption('disconnect');await page.locator('#ws-simulate').click();await page.waitForFunction(()=>document.querySelector('#ws-plan-result').textContent.includes('SIMULATED · failed'));
    await page.locator('#ws-preflight-section>summary').click();await page.locator('#ws-program').fill('G21 G90 G54\nG0 X0 Y0 Z10\nG1 X40 Y20 Z-2 F200');await page.locator('#ws-preflight').click();await page.waitForFunction(()=>document.querySelector('#ws-preflight-result').textContent.includes('plate_bounds'));
    const stl='solid triangle\nfacet normal 0 0 1\nouter loop\nvertex 0 0 0\nvertex 20 0 0\nvertex 0 30 0\nendloop\nendfacet\nendsolid triangle\n';
    await page.locator('#ws-model-library>summary').click();await page.locator('#ws-import-file').setInputFiles({name:'triangle.stl',mimeType:'application/octet-stream',buffer:Buffer.from(stl)});await page.locator('[data-preview-model]').waitFor();await page.locator('[data-preview-model]').click();await page.waitForFunction(()=>document.querySelector('.ws-view-label').textContent.includes('UNREGISTERED'));
    await page.locator('#ws-fit').click();await page.getByRole('button',{name:'Top',exact:true}).click();assert.equal(await page.locator('.ws-canvas').getAttribute('data-view'),'top');
    await page.getByRole('link',{name:'Machine',exact:true}).click();await page.getByRole('link',{name:'Workspace',exact:true}).click();await page.locator('.ws-canvas canvas').waitFor();assert.equal(await page.locator('.ws-canvas canvas').count(),1);
    await page.setViewportSize({width:390,height:900});await page.waitForTimeout(100);const overflow=await page.evaluate(()=>({width:innerWidth,scroll:document.documentElement.scrollWidth,items:[...document.querySelectorAll('body *')].filter(e=>e.getBoundingClientRect().right>innerWidth+1).map(e=>({tag:e.tagName,id:e.id,cls:e.className,width:e.getBoundingClientRect().width,right:e.getBoundingClientRect().right})).slice(0,12)}));assert(overflow.scroll<=overflow.width+1,JSON.stringify(overflow));
    const unsafe=requests.filter(r=>r.method!=='GET'&&!r.url.includes('/workspace/'));
    // PUT /workspace is the local setup save, not a hardware operation.
    assert(unsafe.every(r=>r.method==='PUT'&&r.url===base+'/workspace'),JSON.stringify(unsafe));assert.deepEqual(errors,[]);
    console.log('Workspace browser checks passed: token auth, editor persistence, measurement/failure paths, preflight, local STL conversion/cache, view lifecycle and mobile layout.');
  }finally{await browser?.close();proc.kill('SIGTERM');await new Promise(resolve=>{if(proc.exitCode!==null)return resolve();proc.once('exit',resolve)});fs.rmSync(dir,{recursive:true,force:true})}
}
main().catch(e=>{console.error(e);process.exitCode=1});
