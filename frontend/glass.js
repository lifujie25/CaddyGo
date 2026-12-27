import { h, render } from 'vue';
import { GlassLayer, getGlassEngine } from '@thegw/liquidglass-vue';

// Keep the existing form and button elements (and their native keyboard,
// validation and API handlers). GlassLayer is the actual LiquidGlass-Vue
// renderer; it mounts its canvas directly inside each selected native host.
const mobile = matchMedia('(max-width: 650px)');
const reducedMotion = matchMedia('(prefers-reduced-motion: reduce)');
const mounted = new Map();
let scheduled = false;

function visible(element) {
  if (!element.getClientRects().length) return false;
  const rect = element.getBoundingClientRect();
  return rect.width > 0 && rect.height > 0 && rect.bottom > 0 &&
    rect.top < innerHeight && rect.right > 0 && rect.left < innerWidth;
}

function candidates() {
  const modal = document.querySelector('dialog[open]');
  if (modal) return [...modal.querySelectorAll('.button.primary'), modal];
  const auth = document.querySelector('#auth-screen:not(.hidden)');
  if (auth) return [...auth.querySelectorAll('.auth-submit, .auth-core, .auth-layout')];
  const page = document.querySelector('.page:not(.hidden)');
  return [
    document.querySelector('.sidebar .nav-item.active'),
    ...page?.querySelectorAll('.toolbar .button.primary, .empty:not(.hidden)> .button.primary') ?? [],
    document.querySelector('.sidebar'),
    ...page?.querySelectorAll('.toolbar, .metric, .info-banner') ?? [],
    ...page?.querySelectorAll('.listener-switch') ?? [],
  ].filter(Boolean);
}

function unmount(host) {
  render(null, host);
  host.removeAttribute('data-glass-host');
  host.classList.remove('liquid-host');
  mounted.delete(host);
}

function update() {
  scheduled = false;
  // Only a handful of visible surfaces get a canvas. All other cards, dense
  // rule rows and controls have the same glass palette using CSS alone.
  const limit = mobile.matches ? 3 : 7;
  const enabled = !document.hidden && !reducedMotion.matches && getGlassEngine();
  const targets = new Set(enabled ? candidates().filter(visible).slice(0, limit) : []);
  for (const [host, canvas] of mounted) {
    if (!targets.has(host) || canvas.parentElement !== host) unmount(host);
  }
  for (const host of targets) {
    if (mounted.has(host)) continue;
    const tinted = host.matches('.button.primary, .switch');
    const dialog = host.matches('dialog');
    host.classList.add('liquid-host');
    host.setAttribute('data-glass-host', '');
    render(h(GlassLayer, {
      material: tinted ? 'tinted' : 'clear',
      surface: 'liquid',
      tint: dialog ? 0.75 : (mobile.matches ? 0.62 : 0.52),
      blur: dialog ? 26 : (mobile.matches ? 8 : 12),
      live: false,
      swell: false,
      pull: false,
      optics: {
        rimShine: 0.75, refraction: 0.8, rim: 0.7, bevel: 0.75, inner: 0.65,
        shadow: 0.5, cursorLight: false,
      },
    }), host);
    const canvas = host.querySelector(':scope > canvas');
    if (canvas) mounted.set(host, canvas);
    else unmount(host);
  }
}

function schedule() {
  if (scheduled) return;
  scheduled = true;
  requestAnimationFrame(update);
}

// Existing renderers replace lists and switch pages. Observe only relevant
// mutations; canvas rendering itself doesn't rebuild the application DOM.
new MutationObserver(records => {
  if (records.some(record => record.type === 'attributes' ||
    [...record.addedNodes, ...record.removedNodes].some(node => node.nodeName !== 'CANVAS' && node.nodeType === 1))) schedule();
}).observe(document.body, { subtree: true, childList: true, attributes: true, attributeFilter: ['class', 'open'] });
window.addEventListener('resize', schedule, { passive: true });
window.addEventListener('scroll', schedule, { passive: true, capture: true });
document.addEventListener('visibilitychange', schedule);
mobile.addEventListener('change', schedule);
reducedMotion.addEventListener('change', schedule);
schedule();
