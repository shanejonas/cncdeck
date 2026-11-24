// Verify rename compatibility using owned simulators only; no hardware URL is accepted.
const assert = require('node:assert/strict');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const {spawn, spawnSync} = require('node:child_process');

const root = path.resolve(__dirname, '..');
function environment(values = {}) {
  const env = {...process.env};
  for (const key of ['CNCDECK_API_TOKEN', 'CARVERA_API_TOKEN', 'CNCDECK_DATA_DIR']) delete env[key];
  return {...env, ...values};
}
async function start(cwd, env, args = []) {
  const proc = spawn(path.join(root, 'bin/cncdeck'), ['serve', '--listen', '127.0.0.1:0', ...(env.CNCDECK_API_TOKEN || env.CARVERA_API_TOKEN ? ['--require-api-token'] : []), ...args], {
    cwd, env, stdio: ['ignore', 'ignore', 'pipe'],
  });
  const closed = new Promise(resolve => proc.once('exit', resolve));
  const stop = async () => {
    if (proc.exitCode !== null) return;
    proc.kill('SIGTERM');
    const timer = setTimeout(() => proc.kill('SIGKILL'), 5000);
    await closed; clearTimeout(timer);
  };
  try {
    const url = await new Promise((resolve, reject) => {
      let output = '';
      const timer = setTimeout(() => reject(Error('Simulator startup timed out')), 15000);
      proc.stderr.on('data', b => {
        output += b;
        const match = output.match(/CNCdeck listening at (http:\/\/127\.0\.0\.1:\d+)/);
        if (match) { clearTimeout(timer); resolve(match[1]); }
      });
      proc.once('error', e => { clearTimeout(timer); reject(e); });
      proc.once('exit', () => { clearTimeout(timer); reject(Error('Simulator exited: ' + output)); });
    });
    return {url, stop};
  } catch (e) { await stop(); throw e; }
}
async function request(url, route, token, method = 'GET', body) {
  const headers = token ? {Authorization: `Bearer ${token}`} : {};
  if (body !== undefined) headers['Content-Type'] = 'application/json';
  const response = await fetch(url + route, {method, headers, body: body === undefined ? undefined : JSON.stringify(body)});
  const text = await response.text();
  assert.equal(response.status, 200, `${route}: ${text}`);
  return JSON.parse(text);
}
function cli(binary, args, env) {
  const result = spawnSync(path.join(root, 'bin', binary), args, {env, encoding: 'utf8'});
  assert.equal(result.status, 0, result.stderr);
  return result.stdout;
}

async function main() {
  const dir = fs.realpathSync(fs.mkdtempSync(path.join(os.tmpdir(), 'cncdeck-rename-')));
  let daemon;
  try {
    const legacy = path.join(dir, '.carvera');
    fs.mkdirSync(path.join(legacy, 'firmware'), {recursive: true});
    fs.writeFileSync(path.join(legacy, 'firmware', 'preserved-cache'), 'existing local firmware cache');
    const oldEnv = environment({CARVERA_API_TOKEN: 'legacy-test-token'});
    daemon = await start(dir, oldEnv);
    assert.equal((await fetch(daemon.url + '/status')).status, 401);
    assert(cli('cncdeck', ['status', '--url', daemon.url], oldEnv).startsWith('CNCdeck ·'));
    let setup = await request(daemon.url, '/workspace', 'legacy-test-token');
    setup.stock.size[0] = 137;
    setup = await request(daemon.url, '/workspace', 'legacy-test-token', 'PUT', setup);
    const backup = await request(daemon.url, '/configuration', 'legacy-test-token', 'POST');
    assert.equal(backup.directory, path.join(legacy, 'configuration', backup.id));
    const profile = await request(daemon.url, '/profile', 'legacy-test-token', 'POST', {configuration_id: backup.id});
    fs.writeFileSync(path.join(legacy, 'air.json'), JSON.stringify(profile));
    const stl = 'solid triangle\nfacet normal 0 0 1\nouter loop\nvertex 0 0 0\nvertex 20 0 0\nvertex 0 30 0\nendloop\nendfacet\nendsolid triangle\n';
    const imported = await fetch(daemon.url + '/workspace/models/import?name=legacy.stl', {
      method: 'POST', headers: {Authorization: 'Bearer legacy-test-token'}, body: stl,
    });
    assert.equal(imported.status, 200); const model = await imported.json();
    await daemon.stop(); daemon = null;
    assert(fs.existsSync(path.join(legacy, 'state.db')));
    fs.mkdirSync(path.join(dir, '.cncdeck'));

    const newEnv = environment({CNCDECK_API_TOKEN: 'new-test-token', CARVERA_API_TOKEN: 'legacy-test-token'});
    daemon = await start(dir, newEnv, ['--profile', path.join(legacy, 'air.json')]);
    assert.equal((await fetch(daemon.url + '/status', {headers: {Authorization: 'Bearer legacy-test-token'}})).status, 401);
    assert.deepEqual(await request(daemon.url, '/workspace', 'new-test-token'), setup);
    assert.deepEqual(await request(daemon.url, '/profile', 'new-test-token'), profile);
    assert.deepEqual(await request(daemon.url, '/configuration/' + backup.id, 'new-test-token'), backup);
    assert((await request(daemon.url, '/workspace/history', 'new-test-token')).length > 0);
    assert((await request(daemon.url, '/workspace/models', 'new-test-token')).some(m => m.id === model.id));
    const original = await fetch(daemon.url + '/workspace/models/' + model.id + '/original', {headers: {Authorization: 'Bearer new-test-token'}});
    assert.equal(await original.text(), stl);
    assert.equal(fs.readFileSync(path.join(legacy, 'firmware', 'preserved-cache'), 'utf8'), 'existing local firmware cache');
    assert(!fs.existsSync(path.join(dir, '.cncdeck', 'state.db')));
    for (const binary of ['cncdeck', 'carvera']) {
      assert(cli(binary, ['status', '--url', daemon.url], newEnv).startsWith('CNCdeck ·'));
      assert.equal(JSON.parse(cli(binary, ['workspace', '--json', '--url', daemon.url], newEnv)).stock.size[0], 137);
    }
    assert.equal(JSON.parse(cli('cncdeck', ['workspace', 'plan', 'top', '--json', '--url', daemon.url], newEnv)).hardware_executable, false);
    await daemon.stop(); daemon = null;

    const fresh = path.join(dir, 'fresh'); fs.mkdirSync(fresh);
    daemon = await start(fresh, environment());
    assert(fs.existsSync(path.join(fresh, '.cncdeck', 'state.db')));
    assert(!fs.existsSync(path.join(fresh, '.carvera')));
    await daemon.stop(); daemon = null;
    const custom = path.join(dir, 'selected-data');
    daemon = await start(dir, environment({CNCDECK_DATA_DIR: custom}), ['--db', path.join(custom, 'explicit.db')]);
    assert(fs.existsSync(path.join(custom, 'explicit.db')));
    assert(!fs.existsSync(path.join(custom, 'state.db')));
    const customBackup = await request(daemon.url, '/configuration', '', 'POST');
    assert.equal(customBackup.directory, path.join(custom, 'configuration', customBackup.id));
    console.log('Rename integration passed: legacy data/profile/backups/CAD/history preserved; new/old CLI aliases and token precedence; fresh defaults, data-directory override and explicit database path.');
  } finally {
    await daemon?.stop(); fs.rmSync(dir, {recursive: true, force: true});
  }
}
main().catch(e => { console.error(e); process.exitCode = 1; });
