// Save-state behavior in an owned simulator only.
const {chromium}=require(process.env.CNCDECK_PLAYWRIGHT_MODULE||'playwright');
const fs=require('node:fs'),os=require('node:os'),path=require('node:path'),assert=require('node:assert/strict'),{spawn}=require('node:child_process');
async function main(){
 const root=path.resolve(__dirname,'..'),dir=fs.mkdtempSync(path.join(os.tmpdir(),'cncdeck-save-')),env={...process.env};for(const k of ['CNCDECK_API_TOKEN','CARVERA_API_TOKEN','CNCDECK_DATA_DIR'])delete env[k];
 const proc=spawn(path.join(root,'bin/cncdeck'),['serve','--listen','127.0.0.1:0','--db',path.join(dir,'state.db')],{cwd:dir,env,stdio:['ignore','ignore','pipe']});let browser;
 try{
  const base=await new Promise((resolve,reject)=>{let output='';const timer=setTimeout(()=>reject(Error('Simulator startup timed out')),15000);proc.stderr.on('data',b=>{output+=b;const m=output.match(/http:\/\/127\.0\.0\.1:\d+/);if(m){clearTimeout(timer);resolve(m[0])}});proc.once('error',reject)});
  browser=await chromium.launch(process.env.CNCDECK_TEST_BROWSER?{executablePath:process.env.CNCDECK_TEST_BROWSER}:{});const page=await browser.newPage({viewport:{width:1720,height:1400}}),errors=[],saves=[];page.on('pageerror',e=>errors.push(String(e)));page.on('request',r=>{if(r.method()==='PUT'&&r.url()===base+'/workspace')saves.push(r.postData())});
  const get=async(path='/workspace')=>await(await page.request.get(base+path)).json();
  const clean=async()=>page.waitForFunction(()=>document.querySelector('#ws-save').disabled&&!document.querySelector('#ws-revision').textContent.includes('Unsaved'));
  const dirty=async()=>page.waitForFunction(()=>!document.querySelector('#ws-save').disabled&&document.querySelector('#ws-revision').textContent.includes('Unsaved'));
  await page.goto(base+'/#workspace');await page.locator('.ws-canvas canvas').waitFor();await clean();assert.equal((await get()).revision,0);
  await page.locator('[data-jaw-anchor]').selectOption('M6-X073-Y171');await dirty();
  await page.route(base+'/workspace',async route=>{if(route.request().method()==='PUT')await route.fulfill({status:500,json:{error:'Test save failure'}});else await route.continue()});
  await page.locator('#ws-save').click();await page.waitForFunction(()=>document.querySelector('.ws-error').textContent.includes('Test save failure'));await dirty();assert.equal((await get()).revision,0);await page.unroute(base+'/workspace');
  await page.locator('#ws-save').click();await clean();const saved=await get();assert.equal(saved.revision,1);assert.equal((await get('/workspace/history')).length,1);
  const count=saves.length;await page.locator('#ws-save').evaluate(b=>{b.click();b.click()});assert.equal(saves.length,count);
  for(let i=0;i<2;i++){const r=await page.request.put(base+'/workspace',{data:{...saved,updated_at:'2030-01-01T00:00:00Z'}});assert.equal(r.status(),200);assert.deepEqual(await r.json(),saved)}assert.equal((await get('/workspace/history')).length,1);
  await page.locator('[data-step=stock]').click();await page.getByText('Material & manual placement',{exact:true}).click();const material=page.locator('#ws-material'),original=await material.inputValue();await material.fill('Changed material');await material.blur();await dirty();await material.fill(original);await material.blur();await clean();assert.equal((await get()).revision,1);
  await page.locator('[data-step=check]').click();assert(await page.locator('#ws-next').isDisabled());await page.getByText('Work origin & support plane',{exact:true}).click();const z=page.locator('[data-path="work_origin.position.2"]');await z.fill(String(saved.work_origin.position[2]+5));await z.blur();await dirty();assert(!(await page.locator('#ws-next').isDisabled()));await page.locator('#ws-next').click();await clean();assert(await page.locator('#ws-next').isDisabled());assert.equal((await get()).revision,2);assert.equal((await get('/workspace/history')).length,2);
  assert.equal((await page.request.put(base+'/workspace',{data:saved})).status(),409);
  await page.reload();await page.locator('.ws-canvas canvas').waitFor();await clean();assert.equal((await get()).revision,2);assert.deepEqual(errors,[]);
  console.log('Save browser checks passed: initially disabled, real edits enable save, failure/retry, edit reversal, both save buttons, repeated API saves preserve revision/timestamp/history, stale conflict, reload.');
 }finally{await browser?.close();proc.kill('SIGTERM');await new Promise(resolve=>{if(proc.exitCode!==null)return resolve();proc.once('exit',resolve)});fs.rmSync(dir,{recursive:true,force:true})}
}
main().catch(e=>{console.error(e);process.exitCode=1});
