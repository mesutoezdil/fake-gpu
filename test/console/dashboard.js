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
  querySelector() { return null; },
};
let requests = [];
let failure = false;
const context = vm.createContext({
  document,
  window: { location: { origin: 'http://localhost' } },
  setInterval() {},
  async fetch(url, options) {
    requests.push(url);
    if (failure && options) return { ok: false, status: 409, text: async () => 'recover it first' };
    return { ok: true, json: async () => url.endsWith('/api/profiles') ? [] : {
      gpus: [], trays: [], system: { amdgpu_version: 'test', rocm_version: 'test' },
    } };
  },
});

async function main() {
  vm.runInContext(script, context);
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(document.body.dataset.ready, '1');
  assert.equal(document.getElementById('sum-cards').textContent, 0);
  assert.equal(document.getElementById('sum-hot').innerHTML, '-');
  requests = [];
  await context.refresh();
  assert.deepEqual(requests, ['http://localhost/api/gpus']);
  failure = true;
  await context.fire('busy', 0);
  assert.equal(document.getElementById('error').textContent, 'recover it first');
  assert.equal(document.getElementById('error').hidden, false);
  failure = false;
  await context.fire('recover', 0);
  assert.equal(document.getElementById('error').hidden, true);
  console.log('dashboard: empty fleet, snapshot polling and action errors PASS');
}
main().catch(error => { console.error(error); process.exitCode = 1; });
