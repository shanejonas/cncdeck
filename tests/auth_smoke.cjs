// Authentication defaults and explicit opt-in, using owned simulators only.
const {chromium}=require(process.env.CNCDECK_PLAYWRIGHT_MODULE||'playwright');
const assert=require('node:assert/strict'),fs=require('node:fs'),os=require('node:os'),path=require('node:path');
const {spawn,spawnSync}=require('node:child_process');
const root=path.resolve(__dirname,'..'),binary=path.join(root,'bin/cncdeck');
function environment(values={}){const env={...process.env};for(const k of ['CNCDECK_API_TOKEN','CARVERA_API_TOKEN','CNCDECK_DATA_DIR'])delete env[k];return {...env,...values}}
async function withDaemon(values,args,check){
 const dir=fs.mkdtempSync(path.join(os.tmpdir(),'cncdeck-auth-'));
 const child=spawn(binary,['serve','--listen','0.0.0.0:0',...args],{cwd:dir,env:environment(values),stdio:['ignore','ignore','pipe']});
 const closed=new Promise(resolve=>child.once('exit',resolve));
 try{
  const base=await new Promise((resolve,reject)=>{let text='';const timer=setTimeout(()=>reject(Error('Startup timeout')),15000);child.stderr.on('data',b=>{text+=b;const match=text.match(/CNCdeck listening at http:\/\/(?:\[::\]|0\.0\.0\.0):(\d+)/);if(match){clearTimeout(timer);resolve('http://127.0.0.1:'+match[1])}});child.once('error',e=>{clearTimeout(timer);reject(e)});child.once('exit',()=>{clearTimeout(timer);reject(Error(text))})});
  await check(base);
 }finally{if(child.exitCode===null)child.kill('SIGTERM');await closed;fs.rmSync(dir,{recursive:true,force:true})}
}
async function main(){
 // Failure must happen before opening the machine or creating the database.
 const dir=fs.mkdtempSync(path.join(os.tmpdir(),'cncdeck-auth-missing-'));
 try{const r=spawnSync(binary,['serve','--require-api-token'],{cwd:dir,env:environment(),encoding:'utf8',timeout:10000});assert.equal(r.status,1);assert.match(r.stderr,/--require-api-token requires CNCDECK_API_TOKEN/);assert.deepEqual(fs.readdirSync(dir),[])}finally{fs.rmSync(dir,{recursive:true,force:true})}
 const browser=await chromium.launch(process.env.CNCDECK_TEST_BROWSER?{executablePath:process.env.CNCDECK_TEST_BROWSER}:{});
 try{
  for(const [env,args] of [[{},[]],[{CNCDECK_API_TOKEN:'unused-token',CARVERA_API_TOKEN:'unused-legacy'},[]],[{CNCDECK_API_TOKEN:'unused-token'},['--require-api-token=false']]]){
   await withDaemon(env,args,async base=>{
    assert.deepEqual(await(await fetch(base+'/ui/config')).json(),{authentication_required:false});assert.equal((await fetch(base+'/status')).status,200);
    const page=await browser.newPage(),errors=[];page.on('pageerror',e=>errors.push(String(e)));await page.goto(base+'/#workspace');await page.locator('.ws-canvas canvas').waitFor();assert.equal(await page.locator('#login').isVisible(),false);assert.equal(await page.title(),'CNCdeck · Workspace');assert.deepEqual(errors,[]);await page.close();
    const response=await fetch(base+'/gcode/inspect',{method:'POST',headers:{Origin:base,'X-CNCdeck-Client':'web','Sec-Fetch-Site':'same-origin'},body:'G21 G90 G54\nG1 X1 F100'});assert.equal(response.status,200);
    assert.equal((await fetch(base+'/status',{headers:{Origin:'https://elsewhere.example','X-CNCdeck-Client':'web','Sec-Fetch-Site':'cross-site'}})).status,403);
   });
  }
  for(const env of [{CNCDECK_API_TOKEN:'current-token',CARVERA_API_TOKEN:'legacy-token'},{CARVERA_API_TOKEN:'legacy-token'}]){
   await withDaemon(env,['--require-api-token'],async base=>{
    const token=env.CNCDECK_API_TOKEN||env.CARVERA_API_TOKEN;
    assert.deepEqual(await(await fetch(base+'/ui/config')).json(),{authentication_required:true});
    for(const auth of ['', 'Bearer wrong',...(env.CNCDECK_API_TOKEN?['Bearer legacy-token']:[])])assert.equal((await fetch(base+'/status',{headers:{Authorization:auth}})).status,401);
    assert.equal((await fetch(base+'/status',{headers:{Authorization:'Bearer '+token}})).status,200);
    const cli=spawnSync(binary,['status','--url',base],{env:environment(env),encoding:'utf8',timeout:10000});assert.equal(cli.status,0,cli.stderr);assert.match(cli.stdout,/CNCdeck/);
    const page=await browser.newPage();await page.goto(base+'/#workspace');await page.locator('#login:not([hidden])').waitFor();await page.locator('#token').fill('wrong');await page.locator('#login-form button').click();await page.waitForFunction(()=>document.querySelector('#error').textContent.includes('not accepted'));await page.locator('#token').fill(token);await page.locator('#login-form button').click();await page.locator('.ws-canvas canvas').waitFor();await page.reload();await page.locator('#login:not([hidden])').waitFor();await page.close();
   });
  }
  await withDaemon({},['--disable-web-ui'],async base=>{assert.equal((await fetch(base+'/ui/config')).status,404);assert.equal((await fetch(base+'/status')).status,200)});
 }finally{await browser.close()}
 console.log('Authentication checks passed: all-interface no-token default, environment-only and explicit-false cases, token opt-in, missing-token startup rejection, current/legacy precedence, API and CLI access, browser login/reload, same-origin checks and API-only mode.');
}
main().catch(e=>{console.error(e);process.exitCode=1});
