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

// readGroups собирает группы из UCI как резервный источник,
// если RPC group.all недоступен (например, на старой сборке демона).
function readGroups() {
    var sections = uci.sections('getmygeo', 'group') || [];
    return sections.map(function (s) {
        return {
            name: s['.name'],
            members: [].concat(s.member || []),
        };
    });
}

return view.extend({
    handleSaveApply: null,
    handleSave: null,
    handleReset: null,

    _app: null,

    load: function () {
        ensureStylesheet();
        if (window.location.search.indexOf('gmg_debug=1') >= 0) {
            api.log.setLevel('debug');
        }

        return Promise.all([
            uci.load('getmygeo').catch(function () { return {}; }),
            api.call('list.all', {}),
            L.require('getmygeo.modal-list'),
            L.require('getmygeo.modal-groups'),
        ]);
    },

    render: function (results) {
        var self = this;
        var resp = results[1];
        var listModal = results[2];
        var groupsModal = results[3];

        var curRoot = api.ui.renderListsPage(resp);

        function refreshPage(savedList, saveData) {
            var activeFilter = curRoot ? (curRoot.getAttribute('data-gmg-filter') || 'all') : 'all';
            if (savedList && savedList.name) {
                var st = saveData && saveData.update_status;
                var msg = (st === 'started' || st === 'already_running')
                    ? (savedList.name + ': ' + _('saved — rebuilding in background…'))
                    : (savedList.name + ': ' + _('saved'));
                ui.addNotification(null, E('p', msg), 'info');
            }

            return api.call('list.all', {}).then(function (freshResp) {
                var nextRoot = api.ui.renderListsPage(freshResp);
                if (curRoot) {
                    curRoot.classList.remove('gmg-page--filter-enabled', 'gmg-page--filter-disabled');
                    curRoot.setAttribute('data-gmg-filter', 'all');
                    while (curRoot.firstChild) {
                        curRoot.removeChild(curRoot.firstChild);
                    }
                    while (nextRoot.firstChild) {
                        curRoot.appendChild(nextRoot.firstChild);
                    }
                    if (activeFilter === 'enabled' || activeFilter === 'disabled') {
                        var btn = curRoot.querySelector('[data-gmg-ui="filter"][data-gmg-payload-filter="' + activeFilter + '"]');
                        if (btn) {
                            curRoot.classList.add('gmg-page--filter-' + activeFilter);
                            curRoot.setAttribute('data-gmg-filter', activeFilter);
                            var items = curRoot.querySelectorAll('[data-gmg-ui="filter"]');
                            for (var i = 0; i < items.length; i++) {
                                items[i].classList.remove('gmg-summary__item--active');
                            }
                            btn.classList.add('gmg-summary__item--active');
                        }
                    }
                    if (self._app && typeof self._app.rebuild === 'function') {
                        self._app.rebuild();
                    }
                }
                if (savedList && savedList.name && saveData &&
                    (saveData.update_status === 'started' || saveData.update_status === 'already_running') &&
                    self._app && typeof self._app.trackUpdate === 'function') {
                    self._app.trackUpdate(savedList.name);
                }
            }).catch(function (err) {
                ui.addNotification(null, E('p',
                    _('Cannot refresh lists: ') + ((err && err.message) || err)
                ), 'error');
            });
        }

        function mountRoot(root) {
            if (self._app) {
                try { self._app.stop(); } catch (e) { /* ignore */ }
            }

            root.addEventListener('gmg:error', function (ev) {
                var detail = ev && ev.detail;
                if (detail && detail.error) {
                    ui.addNotification(null, E('p', String(detail.error)), 'error');
                }
            });

            self._app = api.ui.boot(root, {
                onEvent: function (event) {
                    if (!event || event.task !== 'list.update' || event.state !== 'failure') {
                        return;
                    }
                    var payload = event.payload || {};
                    if (payload.phase && payload.phase !== 'pipeline') {
                        return;
                    }
                    var prefix = payload.name ? (payload.name + ': ') : '';
                    ui.addNotification(null, E('p', prefix + (payload.msg || _('Update failed'))), 'error');
                },

                onEditList: function (payload) {
                    api.call('list.get', { name: payload.name })
                        .then(function (res) {
                            if (!res || res.ok !== true ||
                                !res.data || !res.data.list) {
                                throw new Error(
                                    (res && res.error) || 'list not found'
                                );
                            }
                            listModal.open(res.data.list, {
                                onChanged: refreshPage,
                            });
                        })
                        .catch(function (err) {
                            ui.addNotification(null, E('p',
                                _('Cannot load list: ') + ((err && err.message) || err)
                            ), 'error');
                        });
                },

                onEditGroups: function () {
                    Promise.all([
                        api.call('list.all', {}),
                        api.call('group.all', {}).catch(function () { return null; }),
                    ]).then(function (fresh) {
                        var freshListsResp = fresh[0];
                        var freshGroupsResp = fresh[1];
                        if (!freshListsResp || freshListsResp.ok !== true) {
                            throw new Error((freshListsResp && freshListsResp.error) || 'cannot load lists');
                        }
                        var freshLists = (freshListsResp.data && freshListsResp.data.lists) || [];
                        var freshGroups = (freshGroupsResp && freshGroupsResp.ok === true &&
                            freshGroupsResp.data && Array.isArray(freshGroupsResp.data.groups))
                            ? freshGroupsResp.data.groups
                            : readGroups();
                        groupsModal.open(freshLists, freshGroups, {
                            onChanged: function () { refreshPage(); },
                        });
                    }).catch(function (err) {
                        ui.addNotification(null, E('p',
                            _('Cannot load groups: ') + ((err && err.message) || err)
                        ), 'error');
                    });
                },
            });
        }

        mountRoot(curRoot);
        return curRoot;
    },
});
