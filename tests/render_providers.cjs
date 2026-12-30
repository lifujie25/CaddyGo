// Deterministic DOM-mock regression for provider settings-row rendering.
const assert = require('node:assert/strict');
const fs = require('node:fs');
const vm = require('node:vm');

const app = fs.readFileSync('internal/caddygo/public/app.js', 'utf8');
const blocks = [
  ['const $ =', 'const esc ='],
  ['const esc =', 'const providerLabels ='],
  ['const providerLabels =', 'const providerIcons ='],
  ['const providerIcons =', 'const pageInfo ='],
  ['function tag(', 'function iconButton('],
  ['function iconButton(', 'function actionButton('],
  ['function actionButton(', 'async function mutate('],
  ['function renderProviders(){', 'async function refresh(){'],
];
const script = blocks.map(([from, to], i) => {
  const start = app.indexOf(from);
  const end = app.indexOf(to, start);
  assert.ok(start >= 0 && end > start, `missing source block: ${from}`);
  return app.slice(start, end);
}).join('') + '\nrenderProviders();';
class Element {
  constructor(tag) {
    this.tagName = tag.toUpperCase();
    this.className = '';
    this.children = [];
    this._html = '';
    this.onclick = null;
  }
  set innerHTML(html) {
    this._html = html;
    this.children = [];
    if (!html.includes('provider-actions')) return;
    const open = html.indexOf('<div class="provider-actions">');
    const close = html.indexOf('</div>', open);
    assert.ok(open >= 0 && close > open, 'provider-actions markup missing');
    const inner = html.slice(open + '<div class="provider-actions">'.length, close);
    assert.ok(!inner.includes('[object HTMLButtonElement]'), 'button element interpolated as text');
    this.actions = new Element('div');
    this.actions.className = 'provider-actions';
  }
  get innerHTML() { return this._html; }
  querySelector(selector) {
    if (selector === '.provider-actions') return this.actions;
    throw new Error(`unexpected selector: ${selector}`);
  }
  append(...nodes) { this.children.push(...nodes); }
  replaceChildren(...nodes) { this.children = [...nodes]; }
}

const container = new Element('div');
const opened = [];
const context = {
  document: {
    getElementById: id => {
      assert.equal(id, 'provider-list');
      return container;
    },
    createElement: tag => new Element(tag),
  },
  state: {
    providers: [
      {name: 'cloudflare', configured: true},
      {name: 'alidns', configured: false},
      {name: 'tencentcloud', configured: false},
      {name: 'dnspod', configured: true},
    ],
  },
  openProvider: name => opened.push(name),
};
vm.createContext(context);
vm.runInContext(script, context);

assert.equal(container.children.length, 4);
const icons = {
  cloudflare: 'provider-cloudflare.png',
  alidns: 'provider-alidns.ico',
  tencentcloud: 'provider-tencentcloud.ico',
  dnspod: 'provider-dnspod.ico',
};
container.children.forEach((card, index) => {
  const provider = context.state.providers[index];
  assert.equal(card.tagName, 'ARTICLE');
  assert.equal(card.className, 'provider-card provider-row');
  assert.ok(card.innerHTML.includes(`<img src="${icons[provider.name]}"`), `missing local logo for ${provider.name}`);
  assert.ok(!/<code>/.test(card.innerHTML), `env var block still rendered for ${provider.name}`);
  assert.ok(card.innerHTML.includes(provider.configured ? '已填写' : '未配置'));
  assert.equal(card.actions.children.length, 1);
  const button = card.actions.children[0];
  assert.equal(button.tagName, 'BUTTON');
  assert.ok(button.className.includes('provider-cta'));
  assert.equal(button.textContent, provider.configured ? '更新凭据' : '填写凭据');
  button.onclick();
});
assert.deepEqual(opened, ['cloudflare', 'alidns', 'tencentcloud', 'dnspod']);
