// Orientation before mounting and visible jaw identities, using an owned simulator.
const {chromium}=require(process.env.CNCDECK_PLAYWRIGHT_MODULE||'playwright');
const fs=require('node:fs'), os=require('node:os'), path=require('node:path');
const assert=require('node:assert/strict'), {spawn}=require('node:child_process');

async function main(){
  const root=path.resolve(__dirname,'..'), dir=fs.mkdtempSync(path.join(os.tmpdir(),'cncdeck-orientation-'));
  const env={...process.env};
  for(const key of ['CNCDECK_API_TOKEN','CARVERA_API_TOKEN','CNCDECK_DATA_DIR'])delete env[key];
  const proc=spawn(path.join(root,'bin/cncdeck'),['serve','--listen','127.0.0.1:0','--db',path.join(dir,'state.db')],{cwd:dir,env,stdio:['ignore','ignore','pipe']});
  let browser;
  try{
    const base=await new Promise((resolve,reject)=>{
      let output=''; const timer=setTimeout(()=>reject(Error('Simulator startup timed out')),15000);
      proc.stderr.on('data',b=>{output+=b;const m=output.match(/http:\/\/127\.0\.0\.1:\d+/);if(m){clearTimeout(timer);resolve(m[0])}});
      proc.once('error',reject);
    });
    browser=await chromium.launch(process.env.CNCDECK_TEST_BROWSER?{executablePath:process.env.CNCDECK_TEST_BROWSER}:{});
    const page=await browser.newPage({viewport:{width:1720,height:1400}}), errors=[];
    page.on('pageerror',e=>errors.push(String(e)));
    const get=async()=>await(await page.request.get(base+'/workspace')).json();
    const labels=page.locator('.ws-jaw-label');
    async function checkLabels(){
      assert.equal(await labels.count(),2);
      for(const [kind,name] of [['fixed','Fixed jaw'],['adjustable','Adjustable jaw']]){
        const label=page.locator(`.ws-jaw-label[data-jaw-kind="${kind}"]`);
        assert(await label.isVisible()); assert.equal(await label.innerText(),name);
        assert.equal(await label.getAttribute('data-vise-id'),'vise-1');
      }
      const colors=await labels.evaluateAll(nodes=>nodes.map(n=>getComputedStyle(n).borderColor));
      assert.notEqual(colors[0],colors[1]);
    }
    async function rotate(yaw){
      assert(await page.locator('[data-rotate-setup]').isEnabled());
      const response=page.waitForResponse(r=>r.url()===base+'/workspace/jaws/preview'&&r.request().postDataJSON()?.action==='rotate-setup');
      await page.locator('[data-rotate-setup]').click();
      const result=await(await response).json();
      await page.waitForFunction(()=>!document.querySelector('[data-rotate-setup]').disabled);
      assert.equal(result.setup.vises[0].jaws.fixed.pose.yaw_degrees,yaw);
      assert.equal(result.setup.vises[0].jaws.adjustable.pose.yaw_degrees,yaw);
      assert.equal(result.setup.stock.pose.yaw_degrees,yaw);
      assert.equal(result.setup.vises[0].jaws.fixed.mounted,false);
      assert.deepEqual(result.setup.vises[0].jaws.fixed.bolt_holes,['','']);
      // Compare the margins of the complete jaw footprint in plate coordinates.
      const corners=result.jaws.flatMap(j=>j.components.flatMap(({pose,min,max})=>{
        const r=pose.yaw_degrees*Math.PI/180;
        return [min[0],max[0]].flatMap(x=>[min[1],max[1]].map(y=>[
          pose.position[0]+x*Math.cos(r)-y*Math.sin(r),
          pose.position[1]+x*Math.sin(r)+y*Math.cos(r)
        ]));
      }));
      for(const axis of [0,1]){
        const coords=corners.map(p=>p[axis]);
        const left=Math.min(...coords), right=result.setup.plate.size[axis]-Math.max(...coords);
        assert(left>=0 && right>=0 && Math.abs(left-right)<1e-6,'jaw margins must be equal after rotation');
      }
      assert(await page.locator('#ws-next').isDisabled());
      await checkLabels(); return result.setup;
    }
    async function save(){
      await page.locator('#ws-save').click();
      await page.waitForFunction(()=>!document.querySelector('#ws-revision').textContent.includes('Unsaved'));
    }
    await page.goto(base+'/#workspace'); await page.locator('.ws-canvas canvas').waitFor();
    await checkLabels();
    assert.equal(await page.locator('[data-jaw-anchor]').inputValue(),'');
    const original=await get();
    await rotate(90);
    assert.deepEqual(await get(),original,'rotation preview saved without a save action');
    await save(); const saved=await get();
    await page.reload(); await page.locator('.ws-canvas canvas').waitFor();
    assert.deepEqual(await get(),saved); await checkLabels();
    for(const yaw of [180,270,0,90])await rotate(yaw);
    const mountedResponse=page.waitForResponse(r=>r.url()===base+'/workspace/jaws/preview'&&r.request().postDataJSON()?.action==='mount');
    await page.locator('[data-jaw-anchor]').selectOption('M6-X073-Y051');
    const mounted=await(await mountedResponse).json();
    await page.waitForFunction(()=>!document.querySelector('#ws-next').disabled);
    assert.equal(mounted.setup.vises[0].jaws.fixed.pose.yaw_degrees,90);
    assert.deepEqual(mounted.setup.vises[0].jaws.fixed.bolt_holes,['M6-X073-Y051','M6-X073-Y171']);
    assert(mounted.jaws.find(j=>j.kind==='fixed').valid);
    await save(); await checkLabels();
    const perspective=await labels.evaluateAll(nodes=>nodes.map(n=>[n.style.left,n.style.top]));
    await page.locator('[data-view="top"]').click(); await checkLabels();
    const top=await labels.evaluateAll(nodes=>nodes.map(n=>[n.style.left,n.style.top]));
    assert.notDeepEqual(top,perspective,'labels did not follow the camera');
    await page.screenshot({path:'/tmp/cncdeck-jaw-orientation-top.png',fullPage:true});
    await page.locator('[data-view="perspective"]').click();
    await page.screenshot({path:'/tmp/cncdeck-jaw-orientation-perspective.png',fullPage:true});
    await page.setViewportSize({width:390,height:900}); await checkLabels();
    assert(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth+1));
    assert.deepEqual(errors,[]);
    console.log('Jaw orientation browser checks passed: all four orientations before mounting, no auto-mount/save, save/reload, hole selection retains orientation, labeled jaws in perspective/top/mobile.');
  }finally{
    await browser?.close(); proc.kill('SIGTERM');
    await new Promise(resolve=>{if(proc.exitCode!==null)return resolve();proc.once('exit',resolve)});
    fs.rmSync(dir,{recursive:true,force:true});
  }
}
main().catch(e=>{console.error(e);process.exitCode=1});
