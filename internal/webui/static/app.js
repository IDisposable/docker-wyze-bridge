// Wyze Bridge WebUI - Vanilla JS
(function() {
    'use strict';

    // Base path for HA ingress support. When running behind HA's ingress
    // proxy, all URLs must be prefixed with the ingress path. The server
    // injects this as a <script> tag before app.js loads.
    var B = window.__BASE_PATH || '';

    // SSE connection for real-time updates
    let eventSource = null;
    let reloadTimer = null;
    let reconnectTimer = null;

    function connectSSE() {
        if (eventSource) {
            eventSource.close();
        }

        eventSource = new EventSource(B + '/events');

        // Events sent before the connection opened are lost: read the
        // current state of each camera.
        eventSource.onopen = syncCameras;

        eventSource.addEventListener('camera_state', function(e) {
            const data = JSON.parse(e.data);
            updateCameraState(data.name, data.state, data.quality);
        });

        eventSource.addEventListener('camera_added', function(e) {
            // Reload page when a new camera is discovered. A discovery
            // pass adds every camera within a few milliseconds, so
            // coalesce the burst into one reload.
            clearTimeout(reloadTimer);
            reloadTimer = setTimeout(function() { location.reload(); }, 1000);
        });

        eventSource.addEventListener('camera_removed', function(e) {
            const data = JSON.parse(e.data);
            document.querySelectorAll('.camera-card[data-cam="' + data.name + '"]').forEach(function(card) { card.remove(); });
            refreshChips();
        });

        eventSource.addEventListener('snapshot_ready', function(e) {
            // Only update placeholder <img> for non-streaming cards; streaming
            // cards show live video via <video-rtc> and don't need snapshots.
            const data = JSON.parse(e.data);
            document.querySelectorAll('.camera-card[data-cam="' + data.name + '"] .camera-preview img').forEach(function(img) {
                img.src = B + '/api/snapshot/' + data.name + '?cached=1&t=' + Date.now();
                img.style.display = '';
            });
        });

        eventSource.addEventListener('bridge_status', function(e) {
            // Could update a status bar if desired
        });

        eventSource.addEventListener('recording_state', function(e) {
            const data = JSON.parse(e.data);
            updateRecordingUI(data.name, data.recording);
        });

        eventSource.addEventListener('camera_video', function(e) {
            // Whether frames are actually arriving: live / idle / no video.
            const data = JSON.parse(e.data);
            updateVideoUI(data);
            refreshChips();
        });

        eventSource.addEventListener('stream_restarted', function(e) {
            const data = JSON.parse(e.data);
            document.querySelectorAll('[data-cam="' + data.name + '"] video-rtc').forEach(function(el) {
                if (el.streamRestarted) el.streamRestarted();
            });
        });

        eventSource.addEventListener('camera_lan', function(e) {
            // Resolver outcome for a camera: show the "not on this LAN?"
            // hint once the sweeps have given up on it, clear it when
            // it's found again.
            const data = JSON.parse(e.data);
            updateLanHint(data.name, data.absent, data.sweep_misses);
        });

        eventSource.addEventListener('camera_ip', function(e) {
            // The LAN resolver corrected a camera's address; the grid
            // and the detail page both show it via .cam-ip, and the
            // detail page's Network box says how it was found.
            const data = JSON.parse(e.data);
            document.querySelectorAll('[data-cam="' + data.name + '"] .cam-ip, .cam-ip[data-cam="' + data.name + '"]').forEach(function(el) {
                el.textContent = data.ip;
            });
            const box = document.querySelector('.network-box[data-cam="' + data.name + '"]');
            if (box) {
                const cloud = box.querySelector('.cam-cloud-ip');
                if (cloud) cloud.textContent = data.cloud_ip || 'no address';
                const status = box.querySelector('.cam-lan-status');
                if (status && data.source_label) status.textContent = 'just now via ' + data.source_label;
            }
        });

        eventSource.onerror = function() {
            // Close it, or the browser reconnects too.
            eventSource.close();
            clearTimeout(reconnectTimer);
            reconnectTimer = setTimeout(connectSSE, 3000);
        };
    }

    function syncCameras() {
        if (!document.querySelector('[data-cam]')) return;
        fetch(B + '/api/cameras')
            .then(function(resp) { return resp.json(); })
            .then(function(cams) {
                cams.forEach(function(cam) {
                    updateCameraState(cam.name, cam.state, cam.quality);
                    updateVideoUI(cam);
                    updateLanHint(cam.name, cam.lan_absent, cam.lan_sweep_misses);
                });
                refreshChips();
            })
            .catch(function(err) { console.error('Camera state read failed:', err); });
    }

    // Video badge (grid + detail page) and the detail page's last video
    // / last error rows. The server sends the same shape /api/cameras
    // exposes: video, last_video, last_error, last_error_at.
    function updateVideoUI(data) {
        const labels = { live: 'live', idle: 'idle', no_video: 'no video' };
        document.querySelectorAll('.video-badge[data-cam="' + data.name + '"]').forEach(function(el) {
            el.className = 'video-badge ' + data.video;
            el.textContent = labels[data.video] || '';
            el.title = data.video === 'live' ? 'last video just now' : (data.last_error || '');
        });
        // A camera can be "streaming" with no video arriving; the state
        // badge goes amber rather than green so the card stops claiming
        // it's fine. See stateClass in templates.go.
        document.querySelectorAll('.state-badge[data-cam="' + data.name + '"]').forEach(function(el) {
            el.classList.toggle('degraded', data.stream_ok === false);
            el.title = data.last_error || '';
        });
        const err = document.querySelector('.cam-last-error[data-cam="' + data.name + '"]');
        if (err) err.textContent = data.last_error ? data.last_error + ' (just now)' : 'none';
        const lv = document.querySelector('.cam-last-video[data-cam="' + data.name + '"]');
        if (lv && data.video === 'live') lv.textContent = 'just now';
        if (data.video === 'live') {
            document.querySelectorAll('.lan-hint[data-cam="' + data.name + '"]').forEach(function(hint) { hint.hidden = true; });
        }
    }

    // The hint stays hidden while video is flowing even if the resolver
    // can't see the camera (a VLAN'd camera that streams fine, say).
    function updateLanHint(name, absent, misses) {
        const badge = document.querySelector('.video-badge[data-cam="' + name + '"]');
        const live = badge && badge.classList.contains('live');
        document.querySelectorAll('.lan-hint[data-cam="' + name + '"]').forEach(function(hint) {
            const n = hint.querySelector('.lan-hint-misses');
            if (n && typeof misses === 'number') n.textContent = misses;
            hint.hidden = !(absent && !live);
        });
    }

    function updateCameraState(name, state, quality) {
        // A camera with two lenses has two cards.
        document.querySelectorAll('.camera-card[data-cam="' + name + '"]').forEach(function(card) {
            card.setAttribute('data-state', state);
            // A battery camera plays only from its Play button.
            if (state === 'streaming' && !card.getAttribute('data-manual')) addPlayer(card);
        });
        const badges = document.querySelectorAll('.state-badge[data-cam="' + name + '"]');
        if (!badges.length) return;
        badges.forEach(function(badge) {
            // Keep the degraded marker: whether video is arriving is
            // the camera_video event's to say, not this one's.
            const degraded = badge.classList.contains('degraded');
            badge.textContent = state;
            badge.className = 'state-badge ' + state;
            if (degraded && state === 'streaming') badge.classList.add('degraded');
        });

        // Update quality on detail page
        const qualityEl = document.getElementById('quality');
        if (qualityEl && quality) {
            qualityEl.textContent = quality;
        }
    }

    function wirePlayButtons() {
        document.querySelectorAll('.play-btn').forEach(function(btn) {
            btn.addEventListener('click', function() {
                addPlayer(btn.closest('.camera-card'));
                btn.remove();
            });
        });
    }

    // A tile drawn before its camera connected has a still picture. Put
    // the player in its place.
    function addPlayer(card) {
        const preview = card.querySelector('.camera-preview');
        const tpl = preview && preview.querySelector('template.player');
        if (!tpl) return;
        const img = preview.querySelector('img');
        if (img) img.remove();
        tpl.replaceWith(tpl.content.cloneNode(true));
    }

    // Camera actions (used on detail page)
    window.restartStream = function(name) {
        fetch(B + '/api/cameras/' + name + '/restart', { method: 'POST' })
            .then(function(resp) { return resp.json(); })
            .then(function(data) {
                if (data.status === 'ok') {
                    updateCameraState(name, 'connecting');
                }
            })
            .catch(function(err) { console.error('Restart failed:', err); });
    };

    window.setQuality = function(name, quality) {
        fetch(B + '/api/cameras/' + name + '/quality', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ quality: quality })
        })
            .then(function(resp) { return resp.json(); })
            .then(function(data) {
                if (data.status === 'ok') {
                    var el = document.getElementById('quality');
                    if (el) el.textContent = quality;
                }
            })
            .catch(function(err) { console.error('Quality change failed:', err); });
    };

    // Shows a control that is hidden until the camera reports its setting.
    function showControl(property) {
        const row = document.querySelector('.control[data-control="' + property + '"]');
        if (row) row.hidden = false;
    }

    // Marks the button of each property whose value matches the camera's,
    // and fills the number and color fields.
    function markSettings(settings) {
        // irled and ir_range switch the same LEDs. Only a camera with far
        // and near IR LEDs reports ir_range.
        if (settings.ir_range) {
            settings.irled = settings.ir_range === 'off' ? 'off' : 'on';
            showControl('ir_range');
        } else if (settings.irled) {
            settings.ir_range = settings.irled === 'off' ? 'off' : 'far';
        }
        if (settings.night_trigger) showControl('night_trigger');
        document.querySelectorAll('.prop-btn, .act-btn[data-property]').forEach(function(btn) {
            const prop = btn.getAttribute('data-property');
            if (!(prop in settings)) return;
            const on = settings[prop] === btn.getAttribute('data-value');
            btn.classList.toggle('active', on);
            btn.setAttribute('aria-pressed', on ? 'true' : 'false');
        });
        document.querySelectorAll('.prop-num').forEach(function(form) {
            const prop = form.getAttribute('data-property');
            const input = form.querySelector('input');
            if (prop in settings && input && document.activeElement !== input) input.value = settings[prop];
        });
    }

    // The camera settings drawer. It opens over the information column, so
    // the video stays in view. Its state and tab stay for the next page.
    // The first opening reads the values from the camera.
    function wireSettingsDrawer() {
        const drawer = document.getElementById('camera-settings');
        const opener = document.getElementById('drawer-btn');
        if (!drawer || !opener) return;
        const tabs = Array.from(drawer.querySelectorAll('[role="tab"]'));
        const panels = Array.from(drawer.querySelectorAll('[role="tabpanel"]'));
        let loaded = false;

        const show = function(open) {
            drawer.hidden = !open;
            opener.setAttribute('aria-expanded', open ? 'true' : 'false');
            store('wb-drawer', open ? 'open' : '');
            if (open && !loaded) {
                loaded = true;
                loadSettings();
            }
        };
        const select = function(i) {
            tabs.forEach(function(tab, n) {
                tab.setAttribute('aria-selected', n === i ? 'true' : 'false');
                tab.tabIndex = n === i ? 0 : -1;
                panels[n].hidden = n !== i;
            });
            store('wb-drawer-tab', tabs[i].textContent);
        };

        opener.addEventListener('click', function() {
            show(drawer.hidden);
            if (!drawer.hidden) drawer.focus();
        });
        const close = function() {
            show(false);
            opener.focus();
        };
        document.getElementById('drawer-close').addEventListener('click', close);
        document.addEventListener('keydown', function(e) {
            if (e.key === 'Escape' && !drawer.hidden) close();
        });
        tabs.forEach(function(tab, i) {
            tab.addEventListener('click', function() { select(i); });
            tab.addEventListener('keydown', function(e) {
                const step = { ArrowLeft: -1, ArrowRight: 1 }[e.key];
                if (!step) return;
                e.preventDefault();
                const next = (i + step + tabs.length) % tabs.length;
                select(next);
                tabs[next].focus();
            });
        });

        const last = tabs.findIndex(function(tab) { return tab.textContent === stored('wb-drawer-tab'); });
        if (last > 0) select(last);
        if (stored('wb-drawer') === 'open') show(true);
    }

    // Local storage is not available in some private windows.
    function store(key, value) {
        try { localStorage.setItem(key, value); } catch (e) { /* not kept */ }
    }
    function stored(key) {
        try { return localStorage.getItem(key); } catch (e) { return null; }
    }

    // Reads the camera's settings. A TUTK camera gives them over its live
    // session. The page's player opens that session, so a 409 (no session
    // yet) or a 502 (the session failed) is tried again a few times.
    function loadSettings() {
        const box = document.querySelector('.camera-controls');
        const note = document.getElementById('settings-state');
        if (!box || !note) return;
        const cam = box.getAttribute('data-cam');
        let tries = 0;
        note.textContent = 'Reading the current values...';
        function read() {
            fetch(B + '/api/cameras/' + cam + '/settings')
                .then(function(resp) {
                    return resp.json().then(function(body) { return { status: resp.status, body: body }; });
                })
                .then(function(r) {
                    if (r.status === 200) {
                        markSettings(r.body.settings || {});
                        note.textContent = 'Highlighted: the current value on the camera.';
                        return;
                    }
                    if ((r.status === 409 || r.status === 502) && ++tries < 6) {
                        note.textContent = 'Waiting for the live stream to read the current values...';
                        setTimeout(read, 5000);
                        return;
                    }
                    note.textContent = r.status === 501 ? '' : 'Current values unknown: ' + (r.body.error || r.status);
                })
                .catch(function(err) {
                    note.textContent = 'Current values unknown: ' + err.message;
                });
        }
        read();
    }

    // POSTs body to /api/cameras/<cam>/<action> for a control button and
    // flashes it green (sent) or red (failed, the error in its tooltip).
    // A sent data-property/data-value becomes the property's marked button.
    function sendControl(btn, action, body) {
        if (btn.disabled) return;
        const msg = btn.getAttribute('data-confirm');
        if (msg && !confirm(msg)) return;
        const cam = btn.getAttribute('data-cam');
        const title = btn.getAttribute('title');
        btn.disabled = true;
        btn.classList.add('sending');
        fetch(B + '/api/cameras/' + cam + '/' + action, {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify(body)
        })
            .then(function(resp) {
                return resp.json().catch(function() { return {}; }).then(function(j) {
                    if (!resp.ok) throw new Error(j.error || (resp.status + ' ' + resp.statusText));
                    return j;
                });
            })
            .then(function(j) {
                btn.classList.add('sent');
                const prop = btn.getAttribute('data-property');
                if (prop && btn.hasAttribute('data-value')) {
                    const s = {};
                    s[prop] = btn.getAttribute('data-value');
                    markSettings(s);
                }
                // The change also shows on another control.
                if (j.settings) markSettings(j.settings);
                // The page has other controls or URLs after this change.
                if (btn.hasAttribute('data-reload')) location.reload();
            })
            .catch(function(err) {
                console.error(action + ' failed:', err);
                btn.classList.add('failed');
                btn.setAttribute('title', err.message);
            })
            .finally(function() {
                btn.classList.remove('sending');
                setTimeout(function() {
                    btn.classList.remove('sent', 'failed');
                    if (title === null) btn.removeAttribute('title'); else btn.setAttribute('title', title);
                    btn.disabled = false;
                }, 1500);
            });
    }

    // Camera-side settings on the detail page: each button POSTs one
    // property (the MQTT set names).
    function wirePropertyButtons() {
        document.querySelectorAll('.prop-btn').forEach(function(btn) {
            btn.addEventListener('click', function(e) {
                e.preventDefault();
                sendControl(btn, 'property', { property: btn.getAttribute('data-property'), value: btn.getAttribute('data-value') });
            });
        });
        // Number and color settings: the form's Set button sends the value.
        document.querySelectorAll('.prop-num').forEach(function(form) {
            const btn = form.querySelector('button');
            btn.setAttribute('data-cam', form.getAttribute('data-cam'));
            form.addEventListener('submit', function(e) {
                e.preventDefault();
                sendControl(btn, 'property', { property: form.getAttribute('data-property'), value: form.querySelector('input').value });
            });
        });
        // Other camera actions (stream, power, audio, photo, pan): the
        // button carries its REST action and JSON body.
        document.querySelectorAll('.act-btn').forEach(function(btn) {
            btn.addEventListener('click', function(e) {
                e.preventDefault();
                let body = {};
                try { body = JSON.parse(btn.getAttribute('data-body') || '{}'); } catch (err) { /* empty body */ }
                sendControl(btn, btn.getAttribute('data-action'), body);
            });
        });
    }

    // Pin / unpin a camera's LAN address from the detail page's Network
    // box. POST /api/cameras/{name}/pin with {"ip": "..."}; an empty ip
    // clears the pin. The reply carries the effective address.
    function wirePinForms() {
        document.querySelectorAll('.pin-form').forEach(function(form) {
            const cam = form.getAttribute('data-cam');
            const input = form.querySelector('.pin-ip');
            const unpin = form.querySelector('.unpin-btn');
            const send = function(ip) {
                form.classList.remove('failed', 'saved');
                input.title = '';
                return fetch(B + '/api/cameras/' + cam + '/pin', {
                    method: 'POST',
                    headers: { 'Content-Type': 'application/json' },
                    body: JSON.stringify({ ip: ip })
                })
                    .then(function(resp) {
                        return resp.json().then(function(data) {
                            if (!resp.ok) throw new Error(data.error || (resp.status + ' ' + resp.statusText));
                            return data;
                        });
                    })
                    .then(function(data) {
                        input.value = data.pinned_ip || '';
                        if (unpin) unpin.hidden = !data.pinned_ip;
                        document.querySelectorAll('.cam-ip[data-cam="' + cam + '"]').forEach(function(el) { el.textContent = data.ip; });
                        form.classList.add('saved');
                        setTimeout(function() { form.classList.remove('saved'); }, 1500);
                    })
                    .catch(function(err) {
                        console.error('Pin failed:', err);
                        form.classList.add('failed');
                        input.title = String(err.message || err);
                    });
            };
            form.addEventListener('submit', function(e) {
                e.preventDefault();
                send(input.value.trim());
            });
            if (unpin) unpin.addEventListener('click', function(e) {
                e.preventDefault();
                send('');
            });
        });
    }

    // Settings page: the rules form. Textareas are one entry per line;
    // PUT /api/settings validates server-side and kicks a discovery, so
    // the excluded table is refreshed a moment later from /api/excluded.
    function wireRulesForm() {
        const form = document.getElementById('rules-form');
        if (!form) return;
        const status = document.getElementById('rules-status');
        const lines = function(name) {
            return form.elements[name].value.split('\n').map(function(l) { return l.trim(); }).filter(Boolean);
        };
        form.addEventListener('submit', function(e) {
            e.preventDefault();
            const body = {
                scope: form.elements['scope'].value,
                subnets: lines('subnets'),
                names: lines('names'),
                macs: lines('macs'),
                models: lines('models'),
                block: form.elements['block'].value === 'true'
            };
            status.textContent = 'Saving…';
            status.className = 'settings-status';
            fetch(B + '/api/settings', { method: 'PUT', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body) })
                .then(function(resp) {
                    return resp.json().then(function(data) {
                        if (!resp.ok) throw new Error(data.error || (resp.status + ' ' + resp.statusText));
                        return data;
                    });
                })
                .then(function(data) {
                    // Echo the normalized rules back into the form.
                    form.elements['subnets'].value = data.subnets.join('\n');
                    form.elements['names'].value = data.names.join('\n');
                    form.elements['macs'].value = data.macs.join('\n');
                    form.elements['models'].value = data.models.join('\n');
                    status.textContent = 'Saved. Rediscovering…';
                    status.className = 'settings-status ok';
                    setTimeout(refreshExcluded, 2500);
                })
                .catch(function(err) {
                    console.error('Save failed:', err);
                    status.textContent = String(err.message || err);
                    status.className = 'settings-status failed';
                });
        });
    }

    // Settings page: per-camera video quality. Each select POSTs its
    // camera's choice ("" = default) at once; the server saves it and
    // restarts that stream if the frame size changed. The "every camera"
    // buttons walk the selects one at a time so the cameras aren't all
    // redialed in the same instant.
    function wireQualityTable() {
        const table = document.getElementById('quality-table');
        if (!table) return;
        const send = function(sel) {
            const cell = sel.closest('tr').querySelector('.quality-status');
            cell.textContent = 'Saving…';
            cell.className = 'quality-status';
            sel.disabled = true;
            return fetch(B + '/api/cameras/' + encodeURIComponent(sel.dataset.cam) + '/quality', {
                method: 'POST',
                headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify({ quality: sel.value })
            })
                .then(function(resp) {
                    return resp.json().then(function(data) {
                        if (!resp.ok) throw new Error(data.error || (resp.status + ' ' + resp.statusText));
                        return data;
                    });
                })
                .then(function(data) {
                    cell.textContent = 'Saved, streaming ' + data.quality.toUpperCase();
                    cell.className = 'quality-status ok';
                })
                .catch(function(err) {
                    console.error('Quality change failed:', err);
                    cell.textContent = String(err.message || err);
                    cell.className = 'quality-status failed';
                })
                .then(function() { sel.disabled = false; });
        };
        table.querySelectorAll('.quality-select').forEach(function(sel) {
            sel.addEventListener('change', function() { send(sel); });
        });
        document.querySelectorAll('.quality-all button').forEach(function(btn) {
            btn.addEventListener('click', function() {
                let chain = Promise.resolve();
                table.querySelectorAll('.quality-select').forEach(function(sel) {
                    if (sel.value === btn.dataset.all) return;
                    sel.value = btn.dataset.all;
                    chain = chain.then(function() { return send(sel); });
                });
            });
        });
    }

    // ONVIF ports: save one, then load the page again for the new address.
    function wireONVIFPorts() {
        document.querySelectorAll('.onvif-port').forEach(function(form) {
            form.addEventListener('submit', function(e) {
                e.preventDefault();
                const status = form.querySelector('.quality-status');
                const btn = form.querySelector('button');
                btn.disabled = true;
                status.textContent = 'Saving…';
                status.className = 'quality-status';
                fetch(B + '/api/onvif/port', {
                    method: 'POST',
                    headers: { 'Content-Type': 'application/json' },
                    body: JSON.stringify({ device: form.dataset.device, port: Number(form.elements.port.value) })
                })
                    .then(function(resp) {
                        return resp.json().then(function(data) {
                            if (!resp.ok) throw new Error(data.error || (resp.status + ' ' + resp.statusText));
                            location.reload();
                        });
                    })
                    .catch(function(err) {
                        console.error('ONVIF port change failed:', err);
                        status.textContent = String(err.message || err);
                        status.className = 'quality-status failed';
                        btn.disabled = false;
                    });
            });
        });
    }

    function refreshExcluded() {
        const tbody = document.querySelector('#excluded-table tbody');
        if (!tbody) return;
        fetch(B + '/api/excluded')
            .then(function(resp) { return resp.json(); })
            .then(function(list) {
                tbody.textContent = '';
                if (!list.length) {
                    const tr = document.createElement('tr');
                    tr.className = 'empty';
                    const td = document.createElement('td');
                    td.colSpan = 5;
                    td.textContent = 'Nothing. Every camera that passed the env filters is bridged.';
                    tr.appendChild(td);
                    tbody.appendChild(tr);
                }
                list.forEach(function(e) {
                    const tr = document.createElement('tr');
                    [e.nickname || e.mac, e.model, e.mac, e.ip || '', e.reason].forEach(function(v, i) {
                        const td = document.createElement('td');
                        if (i === 2 || i === 3) {
                            const code = document.createElement('code');
                            code.textContent = v;
                            td.appendChild(code);
                        } else {
                            td.textContent = v;
                        }
                        tr.appendChild(td);
                    });
                    tbody.appendChild(tr);
                });
                const status = document.getElementById('rules-status');
                if (status && status.textContent === 'Saved. Rediscovering…') status.textContent = 'Saved and applied.';
            })
            .catch(function(err) { console.error('Excluded refresh failed:', err); });
    }

    // Reboot the camera itself (Wyze cloud restart), after a confirm.
    function wireRebootButtons() {
        document.querySelectorAll('.reboot-btn').forEach(function(btn) {
            btn.addEventListener('click', function(e) {
                e.preventDefault();
                if (btn.disabled) return;
                const cam = btn.getAttribute('data-cam');
                const nick = btn.getAttribute('data-nickname') || cam;
                if (!confirm('Reboot "' + nick + '"?\n\nThe camera itself restarts and the stream drops for about a minute.')) return;
                btn.disabled = true;
                const original = btn.textContent;
                btn.textContent = '⟲ Rebooting…';
                fetch(B + '/api/cameras/' + cam + '/reboot', { method: 'POST' })
                    .then(function(resp) {
                        if (!resp.ok) throw new Error(resp.status + ' ' + resp.statusText);
                        updateCameraState(cam, 'connecting');
                    })
                    .catch(function(err) {
                        console.error('Reboot failed:', err);
                        btn.textContent = '⚠ Failed';
                    })
                    .finally(function() {
                        setTimeout(function() { btn.textContent = original; btn.disabled = false; }, 3000);
                    });
            });
        });
    }

    // Click-to-copy for RTSP and other unsupported URL schemes.
    // Browsers can't navigate to rtsp://, so we copy to clipboard for VLC/ffmpeg use.
    function wireCopyButtons() {
        document.querySelectorAll('.copy-btn').forEach(function(btn) {
            btn.addEventListener('click', function(e) {
                e.preventDefault();
                const url = btn.getAttribute('data-url');
                if (!url) return;
                const original = btn.textContent;
                const done = function() {
                    btn.textContent = 'Copied!';
                    btn.classList.add('copied');
                    setTimeout(function() {
                        btn.textContent = original;
                        btn.classList.remove('copied');
                    }, 1500);
                };
                if (navigator.clipboard && navigator.clipboard.writeText) {
                    navigator.clipboard.writeText(url).then(done).catch(function() {
                        fallbackCopy(url);
                        done();
                    });
                } else {
                    fallbackCopy(url);
                    done();
                }
            });
        });
    }

    function fallbackCopy(text) {
        const ta = document.createElement('textarea');
        ta.value = text;
        ta.style.position = 'fixed';
        ta.style.opacity = '0';
        document.body.appendChild(ta);
        ta.select();
        try { document.execCommand('copy'); } catch (e) {}
        document.body.removeChild(ta);
    }

    // Straighten: saves the choice for the camera and changes the picture of
    // the open page. An empty value is the default, which is on.
    function wireStraightenButton() {
        document.querySelectorAll('.straighten-btn').forEach(function(btn) {
            btn.addEventListener('click', function() {
                if (btn.disabled) return;
                const on = btn.getAttribute('aria-pressed') !== 'true';
                btn.disabled = true;
                fetch(B + '/api/cameras/' + btn.getAttribute('data-cam') + '/option', {
                    method: 'POST',
                    headers: { 'Content-Type': 'application/json' },
                    body: JSON.stringify({ option: 'straighten', value: on ? '' : 'off' })
                })
                    .then(function(resp) {
                        if (!resp.ok) throw new Error(resp.status + ' ' + resp.statusText);
                        btn.setAttribute('aria-pressed', on ? 'true' : 'false');
                        btn.classList.toggle('active', on);
                        document.querySelectorAll('video-rtc[data-curve]').forEach(function(el) {
                            el.toggleAttribute('straighten', on);
                        });
                    })
                    .catch(function(err) {
                        console.error('Straighten failed:', err);
                        btn.classList.add('failed');
                        setTimeout(function() { btn.classList.remove('failed'); }, 1500);
                    })
                    .finally(function() { btn.disabled = false; });
            });
        });
    }

    // Full screen of the player box, so the picture keeps its rotation, its
    // lens and the flat view, which the button of the <video> does not do. An
    // iPhone has full screen only for a <video>.
    function wireFullButton() {
        const btn = document.querySelector('.full-btn');
        const player = document.querySelector('.player-container');
        if (!btn || !player) return;
        btn.hidden = !document.fullscreenEnabled;
        btn.addEventListener('click', function() {
            player.requestFullscreen().catch(function(err) { console.error('Full screen failed:', err); });
        });
    }

    // Snapshot button: POST to /api/cameras/{name}/snapshot, flash "Saved!"
    // on the button. Capture is async on the server side — the 200 just
    // acknowledges the request was accepted, not that the file is on disk
    // yet. For snap-ready feedback we already have the SSE snapshot_ready
    // event which refreshes the card's preview.
    function wireSnapButtons() {
        document.querySelectorAll('.snap-btn').forEach(function(btn) {
            btn.addEventListener('click', function(e) {
                e.preventDefault();
                const cam = btn.getAttribute('data-cam');
                if (!cam || btn.disabled) return;
                const original = btn.textContent;
                btn.disabled = true;
                fetch(B + '/api/cameras/' + cam + '/snapshot', { method: 'POST' })
                    .then(function(resp) {
                        if (!resp.ok) throw new Error(resp.status + ' ' + resp.statusText);
                        btn.textContent = '✓ Saved';
                        btn.classList.add('snapped');
                    })
                    .catch(function(err) {
                        console.error('Snapshot failed:', err);
                        btn.textContent = '⚠ Failed';
                    })
                    .finally(function() {
                        setTimeout(function() {
                            btn.textContent = original;
                            btn.classList.remove('snapped');
                            btn.disabled = false;
                        }, 1500);
                    });
            });
        });
    }

    // Record start/stop button. POSTs to /api/cameras/{name}/record with
    // action: "start" | "stop". The server flips the recorder and replies
    // with the resulting recording state; we drive the UI from that (not
    // from the click, which keeps the button honest if the server refuses).
    // SSE recording_state events update this from the other direction
    // when recording state changes out-of-band (OnChange from another
    // client, or via MQTT).
    function wireRecordButtons() {
        document.querySelectorAll('.record-btn').forEach(function(btn) {
            btn.addEventListener('click', function(e) {
                e.preventDefault();
                const cam = btn.getAttribute('data-cam');
                const recording = btn.getAttribute('data-recording') === 'true';
                if (!cam || btn.disabled) return;
                btn.disabled = true;
                fetch(B + '/api/cameras/' + cam + '/record', {
                    method: 'POST',
                    headers: { 'Content-Type': 'application/json' },
                    body: JSON.stringify({ action: recording ? 'stop' : 'start' })
                })
                    .then(function(resp) {
                        if (!resp.ok) throw new Error(resp.status + ' ' + resp.statusText);
                        return resp.json();
                    })
                    .then(function(data) {
                        updateRecordingUI(cam, !!data.recording);
                    })
                    .catch(function(err) {
                        console.error('Record toggle failed:', err);
                    })
                    .finally(function() { btn.disabled = false; });
            });
        });
    }

    // Reflect a new recording state in every record button on the page
    // (both the grid pill version and the detail-page labeled version).
    // Called by the click handler and by the SSE recording_state event.
    function updateRecordingUI(camName, recording) {
        document.querySelectorAll('.record-btn[data-cam="' + camName + '"]').forEach(function(btn) {
            btn.setAttribute('data-recording', recording ? 'true' : 'false');
            btn.classList.toggle('on', recording);
            if (btn.textContent.indexOf('Recording') >= 0) {
                btn.textContent = recording ? '⏹ Stop Recording' : '⏺ Start Recording';
            } else {
                btn.textContent = recording ? '⏹' : '⏺';
            }
            btn.setAttribute('title', recording ? 'Stop recording' : 'Start recording');
            btn.setAttribute('aria-label', recording ? 'Stop recording' : 'Start recording');
        });
    }

    // Reconnect button on a tile with no video: the server starts its
    // retry waits again and connects now, then the player does the same.
    // The button stays off for a while, because a connect takes some
    // seconds to give a picture.
    function wireReconnectButtons() {
        document.querySelectorAll('.reconnect-btn').forEach(function(btn) {
            btn.addEventListener('click', function(e) {
                e.preventDefault();
                const cam = btn.getAttribute('data-cam');
                if (!cam || btn.disabled) return;
                btn.disabled = true;
                btn.textContent = 'Reconnecting…';
                const done = function(wait) {
                    setTimeout(function() {
                        btn.disabled = false;
                        btn.textContent = 'Reconnect';
                    }, wait);
                };
                fetch(B + '/api/cameras/' + cam + '/restart', { method: 'POST' })
                    .then(function(resp) {
                        if (!resp.ok) throw new Error(resp.status + ' ' + resp.statusText);
                        const player = btn.parentElement.querySelector('video-rtc');
                        if (player && player.reconnect) player.reconnect();
                        done(15000);
                    })
                    .catch(function(err) {
                        console.error('Reconnect failed:', err);
                        done(0);
                    });
            });
        });
    }

    // Ignore button: POST /api/cameras/{name}/ignore after a confirm.
    // The server drops the camera and persists its MAC; the SSE
    // camera_removed event takes the card off the grid, and the page
    // reloads so the "Ignored cameras" strip picks up the new row.
    function wireIgnoreButtons() {
        document.querySelectorAll('.ignore-btn').forEach(function(btn) {
            btn.addEventListener('click', function(e) {
                e.preventDefault();
                const cam = btn.getAttribute('data-cam');
                const nick = btn.getAttribute('data-nickname') || cam;
                if (!cam || btn.disabled) return;
                if (!confirm('Ignore "' + nick + '"?\n\nThe bridge will stop connecting to it and hide it. You can restore it from the Ignored cameras list at the bottom of the dashboard.')) return;
                btn.disabled = true;
                fetch(B + '/api/cameras/' + cam + '/ignore', { method: 'POST' })
                    .then(function(resp) {
                        if (!resp.ok) throw new Error(resp.status + ' ' + resp.statusText);
                        location.reload();
                    })
                    .catch(function(err) {
                        console.error('Ignore failed:', err);
                        btn.disabled = false;
                    });
            });
        });
    }

    // Restore button on the ignored strip: POST /api/ignored/{mac}/restore.
    // The server rediscovers asynchronously; camera_added reloads the
    // page when the card is back, but drop the row right away so the
    // click visibly did something.
    function wireRestoreButtons() {
        document.querySelectorAll('.restore-btn').forEach(function(btn) {
            btn.addEventListener('click', function(e) {
                e.preventDefault();
                const mac = btn.getAttribute('data-mac');
                if (!mac || btn.disabled) return;
                btn.disabled = true;
                btn.textContent = 'Restoring…';
                fetch(B + '/api/ignored/' + encodeURIComponent(mac) + '/restore', { method: 'POST' })
                    .then(function(resp) {
                        if (!resp.ok) throw new Error(resp.status + ' ' + resp.statusText);
                        const row = btn.closest('tr');
                        if (row) row.remove();
                    })
                    .catch(function(err) {
                        console.error('Restore failed:', err);
                        btn.textContent = 'Restore';
                        btn.disabled = false;
                    });
            });
        });
    }

    // Tile arrangement. The grid is either locked (default once you've
    // locked it) or arranging: in arranging mode each card shows a ⠿
    // handle, and dragging the handle moves the card. Pointer events
    // rather than HTML5 drag-and-drop so it works on touch screens.
    // The order is saved server-side (PUT /api/layout) after every
    // drop, and the lock button saves the lock flag, so every browser
    // sees the same grid.
    function currentOrder() {
        return Array.prototype.map.call(document.querySelectorAll('#camera-grid .camera-card'), function(card) {
            return card.getAttribute('data-tile');
        });
    }

    // Rotations are read back off the cards so one PUT carries the whole
    // layout: order, lock and every tile's rotation.
    function currentRotation() {
        const rot = {};
        document.querySelectorAll('#camera-grid .camera-card').forEach(function(card) {
            const preview = card.querySelector('.camera-preview');
            const deg = preview ? parseInt(preview.getAttribute('data-rot') || '0', 10) : 0;
            if (deg) rot[card.getAttribute('data-tile')] = deg;
        });
        return rot;
    }

    function saveLayout(locked) {
        return fetch(B + '/api/layout', {
            method: 'PUT',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ order: currentOrder(), locked: locked, rotation: currentRotation() })
        }).then(function(resp) {
            if (!resp.ok) throw new Error(resp.status + ' ' + resp.statusText);
            return resp.json();
        });
    }

    // Rotate button (arranging mode only): quarter turn per click,
    // applied to the preview at once and saved with the layout.
    function wireRotateButtons() {
        document.querySelectorAll('.rotate-btn').forEach(function(btn) {
            btn.addEventListener('click', function(e) {
                e.preventDefault();
                e.stopPropagation();
                const card = btn.closest('.camera-card');
                const preview = card ? card.querySelector('.camera-preview') : null;
                if (!preview) return;
                const next = (parseInt(preview.getAttribute('data-rot') || '0', 10) + 90) % 360;
                preview.setAttribute('data-rot', String(next));
                saveLayout(false).catch(function(err) { console.error('Saving rotation failed:', err); });
            });
        });
    }

    function wireLockButton() {
        const btn = document.getElementById('lock-btn');
        const grid = document.getElementById('camera-grid');
        if (!btn || !grid) return;
        btn.addEventListener('click', function(e) {
            e.preventDefault();
            if (btn.disabled) return;
            const locked = btn.getAttribute('data-locked') !== 'true';
            btn.disabled = true;
            saveLayout(locked)
                .then(function() {
                    btn.setAttribute('data-locked', locked ? 'true' : 'false');
                    btn.textContent = locked ? '🔒 Locked' : '🔓 Arrange';
                    btn.title = locked ? 'Tiles are locked; click to arrange' : 'Drag the ⠿ handle to arrange; click to lock';
                    grid.classList.toggle('locked', locked);
                    grid.classList.toggle('arranging', !locked);
                })
                .catch(function(err) { console.error('Lock toggle failed:', err); })
                .finally(function() { btn.disabled = false; });
        });
    }

    function wireDragHandles() {
        const grid = document.getElementById('camera-grid');
        if (!grid) return;
        let dragging = null;

        // Find the card under the pointer, ignoring the one being dragged.
        function cardAt(x, y) {
            const el = document.elementFromPoint(x, y);
            const card = el && el.closest ? el.closest('.camera-card') : null;
            return (card && card !== dragging && card.parentNode === grid) ? card : null;
        }

        grid.addEventListener('pointerdown', function(e) {
            const handle = e.target.closest ? e.target.closest('.drag-handle') : null;
            if (!handle || !grid.classList.contains('arranging')) return;
            dragging = handle.closest('.camera-card');
            if (!dragging) return;
            e.preventDefault();
            dragging.classList.add('dragging');
            handle.setPointerCapture(e.pointerId);
        });

        grid.addEventListener('pointermove', function(e) {
            if (!dragging) return;
            e.preventDefault();
            const target = cardAt(e.clientX, e.clientY);
            if (!target) return;
            // Drop before the target when the pointer is in its first
            // half (reading order), after it otherwise.
            const rect = target.getBoundingClientRect();
            const before = (e.clientY < rect.top + rect.height / 2) ||
                (e.clientY < rect.bottom && e.clientX < rect.left + rect.width / 2);
            if (before) {
                grid.insertBefore(dragging, target);
            } else {
                grid.insertBefore(dragging, target.nextSibling);
            }
        });

        function endDrag(e) {
            if (!dragging) return;
            dragging.classList.remove('dragging');
            dragging = null;
            saveLayout(false).catch(function(err) { console.error('Saving layout failed:', err); });
        }
        grid.addEventListener('pointerup', endDrag);
        grid.addEventListener('pointercancel', endDrag);
    }

    // Light/dark toggle. The <head> applies the saved choice before
    // first paint; this just flips and remembers it. With nothing saved
    // the stylesheet follows the OS.
    function wireThemeButton() {
        const btn = document.getElementById('theme-btn');
        if (!btn) return;
        btn.addEventListener('click', function() {
            const root = document.documentElement;
            const current = root.getAttribute('data-theme') ||
                (window.matchMedia && window.matchMedia('(prefers-color-scheme: light)').matches ? 'light' : 'dark');
            const next = current === 'light' ? 'dark' : 'light';
            root.setAttribute('data-theme', next);
            try { localStorage.setItem('wb-theme', next); } catch (e) { /* private mode: theme just won't persist */ }
        });
    }

    // Tile size: each click takes the next size. Each browser keeps its own,
    // because a laptop and a large monitor need different sizes. The <head>
    // applies the saved size before the first paint.
    function wireTilesButton() {
        const btn = document.getElementById('tiles-btn');
        if (!btn) return;
        const root = document.documentElement;
        const sizes = ['small', 'medium', 'large'];
        const current = function() { return Math.max(0, sizes.indexOf(root.getAttribute('data-tiles'))); };
        const label = function() { btn.textContent = '▦ ' + ['Small', 'Medium', 'Large'][current()]; };
        label();
        btn.addEventListener('click', function() {
            const next = sizes[(current() + 1) % sizes.length];
            root.setAttribute('data-tiles', next);
            label();
            try { localStorage.setItem('wb-tiles', next); } catch (e) { /* private mode: the size is not kept */ }
        });
    }

    // Filter box: hides cards whose nickname / model / IP don't contain
    // the text. Purely client-side; nothing is sent to the server.
    function wireSearch() {
        const input = document.getElementById('search');
        if (!input) return;
        input.addEventListener('input', function() {
            const q = input.value.trim().toLowerCase();
            document.querySelectorAll('#camera-grid .camera-card').forEach(function(card) {
                const hay = (card.getAttribute('data-search') || '').toLowerCase();
                card.hidden = q !== '' && hay.indexOf(q) < 0;
            });
        });
    }

    // Header chips are counted from the badges on the page, so they
    // stay right as SSE events change cards without a reload.
    function refreshChips() {
        const set = function(key, n) {
            const chip = document.querySelector('.chip[data-chip="' + key + '"]');
            if (!chip) return;
            chip.querySelector('b').textContent = n;
            chip.classList.toggle('zero', n === 0);
        };
        set('cameras', document.querySelectorAll('#camera-grid .camera-card').length);
        set('live', document.querySelectorAll('#camera-grid .video-badge.live').length);
        set('no_video', document.querySelectorAll('#camera-grid .video-badge.no_video').length);
    }

    // Rediscover button: POST /api/discover to kick a Wyze API refresh.
    // The discovery pass is async on the server — camera state updates
    // arrive over SSE as cameras come online, so we just flash the
    // button and let the grid rewire itself.
    function wireDiscoverButton() {
        const btn = document.getElementById('discover-btn');
        if (!btn) return;
        btn.addEventListener('click', function(e) {
            e.preventDefault();
            if (btn.disabled) return;
            btn.disabled = true;
            const originalText = btn.textContent;
            btn.textContent = '↻ Discovering…';
            fetch(B + '/api/discover', { method: 'POST' })
                .then(function(resp) {
                    if (!resp.ok) throw new Error(resp.status + ' ' + resp.statusText);
                })
                .catch(function(err) {
                    console.error('Rediscover failed:', err);
                })
                .finally(function() {
                    setTimeout(function() {
                        btn.disabled = false;
                        btn.textContent = originalText;
                    }, 2000);
                });
        });
    }

    // Initialize
    function init() {
        connectSSE();
        wireCopyButtons();
        wireSnapButtons();
        wireRecordButtons();
        wireIgnoreButtons();
        wireReconnectButtons();
        wirePlayButtons();
        wireRestoreButtons();
        wirePropertyButtons();
        wireStraightenButton();
        wireFullButton();
        wireSettingsDrawer();
        wireRebootButtons();
        wirePinForms();
        wireRulesForm();
        wireQualityTable();
        wireONVIFPorts();
        wireLockButton();
        wireDragHandles();
        wireRotateButtons();
        wireThemeButton();
        wireTilesButton();
        wireSearch();
        wireDiscoverButton();
        initPTZ();
        initSpeak();
    }

    if (document.readyState === 'loading') {
        document.addEventListener('DOMContentLoaded', init);
    } else {
        init();
    }

    // ── Pan / tilt (camera detail page) ────────────────────────────
    // Press-and-hold: "move" on press, "stop" on release. The motor
    // keeps turning until stopped or it reaches a travel limit.
    function initPTZ() {
        var box = document.querySelector('.ptz[data-cam]');
        if (!box) return;
        var cam = box.getAttribute('data-cam');
        var posEl = box.querySelector('.ptz-pos');
        // Only a TUTK camera has a speed, a home position and a position
        // to read.
        var speedEl = box.querySelector('.ptz-speed input');
        var stepEl = box.querySelector('.ptz-step');
        var stepKey = 'wb-ptz-step-' + cam;
        try {
            var saved = localStorage.getItem(stepKey);
            if (saved && stepEl.querySelector('option[value="' + saved + '"]')) stepEl.value = saved;
        } catch (e) { /* not kept */ }
        stepEl.addEventListener('change', function() {
            try { localStorage.setItem(stepKey, stepEl.value); } catch (e) { /* not kept */ }
        });
        var moving = null;
        var pending = [];   // cancel functions for hold timers not yet fired
        var chain = Promise.resolve();

        // Commands go out one at a time, so a stop can never reach the
        // camera before the move it ends. A failed command does not stop
        // the ones after it.
        function api(body) {
            var p = chain.then(function() {
                return fetch(B + '/api/cameras/' + cam + '/ptz', {
                    method: 'POST',
                    headers: { 'Content-Type': 'application/json' },
                    body: JSON.stringify(body)
                }).then(function(r) {
                    return r.json().then(function(j) {
                        if (!r.ok) throw new Error(j.error || r.statusText);
                        return j;
                    });
                });
            });
            chain = p.catch(function() {});
            return p;
        }

        function refresh() {
            if (!speedEl) return;
            fetch(B + '/api/cameras/' + cam + '/ptz').then(function(r) {
                return r.ok ? r.json() : null;
            }).then(function(j) {
                if (j && j.position) {
                    posEl.textContent = 'pan ' + j.position.horizontal + '\u00b0 \u00b7 tilt ' + j.position.vertical + '\u00b0';
                }
            }).catch(function() {});
        }

        function showError(err) {
            posEl.textContent = err.message;
        }

        function start(dir) {
            if (moving === dir) return;
            moving = dir;
            var body = { action: 'move', direction: dir };
            if (speedEl) body.speed = parseInt(speedEl.value, 10);
            api(body).catch(showError);
        }

        function stop() {
            if (!moving) return;
            moving = null;
            api({ action: 'move', direction: 'stop' }).then(function() {
                setTimeout(refresh, 400);
            }).catch(showError);
        }

        // Tap = one step of the chosen degrees (one request, latency-proof);
        // hold past HOLD_MS = continuous move until release.
        var HOLD_MS = 300;
        box.querySelectorAll('.ptz-btn[data-dir]').forEach(function(btn) {
            var dir = btn.getAttribute('data-dir');
            var holdTimer = null;
            pending.push(function() {
                if (holdTimer) { clearTimeout(holdTimer); holdTimer = null; }
                btn.classList.remove('active');
            });
            btn.addEventListener('pointerdown', function(e) {
                e.preventDefault();
                if (btn.setPointerCapture) btn.setPointerCapture(e.pointerId);
                btn.classList.add('active');
                holdTimer = setTimeout(function() {
                    holdTimer = null;
                    start(dir);
                }, HOLD_MS);
            });
            function release() {
                btn.classList.remove('active');
                if (holdTimer) {
                    clearTimeout(holdTimer);
                    holdTimer = null;
                    api({ action: 'step', direction: dir, degrees: parseInt(stepEl.value, 10) }).then(function() {
                        setTimeout(refresh, 1500);
                    }).catch(showError);
                    return;
                }
                stop();
            }
            btn.addEventListener('pointerup', release);
            ['pointercancel', 'lostpointercapture'].forEach(function(ev) {
                btn.addEventListener(ev, function() {
                    if (holdTimer) { clearTimeout(holdTimer); holdTimer = null; btn.classList.remove('active'); return; }
                    btn.classList.remove('active');
                    stop();
                });
            });
            btn.addEventListener('contextmenu', function(e) { e.preventDefault(); });
        });

        var home = box.querySelector('[data-ptz-home]');
        if (home) {
            home.addEventListener('click', function() {
                posEl.textContent = speedEl ? 'recalibrating\u2026' : 'going home\u2026';
                api({ action: 'home' }).then(function() {
                    if (speedEl) setTimeout(refresh, 20000);
                    else posEl.textContent = '';
                }).catch(showError);
            });
        }

        var keys = { ArrowLeft: 'left', ArrowRight: 'right', ArrowUp: 'up', ArrowDown: 'down' };
        document.addEventListener('keydown', function(e) {
            var dir = keys[e.key];
            if (!dir || e.target.closest('input, textarea, select, [role="tab"]')) return;
            e.preventDefault();
            start(dir);
        });
        document.addEventListener('keyup', function(e) {
            if (keys[e.key]) stop();
        });
        window.addEventListener('blur', function() {
            pending.forEach(function(cancel) { cancel(); });
            stop();
        });

        refresh();
    }


    // ── Voice message (camera detail page) ───────────────────────────
    // Record with the browser microphone (requires https or localhost) or
    // pick a file; the bridge plays it out of the camera speaker.
    function initSpeak() {
        var box = document.querySelector('.speak[data-cam]');
        if (!box) return;
        var cam = box.getAttribute('data-cam');
        var status = box.querySelector('.speak-status');
        var recBtn = box.querySelector('.speak-rec');
        var fileIn = box.querySelector('.speak-file');
        box.querySelector('.speak-upload').addEventListener('click', function() { fileIn.click(); });
        var recorder = null, chunks = [], timer = null;

        function send(blob, filename) {
            var fd = new FormData();
            fd.append('audio', blob, filename);
            status.textContent = 'sending\u2026';
            fetch(B + '/api/cameras/' + cam + '/speak', { method: 'POST', body: fd })
                .then(function(r) { return r.json().then(function(j) {
                    if (!r.ok) throw new Error(j.error || r.statusText);
                    return j;
                }); })
                .then(function(j) {
                    status.textContent = 'playing (' + j.seconds.toFixed(1) + 's)';
                    setTimeout(function() { status.textContent = ''; }, (j.seconds + 2) * 1000);
                })
                .catch(function(err) { status.textContent = err.message; });
        }

        function stopRec() {
            if (recorder && recorder.state === 'recording') recorder.stop();
            clearTimeout(timer);
        }

        recBtn.addEventListener('click', function() {
            if (recorder && recorder.state === 'recording') { stopRec(); return; }
            if (!navigator.mediaDevices || !window.MediaRecorder) {
                status.textContent = 'recording needs https (use the public URL) or a file';
                return;
            }
            // One recorder at a time: no second click while the browser
            // asks for the microphone.
            recBtn.disabled = true;
            navigator.mediaDevices.getUserMedia({ audio: true }).then(function(stream) {
                var rec = new MediaRecorder(stream);
                chunks = [];
                recorder = rec;
                rec.ondataavailable = function(e) { if (e.data.size) chunks.push(e.data); };
                rec.onstop = function() {
                    stream.getTracks().forEach(function(t) { t.stop(); });
                    recBtn.classList.remove('on');
                    recBtn.innerHTML = '&#127908; Record';
                    send(new Blob(chunks, { type: rec.mimeType }), 'message.webm');
                };
                rec.start();
                recBtn.disabled = false;
                recBtn.classList.add('on');
                recBtn.innerHTML = '&#9209; Stop &amp; send';
                status.textContent = 'recording\u2026 (max 60s)';
                timer = setTimeout(stopRec, 60000);
            }).catch(function(err) {
                recBtn.disabled = false;
                status.textContent = 'microphone: ' + err.message;
            });
        });

        fileIn.addEventListener('change', function() {
            if (fileIn.files.length) send(fileIn.files[0], fileIn.files[0].name);
            fileIn.value = '';
        });
    }

})();
