'use strict';
'require view';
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

function fetchDaemonStatus() {
    return Promise.all([
        api.call('daemon.check', {}).then(function (r) {
            return { ok: true, resp: r };
        }).catch(function (err) {
            return { ok: false, err: (err && err.message) || String(err) };
        }),
        api.call('daemon.stats', {}).then(function (r) {
            return { ok: true, resp: r };
        }).catch(function (err) {
            return { ok: false, err: (err && err.message) || String(err) };
        }),
    ]).then(function (pair) {
        var checkRes = pair[0];
        var statsRes = pair[1];
        var errMsg = '';
        if (!checkRes.ok && !statsRes.ok) {
            errMsg = checkRes.err || statsRes.err;
        }
        return {
            check: checkRes.ok ? checkRes.resp : null,
            stats: statsRes.ok ? statsRes.resp : null,
            error: errMsg,
        };
    });
}

return view.extend({
    handleSaveApply: null,
    handleSave: null,
    handleReset: null,

    load: function () {
        ensureStylesheet();
        if (window.location.search.indexOf('gmg_debug=1') >= 0) {
            api.log.setLevel('debug');
        }
        return Promise.all([
            api.call('meta.version', {}).then(function (r) {
                return { ok: true, resp: r };
            }).catch(function (err) {
                return { ok: false, err: (err && err.message) || String(err) };
            }),
            fetchDaemonStatus(),
        ]);
    },

    render: function (results) {
        var ver = results[0] || {};
        var daemon = results[1] || {};
        return api.ui.renderAboutPage({
            version: ver.ok ? ver.resp : null,
            versionError: ver.ok ? null : (ver.err || 'Unavailable'),
            daemonCheck: daemon.check,
            daemonStats: daemon.stats,
            daemonError: daemon.error,
            onCheckDaemon: fetchDaemonStatus,
            onCheckUpdate: function () {
                return api.call('meta.check_update', {});
            },
        });
    },
});
