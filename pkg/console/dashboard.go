package console

// page is the console at "/": a mixing desk with a channel strip per card.
// The needle is the edge temperature, the fader the load to hold, and a pushed
// key a fault. Strips are built once and then only updated, so a refresh never
// takes a control out of someone's hand.
const page = `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>fake-gpu console</title>
<style>
  :root { --desk: #52646c; --strip: #5f727b; --groove: #35434a; --edge: #7e919a; --tape: #f3f0e4; --pen: #1d2429;
          --red: #c8321f; --yellow: #f2c230; --white: #eceeea; --key: #43545c; }
  * { box-sizing: border-box; margin: 0; }
  body { background: var(--desk); color: #fff; font: 14px/1.35 "Helvetica Neue", Helvetica, Arial, sans-serif;
         font-variant-numeric: tabular-nums; padding: 20px 16px;
         max-width: calc(max(4, var(--cards, 8)) * 184px + 32px); margin: 0 auto; }
  header { display: flex; flex-wrap: wrap; align-items: center; gap: 12px 24px; }
  h1 { font-size: 22px; background: var(--tape); color: var(--pen); padding: 3px 14px 4px; transform: rotate(-1deg); }
  #totals { font-size: 15px; flex: 1 1 300px; }
  label { display: inline-flex; align-items: center; gap: 8px; }
  select { font: inherit; color: var(--pen); background: var(--white); border: 0; border-radius: 3px; padding: 6px 8px; max-width: 100%; }
  #error { background: var(--red); padding: 9px 14px; margin-top: 16px; border-radius: 3px; white-space: pre-wrap; }
  .tray { margin-top: 18px; }
  .head { display: flex; flex-wrap: wrap; justify-content: space-between; align-items: center; gap: 8px; margin-bottom: 8px; }
  h2 { font-size: 16px; }
  .strips { display: grid; grid-template-columns: repeat(var(--cards), minmax(0, 1fr)); gap: 3px; background: var(--groove);
            padding: 3px; border-radius: 5px; }
  .strip { background: var(--strip); padding: 10px; display: grid; gap: 10px; align-content: start; border-top: 1px solid var(--edge); }
  .tape { background: var(--tape); color: var(--pen); padding: 4px 8px 5px; display: flex; align-items: baseline; gap: 8px; min-height: 34px; }
  .tape b { font-size: 21px; line-height: 1; }
  .strip:not([data-state=healthy]) .tape { background: var(--yellow); }
  .strip[data-state=crashed]:not([data-state=healthy]) .tape { background: var(--red); color: #fff; }
  .meter { display: block; width: 100%; background: #f6e9c0; border: 3px solid var(--groove); border-radius: 4px; }
  .meter text { font-size: 9px; fill: var(--pen); text-anchor: middle; }
  .meter path { fill: none; stroke: var(--pen); stroke-width: 1.5; }
  .meter .hot { stroke: var(--red); stroke-width: 5; }
  .meter line { stroke: var(--pen); stroke-width: 1.6; transform-origin: 60px 66px; transition: transform .7s cubic-bezier(.3, 1.4, .5, 1); }
  .strip[data-state=crashed] .meter { filter: brightness(.6); }
  dl { display: grid; grid-template-columns: auto 1fr; gap: 1px 8px; font-size: 13px; }
  dd { text-align: right; margin: 0; }
  .keys { display: grid; grid-template-columns: 1fr 1fr; gap: 5px; }
  button { font: inherit; font-size: 13px; color: #fff; background: var(--key); border: 0; border-radius: 3px; height: 30px; padding: 0 2px;
           box-shadow: 0 3px 0 var(--groove); cursor: pointer; }
  button[aria-pressed=true] { background: var(--yellow); color: var(--pen); box-shadow: none; transform: translateY(3px); }
  button.crash[aria-pressed=true] { background: var(--red); color: #fff; }
  button.reset { grid-column: span 2; }
  button:active { box-shadow: none; transform: translateY(3px); }
  .fader { --tall: clamp(170px, 100vh - 522px, 380px); display: grid; grid-template-columns: 1fr 44px 1fr; gap: 8px; height: var(--tall); }
  .tray:not(:only-child) .fader { --tall: 170px; }
  .scale { display: flex; flex-direction: column; justify-content: space-between; text-align: right; font-size: 12px; padding: 5px 0; }
  .load { background: var(--groove); position: relative; margin: 13px 0; width: 14px; }
  .load i { position: absolute; inset: auto 0 0; background: #b9e08a; transition: height .6s; }
  input { writing-mode: vertical-lr; direction: rtl; appearance: none; -webkit-appearance: none; width: 44px; height: var(--tall); margin: 0; cursor: grab; touch-action: none;
          background: linear-gradient(var(--groove), var(--groove)) center / 5px calc(100% - 20px) no-repeat; }
  input::-webkit-slider-thumb { -webkit-appearance: none; width: 40px; height: 26px; border-radius: 3px;
    background: linear-gradient(#fff 0 42%, var(--pen) 42% 58%, #d3d7d3 58%); box-shadow: 0 3px 4px rgb(0 0 0 / .45); }
  input::-moz-range-thumb { width: 40px; height: 26px; border: 0; border-radius: 3px;
    background: linear-gradient(#fff 0 42%, var(--pen) 42% 58%, #d3d7d3 58%); box-shadow: 0 3px 4px rgb(0 0 0 / .45); }
  input:disabled { opacity: .4; cursor: not-allowed; }
  :focus-visible { outline: 3px solid var(--yellow); outline-offset: 2px; }
  footer { margin-top: 14px; font-size: 13px; display: flex; flex-wrap: wrap; justify-content: space-between; gap: 4px 24px; }
  @media (max-width: 1080px) { .many { grid-template-columns: repeat(4, minmax(0, 1fr)); } .fader { --tall: 170px; } }
  @media (max-width: 600px) { .strips { grid-template-columns: repeat(2, minmax(0, 1fr)); } }
  @media (prefers-reduced-motion: reduce) { * { transition: none !important; } }
</style>
</head>
<body>
<header>
  <h1 title="fake-gpu">F@k&pound; @&#8357;&#272;</h1>
  <p id="totals"></p>
  <label>All cards <select id="fleet" onchange="switchFleet(this.value)"></select></label>
  <label>Split into <select id="mode" onchange="split(this.value)"></select></label>
</header>
<p id="error" role="alert" hidden></p>
<main id="desk"></main>
<footer>
  <span>Push a fader to load a card. A key sets a fault, the same key or Reset clears it. Changing one tray or the split does not change what Kubernetes allocates.</span>
  <span id="versions"></span>
</footer>

<script>
var FAULTS = [['throttle', 'Throttle', 'throttling'], ['overheat', 'Overheat', 'overheating'], ['ecc-error', 'ECC', 'ecc_error'],
              ['retire-page', 'Page', 'page_retired'], ['xgmi-down', 'xGMI', 'xgmi_link_down'], ['crash', 'Crash', 'crashed']];
var profiles = null, modes = null;
var built = '';           // the cards the strips on screen are for
var held = {};            // faders somebody is moving
var pollFailed = false;   // the message on screen is about polling, not an action

function el(id) { return document.getElementById(id); }
function esc(v) { return String(v).replace(/[&<>"]/g, function (c) { return '&#' + c.charCodeAt(0) + ';'; }); }
function gib(mb) { return (mb / 1024).toFixed(mb < 10240 ? 1 : 0); }

// The needle swings 100 degrees between 20 and 120 C.
function angle(celsius) { return (Math.max(20, Math.min(120, celsius)) - 70); }
function onArc(celsius, radius) {
  var a = angle(celsius) * Math.PI / 180;
  return (60 + radius * Math.sin(a)).toFixed(1) + ' ' + (66 - radius * Math.cos(a)).toFixed(1);
}
var METER = '<path d="M' + onArc(20, 44) + ' A44 44 0 0 1 ' + onArc(120, 44) + '"/><path class="hot" d="M' + onArc(100, 46) +
  ' A46 46 0 0 1 ' + onArc(120, 46) + '"/>' + [20, 45, 70, 95, 120].map(function (t) {
    var at = onArc(t, 53).split(' ');
    return '<text x="' + at[0] + '" y="' + at[1] + '">' + t + '</text>';
  }).join('');

function strip(g) {
  var i = g.index;
  return '<section class="strip" id="strip-' + i + '" aria-label="Card ' + i + '" title="' + esc(g.pci_bdf) + ', NUMA node ' + g.numa_node + '">' +
    '<div class="tape"><b>' + i + '</b><span id="state-' + i + '"></span></div>' +
    '<svg class="meter" viewBox="0 0 120 70" aria-hidden="true">' + METER + '<line id="needle-' + i + '" x1="60" y1="66" x2="60" y2="24"/></svg>' +
    '<dl><dt>Edge</dt><dd id="temp-' + i + '"></dd><dt>Power</dt><dd id="power-' + i + '"></dd><dt>VRAM</dt><dd id="vram-' + i + '"></dd></dl>' +
    '<div class="keys">' + FAULTS.map(function (f) {
      return '<button id="' + f[0] + '-' + i + '" class="' + f[0] + '" onclick="fire(\'' + f[0] + '\',' + i + ')">' + f[1] + '</button>';
    }).join('') + '<button class="reset" onclick="fire(\'recover\',' + i + ')">Reset</button></div>' +
    '<div class="fader"><div class="scale" aria-hidden="true"><span>100</span><span>75</span><span>50</span><span>25</span><span>0</span></div>' +
    '<input type="range" id="fader-' + i + '" min="0" max="100" aria-label="Load of card ' + i + ' in percent"' +
    ' oninput="hold(' + i + ', true)" onchange="load(' + i + ', this.value)"><div class="load"><i id="load-' + i + '"></i></div></div></section>';
}

function update(g) {
  var i = g.index, dead = g.status === 'crashed';
  el('strip-' + i).dataset.state = g.status;
  el('state-' + i).textContent = { healthy: g.utilization_pct + ' %', throttling: 'Throttling', overheating: 'Overheating', ecc_error: 'ECC error',
    page_retired: 'Page retired', xgmi_link_down: 'xGMI down', crashed: 'Crashed' }[g.status] || g.status;
  el('needle-' + i).style.transform = 'rotate(' + angle(dead ? 20 : g.temperature_c) + 'deg)';
  el('temp-' + i).textContent = dead ? '-' : g.temperature_c + ' C';
  el('power-' + i).textContent = dead ? '-' : g.power_w + ' W';
  el('power-' + i).title = 'of ' + g.power_cap_w + ' W';
  el('vram-' + i).textContent = dead ? '-' : gib(g.memory_used_mb) + ' / ' + gib(g.memory_total_mb) + ' GB';
  el('load-' + i).style.height = g.utilization_pct + '%';
  FAULTS.forEach(function (f) {
    var key = el(f[0] + '-' + i);
    key.ariaPressed = String(g.status === f[2]);
    key.disabled = dead && f[0] !== 'crash';
  });
  el('ecc-error-' + i).textContent = 'ECC' + (g.ecc_errors ? ' ' + g.ecc_errors : '');
  el('retire-page-' + i).textContent = 'Page' + (g.retired_pages ? ' ' + g.retired_pages : '');
  el('fader-' + i).disabled = dead;
  if (!held[i]) el('fader-' + i).value = g.target_utilization_pct;
}

function models(current) {
  return (current ? '' : '<option value="">Different models</option>') + profiles.map(function (p) {
    return '<option value="' + esc(p.slug) + '"' + (p.slug === current ? ' selected' : '') + '>' +
      esc(p.name.replace('AMD Instinct ', '')) + ', ' + p.memory_gb + ' GB, ' + p.tdp_w + ' W</option>';
  }).join('');
}

function build(data) {
  var same = data.trays.every(function (t) { return t.profile_slug === data.trays[0].profile_slug; });
  el('fleet').innerHTML = models(same && data.trays.length ? data.trays[0].profile_slug : '');
  el('mode').innerHTML = modes.available.map(function (m) {
    return '<option value="' + esc(m.mode) + '"' + (m.mode === modes.current ? ' selected' : '') + '>' + m.partitions + ' (' + esc(m.mode) + ')</option>';
  }).join('');
  document.body.style.setProperty('--cards', Math.min(8, Math.max.apply(null, data.trays.map(function (t) { return t.end_gpu - t.start_gpu + 1; }).concat(1))));
  el('desk').innerHTML = data.trays.map(function (t) {
    var cards = data.gpus.filter(function (g) { return g.index >= t.start_gpu && g.index <= t.end_gpu; });
    var title = cards.length ? cards[0].name : (t.profile_name || t.profile_slug);
    return '<section class="tray">' + (data.trays.length < 2 ? '' : '<div class="head"><h2>' + esc(title) + '</h2><label>Cards ' + t.start_gpu + ' to ' + t.end_gpu +
      ' <select onchange="switchTray(' + t.start_gpu + ', this.value)">' + models(t.profile_slug) + '</select></label></div>') +
      '<div class="strips' + (cards.length > 4 ? ' many' : '') + '">' + cards.map(strip).join('') + '</div></section>';
  }).join('');
}

function totals(gpus) {
  if (!gpus.length) return 'No cards';
  var sum = function (key) { return gpus.reduce(function (n, g) { return n + g[key]; }, 0); };
  var hot = gpus.reduce(function (a, b) { return b.temperature_c > a.temperature_c ? b : a; });
  var ill = gpus.filter(function (g) { return g.status !== 'healthy'; }).length;
  return gpus.length + ' simulated cards draw ' + sum('power_w') + ' of ' + sum('power_cap_w') + ' W. Card ' + hot.index +
    ' is the hottest at ' + hot.temperature_c + ' C. ' + (ill ? ill + (ill > 1 ? ' have' : ' has') + ' a fault.' : 'All are healthy.');
}

async function refresh() {
  try {
    if (!profiles) profiles = await request('/api/profiles') || [];
    var data = await request('/api/gpus');
    var now = JSON.stringify([data.trays, data.gpus.map(function (g) { return [g.index, g.name, g.pci_bdf, g.partition]; })]);
    if (now !== built) {
      modes = await request('/api/partitions');
      held = {};
      build(data);
      built = now;
    }
    data.gpus.forEach(update);
    el('totals').textContent = totals(data.gpus);
    el('versions').textContent = 'amdgpu ' + data.system.amdgpu_version + ', ROCm ' + data.system.rocm_version;
    if (pollFailed) el('error').hidden = true;
    pollFailed = false;
  } catch (e) { showError(e); pollFailed = true; }
}

function showError(e) {
  el('error').textContent = e.message || String(e);
  el('error').hidden = false;
  pollFailed = false;
}
async function request(path, options) {
  var response = await fetch(window.location.origin + path, options);
  if (!response.ok) throw new Error((await response.text()).trim() || 'HTTP ' + response.status);
  return response.json();
}
async function post(path) {
  try {
    await request(path, { method: 'POST' });
    el('error').hidden = true;
  } catch (e) {
    showError(e);
    built = '';   // a selector may show what was refused
  }
  await refresh();
}
function fire(name, i) { return post('/api/actions/' + name + '?gpu=' + i); }
function hold(i, on) { held[i] = on; }
async function load(i, percent) {
  // Memory in use goes with the load. At zero both end, a fault stays.
  await post('/api/actions/busy?gpu=' + i + '&util=' + percent + '&mem=' + Math.round(percent * 0.7));
  hold(i, false);
}
function switchFleet(slug) { if (slug) return post('/api/profiles/switch?profile=' + encodeURIComponent(slug)); }
function switchTray(i, slug) { if (slug) return post('/api/profiles/switch-tray?gpu=' + i + '&profile=' + encodeURIComponent(slug)); }
function split(mode) { return post('/api/partitions/set?mode=' + encodeURIComponent(mode)); }

refresh();
setInterval(refresh, 2000);
</script>
</body>
</html>`
