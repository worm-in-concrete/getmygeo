// ui/config.js — страница настроек getmygeo (чистый DOM через h()).
//
// Не знает про LuCI, ubus и UCI. Вся работа с хранилищем
// передаётся снаружи через колбэки onSave / onReset / onPingProxy.

import { h } from './h.js';
import {
    DEFAULT_GLOBAL,
    DEFAULT_SANDBOX,
    HOOK_TYPES,
    HOOK_ACTIONS,
    DAE_HOOK_ACTIONS,
    parsePathList,
    parseTokenList,
    validateConfig,
} from '../core/config-validators.js';

function tr(s) {
    return typeof _ === 'function' ? _(s) : s;
}

function cloneState(data) {
    var g = Object.assign({}, DEFAULT_GLOBAL, (data && data.global) || {});
    var sbSrc = (data && data.sandbox) || {};
    var sb = {};
    Object.keys(DEFAULT_SANDBOX).forEach(function (k) {
        var parsed = parsePathList(sbSrc[k]);
        sb[k] = parsed.length > 0 ? parsed : DEFAULT_SANDBOX[k].slice();
    });
    var hooks = Array.isArray(data && data.hooks)
        ? data.hooks.map(function (hk) {
            return {
                section: hk.section || null,
                name: hk.name || '',
                enabled: hk.enabled !== false,
                type: hk.type || 'service',
                target: hk.target || '',
                action: hk.action || 'reload',
                command: hk.command || '',
                debounce: hk.debounce === undefined || hk.debounce === null ? 3 : hk.debounce,
                list: parseTokenList(hk.list),
                group: parseTokenList(hk.group),
            };
        })
        : [];
    return { global: g, sandbox: sb, hooks: hooks };
}

function formatMetaSummary(version, versionError) {
    if (versionError) {
        return {
            text: tr('Daemon unavailable: ') + versionError,
            isError: true,
        };
    }
    var d = version && version.data ? version.data : version;
    if (!d || typeof d !== 'object') {
        return { text: '', isError: false };
    }
    var parts = [];
    if (d.version) parts.push('v' + d.version);
    if (d.go) parts.push(d.go);
    if (d.os && d.arch) parts.push(d.os + '/' + d.arch);
    return { text: parts.join(' · '), isError: false };
}

function makeToggleField(label, checked, help, onChange) {
    var input = h('input', {
        'type': 'checkbox',
        'onchange': function () { onChange(!!input.checked); },
    });
    input.checked = !!checked;
    var errEl = h('div', { 'class': 'gmg-field__error' });
    var el = h('div', { 'class': 'gmg-field' }, [
        h('label', { 'class': 'gmg-field__label' }, label),
        h('div', { 'class': 'gmg-toggle-wrap' }, [
            h('label', { 'class': 'gmg-toggle' }, [
                input,
                h('span', { 'class': 'gmg-toggle__slider' }),
            ]),
        ]),
        help ? h('div', { 'class': 'gmg-field__help' }, help) : null,
        errEl,
    ]);
    return { el: el, input: input, errEl: errEl };
}

function makeTextField(opts) {
    var input = h('input', {
        'type': opts.type || 'text',
        'class': 'cbi-input-text gmg-field__input',
        'value': opts.value === undefined || opts.value === null ? '' : String(opts.value),
        'placeholder': opts.placeholder || '',
        'min': opts.min !== undefined ? String(opts.min) : null,
        'max': opts.max !== undefined ? String(opts.max) : null,
        'step': opts.type === 'number' ? '1' : null,
        'oninput': function () {
            if (opts.onInput) opts.onInput(input.value);
        },
    });
    var errEl = h('div', { 'class': 'gmg-field__error' });
    var el = h('div', {
        'class': 'gmg-field' + (opts.full ? ' gmg-field--full' : ''),
    }, [
        h('label', { 'class': 'gmg-field__label' }, opts.label),
        input,
        opts.help ? h('div', { 'class': 'gmg-field__help' }, opts.help) : null,
        errEl,
    ]);
    return { el: el, input: input, errEl: errEl };
}

function makeSelectField(opts) {
    var select = h('select', {
        'class': 'cbi-input-select gmg-field__input',
        'onchange': function () {
            if (opts.onChange) opts.onChange(select.value);
        },
    }, (opts.options || []).map(function (o) {
        var opt = h('option', { 'value': o.value }, o.label);
        if (String(o.value) === String(opts.value)) opt.selected = true;
        return opt;
    }));
    var errEl = h('div', { 'class': 'gmg-field__error' });
    var el = h('div', { 'class': 'gmg-field' }, [
        h('label', { 'class': 'gmg-field__label' }, opts.label),
        select,
        opts.help ? h('div', { 'class': 'gmg-field__help' }, opts.help) : null,
        errEl,
    ]);
    return { el: el, input: select, errEl: errEl };
}

function makePathListEditor(opts) {
    var listEl = h('div', { 'class': 'gmg-path-list' });
    var errEl = h('div', { 'class': 'gmg-field__error' });
    var values = opts.values.slice();

    function sync() {
        opts.onChange(values.slice());
    }

    function renderRows() {
        listEl.innerHTML = '';
        if (values.length === 0) {
            listEl.appendChild(
                h('div', { 'class': 'gmg-path-list__empty' }, opts.emptyText || tr('No directories configured'))
            );
            return;
        }
        values.forEach(function (val, idx) {
            var input = h('input', {
                'type': 'text',
                'class': 'cbi-input-text gmg-field__input gmg-path-row__input',
                'value': val,
                'placeholder': opts.placeholder || '/path/to/dir',
                'oninput': function () {
                    values[idx] = input.value;
                    sync();
                },
            });
            var removeBtn = h('button', {
                'type': 'button',
                'class': 'cbi-button gmg-btn gmg-btn--danger gmg-path-row__del',
                'title': tr('Remove path'),
                'onclick': function () {
                    values.splice(idx, 1);
                    renderRows();
                    sync();
                },
            }, '×');
            if (opts.required && values.length <= 1) {
                removeBtn.disabled = true;
            }
            listEl.appendChild(h('div', { 'class': 'gmg-path-row' }, [input, removeBtn]));
        });
    }

    var addBtn = h('button', {
        'type': 'button',
        'class': 'cbi-button gmg-btn gmg-path-list__add',
        'onclick': function () {
            values.push('');
            renderRows();
            sync();
            var inputs = listEl.querySelectorAll('input');
            if (inputs.length > 0) inputs[inputs.length - 1].focus();
        },
    }, tr('+ Add path'));

    renderRows();

    var el = h('div', { 'class': 'gmg-field gmg-field--full gmg-path-editor' }, [
        h('div', { 'class': 'gmg-path-editor__head' }, [
            h('label', { 'class': 'gmg-field__label' }, opts.label),
            addBtn,
        ]),
        listEl,
        opts.help ? h('div', { 'class': 'gmg-field__help' }, opts.help) : null,
        errEl,
    ]);

    return { el: el, errEl: errEl };
}

var SCOPE_TOKEN_RE = /^(\*|[A-Za-z0-9_.-]{1,64})$/;

function normalizeTokenList(arr) {
    var seen = Object.create(null);
    var out = [];
    (Array.isArray(arr) ? arr : []).forEach(function (raw) {
        var t = String(raw || '').trim();
        if (!t || seen[t]) return;
        seen[t] = true;
        out.push(t);
    });
    return out;
}

function makeScopePicker(opts) {
    var errEl = h('div', { 'class': 'gmg-field__error' });
    var selected = normalizeTokenList(opts.value);
    var available = normalizeTokenList(opts.available);
    var selectedEl = h('div', { 'class': 'gmg-scope-picker__selected' });
    var poolEl = h('div', { 'class': 'gmg-scope-picker__pool' });
    var allBtn;
    var clearBtn;

    var customInput = h('input', {
        'type': 'text',
        'class': 'cbi-input-text gmg-input gmg-scope-picker__input',
        'placeholder': opts.placeholder || tr('Add custom...'),
        'onkeydown': function (ev) {
            if (ev.key === 'Enter') {
                ev.preventDefault();
                addCustom();
            }
        },
    });

    function commit(next) {
        selected = normalizeTokenList(next);
        if (opts.onChange) opts.onChange(selected.slice());
        render();
    }

    function addToken(tok) {
        var t = String(tok || '').trim();
        if (!t) return;
        if (t === '*') {
            commit(['*']);
            return;
        }
        var next = selected.filter(function (x) { return x !== '*'; });
        if (next.indexOf(t) < 0) next.push(t);
        commit(next);
    }

    function removeToken(tok) {
        commit(selected.filter(function (x) { return x !== tok; }));
    }

    function addCustom() {
        var tokens = parseTokenList(customInput.value);
        if (tokens.length === 0) return;
        for (var i = 0; i < tokens.length; i++) {
            if (!SCOPE_TOKEN_RE.test(tokens[i])) {
                setFieldError(errEl, tr('Only letters, digits, _, ., - or * are allowed'));
                return;
            }
        }
        setFieldError(errEl, '');
        customInput.value = '';
        if (tokens.indexOf('*') >= 0) {
            commit(['*']);
            return;
        }
        var next = selected.filter(function (x) { return x !== '*'; });
        tokens.forEach(function (t) {
            if (next.indexOf(t) < 0) next.push(t);
        });
        commit(next);
    }

    allBtn = h('button', {
        'type': 'button',
        'class': 'cbi-button gmg-btn gmg-scope-picker__ctrl',
        'onclick': function () {
            if (selected.length === 1 && selected[0] === '*') {
                commit([]);
            } else {
                commit(['*']);
            }
        },
    }, tr('All (*)'));

    clearBtn = h('button', {
        'type': 'button',
        'class': 'cbi-button gmg-btn gmg-scope-picker__ctrl',
        'onclick': function () { commit([]); },
    }, tr('Clear'));

    var addBtn = h('button', {
        'type': 'button',
        'class': 'cbi-button gmg-btn gmg-scope-picker__add-btn',
        'title': tr('Add'),
        'onclick': addCustom,
    }, '+');

    function render() {
        var isAll = selected.indexOf('*') >= 0;
        allBtn.className = 'cbi-button gmg-btn gmg-scope-picker__ctrl' + (isAll ? ' gmg-scope-picker__ctrl--active' : '');
        clearBtn.style.display = selected.length > 0 ? '' : 'none';

        while (selectedEl.firstChild) selectedEl.removeChild(selectedEl.firstChild);
        if (selected.length === 0) {
            selectedEl.appendChild(h('span', { 'class': 'gmg-scope-picker__empty' }, opts.emptyText || tr('None selected')));
        } else {
            selected.forEach(function (tok) {
                var label = tok === '*' ? tr('* (all)') : tok;
                var textEl = h('span', { 'class': 'gmg-scope-chip__text' });
                textEl.textContent = label;
                var delBtn = h('button', {
                    'type': 'button',
                    'class': 'gmg-scope-chip__del',
                    'title': tr('Remove'),
                    'onclick': function () { removeToken(tok); },
                }, '×');
                delBtn.setAttribute('aria-label', tr('Remove') + ' ' + tok);
                var chip = h('span', {
                    'class': 'gmg-scope-chip gmg-scope-chip--selected' + (tok === '*' ? ' gmg-scope-chip--all' : ''),
                }, [textEl, delBtn]);
                selectedEl.appendChild(chip);
            });
        }

        while (poolEl.firstChild) poolEl.removeChild(poolEl.firstChild);
        var selSet = Object.create(null);
        selected.forEach(function (t) { selSet[t] = true; });
        var remaining = available.filter(function (t) { return !selSet[t]; });
        if (available.length > 0 && remaining.length > 0) {
            poolEl.style.display = '';
            remaining.forEach(function (tok) {
                poolEl.appendChild(h('button', {
                    'type': 'button',
                    'class': 'gmg-scope-chip gmg-scope-chip--avail',
                    'title': tr('Click to select'),
                    'onclick': function () { addToken(tok); },
                }, [
                    h('span', { 'class': 'gmg-scope-chip__plus' }, '+'),
                    h('span', { 'class': 'gmg-scope-chip__text' }, tok),
                ]));
            });
        } else {
            poolEl.style.display = 'none';
        }
    }

    render();

    var el = h('div', { 'class': 'gmg-field gmg-scope-picker' }, [
        h('div', { 'class': 'gmg-scope-picker__head' }, [
            h('label', { 'class': 'gmg-field__label' }, opts.label),
            h('div', { 'class': 'gmg-scope-picker__ctrls' }, [allBtn, clearBtn]),
        ]),
        selectedEl,
        poolEl,
        h('div', { 'class': 'gmg-scope-picker__add' }, [customInput, addBtn]),
        opts.help ? h('div', { 'class': 'gmg-field__help' }, opts.help) : null,
        errEl,
    ]);

    return { el: el, input: customInput, errEl: errEl };
}

function setFieldError(errEl, msg) {
    if (!errEl) return;
    errEl.textContent = msg || '';
}

export function renderPage(opts) {
    var o = opts || {};
    var state = cloneState(o);
    var availableLists = normalizeTokenList(o.availableLists);
    var availableGroups = normalizeTokenList(o.availableGroups);
    var busy = false;

    var statusEl = h('div', { 'class': 'gmg-config__status', 'style': 'display:none;' });
    var saveApplyBtn;
    var saveBtn;
    var resetBtn;
    var proxyPingBtn;
    var proxyPinging = false;

    var globalRefs = {};
    var sandboxRefs = {};
    var hookRefList = [];

    function showStatus(msg, kind) {
        if (!msg) {
            statusEl.style.display = 'none';
            statusEl.textContent = '';
            statusEl.className = 'gmg-config__status';
            return;
        }
        statusEl.textContent = msg;
        statusEl.className = 'gmg-config__status gmg-config__status--' + (kind || 'ok');
        statusEl.style.display = '';
    }

    function setBusy(v) {
        busy = !!v;
        if (saveApplyBtn) saveApplyBtn.disabled = busy;
        if (saveBtn) saveBtn.disabled = busy;
        if (resetBtn) resetBtn.disabled = busy;
        if (proxyPingBtn) proxyPingBtn.disabled = busy || proxyPinging;
    }

    function collectValues() {
        var g = Object.assign({}, state.global);
        g.update_interval = g.update_interval === '' ? '' : Number(g.update_interval);
        g.timeout = g.timeout === '' ? '' : Number(g.timeout);
        g.retries = g.retries === '' ? '' : Number(g.retries);
        g.max_download_mb = g.max_download_mb === '' ? '' : Number(g.max_download_mb);
        g.max_drop_pct = g.max_drop_pct === '' ? '' : Number(g.max_drop_pct);
        g.chunk_mem_mb = g.chunk_mem_mb === '' ? '' : Number(g.chunk_mem_mb);
        g.max_tmp_mb = g.max_tmp_mb === '' ? '' : Number(g.max_tmp_mb);

        var sb = {};
        Object.keys(DEFAULT_SANDBOX).forEach(function (k) {
            sb[k] = (state.sandbox[k] || []).map(function (s) {
                return String(s || '').trim();
            }).filter(Boolean);
        });

        var hooks = state.hooks.map(function (hk) {
            return {
                section: hk.section || null,
                name: String(hk.name || '').trim(),
                enabled: !!hk.enabled,
                type: hk.type,
                target: String(hk.target || '').trim(),
                action: hk.action || 'reload',
                command: String(hk.command || '').trim(),
                debounce: hk.debounce === '' ? 0 : Number(hk.debounce),
                list: parseTokenList(hk.list),
                group: parseTokenList(hk.group),
            };
        });

        return { global: g, sandbox: sb, hooks: hooks };
    }

    function clearErrors() {
        Object.keys(globalRefs).forEach(function (k) { setFieldError(globalRefs[k].errEl, ''); });
        Object.keys(sandboxRefs).forEach(function (k) { setFieldError(sandboxRefs[k].errEl, ''); });
        hookRefList.forEach(function (refs) {
            Object.keys(refs).forEach(function (k) { setFieldError(refs[k].errEl, ''); });
        });
    }

    function applyErrors(errors) {
        clearErrors();
        if (!errors) return;
        Object.keys(errors.global || {}).forEach(function (k) {
            if (globalRefs[k]) setFieldError(globalRefs[k].errEl, errors.global[k]);
        });
        Object.keys(errors.sandbox || {}).forEach(function (k) {
            if (sandboxRefs[k]) setFieldError(sandboxRefs[k].errEl, errors.sandbox[k]);
        });
        (errors.hooks || []).forEach(function (he, idx) {
            var refs = hookRefList[idx];
            if (!refs) return;
            Object.keys(he || {}).forEach(function (k) {
                if (refs[k]) setFieldError(refs[k].errEl, he[k]);
            });
        });
    }

    // ─── General section ───────────────────────────────────────

    globalRefs.auto_update = makeToggleField(
        tr('Auto update'), state.global.auto_update,
        tr('Run periodic background updates for enabled lists'),
        function (v) { state.global.auto_update = v; }
    );
    globalRefs.update_on_boot = makeToggleField(
        tr('Update on boot'), state.global.update_on_boot,
        tr('Trigger an update check shortly after daemon startup'),
        function (v) { state.global.update_on_boot = v; }
    );
    globalRefs.debug = makeToggleField(
        tr('Debug logging'), state.global.debug,
        tr('Emit verbose diagnostic logs'),
        function (v) { state.global.debug = v; }
    );
    globalRefs.update_interval = makeTextField({
        label: tr('Update interval (min)'), type: 'number', min: 1,
        value: state.global.update_interval,
        onInput: function (v) { state.global.update_interval = v; },
    });
    globalRefs.timezone = makeTextField({
        label: tr('Timezone (IANA)'),
        value: state.global.timezone,
        placeholder: o.systemTimezone || 'UTC',
        onInput: function (v) { state.global.timezone = v; },
    });
    globalRefs.daemon_user = makeTextField({
        label: tr('Daemon user'),
        value: state.global.daemon_user,
        placeholder: 'getmygeo',
        help: tr('Requires service restart to take effect'),
        onInput: function (v) { state.global.daemon_user = v; },
    });
    var proxyStatusEl = h('div', { 'class': 'gmg-proxy-status', 'style': 'display:none;' });
    function setProxyStatus(msg, kind) {
        if (!msg) {
            proxyStatusEl.style.display = 'none';
            proxyStatusEl.textContent = '';
            proxyStatusEl.className = 'gmg-proxy-status';
            return;
        }
        proxyStatusEl.textContent = msg;
        proxyStatusEl.className = 'gmg-proxy-status gmg-proxy-status--' + (kind || 'ok');
        proxyStatusEl.style.display = '';
    }
    var proxyInput = h('input', {
        'type': 'text',
        'class': 'cbi-input-text gmg-field__input gmg-proxy-row__input',
        'value': state.global.proxy === undefined || state.global.proxy === null ? '' : String(state.global.proxy),
        'placeholder': 'socks5h://127.0.0.1:1080',
        'oninput': function () {
            state.global.proxy = proxyInput.value;
            setProxyStatus('', 'ok');
        },
    });
    var proxyErrEl = h('div', { 'class': 'gmg-field__error' });
    proxyPingBtn = h('button', {
        'type': 'button',
        'class': 'cbi-button gmg-btn gmg-btn--info gmg-proxy-row__btn',
        'onclick': function () {
            if (busy || proxyPinging) return;
            var raw = String(proxyInput.value || '').trim();
            if (!raw) {
                setProxyStatus(tr('Enter a proxy URL first.'), 'err');
                return;
            }
            if (typeof o.onPingProxy !== 'function') {
                setProxyStatus(tr('Ping is unavailable in this mode.'), 'err');
                return;
            }
            proxyPinging = true;
            proxyPingBtn.disabled = true;
            proxyPingBtn.textContent = tr('Pinging...');
            setProxyStatus('', 'ok');
            Promise.resolve()
                .then(function () { return o.onPingProxy(raw); })
                .then(function (resp) {
                    if (resp && resp.ok === false) {
                        throw new Error(resp.error || tr('Proxy unreachable'));
                    }
                    var d = resp && resp.data ? resp.data : resp;
                    function fmtMs(v) {
                        if (typeof v !== 'number' || !isFinite(v)) return '';
                        if (v < 0.1) return '<0.1 ms';
                        if (v < 10) return v.toFixed(1) + ' ms';
                        return Math.round(v) + ' ms';
                    }
                    var tcpText = d && typeof d.tcp_ms === 'number'
                        ? fmtMs(d.tcp_ms)
                        : (d && typeof d.latency_ms === 'number' ? fmtMs(d.latency_ms) : '');
                    if (d && typeof d.exit_ok === 'boolean') {
                        if (d.exit_ok) {
                            var okParts = [tr('Proxy OK')];
                            var exitText = fmtMs(d.exit_ms);
                            if (exitText || d.status_code) {
                                okParts.push(tr('Exit') + (exitText ? ' ' + exitText : '') + (d.status_code ? ' (HTTP ' + d.status_code + ')' : ''));
                            }
                            if (tcpText) okParts.push('TCP ' + tcpText);
                            setProxyStatus(okParts.join(' · '), 'ok');
                        } else {
                            var warnPrefix = tr('TCP') + (tcpText ? ' ' + tcpText : '') + ' ' + tr('OK');
                            var reason = d.exit_error || tr('outbound request failed');
                            setProxyStatus(warnPrefix + ' · ' + tr('Exit failed: ') + reason, 'warn');
                        }
                    } else {
                        var parts = [tr('Reachable')];
                        if (tcpText) parts.push(tcpText);
                        var text = parts.join(' · ');
                        if (d && d.addr) text += ' (' + d.addr + ')';
                        setProxyStatus(text, 'ok');
                    }
                })
                .catch(function (err) {
                    setProxyStatus((err && err.message) || String(err), 'err');
                })
                .then(function () {
                    proxyPinging = false;
                    proxyPingBtn.disabled = busy;
                    proxyPingBtn.textContent = tr('Ping');
                });
        },
    }, tr('Ping'));
    globalRefs.proxy = {
        input: proxyInput,
        errEl: proxyErrEl,
        el: h('div', { 'class': 'gmg-field' }, [
            h('label', { 'class': 'gmg-field__label' }, tr('Global proxy')),
            h('div', { 'class': 'gmg-proxy-row' }, [
                proxyInput,
                proxyPingBtn,
            ]),
            proxyStatusEl,
            proxyErrEl,
        ]),
    };
    globalRefs.user_agent = makeTextField({
        label: tr('User-Agent'),
        value: state.global.user_agent,
        placeholder: 'getmygeo',
        onInput: function (v) { state.global.user_agent = v; },
    });
    globalRefs.timeout = makeTextField({
        label: tr('HTTP timeout (sec)'), type: 'number', min: 1,
        value: state.global.timeout,
        onInput: function (v) { state.global.timeout = v; },
    });
    globalRefs.retries = makeTextField({
        label: tr('Retries'), type: 'number', min: 0, max: 10,
        value: state.global.retries,
        help: tr('0 disables transient retries (0–10)'),
        onInput: function (v) { state.global.retries = v; },
    });
    globalRefs.max_download_mb = makeTextField({
        label: tr('Max download size (MiB)'), type: 'number', min: 1,
        value: state.global.max_download_mb,
        onInput: function (v) { state.global.max_download_mb = v; },
    });
    globalRefs.max_drop_pct = makeTextField({
        label: tr('Max record drop (%)'), type: 'number', min: 1, max: 99,
        value: state.global.max_drop_pct,
        help: tr('Reject updates dropping more than this percent (1–99)'),
        onInput: function (v) { state.global.max_drop_pct = v; },
    });
    globalRefs.chunk_mem_mb = makeTextField({
        label: tr('Chunk memory budget (MiB)'), type: 'number', min: 1, max: 2048,
        value: state.global.chunk_mem_mb,
        onInput: function (v) { state.global.chunk_mem_mb = v; },
    });
    globalRefs.max_tmp_mb = makeTextField({
        label: tr('Max temp workspace (MiB)'), type: 'number', min: 0,
        value: state.global.max_tmp_mb,
        help: tr('0 means unlimited'),
        onInput: function (v) { state.global.max_tmp_mb = v; },
    });

    var generalSection = h('section', { 'class': 'gmg-section' }, [
        h('div', { 'class': 'gmg-section__head' }, [
            h('span', { 'class': 'gmg-section__title' }, tr('General')),
        ]),
        h('div', { 'class': 'gmg-config__card' }, [
            h('div', { 'class': 'gmg-config__group' }, [
                h('div', { 'class': 'gmg-config__group-title' }, tr('Schedule & runtime')),
                h('div', { 'class': 'gmg-config__toggles' }, [
                    globalRefs.auto_update.el,
                    globalRefs.update_on_boot.el,
                    globalRefs.debug.el,
                ]),
                h('div', { 'class': 'gmg-modal__grid gmg-config__grid' }, [
                    globalRefs.update_interval.el,
                    globalRefs.timezone.el,
                    globalRefs.daemon_user.el,
                ]),
            ]),
            h('div', { 'class': 'gmg-config__divider' }),
            h('div', { 'class': 'gmg-config__group' }, [
                h('div', { 'class': 'gmg-config__group-title' }, tr('Network')),
                h('div', { 'class': 'gmg-modal__grid gmg-config__grid' }, [
                    globalRefs.proxy.el,
                    globalRefs.user_agent.el,
                    globalRefs.timeout.el,
                    globalRefs.retries.el,
                ]),
            ]),
            h('div', { 'class': 'gmg-config__divider' }),
            h('div', { 'class': 'gmg-config__group' }, [
                h('div', { 'class': 'gmg-config__group-title' }, tr('Limits')),
                h('div', { 'class': 'gmg-modal__grid gmg-config__grid' }, [
                    globalRefs.max_download_mb.el,
                    globalRefs.max_drop_pct.el,
                    globalRefs.chunk_mem_mb.el,
                    globalRefs.max_tmp_mb.el,
                ]),
            ]),
        ]),
    ]);

    // ─── Sandbox section ───────────────────────────────────────

    var sandboxSpecs = [
        {
            key: 'path_output_dir',
            label: tr('Output directories'),
            required: true,
            placeholder: '/usr/share/v2ray',
            help: tr('Compiled lists (.dat, .mrs, .json, .txt, etc.)'),
        },
        {
            key: 'path_configs_dir',
            label: tr('Config directories'),
            required: true,
            placeholder: '/etc/sing-box',
            help: tr('VPN core directories (used as default for .srs)'),
        },
        {
            key: 'path_input_dir',
            label: tr('Input directories (read-only, optional)'),
            required: false,
            placeholder: '/etc/getmygeo/input',
            help: tr('Local source files for lists. Never modified by the daemon.'),
        },
        {
            key: 'path_tmp_dir',
            label: tr('Temp directories'),
            required: true,
            placeholder: '/tmp/getmygeo',
            help: tr('Temporary downloads and external sort scratch files'),
        },
        {
            key: 'path_state_dir',
            label: tr('State directories'),
            required: true,
            placeholder: '/var/lib/getmygeo',
            help: tr('Persistent metadata (state.json and .idx sidecars)'),
        },
    ];

    var sandboxEditors = sandboxSpecs.map(function (spec) {
        var editor = makePathListEditor({
            label: spec.label,
            values: state.sandbox[spec.key],
            required: spec.required,
            placeholder: spec.placeholder,
            help: spec.help,
            emptyText: tr('Not configured'),
            onChange: function (nextList) {
                state.sandbox[spec.key] = nextList;
            },
        });
        sandboxRefs[spec.key] = editor;
        return editor.el;
    });

    var sandboxSection = h('section', { 'class': 'gmg-section' }, [
        h('div', { 'class': 'gmg-section__head' }, [
            h('span', { 'class': 'gmg-section__title' }, tr('Sandbox directories')),
        ]),
        h('div', { 'class': 'gmg-config__card' }, [
            h('p', { 'class': 'gmg-config__note' },
                tr('Multiple directories per category are supported. Changing sandbox roots takes effect on Save & Apply.')),
            h('div', { 'class': 'gmg-config__paths' }, sandboxEditors),
        ]),
    ]);

    // ─── Hooks section ─────────────────────────────────────────

    var hooksListEl = h('div', { 'class': 'gmg-hooks-list' });

    function renderHooks() {
        hooksListEl.innerHTML = '';
        hookRefList = [];

        if (state.hooks.length === 0) {
            hooksListEl.appendChild(
                h('div', { 'class': 'gmg-hooks-empty' }, [
                    h('span', { 'class': 'gmg-hooks-empty__text' }, tr('No post-update hooks configured')),
                    h('span', { 'class': 'gmg-hooks-empty__hint' }, tr('Use "+ Add hook" to reload services or run scripts after updates.')),
                ])
            );
            return;
        }

        state.hooks.forEach(function (hk, idx) {
            var refs = {};
            var actionOpts = (hk.type === 'dae' ? DAE_HOOK_ACTIONS : HOOK_ACTIONS).map(function (a) {
                return { value: a, label: a };
            });

            var titleEl = h('span', { 'class': 'gmg-hook-card__title' },
                hk.name ? hk.name : tr('Hook #') + (idx + 1));
            var badgeEl = h('span', {
                'class': 'gmg-hook-card__state' + (hk.enabled ? ' gmg-hook-card__state--on' : ''),
            }, hk.enabled ? tr('enabled') : tr('disabled'));
            var cardEl;

            var enabledInput = h('input', {
                'type': 'checkbox',
                'onchange': function () {
                    hk.enabled = !!enabledInput.checked;
                    badgeEl.textContent = hk.enabled ? tr('enabled') : tr('disabled');
                    badgeEl.className = 'gmg-hook-card__state' + (hk.enabled ? ' gmg-hook-card__state--on' : '');
                    if (cardEl) {
                        cardEl.className = 'gmg-hook-card' + (hk.enabled ? '' : ' gmg-hook-card--disabled');
                    }
                },
            });
            enabledInput.checked = !!hk.enabled;
            var enabledErrEl = h('div', { 'class': 'gmg-field__error' });
            refs.enabled = { input: enabledInput, errEl: enabledErrEl };

            refs.name = makeTextField({
                label: tr('Name'),
                value: hk.name,
                placeholder: 'reload_dnsmasq',
                onInput: function (v) {
                    hk.name = v;
                    var trimmed = String(v || '').trim();
                    titleEl.textContent = trimmed ? trimmed : tr('Hook #') + (idx + 1);
                },
            });
            refs.type = makeSelectField({
                label: tr('Type'),
                value: hk.type,
                options: HOOK_TYPES.map(function (t) { return { value: t, label: t }; }),
                onChange: function (v) {
                    hk.type = v;
                    if (v === 'dae' && DAE_HOOK_ACTIONS.indexOf(hk.action) < 0) {
                        hk.action = 'reload';
                    }
                    renderHooks();
                },
            });
            refs.action = makeSelectField({
                label: tr('Action'),
                value: hk.action,
                options: actionOpts,
                onChange: function (v) { hk.action = v; },
            });
            refs.target = makeTextField({
                label: hk.type === 'script' ? tr('Script path') : tr('Service name'),
                value: hk.target,
                placeholder: hk.type === 'script' ? '/etc/getmygeo/hook.sh' : 'dnsmasq',
                onInput: function (v) { hk.target = v; },
            });
            refs.command = makeTextField({
                label: tr('Shell command'),
                value: hk.command,
                placeholder: '/etc/init.d/dnsmasq reload',
                full: true,
                onInput: function (v) { hk.command = v; },
            });
            refs.debounce = makeTextField({
                label: tr('Debounce (sec)'), type: 'number', min: 0, max: 300,
                value: hk.debounce,
                onInput: function (v) { hk.debounce = v; },
            });
            refs.list = makeScopePicker({
                label: tr('Lists'),
                value: hk.list,
                available: availableLists,
                placeholder: tr('Add list name or *'),
                emptyText: tr('No lists selected'),
                help: availableLists.length > 0
                    ? tr('Click a list below to add it, or use All (*).')
                    : tr('Type list names or click All (*).'),
                onChange: function (next) { hk.list = next; },
            });
            refs.group = makeScopePicker({
                label: tr('Groups'),
                value: hk.group,
                available: availableGroups,
                placeholder: tr('Add group name or *'),
                emptyText: tr('No groups selected'),
                help: availableGroups.length > 0
                    ? tr('Click a group below to add it, or use All (*).')
                    : tr('Type group names or click All (*).'),
                onChange: function (next) { hk.group = next; },
            });

            hookRefList.push(refs);

            var targetFields = [refs.name.el, refs.type.el];
            if (hk.type === 'service' || hk.type === 'script') {
                targetFields.push(refs.target.el);
            }
            if (hk.type === 'service' || hk.type === 'dae') {
                targetFields.push(refs.action.el);
            }
            targetFields.push(refs.debounce.el);

            var bodyChildren = [
                h('div', { 'class': 'gmg-modal__grid gmg-hook-grid' }, targetFields),
            ];
            if (hk.type === 'shell') {
                bodyChildren.push(refs.command.el);
            }
            bodyChildren.push(
                h('div', { 'class': 'gmg-hook-card__divider' }),
                h('div', { 'class': 'gmg-modal__grid gmg-hook-scope' }, [
                    refs.list.el,
                    refs.group.el,
                ])
            );

            cardEl = h('div', {
                'class': 'gmg-hook-card' + (hk.enabled ? '' : ' gmg-hook-card--disabled'),
            }, [
                h('div', { 'class': 'gmg-hook-card__head' }, [
                    h('div', { 'class': 'gmg-hook-card__identity' }, [
                        titleEl,
                        h('span', { 'class': 'gmg-hook-card__type' }, hk.type),
                        badgeEl,
                    ]),
                    h('div', { 'class': 'gmg-hook-card__controls' }, [
                        h('label', { 'class': 'gmg-toggle', 'title': tr('Enabled') }, [
                            enabledInput,
                            h('span', { 'class': 'gmg-toggle__slider' }),
                        ]),
                        h('button', {
                            'type': 'button',
                            'class': 'cbi-button gmg-btn gmg-btn--danger gmg-hook-card__del',
                            'onclick': function () {
                                state.hooks.splice(idx, 1);
                                renderHooks();
                            },
                        }, tr('Del')),
                    ]),
                ]),
                h('div', { 'class': 'gmg-hook-card__body' }, bodyChildren),
            ]);
            hooksListEl.appendChild(cardEl);
        });
    }

    var addHookBtn = h('button', {
        'type': 'button',
        'class': 'cbi-button gmg-btn gmg-btn--ok gmg-hooks-head__add',
        'onclick': function () {
            state.hooks.push({
                section: null,
                name: '',
                enabled: true,
                type: 'service',
                target: '',
                action: 'reload',
                command: '',
                debounce: 3,
                list: [],
                group: [],
            });
            renderHooks();
        },
    }, tr('+ Add hook'));

    var hooksSection = h('section', { 'class': 'gmg-section' }, [
        h('div', { 'class': 'gmg-section__head gmg-section__head--row' }, [
            h('span', { 'class': 'gmg-section__title' }, tr('Post-update hooks')),
            addHookBtn,
        ]),
        h('div', { 'class': 'gmg-config__card gmg-hooks-panel' }, [
            h('p', { 'class': 'gmg-config__note gmg-hooks-panel__note' },
                tr('Executed by the privileged broker parent after matching lists finish updating with changes.')),
            hooksListEl,
        ]),
    ]);

    renderHooks();

    // ─── Actions ───────────────────────────────────────────────

    function submit(apply) {
        if (busy) return;
        var next = collectValues();
        var check = validateConfig(next);
        if (!check.valid) {
            applyErrors(check.errors);
            showStatus(tr('Please fix the highlighted fields before saving.'), 'err');
            return;
        }
        clearErrors();
        showStatus('', 'ok');

        if (typeof o.onSave !== 'function') return;
        setBusy(true);
        Promise.resolve()
            .then(function () { return o.onSave(next, { apply: !!apply }); })
            .then(function (result) {
                setBusy(false);
                if (result && result.message) {
                    showStatus(result.message, result.kind || 'ok');
                }
            })
            .catch(function (err) {
                setBusy(false);
                showStatus((err && err.message) || String(err), 'err');
            });
    }

    saveApplyBtn = h('button', {
        'type': 'button',
        'class': 'cbi-button cbi-button-apply gmg-btn',
        'onclick': function () { submit(true); },
    }, tr('Save & Apply'));

    saveBtn = h('button', {
        'type': 'button',
        'class': 'cbi-button cbi-button-save gmg-btn',
        'onclick': function () { submit(false); },
    }, tr('Save'));

    resetBtn = h('button', {
        'type': 'button',
        'class': 'cbi-button cbi-button-reset gmg-btn gmg-btn--danger',
        'onclick': function () {
            if (busy) return;
            if (typeof o.onReset === 'function') o.onReset();
        },
    }, tr('Reset'));

    var meta = formatMetaSummary(o.version, o.versionError);
    var versionData = o.version && o.version.data ? o.version.data : o.version;
    var safeGithubHref = function (raw, fallback) {
        var s = String(raw || '').trim();
        if (s.indexOf('https://github.com/worm-in-concrete/getmygeo') === 0) return s;
        return fallback;
    };
    var repoUrl = safeGithubHref(versionData && versionData.repo_url, 'https://github.com/worm-in-concrete/getmygeo');
    var issuesUrl = safeGithubHref(versionData && versionData.issues_url, 'https://github.com/worm-in-concrete/getmygeo/issues');

    var updateStatusEl = h('div', { 'class': 'gmg-about__status' });
    updateStatusEl.hidden = true;
    var updateChecking = false;
    var checkUpdateBtn = h('button', {
        'type': 'button',
        'class': 'cbi-button gmg-btn gmg-about__check',
        'onclick': function () {
            if (updateChecking || typeof o.onCheckUpdate !== 'function') return;
            updateChecking = true;
            checkUpdateBtn.disabled = true;
            checkUpdateBtn.textContent = tr('Checking…');
            updateStatusEl.hidden = false;
            updateStatusEl.className = 'gmg-about__status';
            updateStatusEl.textContent = tr('Checking GitHub Releases…');
            Promise.resolve()
                .then(function () { return o.onCheckUpdate(); })
                .then(function (resp) {
                    var d = resp && resp.data ? resp.data : resp;
                    if (!d || typeof d !== 'object') {
                        throw new Error(tr('Empty response'));
                    }
                    updateStatusEl.textContent = '';
                    var appendReleaseLink = function (href, label) {
                        var safe = safeGithubHref(href, '');
                        if (!safe) return;
                        var a = document.createElement('a');
                        a.className = 'gmg-about__link';
                        a.setAttribute('href', safe);
                        a.setAttribute('target', '_blank');
                        a.setAttribute('rel', 'noopener noreferrer');
                        a.textContent = label;
                        updateStatusEl.appendChild(document.createTextNode(' '));
                        updateStatusEl.appendChild(a);
                    };
                    if (d.no_releases) {
                        updateStatusEl.className = 'gmg-about__status';
                        updateStatusEl.textContent = tr('No releases published yet.');
                    } else if (d.is_dev) {
                        updateStatusEl.className = 'gmg-about__status gmg-about__status--warn';
                        updateStatusEl.textContent = tr('Development build') + (d.latest ? ' · ' + tr('latest release: ') + 'v' + d.latest : '') + '.';
                        appendReleaseLink(d.release_url, tr('View release'));
                    } else if (d.update_available) {
                        updateStatusEl.className = 'gmg-about__status gmg-about__status--warn';
                        updateStatusEl.textContent = tr('Update available: ') + 'v' + d.latest + ' (' + tr('installed ') + 'v' + d.current + ').';
                        appendReleaseLink(d.release_url, tr('Open release'));
                    } else {
                        updateStatusEl.className = 'gmg-about__status gmg-about__status--ok';
                        updateStatusEl.textContent = tr('Up to date') + (d.latest ? ' (v' + d.latest + ')' : '') + '.';
                    }
                })
                .catch(function (err) {
                    updateStatusEl.className = 'gmg-about__status gmg-about__status--err';
                    updateStatusEl.textContent = tr('Update check failed: ') + ((err && err.message) || String(err));
                })
                .then(function () {
                    updateChecking = false;
                    checkUpdateBtn.disabled = false;
                    checkUpdateBtn.textContent = tr('Check for updates');
                });
        },
    }, tr('Check for updates'));

    var makeExtLink = function (href, label) {
        var a = document.createElement('a');
        a.className = 'cbi-button gmg-btn gmg-about__ext';
        a.setAttribute('href', href);
        a.setAttribute('target', '_blank');
        a.setAttribute('rel', 'noopener noreferrer');
        a.textContent = label;
        return a;
    };

    var aboutSection = h('section', { 'class': 'gmg-section' }, [
        h('div', { 'class': 'gmg-section__head' }, [
            h('span', { 'class': 'gmg-section__title' }, tr('About & Updates')),
        ]),
        h('div', { 'class': 'gmg-config__card gmg-about' }, [
            h('div', { 'class': 'gmg-about__row' }, [
                h('div', { 'class': 'gmg-about__info' }, [
                    h('div', {
                        'class': 'gmg-about__ver' + (meta.isError ? ' gmg-config__meta--err' : ''),
                    }, meta.text || tr('Version unavailable')),
                    updateStatusEl,
                ]),
                h('div', { 'class': 'gmg-about__btns' }, [
                    typeof o.onCheckUpdate === 'function' ? checkUpdateBtn : null,
                    makeExtLink(repoUrl, 'GitHub'),
                    makeExtLink(issuesUrl, 'Issues'),
                ]),
            ]),
        ]),
    ]);

    var root = h('div', { 'class': 'gmg-page gmg-config' }, [
        h('div', { 'class': 'gmg-page__head' }, [
            h('h2', { 'class': 'gmg-page__title' }, tr('Configuration')),
            meta.text
                ? h('div', {
                    'class': 'gmg-config__meta' + (meta.isError ? ' gmg-config__meta--err' : ''),
                }, meta.text)
                : null,
        ]),
        statusEl,
        h('div', { 'class': 'gmg-sections' }, [
            generalSection,
            sandboxSection,
            hooksSection,
            aboutSection,
        ]),
        h('div', { 'class': 'gmg-config__actions' }, [
            saveApplyBtn,
            saveBtn,
            resetBtn,
        ]),
    ]);

    root._gmgConfig = {
        getValues: collectValues,
        showStatus: showStatus,
        applyErrors: applyErrors,
    };

    return root;
}
