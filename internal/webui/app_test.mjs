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
        getAttribute(k) { return this.attrs[k] ?? null; },
        querySelector: () => null,
        ...extra,
    });
    const shown = { img: true, player: 0, told: 0, misses: el() };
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
            querySelector: s => s === '[data-cam]' ? card : null,
            querySelectorAll: s => s === '[data-cam="front_door"] video-rtc' ? [{ streamRestarted() { shown.told++; } }]
                : s.startsWith('.lan-hint[') ? [hint]
                : s.startsWith('.state-badge[') ? [badge]
                : s.startsWith('.camera-card[') && s.endsWith(']') ? [card] : [],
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

test('a replaced stream tells the players of that camera', () => {
    const p = page([]);
    p.sources[0].on.stream_restarted({ data: JSON.stringify({ name: cam.name }) });
    assert.equal(p.shown.told, 1);
    p.sources[0].on.stream_restarted({ data: JSON.stringify({ name: 'other' }) });
    assert.equal(p.shown.told, 1);
});

test('a battery camera does not play by itself', () => {
    const p = page([]);
    p.card.attrs['data-manual'] = '1';
    p.sources[0].on.camera_state({ data: JSON.stringify({ name: cam.name, state: 'streaming' }) });
    assert.equal(p.card.attrs['data-state'], 'streaming');
    assert.equal(p.shown.player, 0);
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

test('the settings drawer reads the camera once and keeps its tab', async () => {
    const el = (attrs = {}, more = {}) => ({
        attrs, on: {}, hidden: false, disabled: false, textContent: '',
        getAttribute(k) { return this.attrs[k] ?? null; },
        setAttribute(k, v) { this.attrs[k] = v; },
        addEventListener(type, fn) { this.on[type] = fn; },
        focus() { this.focused = true; },
        querySelector: () => null, querySelectorAll: () => [],
        ...more,
    });
    const tabs = ['Picture', 'Light'].map(textContent => el({}, { textContent }));
    const panels = [el(), el({}, { hidden: true })];
    const drawer = el({ 'data-cam': 'v4' }, {
        hidden: true,
        querySelectorAll: s => s === '[role="tab"]' ? tabs : s === '[role="tabpanel"]' ? panels : [],
    });
    const row = el({}, { hidden: true });
    const byId = { 'camera-settings': drawer, 'drawer-btn': el(), 'drawer-close': el(), 'settings-state': el() };
    const kept = {}, reads = [], keys = [];
    const ctx = {
        console, setInterval() {}, clearTimeout() {}, setTimeout() {},
        localStorage: { getItem: k => kept[k] ?? null, setItem(k, v) { kept[k] = v; } },
        fetch: url => {
            reads.push(url);
            return Promise.resolve({ status: 200, json: () => Promise.resolve({ settings: { night_trigger: 'dusk' } }) });
        },
        EventSource: class { addEventListener() {} close() {} },
        document: {
            readyState: 'complete', documentElement: el(),
            addEventListener(type, fn) { if (type === 'keydown') keys.push(fn); },
            getElementById: id => byId[id] || null,
            querySelector: s => s === '.camera-controls' ? drawer : s === '.control[data-control="night_trigger"]' ? row : null,
            querySelectorAll: () => [],
        },
    };
    ctx.window = ctx;
    ctx.addEventListener = () => {};
    const load = () => vm.runInNewContext(fs.readFileSync('static/app.js', 'utf8'), ctx);

    load();
    assert.equal(drawer.hidden, true);
    assert.equal(reads.length, 0);
    byId['drawer-btn'].on.click();
    await settle();
    assert.equal(drawer.hidden, false);
    assert.equal(row.hidden, false);
    tabs[0].on.keydown({ key: 'ArrowRight', preventDefault() {} });
    assert.deepEqual(panels.map(p => p.hidden), [true, false]);
    keys.forEach(fn => fn({ key: 'Escape', target: el() }));
    assert.equal(drawer.hidden, true);
    byId['drawer-btn'].on.click();
    assert.deepEqual(reads, ['/api/cameras/v4/settings']);

    // The next page opens the same tab.
    panels[0].hidden = false;
    panels[1].hidden = true;
    drawer.hidden = true;
    load();
    assert.equal(drawer.hidden, false);
    assert.deepEqual(panels.map(p => p.hidden), [true, false]);
});

test('an audio choice shows on both audio controls', async () => {
    const button = attrs => ({
        attrs, on: {}, active: false,
        getAttribute(k) { return this.attrs[k] ?? null; },
        setAttribute(k, v) { this.attrs[k] = v; },
        removeAttribute(k) { delete this.attrs[k]; },
        hasAttribute(k) { return k in this.attrs; },
        addEventListener(type, fn) { this.on[type] = fn; },
        classList: { add() {}, remove() {}, toggle: () => {} },
    });
    const make = (property, value, action) => {
        const b = button({ 'data-cam': 'v4', 'data-action': action, 'data-body': '{}', 'data-property': property, 'data-value': value });
        b.classList.toggle = (c, on) => { b.active = on; };
        return b;
    };
    const bar = make('audio', 'off', 'audio');
    const saved = make('option_audio', 'off', 'option');
    const fallback = make('option_audio', '', 'option');
    const all = [bar, saved, fallback];
    const ctx = {
        console, setInterval() {}, clearTimeout() {}, setTimeout() {},
        fetch: () => Promise.resolve({ ok: true, json: () => Promise.resolve({ settings: { audio: 'off', option_audio: 'off' } }) }),
        EventSource: class { addEventListener() {} close() {} },
        document: {
            readyState: 'complete', documentElement: button({}),
            addEventListener(type, fn) { if (type === 'DOMContentLoaded') fn(); },
            getElementById: () => null, querySelector: () => null,
            querySelectorAll: s => s.includes('.act-btn') ? all : [],
        },
    };
    ctx.window = ctx;
    ctx.addEventListener = () => {};
    vm.runInNewContext(fs.readFileSync('static/app.js', 'utf8'), ctx);
    bar.on.click({ preventDefault() {} });
    await settle();
    await settle();
    assert.deepEqual(all.map(b => b.active), [true, true, false]);
});

test('the tile size button takes the next size and keeps it', () => {
    const kept = {};
    const root = { attrs: { 'data-tiles': 'medium' }, getAttribute(k) { return this.attrs[k] ?? null; }, setAttribute(k, v) { this.attrs[k] = v; } };
    const btn = { textContent: '', addEventListener(type, fn) { this[type] = fn; } };
    const ctx = {
        console, setInterval() {}, clearTimeout() {}, setTimeout() {},
        localStorage: { getItem: k => kept[k] ?? null, setItem(k, v) { kept[k] = v; } },
        fetch: () => Promise.resolve({ json: () => Promise.resolve([]) }),
        EventSource: class { addEventListener() {} close() {} },
        document: {
            readyState: 'complete', documentElement: root, addEventListener() {},
            getElementById: id => id === 'tiles-btn' ? btn : null,
            querySelector: () => null, querySelectorAll: () => [],
        },
    };
    ctx.window = ctx;
    ctx.addEventListener = () => {};
    vm.runInNewContext(fs.readFileSync('static/app.js', 'utf8'), ctx);
    assert.match(btn.textContent, /Medium/);
    btn.click();
    assert.equal(kept['wb-tiles'], 'large');
    btn.click();
    assert.equal(root.attrs['data-tiles'], 'small');
    assert.match(btn.textContent, /Small/);
});
