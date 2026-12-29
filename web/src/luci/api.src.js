// src/luci/api.src.js
//
// LuCI-модуль: обёртка над ядром и ubus-транспортом.
//
// Это НЕ view. У него нет render, нет состояния, нет жизненного
// цикла. Он возвращает класс — LuCI инстанцирует его сам, и
// вьюхи получают экземпляр.
//
// Класс предоставляет:
//   call, wait, snapshot  — транспорт
//   log                   — управление логированием ядра
//   ui.renderListsPage    — готовая страница списков
//   ui.boot               — запуск поллера и адаптера на узле
//   core                  — доступ к ядру для нестандартных нужд

import { createPoller } from '../core/poller.js';
import { createTasks } from '../core/tasks.js';
import { createEngine } from '../core/engine.js';
import { decode } from '../core/envelope.js';
import * as log from '../core/log.js';
import { renderPage as renderListsPage } from '../ui/lists.js';
import { renderPage as renderConfigPage } from '../ui/config.js';
import { renderPage as renderInspectPage } from '../ui/inspect.js';
import { renderPage as renderAboutPage } from '../ui/about.js';
import { createApp } from '../ui/boot.js';
import * as validators from '../core/list-validators.js';
import * as configValidators from '../core/config-validators.js';
import { planGroupOps } from '../core/groups.js';

// Коды ubus, которые rpc.declare возвращает как число вместо
// нормального ответа.
var UBUS_ERRORS = {
    1: 'invalid command',
    2: 'invalid argument',
    3: 'method not found',
    4: 'not found',
    5: 'permission denied',
    6: 'timeout',
    7: 'not supported',
    8: 'unknown error',
};

function describeUbusError(code) {
    return UBUS_ERRORS[code] || ('ubus error ' + code);
}

// normalizeCall превращает любой ответ rpc.declare в один из
// двух результатов: нормальный объект или брошенный Error.
function normalizeCall(promise, tag) {
    return promise.then(function (res) {
        if (typeof res === 'number') {
            var err = new Error(describeUbusError(res));
            err.tag = tag;
            err.ubusCode = res;
            throw err;
        }
        if (res === null || res === undefined) {
            var emptyErr = new Error('empty response');
            emptyErr.tag = tag;
            throw emptyErr;
        }
        return res;
    }, function (err) {
        if (err && typeof err === 'object') {
            if (!err.tag) err.tag = tag;
            throw err;
        }
        var wrapped = new Error(String(err));
        wrapped.tag = tag;
        throw wrapped;
    });
}

export default function make(rpc, baseclass) {
    var declCache = {};

    // LuCI rpc.declare не поддерживает переопределение XHR-таймаута
    // на уровне отдельного вызова — используется общий таймаут L.Request
    // (~10s). Поэтому event.wait ниже ограничивается 6 секундами.
    function declare(tag, params) {
        var key = tag + ':' + (params || []).join(',');
        if (!declCache[key]) {
            declCache[key] = rpc.declare({
                object: 'getmygeo',
                method: tag,
                params: params || [],
                expect: {},
            });
        }
        return declCache[key];
    }

    // sessionID возвращает идентификатор сессии LuCI. Строка —
    // прослойка rpcd превратит её в uint64 тем же FNV, что и
    // сейчас, важно только чтобы строка была непустой.
    //
    // Три источника по порядку:
    //
    //   1. LuCI.session.getID() — самый прямой, но не во всех
    //      версиях LuCI доступен как глобальный символ. В нашем
    //      окружении вернул пустоту.
    //
    //   2. L.env.sessionid — переменная окружения LuCI,
    //      заполняется при инициализации рантайма. Стабильна и
    //      обычно есть.
    //
    //   3. Заглушка на базе Date.now() — на случай, если ни один
    //      из первых двух не сработал. Сессия не будет совпадать
    //      с LuCI-сессией, но она уникальна и живёт в рамках
    //      одной загрузки страницы.
    function sessionID() {
        try {
            if (typeof LuCI !== 'undefined' &&
                LuCI.session &&
                typeof LuCI.session.getID === 'function') {
                var id = LuCI.session.getID();
                if (id) return id;
            }
        } catch (e) { /* ignore */ }

        try {
            if (typeof L !== 'undefined' && L.env && L.env.sessionid) {
                return L.env.sessionid;
            }
        } catch (e) { /* ignore */ }

        return 'nosession-' + Date.now();
    }

    function normalizePayload(payload, tag) {
        if (payload === null || payload === undefined) return {};
        if (typeof payload !== 'object' || Array.isArray(payload)) {
            throw new TypeError(
                'api.call(' + tag + '): payload must be an object, got ' +
                (Array.isArray(payload) ? 'array' : typeof payload)
            );
        }
        return payload;
    }

    function fmtPayload(p) {
        return Object.keys(p).length === 0 ? null : p;
    }

    // api — плоский объект. Используется и снаружи (через класс),
    // и внутри boot.js — там api передаётся как зависимость.
    var api = {
        call: function (tag, payload) {
            var p = normalizePayload(payload, tag);
            var keys = Object.keys(p).sort();
            var fn = declare(tag, keys);
            var args = keys.map(function (k) { return p[k]; });
            log.debug('api: call', tag, fmtPayload(p));
            return normalizeCall(fn.apply(null, args), tag);
        },

        wait: function (timeout) {
            var fn = declare('event.wait', ['session_id', 'timeout']);
            var capped = Math.max(1, Math.min(Number(timeout) || 5, 6));
            return normalizeCall(fn(sessionID(), capped), 'event.wait')
                .then(function (resp) {
                    // rpc.declare резолвит в тело ответа ubus целиком:
                    // {ok: bool, data: {...}} при успехе. Полезная часть —
                    // под data. normalizeCall выше уже отверг числовые
                    // коды ubus-ошибок.
                    var data = (resp && resp.data) || {};
                    return {
                        entries: Array.isArray(data.entries) ? data.entries : [],
                        newSession: !!data.new_session,
                    };
                });
        },

        snapshot: function () {
            var fn = declare('event.snapshot', []);
            return normalizeCall(fn(), 'event.snapshot').then(function (resp) {
                var data = (resp && resp.data) || {};
                return Array.isArray(data.entries) ? data.entries : [];
            });
        },
    };

    var freshnessChecked = false;
    function checkAssetFreshness() {
        if (freshnessChecked) return;
        freshnessChecked = true;
        var curHash = (typeof __gmgBuildHash__ === 'string') ? __gmgBuildHash__ : '';
        if (!curHash || typeof fetch !== 'function' || typeof L === 'undefined' || typeof L.resource !== 'function') {
            return;
        }
        var hashUrl = L.resource('getmygeo/build-hash.txt');
        hashUrl += (hashUrl.indexOf('?') >= 0 ? '&' : '?') + 't=' + Date.now();
        fetch(hashUrl, { cache: 'no-store' })
            .then(function (resp) {
                if (!resp || !resp.ok) return '';
                return resp.text();
            })
            .then(function (raw) {
                var remoteHash = String(raw || '').trim();
                if (!remoteHash || remoteHash === curHash) return;
                if (!/^[0-9a-f]{8,16}$/i.test(remoteHash)) return;
                try {
                    if (typeof sessionStorage !== 'undefined') {
                        if (sessionStorage.getItem('gmg_reloaded_hash') === remoteHash) return;
                        sessionStorage.setItem('gmg_reloaded_hash', remoteHash);
                    }
                } catch (e) { /* ignore storage errors */ }
                var urls = [
                    L.resource('getmygeo/api.js'),
                    L.resource('getmygeo/modal.js'),
                    L.resource('getmygeo/modal-list.js'),
                    L.resource('getmygeo/modal-groups.js'),
                    L.resource('view/getmygeo/lists.js'),
                    L.resource('view/getmygeo/inspect.js'),
                    L.resource('view/getmygeo/config.js'),
                    L.resource('view/getmygeo/about.js'),
                ];
                return Promise.all(urls.map(function (u) {
                    return fetch(u, { cache: 'reload' }).catch(function () {});
                })).then(function () {
                    if (typeof window !== 'undefined' && window.location && typeof window.location.reload === 'function') {
                        window.location.reload();
                    }
                });
            })
            .catch(function () { /* ignore offline/missing hash */ });
    }

    return baseclass.extend({
        cssHash: (typeof __gmgCssHash__ === 'string') ? __gmgCssHash__ : '',
        buildHash: (typeof __gmgBuildHash__ === 'string') ? __gmgBuildHash__ : '',
        call: api.call,
        wait: api.wait,
        snapshot: api.snapshot,

        log: {
            setLevel: log.setLevel,
            getLevel: log.getLevel,
        },

        validators: validators,
        configValidators: configValidators,
        planGroupOps: planGroupOps,

        ui: {
            ensureStylesheet: function () {
                if (typeof document === 'undefined' || !document.head || typeof L === 'undefined' || typeof L.resource !== 'function') {
                    return;
                }
                var v = (typeof __gmgCssHash__ === 'string' && __gmgCssHash__) ? __gmgCssHash__ : '';
                var existingLinks = document.querySelectorAll('link[rel="stylesheet"][href*="getmygeo/"]');
                for (var k = 0; k < existingLinks.length; k++) {
                    var curHref = existingLinks[k].getAttribute('href') || '';
                    if (curHref.indexOf('getmygeo/base.css') >= 0 || (v && curHref.indexOf('gmg=' + v) < 0)) {
                        if (existingLinks[k].parentNode) {
                            existingLinks[k].parentNode.removeChild(existingLinks[k]);
                        }
                    }
                }
                var files = [
                    'tokens.css',
                    'buttons.css',
                    'page.css',
                    'section.css',
                    'tile.css',
                    'modal.css',
                    'groups.css',
                    'config.css',
                    'inspect.css',
                    'about.css',
                ];
                for (var i = 0; i < files.length; i++) {
                    var href = L.resource('getmygeo/' + files[i]);
                    if (v) {
                        href += (href.indexOf('?') >= 0 ? '&' : '?') + 'gmg=' + v;
                    }
                    if (document.querySelector('link[href="' + href + '"]')) continue;
                    var link = document.createElement('link');
                    link.rel = 'stylesheet';
                    link.type = 'text/css';
                    link.href = href;
                    document.head.appendChild(link);
                }
                checkAssetFreshness();
            },

            renderListsPage: renderListsPage,
            renderConfigPage: renderConfigPage,
            renderInspectPage: renderInspectPage,
            renderAboutPage: renderAboutPage,

            // boot принимает корневой узел и actions — набор
            // колбэков, которые LuCI-view передаёт извне.
            // Дом-адаптер зовёт их через handleUiAction, когда
            // видит data-gmg-ui на элементе.
            //
            // Если actions не передан или поле не задано —
            // handleUiAction пишет в лог и ничего не делает.
            boot: function (root, actions) {
                var app = createApp({
                    root: root,
                    api: api,
                    actions: actions || {},
                });
                app.start();
                return app;
            },
        },

        core: function () {
            return {
                createPoller: createPoller,
                createTasks: createTasks,
                createEngine: createEngine,
                decode: decode,
                log: log,
            };
        },
    });
}