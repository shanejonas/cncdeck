// The Go test supplies a server connected to its own protocol simulator.
const assert = require('node:assert/strict');
const {chromium} = require(process.env.CNCDECK_PLAYWRIGHT_MODULE || 'playwright');

(async () => {
  const base = process.argv[2];
  assert.match(base, /^http:\/\/127\.0\.0\.1:\d+$/);
  const initial = await (await fetch(base+'/status')).json();
  assert.match(initial.target, /^127\.0\.0\.1:\d+$/);
  assert.equal(initial.capability,'machining');
  const browser = await chromium.launch({executablePath:process.env.CNCDECK_TEST_BROWSER});
  const page = await browser.newPage({viewport:{width:1280,height:850}});
  const errors = [];
  page.on('pageerror', error => errors.push(error.message));
  const button = name => page.getByRole('button',{name,exact:true});
  const confirm = () => button('Confirm').click();
  const upload = async (name, program, drop=false) => {
    if(drop){
      const data=await page.evaluateHandle(([name,program])=>{
        const dt=new DataTransfer();
        dt.items.add(new File([program],name,{type:'text/plain'}));
        return dt;
      },[name,program]);
      await page.locator('.job-file-pick').dispatchEvent('drop',{dataTransfer:data});
    }else{
      await page.locator('#job-program').setInputFiles({name,mimeType:'text/plain',buffer:Buffer.from(program)});
      await button('Refresh').click();
    }
    await page.locator('.job-file-pick').getByText(name,{exact:true}).waitFor();
    await button('Upload program').click();
    const row = page.getByRole('row').filter({hasText:name});
    const ready=row.getByRole('button',{name:'Review start'});
    await ready.or(page.locator('#error:visible')).first().waitFor();
    assert(await ready.isVisible(), await page.locator('#error').textContent());
    return row;
  };
  try {
    await page.goto(base+'/#workspace');
    await page.getByRole('heading',{name:'Locate stock',exact:true}).waitFor();
    assert.doesNotMatch(await page.locator('#content').innerText(),/simulat|physical clamp record/i);
    assert.equal(await page.locator('#ws-measurement-panel').count(),0);
    const firstReview=page.waitForResponse(r=>r.url().endsWith('/machining/stock/review'));
    await button('Probe stock').click();
    const defaultPlan=await (await firstReview).json();
    assert.equal(defaultPlan.y_buffer_mm,10);
    assert.equal(await page.locator('#ws-y-buffer').inputValue(),'10');
    await button('Run stock probe').waitFor();
    assert(await button('Run stock probe').isDisabled());
    await page.getByText('Raise straight up to machine Z -3.000 mm.',{exact:false}).waitFor();
    await page.getByText('Machine approach positions',{exact:true}).click();
    const stations=page.locator('#ws-review-body li');
    assert.equal(await stations.count(),4);
    assert.match(await stations.last().innerText(),/^Back \(\+Y\)/);
    const revise=async value=>{
      const response=page.waitForResponse(r=>r.url().endsWith('/machining/stock/review'));
      await page.locator('#ws-y-buffer').fill(value);
      await page.locator('#ws-y-buffer').press('Tab');
      return (await response).json();
    };
    const smaller=await revise('6');
    assert.equal(smaller.y_buffer_mm,6);
    assert.equal(smaller.stations[2][1]-defaultPlan.stations[2][1],4);
    assert.equal(defaultPlan.stations[3][1]-smaller.stations[3][1],4);
    assert.equal(smaller.stations[1][0],defaultPlan.stations[1][0]);
    await revise('10');
    assert.doesNotMatch(await page.locator('#ws-jaw-review').innerText(),/lid|cover/i);
    await page.locator('#ws-confirm-stock').check();
    await button('Run stock probe').click();
    await button('Set G54').waitFor();
    const color=locator=>locator.evaluate(b=>getComputedStyle(b).backgroundColor);
    assert.equal(await color(button('Set G54')),'rgb(255, 138, 54)');
    assert.notEqual(await color(button('Probe stock')),'rgb(255, 138, 54)');
    await page.getByText('Measured Y span · 149.890 mm',{exact:true}).waitFor();
    await page.getByText(/X span from fixed jaw/).waitFor();
    await page.reload();
    await button('Set G54').click();
    await page.getByRole('dialog').getByRole('button',{name:'Set G54',exact:true}).click();
    await page.getByRole('link',{name:'Continue to job'}).click();
    await page.locator('.job-setup').getByText(/Stock X .* Y 149.890 mm/).waitFor();
    const nav=page.getByRole('navigation',{name:'Primary navigation'});
    assert.deepEqual(await nav.getByRole('link').evaluateAll(links=>links.slice(0,5).map(link=>link.dataset.page)),['machine','pendant','files','simulate','workspace']);

    const good = 'G21 G90 G54\nT3 M6\nG0 Z10\nG0 X30 Y30\nS1000 M3\nG1 Z-0.1 F100\nG1 X35\nG0 Z10\nM5\nM30\n';
    const job = await upload('part.nc',good);
    await job.getByText(/T3/).waitFor();
    const downloadEvent=page.waitForEvent('download');
    await job.getByRole('button',{name:'Download part.nc',exact:true}).click();
    assert.equal((await downloadEvent).suggestedFilename(),'part.nc');
    const review=async (row,name) =>{
      await row.getByRole('button',{name:'Review start'}).click();
      const modal=page.getByRole('dialog',{name:'Start '+name+'?',exact:true});
      await modal.waitFor();
      return modal;
    };
    let modal=await review(job,'part.nc');
    await modal.getByRole('alert').filter({hasText:/close the lid/i}).waitFor();
    await modal.getByRole('button',{name:'Close',exact:true}).click();
    assert.equal((await page.request.post(base+'/test/close-cover')).status(),204);
    modal=await review(job,'part.nc');
    await modal.getByRole('alert').filter({hasText:'load and calibrate cutter'}).waitFor();
    await modal.getByRole('button',{name:'Close',exact:true}).click();
    await button('Prepare T3').click();
    const prepare=page.getByRole('dialog',{name:'Change tool',exact:true});
    assert.equal(await prepare.getByLabel('Tool',{exact:true}).inputValue(),'3');
    await prepare.getByRole('button',{name:'Change tool',exact:true}).click();
    await button('Cutter installed').click();
    await confirm();
    await page.waitForFunction(()=>document.querySelector('.job-setup').textContent.includes('TLO 34.230'));
    await button('Calibrate cutter').waitFor();

    const bad = await upload('bad.nc',good.replace('G1 Z-0.1 F100','G0 Z-1'),true);
    modal=await review(bad,'bad.nc');
    await modal.getByRole('alert').filter({hasText:'possible overlap with estimated stock'}).waitFor();
    assert.equal(await modal.getByRole('button',{name:'Start job',exact:true}).count(),0);
    await modal.getByRole('button',{name:'Close',exact:true}).click();
    modal=await review(job,'part.nc');
    await modal.getByText('T3 · TLO 34.230 mm',{exact:true}).waitFor();
    await modal.getByRole('button',{name:'Cancel',exact:true}).click();
    await modal.waitFor({state:'hidden'});
    modal=await review(job,'part.nc');
    await modal.getByRole('button',{name:'Start job',exact:true}).click();
    const current=page.locator('.job-active');
    await current.getByText('Running',{exact:true}).waitFor();
    const progress=current.getByRole('progressbar',{name:'Program progress'});
    await progress.waitFor();
    assert(Number(await progress.getAttribute('value'))<=100);
    await current.getByRole('button',{name:'Pause',exact:true}).click();
    await current.getByText('Paused',{exact:true}).waitFor();
    await current.getByRole('button',{name:'Resume',exact:true}).click();
    await confirm();
    const history=page.getByRole('table',{name:'Job history',exact:true});
    await history.getByRole('row').filter({hasText:'part.nc'}).getByText('Completed',{exact:true}).waitFor();
    assert.equal(await current.count(),0);

    const cancel=await upload('cancel.nc',good);
    modal=await review(cancel,'cancel.nc');
    await modal.getByRole('button',{name:'Start job',exact:true}).click();
    await current.getByRole('button',{name:'Cancel job',exact:true}).click();
    await confirm();
    await history.getByRole('row').filter({hasText:'cancel.nc'}).getByText('Canceled',{exact:true}).waitFor();

    await page.getByRole('link',{name:'Machine',exact:true}).click();
    await page.getByRole('heading',{name:'Machine status',exact:true}).waitFor();
    assert.doesNotMatch(await page.locator('#content').innerText(),/before movement|not armed|physical motion is disabled|physical transition check/i);
    for(const viewport of [{width:1440,height:900},{width:390,height:844}]){
      await page.setViewportSize(viewport);
      const pad=await page.locator('[data-jog-axis]').evaluateAll(buttons=>Object.fromEntries(buttons.map(button=>{
        const {left,right,top,bottom}=button.getBoundingClientRect();
        return [button.dataset.jogAxis+button.dataset.direction,{left,right,top,bottom}];
      })));
      assert.equal(Object.keys(pad).length,6);
      assert(pad['Y1'].bottom<=pad['X-1'].top && pad['X-1'].bottom<=pad['Y-1'].top);
      assert(pad['X-1'].right<=pad['X1'].left && pad['X1'].right<=pad['Z1'].left);
      assert(pad['Z1'].bottom<=pad['Z-1'].top);
      for(const box of Object.values(pad))assert(box.left>=0 && box.right<=viewport.width && box.bottom-box.top>=43);
      assert.equal(await page.evaluate(()=>document.documentElement.scrollWidth),viewport.width);
    }
    await page.setViewportSize({width:1440,height:900});
    const jog=page.getByRole('button',{name:'Jog X positive',exact:true});
    const step=page.getByRole('radio',{name:'0.1',exact:true});
    await step.check();
    const status=async()=> (await (await fetch(base+'/status')).json()).report;
    const before=await status();
    await jog.click();
    await page.waitForFunction(x=>Math.abs(Number(document.querySelector('.axis-value[data-axis="0"]').textContent)-x)<.002,before.machine_position[0]+0.1);
    assert(await step.isChecked());
    await button('Turn on EXT').click();
    await button('Turn off EXT').click();
    await button('Turn on EXT').waitFor();
    await button('Halt').click();
    await button('Clear alarm').click();
    assert(await page.getByRole('dialog',{name:'Clear alarm?'}).isVisible());
    await confirm();
    await button('Home').click();
    await confirm();
    await page.waitForFunction(()=>Array.from(document.querySelectorAll('.axis-value')).every(axis=>axis.textContent==='0.000'));
    await page.waitForFunction(() => document.querySelector('[data-action="calibrate-machine-tool"]')?.disabled === false);
    const staleCalibration=await page.request.post(base+'/machining/tools/calibrate',{data:{tool:12,confirmed:true}});
    assert.equal(staleCalibration.status(),400);
    assert.match((await staleCalibration.json()).error,/active tool changed/);
    const missingNumber=await page.request.post(base+'/machining/cutter',{data:{confirmed:true}});
    assert.equal(missingNumber.status(),400);

    const toolDialog=page.getByRole('dialog',{name:'Change tool',exact:true});
    const choice=toolDialog.getByLabel('Tool',{exact:true});
    const number=toolDialog.getByLabel('Tool number',{exact:true});
    const change=toolDialog.getByRole('button',{name:'Change tool',exact:true});
    const openTools=async()=>{
      await button('Change tool').click();
      await toolDialog.waitFor();
    };
    const install=async (target, expectedName)=>{
      await button(target).click();
      await confirm();
      await page.waitForFunction(name=>document.querySelector('#active-tool')?.textContent===name,expectedName);
    };
    await openTools();
    assert.deepEqual(await choice.locator('option').allTextContents(),
      ['Select a tool','Probe','3D Probe','1','2','3','4','5','6','Enter tool #']);
    assert(await number.isHidden());
    await choice.selectOption('3');
    assert(await change.isDisabled());
    await choice.selectOption('custom');
    assert(await number.isVisible());
    await number.fill('100');
    assert(await change.isDisabled());
    await number.fill('12');
    await change.click();
    await install('Cutter installed','T12');

    await openTools();
    await choice.selectOption('0');
    await change.click();
    await install('Probe installed','Probe');
    await button('Calibrate probe').click();
    await page.getByRole('dialog',{name:'Calibrate Probe?',exact:true}).waitFor();
    await confirm();
    await button('Calibrate probe').waitFor();

    await openTools();
    await choice.selectOption('999990');
    await change.click();
    await install('Probe installed','3D Probe');
    await button('Calibrate probe').waitFor();
    await openTools();
    await choice.selectOption('4');
    await toolDialog.getByRole('button',{name:'Cancel',exact:true}).click();
    await toolDialog.waitFor({state:'hidden'});
    assert.equal(await page.locator('#active-tool').innerText(),'3D Probe');
    await page.waitForFunction(()=>!document.querySelector('[aria-label="Jog X positive"]').disabled);
    assert.deepEqual(errors,[]);
  } finally {
    await browser.close();
  }
})().catch(error=>{console.error(error);process.exitCode=1});
