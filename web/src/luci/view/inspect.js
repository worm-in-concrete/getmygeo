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

function getInitialListParam() {
    try {
        var params = new URLSearchParams(window.location.search || '');
        return params.get('list') || '';
    } catch (e) {
        return '';
    }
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
        return api.call('list.all', {}).catch(function (err) {
            return { ok: false, error: (err && err.message) || String(err), data: { lists: [] } };
        });
    },

    render: function (resp) {
        var payload = resp && resp.data ? resp.data : resp;
        var lists = (payload && Array.isArray(payload.lists)) ? payload.lists : [];

        return api.ui.renderInspectPage({
            lists: lists,
            initialList: getInitialListParam(),
            onInspect: function (name) {
                return api.call('list.inspect', { name: name });
            },
            onPreviewTag: function (name, tag, limit) {
                return api.call('list.inspect_tag', {
                    name: name,
                    tag: tag,
                    limit: limit || 200,
                });
            },
            onSearch: function (name, query, mode, limit) {
                return api.call('list.search', {
                    name: name || '',
                    query: query,
                    mode: mode || 'auto',
                    limit: limit || 100,
                });
            },
        });
    },
});
