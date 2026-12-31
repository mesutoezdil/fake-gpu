const assert = require('node:assert/strict');
const fs = require('node:fs');
const vm = require('node:vm');

const page = fs.readFileSync('pkg/console/dashboard.go', 'utf8');
const script = page.split('<script>')[1].split('</script>')[0];
const elements = new Map();
const document = {
  body: { dataset: {} },
  getElementById(id) {
    if (!elements.has(id)) elements.set(id, { hidden: true });
    return elements.get(id);
  },
};
const picked = { blur() { document.activeElement = document.body; } };
document.activeElement = document.body;
document.body.blur = () => {};
document.querySelector = selector => selector.endsWith('select:focus') && document.activeElement === picked ? picked : null;
let model = 'MI300X';
let requests = [];
let failure = false;
let offline = true;
let fleet = [];
const gpu = { index: 0, pci_bdf: '0000:05:00.0', numa_node: 0, status: 'healthy', temperature_c: 49, power_w: 183, power_cap_w: 750,
  utilization_pct: 0, memory_used_mb: 300, memory_total_mb: 196608, target_utilization_pct: 0, ecc_errors: 0, retired_pages: 0 };
const context = vm.createContext({
  document,
  window: { location: { origin: 'http://localhost' } },
  setInterval() {},
  async fetch(url, options) {
    requests.push(url);
    if (offline) throw new Error('Failed to fetch');
    if (failure && options) return { ok: false, status: 409, text: async () => 'recover it first' };
    if (url.includes('switch-tray')) model = 'MI210';
    return { ok: true, json: async () => url.endsWith('/api/profiles') ? [] : {
      gpus: fleet.map(g => ({ ...g, name: model })), trays: fleet.length ? [{ index: 0, start_gpu: 0, end_gpu: 0, profile_slug: 'any' }] : [], system: { amdgpu_version: 'test', rocm_version: 'test' },
    } };
  },
});

async function main() {
  vm.runInContext(script, context);
  await new Promise(resolve => setImmediate(resolve));
  const error = document.getElementById('error');
  assert.equal(error.textContent, 'Failed to fetch');
  offline = false;
  requests = [];
  await context.refresh();
  assert.deepEqual(requests, ['http://localhost/api/profiles', 'http://localhost/api/gpus']);
  assert.equal(error.hidden, true, 'the message stays after the outage');
  assert.equal(document.body.dataset.ready, '1');
  assert.equal(document.getElementById('sum-cards').textContent, 0);
  assert.equal(document.getElementById('sum-hot').innerHTML, '-');
  requests = [];
  await context.refresh();
  assert.deepEqual(requests, ['http://localhost/api/gpus']);
  failure = true;
  await context.fire('busy', 0);
  assert.equal(document.getElementById('error').textContent, 'recover it first');
  await context.refresh();
  assert.equal(document.getElementById('error').hidden, false, 'polling hides an action error');
  failure = false;
  await context.fire('recover', 0);
  assert.equal(document.getElementById('error').hidden, true);

  fleet = [gpu];
  const rack = document.getElementById('rack');
  await context.refresh();
  assert.match(rack.innerHTML, /MI300X/);
  document.activeElement = picked;
  await context.switchTray(0, 'mi210');
  assert.match(rack.innerHTML, /MI210/, 'the rack keeps the old model after a tray switch');

  let refocused = false;
  document.getElementById('busy-0').focus = () => { refocused = true; };
  document.activeElement = { id: 'busy-0' };
  await context.refresh();
  assert.match(rack.innerHTML, /id="busy-0"/);
  assert.ok(refocused, 'the redraw drops keyboard focus');

  console.log('dashboard: empty fleet, polling, action errors, tray switch and focus PASS');
}
main().catch(error => { console.error(error); process.exitCode = 1; });
