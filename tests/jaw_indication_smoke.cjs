// This script runs physical-control UI actions only against the test-owned Go simulator.
const assert = require('node:assert/strict');
const {chromium} = require(process.env.CNCDECK_PLAYWRIGHT_MODULE || 'playwright');
(async () => {
  const base = process.argv[2];
  assert.match(base, /^http:\/\/127\.0\.0\.1:\d+$/);
  const machine = await (await fetch(base+'/status')).json();
  assert.match(machine.target, /^127\.0\.0\.1:\d+$/);
  assert.equal(machine.capability, 'fixed-jaw-indication');
  const browser = await chromium.launch({executablePath:process.env.CNCDECK_TEST_BROWSER});
  try {
    const page = await browser.newPage({viewport:{width:1280,height:720}}), errors=[];
    let dispatched=0;
    page.on('request',r=>{if(r.url()===base+'/workspace/jaws/indication/run')dispatched++});
    page.on('pageerror', e=>errors.push(e.message));
    await page.goto(base+'/#workspace');
    await page.getByRole('heading',{name:'Indicate',exact:true}).waitFor();
    assert.equal(await page.locator('#ws-review-find').count(),0);
    await page.getByRole('button',{name:'Record stock removed'}).click();
    await page.getByText('Select XYZ touch probe in Settings before live indication.').waitFor();
    const cleared=await (await fetch(base+'/workspace')).json();
    assert.equal(cleared.stock.removed_for_setup,true);
    assert.equal(cleared.stock.holding.seat_state,'needs-review');
    await page.getByRole('button',{name:'Open probe settings'}).click();
    await page.locator('#ws-probe-kind').selectOption('xyz');
    await page.locator('#ws-save').click();
    await page.getByRole('button',{name:'Set up fixed jaw'}).click();
    await page.getByRole('button',{name:'Continue to indication'}).click();
    const faceReview=page.getByRole('button',{name:'Review top and face search',exact:true});
    const dialog=page.getByRole('dialog',{name:'Top and face search',exact:true});
    // A delayed or failed review must be visible where the operator clicked.
    const endpoint=base+'/workspace/jaws/indication/review';
    let releaseReply;
    const pending=new Promise(resolve=>{releaseReply=resolve});
    await page.route(endpoint,async route=>{
      await pending;
      await route.fulfill({status:503,contentType:'application/json',body:JSON.stringify({error:'Machine connection unavailable'})});
    });
    await faceReview.click();
    await dialog.getByRole('status').filter({hasText:'Reading the mill position and checking the setup…'}).waitFor();
    releaseReply();
    await dialog.getByRole('alert').filter({hasText:'Machine connection unavailable'}).waitFor();
    assert.equal(await dialog.locator('#ws-run-sweep').count(),0);
    await page.keyboard.press('Escape');
    await dialog.waitFor({state:'hidden'});
    await page.unroute(endpoint);
    await faceReview.click();
    await page.getByText('Position above the center of the fixed insert before finding the face.').waitFor();
    assert.equal(await page.locator('#ws-run-sweep').count(),0);
    await dialog.getByRole('button',{name:'Close',exact:true}).click();
    assert.equal(dispatched,0);
    await page.getByText('Manually staged sweep',{exact:true}).click();
    await page.locator('#ws-release-jog').click();
    await page.locator('#ws-reconnect-jog').click();
    await page.locator('#ws-review-overhead').click();
    const run=page.locator('#ws-run-sweep');
    await run.waitFor();
    assert(await run.isDisabled());
    assert.deepEqual((await (await fetch(base+'/status')).json()).report.machine_position.slice(0,3),[-2,-2,-3]);
    await page.locator('#ws-confirm-sweep').check();
    const overhead=page.waitForResponse(r=>r.url()===base+'/workspace/jaws/indication/run');
    await run.click();
    const move=await (await overhead).json();
    assert.equal(move.state,'unknown',JSON.stringify(move));
    assert.match(move.error,/connection lost/);
    assert.equal(move.kind,'jaw-position');
    const overheadDialog=page.getByRole('dialog',{name:'Overhead approach'});
    await overheadDialog.getByRole('alert').filter({hasText:'connection lost'}).waitFor();
    await overheadDialog.getByRole('button',{name:'Close',exact:true}).click();
    const deadline=Date.now()+8000;
    for(;;){
      const s=await(await fetch(base+'/status')).json();
      if(s.generation>move.result.plan.generation && s.connected && !s.stale && s.report?.state==='Idle' && Math.abs(s.report.machine_position[0]+169.765)<0.001)break;
      assert(Date.now()<deadline,JSON.stringify(s));
      await new Promise(resolve=>setTimeout(resolve,100));
    }
    await page.getByText('The mill reports the overhead XYZ for this insert.').waitFor();
    assert.equal(await faceReview.evaluate(b=>b.classList.contains('secondary')),false);
    await page.reload();
    const recovered=page.waitForResponse(r=>r.url().includes('/workspace/jaws/indication/position?'));
    await page.locator('#ws-steps [data-step="indicate"]').click();
    const position=await(await recovered).json();
    assert.equal(position.at_overhead,true,JSON.stringify(position));
    assert.equal(position.id,undefined);
    await page.getByText('The mill reports the overhead XYZ for this insert.').waitFor();
    assert.equal(await faceReview.evaluate(b=>getComputedStyle(b).backgroundColor),'rgb(255, 138, 54)');
    assert.equal(await page.locator('#ws-next').evaluate(b=>getComputedStyle(b).backgroundColor),'rgba(0, 0, 0, 0)');
    for(const viewport of [{width:1280,height:720},{width:390,height:667}]){
      await page.setViewportSize(viewport);
      await faceReview.click();
      await run.waitFor();
      assert(await run.isDisabled());
      assert(await dialog.evaluate(d=>d.matches(':modal') && d.contains(document.activeElement)));
      for(const selector of ['#ws-review-title','#ws-confirm-sweep','#ws-run-sweep']){
        const box=await dialog.locator(selector).boundingBox();
        assert(box && box.y>=0 && box.y+box.height<=viewport.height,selector+' off screen at '+JSON.stringify(viewport));
      }
      if(viewport.width===1280){
        await dialog.getByRole('button',{name:'Close',exact:true}).click();
        assert.equal(dispatched,1);
      }
    }
    await page.locator('#ws-confirm-sweep').check();
    const reply=page.waitForResponse(r=>r.url()===base+'/workspace/jaws/indication/run');
    await run.click();
    await page.locator('#ws-sweep-status').filter({hasText:/Measured [1-4] of 5 face contacts|Five contacts measured/}).waitFor();
    const data=await (await reply).json();
    assert.equal(data.state,'completed',JSON.stringify(data));
    assert.equal(data.result.machine_trigger_centers_mm.length,5);
    assert.equal(data.result.top_contact_machine_mm[2],-15);
    assert.equal(data.result.measured_sweep_starts_mm.length,5);
    assert.equal((await (await fetch(base+'/status')).json()).report.machine_position[2],-3);
    async function checkCompletedIndication(){
      await page.getByRole('heading',{name:'Measured fixed jaw'}).waitFor();
      const next=page.locator('#ws-next');
      await page.waitForFunction(()=>!document.querySelector('#ws-next').disabled);
      assert.equal(await next.innerText(),'Continue to stock');
      assert.equal(await next.evaluate(b=>getComputedStyle(b).backgroundColor),'rgb(255, 138, 54)');
      for(const id of ['ws-review-overhead','ws-review-find']){
        assert(await page.locator('#'+id).evaluate(b=>b.classList.contains('secondary')&&!b.disabled));
      }
    }
    await checkCompletedIndication();
    await page.reload();
    await page.getByRole('heading',{name:'Stock',exact:true}).waitFor();
    assert.equal(await page.locator('#ws-steps [aria-current="step"]').getAttribute('data-step'),'stock');
    await page.locator('#ws-steps [data-step="indicate"]').click();
    await checkCompletedIndication();
    await page.getByRole('button',{name:'Continue to stock',exact:true}).click();
    await page.getByRole('heading',{name:'Stock',exact:true}).waitFor();
    await page.locator('[data-path="stock.size.1"]').fill('60');
    await page.getByRole('button',{name:'Place stock & continue',exact:true}).click();
    await page.locator('[data-candidate-adjustable]').waitFor();
    await page.reload();
    await page.getByRole('heading',{name:'Adjustable jaw',exact:true}).waitFor();
    await page.getByRole('button',{name:'Find mounting positions',exact:true}).click();
    await page.locator('[data-candidate-adjustable]').click();
    await page.getByRole('button',{name:'Check setup',exact:true}).click();
    await page.getByRole('heading',{name:'Check',exact:true}).waitFor();
    await page.reload();
    await page.getByRole('heading',{name:'Check',exact:true}).waitFor();
    assert.equal(await page.locator('#ws-sim-clamp').count(),0);
    assert.equal(await page.getByRole('heading',{name:'Simulate stock measurement'}).count(),0);
    await page.getByText('Live stock probing is unavailable in CNCdeck.',{exact:false}).waitFor();
    assert.equal(await page.getByText('Physical clamp record',{exact:false}).count(),0);
    const saved = await (await fetch(base+'/workspace')).json();
    const report = await fetch(base+'/workspace/jaws/clamp-report',{
      method:'POST',headers:{'Content-Type':'application/json'},
      body:JSON.stringify({revision:saved.revision,vise_id:'vise-1',action:'report-clamped',operator_reported:true})
    });
    assert.equal(report.status,200);
    await page.reload();
    await page.getByRole('button',{name:'Stock released'}).waitFor();
    const clamped=await (await fetch(base+'/workspace')).json();
    assert.equal(clamped.stock.holding.clamp_state,'operator-reported');
    await page.getByRole('button',{name:'Release for Community Controller'}).click();
    await page.getByText('The mill connection is released.',{exact:false}).waitFor();
    await page.reload();
    await page.getByRole('heading',{name:'Check',exact:true}).waitFor();
    await page.getByRole('button',{name:'Reconnect CNCdeck'}).click();
    await page.getByRole('button',{name:'Release for Community Controller'}).waitFor();
    assert.deepEqual(await (await fetch(base+'/workspace')).json(),clamped);
    const released = page.waitForResponse(r=>r.url()===base+'/workspace/jaws/clamp-report');
    await page.getByRole('button',{name:'Stock released'}).click();
    assert.notEqual((await (await released).json()).stock.holding.clamp_state,'operator-reported');
    await page.locator('[data-journey="fixture"]').click();
    await page.locator('[data-jaw-anchor]').selectOption('M6-X093-Y171');
    await page.getByRole('button',{name:'Continue to indication'}).click();
    await page.getByRole('heading',{name:'Previous fixed-jaw measurement'}).waitFor();
    await page.reload();
    await page.getByRole('heading',{name:'Previous fixed-jaw measurement'}).waitFor();
    assert.equal(dispatched,2);
    assert.deepEqual(errors,[]);
  } finally {await browser.close();}
})().catch(e=>{console.error(e);process.exitCode=1});
