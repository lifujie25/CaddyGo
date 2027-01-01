// Run with node tests/traffic_trend_browser.cjs [path-to-chrome] [Chrome options].
const assert = require('node:assert/strict');
const {spawnSync} = require('node:child_process');
const {readFileSync, writeFileSync, mkdtempSync, rmSync} = require('node:fs');
const {tmpdir} = require('node:os');
const {join} = require('node:path');
const {pathToFileURL} = require('node:url');

function installMock() {
  window.trendRequests = [];
  window.trendIntervals = [];
  window.trendViolations = [];
  document.addEventListener('securitypolicyviolation', event => trendViolations.push(event.violatedDirective));
  window.setInterval = (callback, delay) => trendIntervals.push({callback, delay});
  window.fetch = async input => {
    const url = new URL(input, 'https://synthetic.invalid');
    trendRequests.push(url);
    if (url.pathname === '/api/auth/status') return Response.json({authenticated: false});
    if (url.pathname === '/api/traffic') return Response.json(window.trendReply);
    if (url.pathname === '/api/status') return Response.json({mode: 'skip', reachable: true});
    if (['sites', 'ddns', 'certificates', 'listeners', 'access-policies', 'providers']
      .some(name => url.pathname === '/api/' + name)) return Response.json([]);
    throw Error('Unexpected request ' + url.pathname);
  };
}

async function checkTrend(width) {
  const el = id => document.getElementById(id);
  const plot = el('traffic-plot'), point = el('traffic-point'), list = el('traffic-list');
  const metric = el('traffic-measure'), range = el('traffic-hours');
  const check = (condition, message) => { if (!condition) throw Error(message); };
  const equal = (actual, expected) => check(actual === expected, `${actual} != ${expected}`);
  const near = (actual, expected) => check(Math.abs(actual - expected) < 0.001, `${actual} != ${expected}`);
  const tick = () => new Promise(resolve => setTimeout(resolve, 0));
  const noOverflow = node => node.scrollWidth <= node.clientWidth + 1;
  const line = () => plot.querySelector('.traffic-trend-line');
  const area = () => plot.querySelector('path:not(.traffic-trend-line)');
  const marker = () => plot.querySelector('.traffic-trend-marker');
  const vertices = () => Array.from(line().getAttribute('d').matchAll(/([ML]) (\S+) (\S+)/g),
    ([, command, x, y]) => ({command, x: Number(x), y: Number(y)}));
  const choose = (select, value) => { select.value = value; select.dispatchEvent(new Event('change')); };
  const key = name => check(!plot.dispatchEvent(new KeyboardEvent('keydown', {key: name, cancelable: true})), name + ' not handled');
  const trafficRequests = () => trendRequests.filter(url => url.pathname === '/api/traffic');
  const settle = async () => {
    for (let i = 0; i < 30 && el('traffic').hasAttribute('aria-busy'); i++) await tick();
    check(!el('traffic').hasAttribute('aria-busy') && !el('traffic-data').classList.contains('hidden'), 'report not visible');
  };

  const byteValues = [0, 1024, 1536, 1073741824, 1100585369600, 1048576, 17];
  const byteLabels = ['0 B', '1 KiB', '1.5 KiB', '1 GiB', '1 TiB', '1 MiB', '17 B'];
  const date = new Intl.DateTimeFormat('en-US', {month: '2-digit', day: '2-digit', timeZone: 'UTC'});
  const hour = new Intl.DateTimeFormat('en-GB', {hour: '2-digit', minute: '2-digit', timeZone: 'UTC'});
  function report(count, step) {
    return {
      start: Date.UTC(2027, 0, 1) / 1000 - (count - 1) * step, step, options: {enabled: true},
      series: Array.from({length: count}, (_, i) => ({
        Requests: i === 3 ? 40003 : i % 3, Visitors: i === 2 ? 8756 : i % 2, Out: byteValues[i % byteValues.length]
      })),
      summary: {Requests: 40020, Visitors: 8756, Out: 1536, P95: 128, ClientErrors: 1, ServerErrors: 0},
      security: {known: 40020, blocked: 0, activeBannedIPs: 2},
      domains: {'a.example': 12, '*.example.org（泛域名汇总）': 7}, paths: {'a.example · GET /': 8}
    };
  }
  function checkCaption(data, index, value) {
    const time = new Date((data.start + index * data.step) * 1000);
    const timestamp = date.format(time).replace('/', '-') + (data.step === 3600 ? ' ' + hour.format(time) : '');
    equal(point.textContent, `${timestamp} UTC · ${value}`);
    equal(plot.getAttribute('aria-valuetext'), point.textContent);
    equal(plot.getAttribute('aria-valuenow'), String(index));
  }
  function checkBox() {
    const box = plot.getBoundingClientRect();
    equal(innerWidth, width);
    near(box.height, 140);
    check(box.width >= 44 && box.left >= 0 && box.right <= width, 'chart target outside viewport');
    check([document.documentElement, el('traffic'), plot, point].every(noOverflow), 'horizontal overflow');
    check(plot.firstElementChild.namespaceURI === 'http://www.w3.org/2000/svg', 'chart is not SVG');
    const graph = plot.querySelector('svg svg').getScreenCTM();
    near(graph.a * 100, box.width);
    near(graph.d * 140, box.height);
    near(graph.e, box.left);
    near(graph.f, box.top);
  }

  await tick();
  window.trendReply = report(24, 3600);
  el('app').classList.remove('hidden');
  el('auth-screen').classList.add('hidden');
  setPage('overview');
  await settle();
  equal(trendRequests.map(url => url.pathname).join(), '/api/auth/status,/api/traffic');
  const rankings = list.innerHTML;
  const summary = el('traffic-cards').innerHTML;
  equal(list.firstElementChild.querySelector('span').textContent, 'a.example');
  check(rankings.includes('泛域名汇总'), 'wildcard ranking label missing');
  const grid = [...plot.querySelectorAll('.traffic-trend-grid')];
  const theme = getComputedStyle(plot);
  const canvas = document.createElement('canvas').getContext('2d');
  const color = value => { canvas.fillStyle = value; return canvas.fillStyle; };
  const accent = getComputedStyle(line()).stroke;
  equal(color(accent), color(theme.getPropertyValue('--accent').trim()));
  equal(getComputedStyle(line()).fill, 'none');
  equal(getComputedStyle(line()).strokeWidth, '1.8px');
  equal(getComputedStyle(line()).vectorEffect, 'non-scaling-stroke');
  equal(getComputedStyle(area()).stroke, 'none');
  check(getComputedStyle(area()).fill.includes('#traffic-trend-gradient'), 'area gradient missing');
  equal(grid.length, 3);
  const gridColor = color(theme.getPropertyValue('--line').trim());
  check(grid.every(node => color(getComputedStyle(node).stroke) === gridColor), 'grid or baseline is not light');
  equal(getComputedStyle(plot).borderBottomWidth, '0px');
  const stops = [...plot.querySelectorAll('stop')];
  equal(stops.map(node => getComputedStyle(node).stopOpacity).join(), '0.14,0');
  check(stops.every(node => getComputedStyle(node).stopColor === accent), 'gradient hue differs from line');
  equal(plot.getAttribute('role'), 'slider');
  equal(plot.tabIndex, 0);
  check(!plot.querySelector('[tabindex],button,[style]'), 'extra focus targets or inline styles');
  plot.focus();
  checkCaption(trendReply, 23, '2');

  for (const [hours, count, step] of [[24, 24, 3600], [168, 7, 86400], [720, 30, 86400]]) {
    const data = report(count, step);
    window.trendReply = data;
    choose(range, String(hours));
    await settle();
    equal(trafficRequests().at(-1).searchParams.get('hours'), String(hours));
    const requests = trendRequests.length;
    for (const measure of ['Requests', 'Visitors', 'Out']) {
      choose(metric, measure);
      const points = vertices();
      equal(points.length, count);
      equal(plot.getAttribute('aria-valuemax'), String(count - 1));
      const peak = Math.max(...data.series.map(row => row[measure]));
      key('Home');
      data.series.forEach((row, i) => {
        if (i) key('ArrowRight');
        const value = row[measure];
        checkCaption(data, i, measure === 'Out' ? byteLabels[i % byteValues.length] : value.toLocaleString());
        equal(points[i].command, i ? 'L' : 'M');
        near(points[i].x, 4 + 92 * i / (count - 1));
        near(points[i].y, 132 - value / peak * 124);
        near(Number(marker().getAttribute('cy')), points[i].y);
        near(parseFloat(marker().getAttribute('cx')), points[i].x);
      });
      key('ArrowRight');
      equal(plot.getAttribute('aria-valuenow'), String(count - 1));
      key('ArrowLeft');
      equal(plot.getAttribute('aria-valuenow'), String(count - 2));
      key('End');
      equal(plot.getAttribute('aria-valuenow'), String(count - 1));
      key('Home');
      key('ArrowLeft');
      equal(plot.getAttribute('aria-valuenow'), '0');
      checkBox();
      equal(list.innerHTML, rankings);
      equal(el('traffic-cards').innerHTML, summary);
    }
    equal(trendRequests.length, requests);
  }

  choose(metric, 'Requests');
  plot.scrollIntoView({block: 'center', behavior: 'instant'});
  function pointer(type, x, y, pointerType) {
    const box = plot.getBoundingClientRect();
    const clientX = box.left + box.width * x, clientY = box.top + y;
    const target = document.elementFromPoint(clientX, clientY);
    check(plot.contains(target), 'no chart target at pointer location');
    target.dispatchEvent(new PointerEvent(type, {bubbles: true, pointerType, clientX, clientY}));
  }
  pointer('pointermove', 0.001, 2, 'mouse');
  checkCaption(trendReply, 0, '0');
  pointer('pointermove', 0.13, 125, 'mouse');
  checkCaption(trendReply, 3, (40003).toLocaleString());
  pointer('pointermove', 0.999, 137, 'touch');
  checkCaption(trendReply, 3, (40003).toLocaleString());
  pointer('click', 0.999, 137, 'touch');
  checkCaption(trendReply, 29, '2');
  equal(trendRequests.length, 5);
  equal(trendIntervals.map(({delay}) => delay).join(), '5000,1500');

  const old = trendReply;
  window.trendReply = {...old, start: old.start + old.step, series: [...old.series.slice(1), {Requests: 26}]};
  const beforeRefresh = trendRequests.length;
  await trendIntervals[0].callback();
  await settle();
  equal(trendRequests.slice(beforeRefresh).map(url => url.pathname).sort().join(),
    '/api/access-policies,/api/certificates,/api/ddns,/api/listeners,/api/providers,/api/sites,/api/status,/api/traffic');
  equal(document.activeElement, plot);
  checkCaption(trendReply, 28, '2');
  equal(list.innerHTML, rankings);
  choose(el('traffic-dimension'), 'paths');
  equal(list.textContent, 'a.example · GET /8');
  equal(trendRequests.length, beforeRefresh + 8);

  plot.blur();
  const special = {...report(7, 86400), start: Date.UTC(2027, 3, 1) / 1000};
  const zeros = {...special, summary: {Requests: 0}, series: Array(7).fill({Requests: 0})};
  renderTrafficTrend(zeros, 'Requests');
  equal(point.textContent, '此期间暂无记录');
  check(vertices().length === 7 && vertices().every(({y}) => y === 132), 'zero line is not flat');
  plot.focus();
  key('Home');
  checkCaption(zeros, 0, '0');

  const gaps = {...special, series: [{Requests: 0}, , {Requests: NaN}, {Requests: Infinity},
    {Requests: Number.MAX_VALUE}, {Requests: Number.MAX_VALUE / 2}, null]};
  renderTrafficTrend(gaps, 'Requests');
  equal(vertices().map(({command, y}) => command + y).join(), 'M132,M8,L70');
  equal((area().getAttribute('d').match(/Z/g) || []).length, 2);
  equal(plot.querySelectorAll('.traffic-trend-dot').length, 1);
  key('Home');
  for (const i of [1, 2, 3]) {
    key('ArrowRight');
    checkCaption(gaps, i, '—');
    equal(marker().getAttribute('visibility'), 'hidden');
    equal(plot.querySelector('.traffic-trend-gap').getAttribute('visibility'), 'visible');
  }
  key('ArrowRight');
  checkCaption(gaps, 4, Number.MAX_VALUE.toLocaleString());
  checkBox();
  key('End');
  checkCaption(gaps, 6, '—');
  const single = {...special, series: [{Requests: 0.25}]};
  renderTrafficTrend(single, 'Requests');
  equal(vertices().map(({x, y}) => `${x},${y}`).join(), '50,8');
  checkCaption(single, 0, (0.25).toLocaleString());
  renderTrafficTrend({...special, series: []}, 'Requests');
  equal(vertices().length, 0);
  equal(plot.tabIndex, -1);
  equal(point.textContent, '此期间暂无记录');
  await tick();
  equal(trendViolations.join(), '');
  equal(trendRequests.length, beforeRefresh + 8);

  for (const [known, blocked, value, note] of [
    [0, 0, '未统计', ''], [80, 0, '0', '部分统计'], [80, 3, '3', '部分统计'], [40020, 0, '0', '']
  ]) {
    window.trendReply = {...report(24, 3600), security: {known, blocked, activeBannedIPs: 2}};
    choose(range, '24');
    await settle();
    const cards = [...el('traffic-cards').children];
    const labels = cards.map(card => card.querySelector('span'));
    equal(labels.map(label => label.textContent).join(), '请求数,出站流量,估算访客,P95 耗时,安全拦截,当前封禁 IP');
    equal(cards[4].querySelector('strong').textContent, value);
    equal(cards[4].querySelector('small')?.textContent || '', note);
    equal(cards[5].querySelector('strong').textContent, '2');
    equal(cards[5].querySelector('small').textContent, '全局实时 · 自动封禁');
    for (const label of [...labels, ...el('traffic-cards').querySelectorAll('small')]) {
      const textRange = document.createRange();
      textRange.selectNodeContents(label);
      const rect = textRange.getBoundingClientRect(), card = label.parentElement.getBoundingClientRect();
      equal(textRange.getClientRects().length, 1);
      check(rect.width > 0 && rect.left >= card.left && rect.right <= card.right, 'summary card text overflow');
    }
    check([document.documentElement, el('traffic-cards'), ...cards].every(noOverflow), 'summary card overflow');
  }
}

const widths = [320, 390, 430];
const publicDir = join(__dirname, '..', 'internal', 'caddygo', 'public');
const read = file => readFileSync(join(publicDir, file), 'utf8');
const csp = '<meta http-equiv="Content-Security-Policy" content="default-src \'none\'; script-src \'nonce-trend\'; style-src \'nonce-trend\'">';
const fixture = read('index.html')
  .replace(/<link\b[^>]*>/g, '')
  .replace(/(<img\b[^>]*?) src="[^"]*"/g, '$1')
  .replace(/<script src="\/app\.js" defer><\/script>/, '')
  .replace('</head>', () => csp + '<style nonce="trend">' + read('styles.css') + '</style></head>')
  .replace('</body>', () => '<script nonce="trend">(' + installMock + ')();\n' + read('app.js') + '</script>' +
    '<script nonce="trend">(' + checkTrend + ')(Number(window.name)).then(() => parent.report(window.name, "PASS"), ' +
    'error => parent.report(window.name, error.stack));</script></body>');

const work = mkdtempSync(join(tmpdir(), 'caddygo-trend-chrome-'));
try {
  const html = join(work, 'trend-test.html');
  const fixtureJSON = JSON.stringify(fixture).replace(/</g, '\\u003c');
  writeFileSync(html, '<meta charset="utf-8"><pre id="result"></pre><script>' +
    'const widths = ' + JSON.stringify(widths) + ';' +
    'window.report = (width, result) => {' +
    '  document.getElementById("result").textContent += width + " " + result + "\\n";' +
    '  document.querySelector("iframe").remove(); next();' +
    '};' +
    'function next() {' +
    '  if (!widths.length) return; const width = widths.shift();' +
    '  const frame = document.createElement("iframe"); frame.name = width; frame.width = width; frame.height = 720;' +
    '  frame.style.border = "0"; frame.srcdoc = ' + fixtureJSON + ';document.body.appendChild(frame);' +
    '} next();</script>');
  const chrome = process.argv[2] || process.env.CHROME_PATH ||
    (process.platform === 'win32' ? join(process.env.ProgramFiles, 'Google', 'Chrome', 'Application', 'chrome.exe') : 'google-chrome');
  const result = spawnSync(chrome, ['--headless', '--disable-gpu', '--disable-background-networking',
    '--no-first-run', '--no-default-browser-check', '--no-proxy-server', '--virtual-time-budget=5000',
    '--user-data-dir=' + join(work, 'profile'), ...process.argv.slice(3), '--dump-dom', pathToFileURL(html).href],
  {encoding: 'utf8', maxBuffer: 4 << 20, timeout: 30000, windowsHide: true});
  if (result.error) throw result.error;
  assert.equal(result.status, 0, result.stderr);
  const report = /<pre id="result">([\s\S]*?)<\/pre>/.exec(result.stdout)?.[1] || '';
  assert.deepEqual(report.trim().split(/\r?\n/).sort(), widths.map(width => width + ' PASS'), report);
  process.stdout.write(report);
} finally {
  rmSync(work, {recursive: true, force: true, maxRetries: 5, retryDelay: 100});
}
