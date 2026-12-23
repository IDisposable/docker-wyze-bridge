import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import vm from 'node:vm';

// Runs app.js on a page with one tile whose camera is not connected yet.
function page(cams) {
    const el = (extra = {}) => ({
        textContent: '', className: '', hidden: false, title: '', attrs: {},
        classList: { contains: () => false, toggle() {}, add() {}, remove() {} },
        setAttribute(k, v) { this.attrs[k] = v; },
        querySelector: () => null,
        ...extra,
    });
    const shown = { img: true, player: 0, misses: el() };
    const tpl = {
        content: { cloneNode: () => 'player' },
        replaceWith(node) { assert.equal(node, 'player'); shown.player++; shown.tpl = null; },
    };
    shown.tpl = tpl;
    const preview = el({
        querySelector: s => s === 'template.player' ? shown.tpl
            : s === 'img' && shown.img ? { remove() { shown.img = false; } } : null,
    });
    const badge = el();
    const hint = el({ querySelector: () => shown.misses });
    const card = el({
        querySelector: s => s === '.camera-preview' ? preview : s === '.state-badge' ? badge : null,
    });
    const sources = [];
    const timers = [];
    const ctx = {
        console, setInterval() {}, clearTimeout() {},
        setTimeout: fn => { timers.push(fn); return timers.length; },
        fetch: () => Promise.resolve({ json: () => Promise.resolve(cams) }),
        EventSource: class {
            constructor() { this.on = {}; sources.push(this); }
            addEventListener(type, fn) { this.on[type] = fn; }
            close() { this.closed = true; }
        },
        document: {
            readyState: 'complete',
            documentElement: el(),
            addEventListener(type, fn) { if (type === 'DOMContentLoaded') fn(); },
            getElementById: () => null,
            querySelector: s => s.startsWith('.lan-hint') ? hint
                : s.startsWith('[data-cam') ? card : null,
            querySelectorAll: () => [],
        },
    };
    ctx.window = ctx;
    ctx.addEventListener = () => {};
    vm.runInNewContext(fs.readFileSync('static/app.js', 'utf8'), ctx);
    return { shown, hint, card, sources, timers };
}

const cam = { name: 'front_door', state: 'streaming', video: 'idle', lan_absent: true, lan_sweep_misses: 2 };
const settle = () => new Promise(resolve => setImmediate(resolve));

test('a tile gets its player once when the camera starts to stream', () => {
    const p = page([]);
    const send = state => p.sources[0].on.camera_state({ data: JSON.stringify({ name: cam.name, state }) });
    send('connecting');
    assert.equal(p.shown.player, 0);
    send('streaming');
    send('streaming');
    assert.equal(p.shown.player, 1);
    assert.equal(p.shown.img, false);
});

test('an open event stream reads the state that the page missed', async () => {
    const p = page([cam]);
    p.sources[0].onopen();
    await settle();
    assert.equal(p.card.attrs['data-state'], 'streaming');
    assert.equal(p.shown.player, 1);
    assert.equal(p.hint.hidden, false);
    assert.equal(p.shown.misses.textContent, 2);
});

test('a broken event stream is replaced by one new stream', () => {
    const p = page([]);
    p.sources[0].onerror();
    assert.equal(p.sources[0].closed, true);
    p.timers.at(-1)();
    assert.equal(p.sources.length, 2);
});
