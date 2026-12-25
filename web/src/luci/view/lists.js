'use strict';
'require view';
'require uci';
'require ui';
'require getmygeo.api as api';

function ensureStylesheet() {
    var href = L.resource('getmygeo/base.css');
    if (document.querySelector('link[href="' + href + '"]')) return;
    var link = document.createElement('link');
    link.rel = 'stylesheet';
    link.type = 'text/css';
    link.href = href;
    document.head.appendChild(link);
}

// readGroups собирает группы из UCI. Только здесь мы
// трогаем UCI напрямую: view — LuCI-специфичен по определению,
// а сами группы пока не имеют серверного тега group.all.
//
// Когда появится group.all, эту функцию можно заменить на
// api.call('group.all', {}) без изменения формата результата.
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
        var resp = results[1];
        var listModal = results[2];
        var groupsModal = results[3];

        var root = api.ui.renderListsPage(resp);

        if (this._app) {
            try { this._app.stop(); } catch (e) { /* ignore */ }
        }

        // reload — колбэк, который модалки зовут после
        // каждого успешного RPC, изменяющего состав списков
        // или групп.
        //
        // Модалки больше не собирают изменения в draft и не
        // применяют их одним пакетом при Save. Каждый успешный
        // list.create / list.set / list.delete / group.*
        // немедленно уведомляет главную страницу. Это значит,
        // что Cancel в модалке не отменяет уже применённые
        // изменения — они уже на сервере — но Cancel и не
        // должен: его роль — закрыть диалог, а не откатить
        // работу.
        //
        // Пока reload делает полную перезагрузку страницы.
        // Позже заменим на локальную перерисовку корня.
        var reload = function () {
            window.location.reload();
        };

        this._app = api.ui.boot(root, {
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
                            onChanged: reload,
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
                        onChanged: reload,
                    });
                }).catch(function (err) {
                    ui.addNotification(null, E('p',
                        _('Cannot load groups: ') + ((err && err.message) || err)
                    ), 'error');
                });
            },
        });

        return root;
    },
});