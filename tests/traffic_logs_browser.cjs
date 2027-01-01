// Run with node tests/traffic_logs_browser.cjs [path-to-chrome] [Chrome options].
const assert = require('node:assert/strict');
const {spawnSync} = require('node:child_process');
const {readFileSync, writeFileSync, mkdtempSync, rmSync} = require('node:fs');
const {tmpdir} = require('node:os');
const {join} = require('node:path');
const {pathToFileURL} = require('node:url');

function installMock() {
  window.logRequests = [];
  window.logReplies = [];
  window.fetch = async (input, options) => {
    const url = new URL(input, 'https://synthetic.invalid');
    if (url.pathname === '/api/auth/status') return Response.json({authenticated: false});
    if (url.pathname === '/api/traffic') return Response.json({options: {enabled: false}});
    if (url.pathname !== '/api/traffic/logs') throw Error('Unexpected request ' + url.pathname);
    window.logRequests.push({params: Object.fromEntries(url.searchParams), signal: options.signal});
    if (!window.logReplies.length) throw Error('Unexpected log request');
    return window.logReplies.shift()();
  };
}

async function checkPanel(width) {
  const el = id => document.getElementById(id);
  const check = (condition, message) => { if (!condition) throw Error(message); };
  const tick = () => new Promise(resolve => setTimeout(resolve, 0));
  const rect = node => node.getBoundingClientRect();
  const equal = (a, b) => Math.abs(a - b) < 1;
  const visible = node => node.getClientRects().length > 0;
  const noOverflow = node => node.scrollWidth <= node.clientWidth + 1;
  const tapSize = node => rect(node).width >= 44 && rect(node).height >= 44;
  const domain = '*.' + ['a', 'b', 'c', 'd'].map(letter => letter.repeat(60)).join('.');
  const item = {timestamp: 1798723200, domain, port: 8443, status: 502, method: 'GET',
    path: '/' + '<x>'.repeat(170) + 'z', durationMs: 42};
  const next = '1'.repeat(64), following = '2'.repeat(64), expired = '3'.repeat(64);
  const reply = (body, status = 200) => logReplies.push(() => Response.json(body, {status}));
  const settled = async () => {
    for (let tries = 0; tries < 50 && el('traffic-log-list').getAttribute('aria-busy') === 'true'; tries++) await tick();
    check(el('traffic-log-list').getAttribute('aria-busy') === 'false', 'query did not settle');
  };

  await tick();
  el('app').classList.remove('hidden');
  el('auth-screen').classList.add('hidden');
  setPage('overview');
  await tick();
  el('traffic-data').classList.remove('hidden');
  el('traffic-hours').value = '168';
  el('traffic-domain').add(new Option(domain, domain, true, true));
  el('traffic-port').add(new Option('8443', '8443', true, true));
  const buttons = ['traffic-logs', 'geo-settings', 'traffic-settings'].map(el);
  const dialog = el('traffic-logs-dialog'), list = el('traffic-log-list');
  const input = el('traffic-log-status'), refresh = el('traffic-log-refresh'), more = el('traffic-log-more');
  check(innerWidth === width && matchMedia('(max-width: 650px)').matches, 'wrong mobile viewport');
  check(noOverflow(document.documentElement), 'overview has horizontal overflow');
  check(el('traffic-dimension').value === 'domains', 'wrong default ranking');
  check(buttons.every(button => tapSize(button) && equal(rect(button).top, rect(buttons[0]).top)), 'header controls do not share a 44px row');
  for (const button of buttons) {
    const range = document.createRange();
    range.selectNodeContents(button);
    check(getComputedStyle(button).whiteSpace === 'nowrap' && rect(button).width >= rect(range).width, 'header label wraps or clips');
  }
  check(logRequests.length === 0, 'requested logs while closed');
  reply({items: [], nextCursor: next, hasMore: true, partial: true});
  buttons[0].focus();
  buttons[0].click();
  await settled();
  check(dialog.open && equal(rect(dialog).width, width) && equal(rect(dialog).bottom, innerHeight), 'dialog is not a full-width bottom sheet');
  check(document.activeElement && dialog.contains(document.activeElement), 'modal did not take focus');
  check([input, refresh, more, el('traffic-logs-close-icon'), el('traffic-log-close')].every(tapSize), 'dialog control smaller than 44px');
  check(equal(rect(input).bottom, rect(refresh).bottom), 'status input and refresh are misaligned');
  check(list.textContent.includes('本页暂无') && el('traffic-log-state').textContent.includes('扫描上限'), 'empty budget page messaging');
  check(noOverflow(el('traffic-log-filters')), 'long filter summary overflows');
  const first = logRequests[0].params;
  check(first.hours === '168' && first.domain === domain && first.port === '8443' && first.limit === '50' && !first.cursor, 'overview filters were not passed');

  reply({items: Array(50).fill(item), nextCursor: following, hasMore: true, partial: true, incomplete: true});
  more.click();
  await settled();
  check(list.children.length === 50 && !list.textContent.includes('本页暂无'), 'empty text leaked into next page');
  check(list.firstElementChild.querySelector('.traffic-log-domain').textContent.includes('泛域名汇总'), 'wildcard aggregation label missing');
  check(list.firstElementChild.querySelector('.traffic-log-path').textContent.endsWith(item.path), 'long path was changed');
  check(!list.querySelector('x') && [dialog, list, ...list.firstElementChild.children].every(noOverflow), 'log cards overflow or render path markup');
  check(logRequests[1].params.cursor === next, 'continuation was not sent');
  reply({items: [{...item, path: '/last'}], nextCursor: expired, hasMore: true, partial: true, incomplete: true});
  more.click();
  await settled();
  check(list.children.length === 1 && list.textContent.includes('/last'), 'previous rows were retained');
  check(el('traffic-log-state').textContent.includes('缺失'), 'incomplete state was lost');
  reply({error: '日志游标无效或已过期'}, 400);
  more.click();
  await settled();
  check(!visible(more) && el('traffic-log-error').textContent.includes('刷新'), 'expired continuation remains visible');
  const count = logRequests.length;
  more.click();
  check(logRequests.length === count, 'expired continuation was reused');

  const goodPage = {items: [{...item, path: '/kept'}], nextCursor: next, hasMore: true, partial: false};
  const endPage = {items: [], hasMore: false, partial: false};
  const malformed = [
    () => new Response('<html>fallback</html>', {status: 200}),
    () => Response.json({}),
    () => Response.json({items: [], hasMore: false}),
    () => Response.json({...endPage, hasMore: 'false'}),
    () => Response.json({...endPage, incomplete: 'false'}),
    () => Response.json({...endPage, items: {}}),
    () => Response.json({...endPage, hasMore: true}),
    () => Response.json({...endPage, nextCursor: following}),
    () => Response.json({...goodPage, nextCursor: 'bad'}),
    () => Response.json(goodPage),
    () => Response.json({...endPage, items: [item, {...item, durationMs: '42'}]}),
    () => Response.json({...endPage, items: [{...item, visitorHash: 'private-synthetic'}]}),
    () => Response.json({...endPage, items: [{...item, path: '/bad?token=private-synthetic'}]})
  ];
  const checkMalformedPage = () => {
    check(list.children.length === 1 && list.textContent.includes('/kept'), 'malformed response replaced good rows');
    check(el('traffic-log-error').textContent.includes('请刷新') && !el('traffic-log-state').textContent.includes('已读完'), 'malformed response looked complete');
    check(!visible(more), 'malformed response left a usable cursor');
  };
  for (const badReply of malformed) {
    reply(goodPage);
    refresh.click();
    await settled();
    check(list.textContent.includes('/kept') && visible(more), 'refresh did not restore continuation');
    logReplies.push(badReply);
    more.click();
    await settled();
    check(logRequests.at(-1).params.cursor === next, 'malformed-page request skipped the good cursor');
    checkMalformedPage();
  }
  logReplies.push(malformed[0]);
  refresh.click();
  await settled();
  check(!logRequests.at(-1).params.cursor, 'malformed refresh reused a cursor');
  checkMalformedPage();

  let finishOld;
  logReplies.push(() => new Promise(resolve => finishOld = resolve));
  refresh.click();
  check(!logRequests.at(-1).params.cursor, 'refresh reused a cursor');
  const oldSignal = logRequests.at(-1).signal;
  reply({items: [{...item, path: '/status-filtered'}], hasMore: false, partial: true, incomplete: true});
  input.value = '502';
  input.dispatchEvent(new Event('change'));
  await settled();
  check(oldSignal.aborted && logRequests.at(-1).params.status === '502', 'changing status did not cancel and restart the query');
  finishOld(Response.json({...endPage, items: [{...item, path: '/stale'}]}));
  await tick();
  check(list.textContent.includes('/status-filtered') && !list.textContent.includes('/stale'), 'stale response reached the DOM');
  check(el('traffic-log-state').textContent.includes('缺失') && !visible(more), 'final incomplete state is misleading');

  logReplies.push(() => new Promise(() => {}));
  refresh.click();
  const closingRequest = logRequests.at(-1);
  el('traffic-log-close').click();
  for (let tries = 0; tries < 50 && !closingRequest.signal.aborted; tries++) await tick();
  check(!dialog.open && closingRequest.signal.aborted && list.textContent === '', 'close did not cancel and clear the dialog');
  await loadTrafficLogs();
  check(logRequests.at(-1) === closingRequest, 'closed dialog queried the backend');
}

const widths = [320, 390, 430];
const publicDir = join(__dirname, '..', 'internal', 'caddygo', 'public');
const read = file => readFileSync(join(publicDir, file), 'utf8');
const fixture = read('index.html')
  .replace(/<link\b[^>]*>/g, '')
  .replace(/<script src="\/app\.js" defer><\/script>/, '')
  .replace('</head>', () => '<style>' + read('styles.css') + '</style></head>')
  .replace('</body>', () => '<script>(' + installMock + ')();\n' + read('app.js') + '</script>' +
    '<script>(' + checkPanel + ')(Number(window.name)).then(() => parent.report(window.name, "PASS"), ' +
    'error => parent.report(window.name, error.stack));</script></body>');

const work = mkdtempSync(join(tmpdir(), 'caddygo-traffic-chrome-'));
try {
  const html = join(work, 'traffic-test.html');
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
