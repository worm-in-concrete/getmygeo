'use strict';
'require view';
'require uci';
'require ui';
'require getmygeo.api as api';

function ensureStylesheet() {
    if (api && api.ui && typeof api.ui.ensureStylesheet === 'function') {
        api.ui.ensureStylesheet();
        return;
    }
    var href = L.resource('getmygeo/base.css');
    if (document.querySelector('link[href="' + href + '"]')) return;
    var link = document.createElement('link');
    link.rel = 'stylesheet';
    link.type = 'text/css';
    link.href = href;
    document.head.appendChild(link);
}

function asBool(v, fallback) {
    if (v === undefined || v === null || v === '') return fallback;
    var s = String(v).toLowerCase();
    return s === '1' || s === 'true' || s === 'on' || s === 'yes';
}

function asInt(v, fallback) {
    if (v === undefined || v === null || v === '') return fallback;
    var n = Number(v);
    return Number.isFinite(n) ? Math.trunc(n) : fallback;
}

function setOrUnset(sid, key, value) {
    if (value === undefined || value === null || value === '') {
        uci.unset('getmygeo', sid, key);
    } else {
        uci.set('getmygeo', sid, key, String(value));
    }
}

function setListOrUnset(sid, key, arr) {
    if (!Array.isArray(arr) || arr.length === 0) {
        uci.unset('getmygeo', sid, key);
    } else {
        uci.set('getmygeo', sid, key, arr);
    }
}

function readConfigState(cv) {
    var globalSecs = uci.sections('getmygeo', 'global') || [];
    var sandboxSecs = uci.sections('getmygeo', 'sandbox') || [];
    var hookSecs = uci.sections('getmygeo', 'hook') || [];

    var gs = globalSecs[0] || {};
    var ss = sandboxSecs[0] || {};
    var dg = cv.DEFAULT_GLOBAL;
    var ds = cv.DEFAULT_SANDBOX;

    var globalData = {
        debug: asBool(gs.debug, dg.debug),
        auto_update: asBool(gs.auto_update, dg.auto_update),
        update_on_boot: asBool(gs.update_on_boot, dg.update_on_boot),
        update_interval: asInt(gs.update_interval, dg.update_interval),
        timezone: gs.timezone || '',
        daemon_user: gs.daemon_user || dg.daemon_user,
        proxy: gs.proxy || '',
        user_agent: gs.user_agent || '',
        timeout: asInt(gs.timeout, dg.timeout),
        retries: asInt(gs.retries, dg.retries),
        max_download_mb: asInt(gs.max_download_mb, dg.max_download_mb),
        max_drop_pct: asInt(gs.max_drop_pct, dg.max_drop_pct),
        chunk_mem_mb: asInt(gs.chunk_mem_mb, dg.chunk_mem_mb),
        max_tmp_mb: asInt(gs.max_tmp_mb, dg.max_tmp_mb),
    };

    var sandboxData = {};
    cv.SANDBOX_FIELDS.forEach(function (spec) {
        var parsed = cv.parsePathList(ss[spec.key]);
        sandboxData[spec.key] = parsed.length > 0 ? parsed : ds[spec.key].slice();
    });

    var hooksData = hookSecs.map(function (hs) {
        var sid = hs['.name'];
        var isAnon = !!hs['.anonymous'];
        return {
            section: sid,
            name: hs.name || (isAnon ? '' : sid),
            enabled: asBool(hs.enabled, true),
            type: hs.type || 'service',
            target: hs.target || '',
            action: hs.action || 'reload',
            command: hs.command || '',
            debounce: asInt(hs.debounce, 3),
            list: cv.parseTokenList(hs.list),
            group: cv.parseTokenList(hs.group),
        };
    });

    return {
        globalSid: gs['.name'] || null,
        sandboxSid: ss['.name'] || null,
        hookSids: hookSecs.map(function (hs) { return hs['.name']; }),
        data: {
            global: globalData,
            sandbox: sandboxData,
            hooks: hooksData,
        },
    };
}

function writeConfigToUci(cv, meta, next) {
    var g = next.global;
    var sb = next.sandbox;
    var hooks = next.hooks || [];

    // global section (preserve existing section name or create 'main')
    var gSid = meta.globalSid || uci.add('getmygeo', 'global', 'main');
    meta.globalSid = gSid;
    uci.set('getmygeo', gSid, 'debug', g.debug ? '1' : '0');
    uci.set('getmygeo', gSid, 'auto_update', g.auto_update ? '1' : '0');
    uci.set('getmygeo', gSid, 'update_on_boot', g.update_on_boot ? '1' : '0');
    uci.set('getmygeo', gSid, 'update_interval', String(g.update_interval));
    setOrUnset(gSid, 'timezone', g.timezone);
    setOrUnset(gSid, 'proxy', g.proxy);
    setOrUnset(gSid, 'user_agent', g.user_agent);
    setOrUnset(gSid, 'daemon_user', g.daemon_user);
    uci.set('getmygeo', gSid, 'timeout', String(g.timeout));
    uci.set('getmygeo', gSid, 'retries', String(g.retries));
    uci.set('getmygeo', gSid, 'max_download_mb', String(g.max_download_mb));
    uci.set('getmygeo', gSid, 'max_drop_pct', String(g.max_drop_pct));
    uci.set('getmygeo', gSid, 'chunk_mem_mb', String(g.chunk_mem_mb));
    uci.set('getmygeo', gSid, 'max_tmp_mb', String(g.max_tmp_mb));

    // sandbox section (preserve existing section name or create 'limits')
    var sSid = meta.sandboxSid || uci.add('getmygeo', 'sandbox', 'limits');
    meta.sandboxSid = sSid;
    cv.SANDBOX_FIELDS.forEach(function (spec) {
        var serialized = cv.serializePathList(sb[spec.key]);
        if (serialized) {
            uci.set('getmygeo', sSid, spec.key, serialized);
        } else {
            uci.unset('getmygeo', sSid, spec.key);
        }
    });

    // hook sections (leave database and group sections untouched)
    var kept = Object.create(null);
    var existingBySid = Object.create(null);
    meta.hookSids.forEach(function (sid) { existingBySid[sid] = true; });

    hooks.forEach(function (hk) {
        var sid = hk.section && existingBySid[hk.section] ? hk.section : null;
        if (!sid) {
            if (hk.name && cv.UCI_SECTION_NAME_RE.test(hk.name) && !uci.get('getmygeo', hk.name)) {
                sid = uci.add('getmygeo', 'hook', hk.name);
            } else {
                sid = uci.add('getmygeo', 'hook');
            }
        }
        kept[sid] = true;
        hk.section = sid;

        if (sid !== hk.name) {
            setOrUnset(sid, 'name', hk.name);
        } else {
            uci.unset('getmygeo', sid, 'name');
        }
        uci.set('getmygeo', sid, 'enabled', hk.enabled ? '1' : '0');
        uci.set('getmygeo', sid, 'type', hk.type);
        setOrUnset(sid, 'target', (hk.type === 'service' || hk.type === 'script') ? hk.target : '');
        setOrUnset(sid, 'action', (hk.type === 'service' || hk.type === 'dae') ? (hk.action || 'reload') : '');
        setOrUnset(sid, 'command', hk.type === 'shell' ? hk.command : '');
        uci.set('getmygeo', sid, 'debounce', String(hk.debounce || 0));
        setListOrUnset(sid, 'list', hk.list);
        setListOrUnset(sid, 'group', hk.group);
    });

    meta.hookSids.forEach(function (sid) {
        if (!kept[sid]) {
            uci.remove('getmygeo', sid);
        }
    });
    meta.hookSids = hooks.map(function (hk) { return hk.section; });
}

return view.extend({
    // Скрываем стандартный нижний тулбар LuCI — у формы своя панель действий,
    // общая для LuCI и standalone-оболочки.
    handleSaveApply: null,
    handleSave: null,
    handleReset: null,

    load: function () {
        ensureStylesheet();
        if (window.location.search.indexOf('gmg_debug=1') >= 0) {
            api.log.setLevel('debug');
        }

        return Promise.all([
            uci.load('getmygeo').catch(function () { return {}; }),
            uci.load('system').catch(function () { return {}; }),
        ]);
    },

    render: function () {
        var cv = api.configValidators;
        var initial = readConfigState(cv);
        var prevData = JSON.parse(JSON.stringify(initial.data));

        var sysSecs = uci.sections('system', 'system') || [];
        var sysTz = (sysSecs[0] && sysSecs[0].zonename) || 'UTC';

        var collectNames = function (secType) {
            var seen = Object.create(null);
            var out = [];
            (uci.sections('getmygeo', secType) || []).forEach(function (sec) {
                var nm = String(sec.name || (sec['.anonymous'] ? '' : sec['.name']) || '').trim();
                if (!nm || seen[nm]) return;
                seen[nm] = true;
                out.push(nm);
            });
            out.sort(function (a, b) {
                return a.toLowerCase().localeCompare(b.toLowerCase());
            });
            return out;
        };
        var root = api.ui.renderConfigPage({
            global: initial.data.global,
            sandbox: initial.data.sandbox,
            hooks: initial.data.hooks,
            availableLists: collectNames('database'),
            availableGroups: collectNames('group'),
            systemTimezone: sysTz,
            onPingProxy: function (proxyUrl) {
                return api.call('daemon.ping_proxy', { proxy: proxyUrl });
            },

            onReset: function () {
                if (typeof uci.reset === 'function') {
                    uci.reset();
                }
                window.location.reload();
            },

            onSave: function (next, opts) {
                var apply = !!(opts && opts.apply);
                var needsRestart = cv.hasRestartRequiredChanges(prevData, next);

                try {
                    writeConfigToUci(cv, initial, next);
                } catch (err) {
                    return Promise.reject(err);
                }

                var refreshChangesBadge = function () {
                    if (ui && ui.changes && typeof ui.changes.init === 'function') {
                        return Promise.resolve(ui.changes.init()).catch(function () {});
                    }
                    return Promise.resolve();
                };

                var hasPendingChanges = function (changes) {
                    if (!changes || typeof changes !== 'object') return false;
                    return Object.keys(changes).some(function (pkg) {
                        return Array.isArray(changes[pkg]) && changes[pkg].length > 0;
                    });
                };

                var isNoDataApplyError = function (err) {
                    if (!err) return false;
                    var msg = (err.message || String(err));
                    return err.code === 5 || /\bubus code 5\b|No data received/i.test(msg);
                };

                var savePromise = uci.save().then(function () {
                    if (!apply) {
                        return refreshChangesBadge();
                    }
                    return Promise.resolve(
                        typeof uci.changes === 'function' ? uci.changes() : null
                    ).catch(function () {
                        return null;
                    }).then(function (changes) {
                        if (changes !== null && !hasPendingChanges(changes)) {
                            return Promise.resolve();
                        }
                        return uci.apply().catch(function (err) {
                            if (isNoDataApplyError(err)) {
                                return;
                            }
                            throw err;
                        });
                    }).then(function () {
                        if (typeof uci.unload === 'function') {
                            uci.unload('getmygeo');
                        }
                        return uci.load('getmygeo').catch(function () {});
                    }).then(function () {
                        return refreshChangesBadge();
                    }).then(function () {
                        return api.call('daemon.reload', {}).then(function (r) {
                            if (r && r.ok === false) {
                                throw new Error(r.error || 'daemon.reload failed');
                            }
                            return r;
                        });
                    });
                });

                return savePromise.then(function () {
                    prevData = JSON.parse(JSON.stringify(next));
                    var msg;
                    var kind = 'ok';
                    if (!apply) {
                        msg = _('Configuration staged in UCI. Click "Save & Apply" to commit and reload the daemon.');
                    } else if (needsRestart) {
                        kind = 'warn';
                        msg = _('Configuration applied and reloaded. Restart the getmygeo service for daemon user changes to take effect.');
                    } else {
                        msg = _('Configuration saved, applied, and daemon reloaded.');
                    }
                    ui.addNotification(null, E('p', msg), kind === 'warn' ? 'warning' : 'info');
                    return { message: msg, kind: kind };
                }).catch(function (err) {
                    var emsg = (err && err.message) || String(err);
                    ui.addNotification(null, E('p', _('Failed to save configuration: ') + emsg), 'error');
                    throw err;
                });
            },
        });

        return root;
    },
});
