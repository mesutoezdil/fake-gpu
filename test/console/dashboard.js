// The console's script against an agent and a page made of plain objects.
const assert = require('node:assert/strict');
const fs = require('node:fs');
const vm = require('node:vm');

const script = fs.readFileSync('pkg/console/dashboard.go', 'utf8').split('<script>')[1].split('</script>')[0];

const elements = {};
const el = id => elements[id] ??= { hidden: true, style: {}, dataset: {} };
const card = index => ({ index, name: 'AMD Instinct MI300X', pci_bdf: `0000:0${index}:00.0`, numa_node: 0, status: 'healthy', partition: 'SPX',
  temperature_c: 45, power_w: 150, power_cap_w: 750, utilization_pct: 0, target_utilization_pct: 0, memory_used_mb: 300,
  memory_total_mb: 196608, ecc_errors: 0, retired_pages: 0 });

const agent = { up: false, refuses: false, gpus: [], profile: 'mi300x', calls: [] };
async function fetch(url, options) {
  const path = url.replace('http://desk', '');
  agent.calls.push(path);
  if (!agent.up) throw new Error('Failed to fetch');
  if (options && agent.refuses) return { ok: false, status: 409, text: async () => 'recover it first' };
  const last = agent.gpus.length - 1;
  const answers = {
    '/api/profiles': [{ slug: 'mi300x', name: 'AMD Instinct MI300X', memory_gb: 192, tdp_w: 750 }, { slug: 'mi210', name: 'AMD Instinct MI210', memory_gb: 64, tdp_w: 300 }],
    '/api/partitions': { current: 'SPX', available: [{ mode: 'SPX', partitions: 1 }, { mode: 'DPX', partitions: 2 }] },
    '/api/gpus': { gpus: agent.gpus, trays: last < 0 ? [] : [{ index: 0, start_gpu: 0, end_gpu: last, profile_slug: agent.profile }],
      system: { amdgpu_version: '1', rocm_version: '2' } },
  };
  return { ok: true, json: async () => structuredClone(answers[path] ?? {}) };
}
const page = vm.createContext({ document: { getElementById: el, body: { style: { setProperty(name, value) { page[name] = value; } } } }, window: { location: { origin: 'http://desk' } }, fetch, setInterval() {} });

async function main() {
  vm.runInContext(script, page);
  await new Promise(setImmediate);
  assert.equal(el('error').textContent, 'Failed to fetch');

  agent.up = true;
  await page.refresh();
  assert.equal(el('error').hidden, true, 'the message outlives the outage');
  assert.equal(el('totals').textContent, 'No cards');

  agent.gpus = [card(0), card(1)];
  await page.refresh();
  assert.match(el('desk').innerHTML, /strip-0[^]*strip-1/);
  assert.match(el('mode').innerHTML, /"SPX" selected/);
  assert.equal(page['--cards'], 2, 'the desk is not as wide as its cards');

  // A refresh moves needle, keys and fader, but leaves the elements alone.
  el('desk').innerHTML = 'untouched';
  Object.assign(agent.gpus[1], { status: 'ecc_error', ecc_errors: 3, temperature_c: 95, target_utilization_pct: 40 });
  await page.refresh();
  assert.equal(el('desk').innerHTML, 'untouched', 'a refresh rebuilt the strips');
  assert.equal(el('needle-1').style.transform, 'rotate(25deg)');
  assert.equal(el('ecc-error-1').ariaPressed, 'true');
  assert.equal(el('ecc-error-1').textContent, 'ECC 3');
  assert.equal(el('fader-1').value, 40);
  assert.match(el('totals').textContent, /Card 1 is the hottest at 95 C. 1 has a fault/);

  // A fader somebody holds stays where the hand is, until it is let go.
  page.hold(1, true);
  el('fader-1').value = 80;
  await page.refresh();
  assert.equal(el('fader-1').value, 80, 'a refresh pulled the fader away');
  agent.calls = [];
  await page.load(1, 80);
  assert.equal(agent.calls[0], '/api/actions/busy?gpu=1&util=80&mem=56');
  await page.refresh();
  assert.equal(el('fader-1').value, 40);

  agent.gpus[1].status = 'crashed';
  await page.refresh();
  assert.equal(el('fader-1').disabled, true);
  assert.equal(el('crash-1').disabled, false, 'a crashed card cannot be brought back');

  // What the agent refuses is said until something works, and a selector goes
  // back to what is true.
  agent.refuses = true;
  await page.split('DPX');
  assert.equal(el('error').textContent, 'recover it first');
  assert.notEqual(el('desk').innerHTML, 'untouched', 'the selector keeps the refused mode');
  await page.refresh();
  assert.equal(el('error').hidden, false, 'polling hides why an action failed');
  agent.refuses = false;
  await page.fire('recover', 1);
  assert.equal(el('error').hidden, true);

  agent.profile = 'mi210';
  await page.switchTray(0, 'mi210');
  assert.match(el('fleet').innerHTML, /"mi210" selected/);
  console.log('console: outage, strips, needle, keys, faders, refusals and models PASS');
}
main().catch(error => { console.error(error); process.exitCode = 1; });
