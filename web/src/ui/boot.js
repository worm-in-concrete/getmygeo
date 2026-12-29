// boot.js — сборка ядра и адаптера в одно приложение.
//
// Принимает root, api и actions, создаёт tasks, engine, poller,
// adapter, связывает их и запускает. Вьюха вызывает createApp
// один раз после рендера.
//
// Всё, что зависит от транспорта, спрятано за api.* — boot.js
// не знает ни про ubus, ни про fetch. В standalone подставится
// другой api, а boot останется тот же.

import { createTasks } from '../core/tasks.js';
import { createEngine } from '../core/engine.js';
import { createPoller } from '../core/poller.js';
import { createDomAdapter } from './dom-adapter.js';
import * as log from '../core/log.js';

// TERMINAL_TAGS перечисляет теги, у которых ack является
// финальным ответом: событий после него не будет. Task в
// таблице pending-задач завершается сразу после успешного
// ответа, а не по событию из поллера. Без этого набора
// задача от list.delete висит до TTL — шесть минут кнопка
// остаётся жёлтой, хотя работа давно сделана.
var TERMINAL_TAGS = {
    'list.delete': true,
    'group.delete': true,
};

export function createApp({ root, api, actions }) {
    if (!root) throw new Error('boot: root required');
    if (!api) throw new Error('boot: api required');
    actions = actions || {};

    const tasks = createTasks({
        onExpire: function (task) {
            if (task.el) {
                task.el.classList.remove('gmg-btn--pending');
            }
            log.debug('boot: task expired', task.tag, task.payload);
        },
    });

    const adapter = createDomAdapter({
        root: root,
        onClick: handleClick,
        onUiAction: handleUiAction,
    });

    const engine = createEngine({
        tasks: tasks,
        sink: adapter.sink,
        onError: function (err, ctx) {
            log.error('boot: engine error', err, ctx);
        },
    });

    const refreshInflight = new Set();
    const refreshPending = new Set();

    function shouldRefreshMeta(event) {
        if (!event || event.task !== 'list.update' || !event.payload || !event.payload.name) {
            return false;
        }
        var phase = event.payload.phase;
        if (event.state === 'success') {
            if (phase === 'pipeline' || phase === 'deploy') return true;
            if (phase === 'download' && event.payload.msg === 'not modified') return true;
        }
        if (event.state === 'failure' && phase === 'pipeline') {
            return true;
        }
        return false;
    }

    function refreshListMeta(name) {
        if (!name || typeof api.call !== 'function') return;
        if (refreshInflight.has(name)) {
            refreshPending.add(name);
            return;
        }
        refreshInflight.add(name);
        api.call('list.get', { name: name }).then(function (resp) {
            if (!resp || resp.ok !== true || !resp.data || !resp.data.list) return;
            var targets = adapter.sink.match('list.update', { name: name });
            for (var i = 0; i < targets.length; i++) {
                targets[i].dispatchEvent(new CustomEvent('gmg:meta', {
                    bubbles: false,
                    composed: false,
                    detail: resp.data.list,
                }));
            }
        }).catch(function (err) {
            log.warn('boot: list.get refresh failed', name, err);
        }).then(function () {
            refreshInflight.delete(name);
            if (refreshPending.delete(name)) {
                refreshListMeta(name);
            }
        });
    }

    let started = false;
    let hasMounted = false;
    let observer = null;

    function isDetached() {
        if (root.isConnected) {
            hasMounted = true;
            return false;
        }
        return hasMounted;
    }

    function stopApp() {
        if (!started) return;
        started = false;
        poller.stop();
        adapter.stop();
        if (observer) {
            try { observer.disconnect(); } catch (e) { /* ignore */ }
            observer = null;
        }
        if (typeof window !== 'undefined') {
            window.removeEventListener('pagehide', stopApp);
            window.removeEventListener('beforeunload', stopApp);
        }
        if (typeof document !== 'undefined') {
            document.removeEventListener('visibilitychange', onVisibilityChange);
        }
        log.debug('boot: stopped');
    }

    function onVisibilityChange() {
        if (!started) return;
        if (isDetached()) {
            stopApp();
            return;
        }
        if (typeof document !== 'undefined' && document.hidden) {
            poller.stop();
        } else {
            poller.start();
        }
    }

    const poller = createPoller({
        wait: function (sid, t) {
            if (!started || isDetached()) {
                stopApp();
                return Promise.resolve({ entries: [] });
            }
            if (typeof document !== 'undefined' && document.hidden) {
                poller.stop();
                return Promise.resolve({ entries: [] });
            }
            return api.wait(t);
        },
        onBatch: function (events) {
            engine.handleBatch(events);
            if (!Array.isArray(events)) return;
            for (var i = 0; i < events.length; i++) {
                if (typeof actions.onEvent === 'function') {
                    actions.onEvent(events[i]);
                }
                if (shouldRefreshMeta(events[i])) {
                    refreshListMeta(events[i].payload.name);
                }
            }
        },
        onError: function (err) {
            var msg = (err && err.message) || String(err);
            if (/timed out/i.test(msg)) {
                log.debug('boot: poller timeout', msg);
            } else {
                log.warn('boot: poller error', err);
            }
        },
    });

    // ─── Обработка клика ────────────────────────────────────────

    function handleClick(tag, payload, el, completeAttr) {
        // Дедупликация: если такая задача уже в полёте, второй
        // RPC не отправляем.
        const existing = tasks.match(tag, payload);
        if (existing) {
            log.debug('boot: task already pending, skip RPC', tag, payload);
            return;
        }

        const spec = parseComplete(completeAttr);

        const task = tasks.create(tag, payload, function (t, event) {
            var isPipelineDone = tag === 'list.update' &&
                event.state === 'success' &&
                event.payload &&
                event.payload.phase === 'pipeline';
            if (event.state === 'failure' || isPipelineDone || matchesComplete(event, spec)) {
                log.debug('boot: task done', tag, event.state,
                    event.payload && event.payload.phase);
                tasks.remove(t);
                if (t.el) t.el.classList.remove('gmg-btn--pending');
            }
        });
        task.el = el;

        if (el.classList.contains('cbi-button')) {
            el.classList.add('gmg-btn--pending');
        }

        api.call(tag, payload).then(function (resp) {
            log.debug('boot: ack', tag, resp);

            if (!resp || resp.ok !== true) {
                var msg = (resp && resp.error) || 'request rejected';
                log.error('boot: call rejected', tag, msg, resp);
                tasks.remove(task);
                if (task.el) task.el.classList.remove('gmg-btn--pending');
                el.dispatchEvent(new CustomEvent('gmg:error', {
                    bubbles: true,
                    composed: false,
                    detail: {
                        tag: tag,
                        payload: payload,
                        error: msg,
                    },
                }));
                return;
            }

            // Оповещаем UI. bubbles: true — кнопка сидит
            // глубоко в дереве, а слушатели находятся на
            // плитке, секции, корне. Все они должны увидеть
            // одно и то же событие.
            //
            // composed: false — на случай shadow DOM в
            // будущих версиях LuCI, изоляция как в gmg:event.
            el.dispatchEvent(new CustomEvent('gmg:applied', {
                bubbles: true,
                composed: false,
                detail: {
                    tag: tag,
                    payload: payload,
                    response: resp,
                },
            }));

            // Терминальные теги: ack = done. Снимаем pending,
            // удаляем задачу из таблицы.
            if (TERMINAL_TAGS[tag]) {
                tasks.remove(task);
                if (task.el) {
                    task.el.classList.remove('gmg-btn--pending');
                }
            }
        }).catch(function (err) {
            log.error('boot: call failed', tag, err);
            tasks.remove(task);
            if (task.el) task.el.classList.remove('gmg-btn--pending');
            el.dispatchEvent(new CustomEvent('gmg:error', {
                bubbles: true,
                composed: false,
                detail: {
                    tag: tag,
                    payload: payload,
                    error: (err && err.message) || String(err),
                },
            }));
        });
    }

    function handleUiAction(action, payload, el) {
        if (action === 'edit') {
            if (typeof actions.onEditList !== 'function') {
                log.warn('boot: edit action has no handler; pass onEditList');
                return;
            }
            actions.onEditList(payload, function () {
                window.location.reload();
            });
            return;
        }
        if (action === 'edit-groups') {
            if (typeof actions.onEditGroups !== 'function') {
                log.warn('boot: edit-groups action has no handler; pass onEditGroups');
                return;
            }
            actions.onEditGroups(function () {
                window.location.reload();
            });
            return;
        }
        if (action === 'filter') {
            applyFilter(payload.filter, el);
            return;
        }
        log.debug('boot: unknown ui action', action, payload);
    }

    // applyFilter переключает визуальный фильтр на корне view.
    //
    // Состояние фильтра живёт не в JS-переменной, а прямо в
    // DOM: класс gmg-page--filter-* на корне и атрибут
    // data-gmg-filter.
    //
    // Клик по активному фильтру сбрасывает в 'all' — toggle.
    function applyFilter(value, clickedEl) {
        if (!value) return;

        var r = clickedEl.closest('[data-gmg-root]');
        if (!r) return;

        var current = r.getAttribute('data-gmg-filter') || 'all';
        var next = (value === current && value !== 'all') ? 'all' : value;

        r.classList.remove(
            'gmg-page--filter-enabled',
            'gmg-page--filter-disabled'
        );
        if (next === 'enabled') {
            r.classList.add('gmg-page--filter-enabled');
        } else if (next === 'disabled') {
            r.classList.add('gmg-page--filter-disabled');
        }

        r.setAttribute('data-gmg-filter', next);

        var items = r.querySelectorAll('[data-gmg-ui="filter"]');
        for (var i = 0; i < items.length; i++) {
            var f = items[i].getAttribute('data-gmg-payload-filter');
            if (f === next) {
                items[i].classList.add('gmg-summary__item--active');
            } else {
                items[i].classList.remove('gmg-summary__item--active');
            }
        }

        log.debug('boot: filter applied', next);
    }

    // ─── Запуск ─────────────────────────────────────────────────

    function trackUpdate(name) {
        if (!name) return;
        var payload = { name: name };
        var targets = adapter.sink.match('list.update', payload);
        var btn = null;
        for (var i = 0; i < targets.length; i++) {
            var cand = targets[i].querySelector('[data-gmg-tag="update"]');
            if (cand) {
                btn = cand;
                cand.classList.add('gmg-btn--pending');
                break;
            }
        }
        var existing = tasks.match('list.update', payload);
        if (existing) {
            if (btn) existing.el = btn;
            return;
        }
        var task = tasks.create('list.update', payload, function (t, event) {
            var isPipelineDone = event.state === 'success' &&
                event.payload &&
                event.payload.phase === 'pipeline';
            if (event.state === 'failure' || isPipelineDone ||
                (event.state === 'success' && event.payload && event.payload.phase === 'deploy')) {
                tasks.remove(t);
                if (t.el) t.el.classList.remove('gmg-btn--pending');
            }
        });
        task.el = btn;
    }

    return {
        start: function () {
            if (started) return;
            started = true;
            hasMounted = !!root.isConnected;

            if (typeof window !== 'undefined') {
                window.addEventListener('pagehide', stopApp);
                window.addEventListener('beforeunload', stopApp);
            }
            if (typeof document !== 'undefined') {
                document.addEventListener('visibilitychange', onVisibilityChange);
            }
            if (typeof MutationObserver === 'function' &&
                typeof document !== 'undefined' && document.body) {
                observer = new MutationObserver(function () {
                    if (isDetached()) stopApp();
                });
                observer.observe(document.body, { childList: true, subtree: true });
            }

            api.call('meta.manifest', {}).then(function (resp) {
                if (resp && resp.ok === true && resp.data) {
                    adapter.setManifest(resp.data);
                }
            }).catch(function (err) {
                log.warn('boot: manifest unavailable, using string types', err);
            });

            adapter.start();
            if (!(typeof document !== 'undefined' && document.hidden)) {
                poller.start();
            }
            log.debug('boot: started');
        },

        stop: stopApp,

        rebuild: function () { adapter.rebuild(); },
        trackUpdate: trackUpdate,
        tasks: tasks,
        adapter: adapter,
    };
}

// parseComplete разбирает значение data-gmg-complete.
// Формат: "state" или "state:phase".
function parseComplete(s) {
    if (!s) return { state: 'success', phase: null };
    var i = s.indexOf(':');
    if (i < 0) return { state: s, phase: null };
    return {
        state: s.slice(0, i),
        phase: s.slice(i + 1),
    };
}

function matchesComplete(event, spec) {
    if (event.state !== spec.state) return false;
    if (spec.phase !== null) {
        var phase = event.payload && event.payload.phase;
        if (phase !== spec.phase) return false;
    }
    return true;
}