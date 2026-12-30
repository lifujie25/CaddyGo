// Exercise the panel's pure converters without bootstrapping the DOM or a server.
const assert = require('node:assert/strict');
const fs = require('node:fs');
const vm = require('node:vm');
const app = fs.readFileSync('internal/caddygo/public/app.js', 'utf8');
const parse = vm.runInNewContext(app.slice(app.indexOf('function batchTarget('), app.indexOf('function openBatch(')) + '\nbatchPayload');
const listener = {listenPort: 8899, listenScheme: 'https'};
const rows = parse('nas.example.org http://localhost:8123 off home server\na.example.org https://[::1]:9443', listener);
assert.equal(rows.rules[0].note, 'home server');
assert.equal(rows.rules[0].enabled, false);
assert.equal(rows.rules[1].upstream, '[::1]:9443');
assert.equal(rows.rules[1].enabled, true);
assert.equal(JSON.stringify(parse(JSON.stringify(rows), listener)), JSON.stringify(rows));
assert.throws(() => parse('a.example.org https://localhost:1234/foo', listener));
const row = {Domains: ['a.example.org', 'b.example.org'], Locations: ['https://localhost:9443'], Enable: true};
function lucky(parent = {}, child = {}) {
  return parse(JSON.stringify({ReverseProxyRuleList: [{
    ListenPort: 8899, EnableTLS: true, Enable: false, ProxyList: [{...row, ...child}], ...parent
  }]}), listener);
}
const group = lucky();
assert.equal(group.listenPort, 8899);
assert.equal(group.rules.length, 2);
assert.equal(group.rules[1].enabled, false);
assert.equal(group.rules[1].upstreamProtocol, 'https');
assert.equal(lucky({Enable: true}).rules[0].enabled, true);
assert.equal(lucky({Enable: true}, {Enable: false}).rules[0].enabled, false);
assert.throws(() => lucky({ListenPort: 443}));
assert.throws(() => lucky({EnableTLS: false}));
assert.throws(() => lucky({}, {EnableBasicAuth: true}));
assert.throws(() => lucky({}, {Locations: [...row.Locations, 'http://localhost:9090']}));
