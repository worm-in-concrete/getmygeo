'use strict';
'require view';
'require getmygeo.api as api';

function ensureStylesheet() {
    var href = L.resource('getmygeo/base.css');
    var found = document.querySelector('link[href="' + href + '"]');
    if (found) return;
    var link = document.createElement('link');
    link.rel = 'stylesheet';
    link.type = 'text/css';
    link.href = href;
    document.head.appendChild(link);
}

return view.extend({
    load: function () {
        ensureStylesheet();
        if (window.location.search.indexOf('gmg_debug=1') >= 0) {
            api.log.setLevel('debug');
        }

        return api.call('meta.version', {}).then(function (resp) {
            return { ok: true, resp: resp };
        }).catch(function (err) {
            return { ok: false, err: err };
        });
    },

    render: function (state) {
        var body = [];

        body.push(E('p', {}, [
            'api type: ',
            E('b', {}, typeof api),
        ]));

        if (!state.ok) {
            body.push(E('div', {
                'style': 'padding:12px;border-radius:6px;' +
                         'background:rgba(248,113,113,.12);' +
                         'color:#f87171;',
            }, [
                E('b', {}, 'RPC failed: '),
                (state.err && state.err.message) || String(state.err),
                state.err && state.err.tag
                    ? E('span', {
                        'style': 'opacity:.6;margin-left:8px;',
                    }, '(' + state.err.tag + ')')
                    : '',
            ]));
            return E('div', { 'class': 'cbi-map' }, body);
        }

        body.push(E('h3', {}, 'meta.version'));
        body.push(E('pre', {
            'style': 'background:#222;color:#ddd;padding:12px;' +
                     'border-radius:6px;overflow:auto;',
        }, JSON.stringify(state.resp, null, 2)));

        return E('div', { 'class': 'cbi-map' }, body);
    },
});