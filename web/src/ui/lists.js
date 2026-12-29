// lists.js — компоненты страницы списков.
//
// Не знает про LuCI. Возвращает HTMLElement'ы, которые LuCI
// вставляет в свою разметку, а standalone — в body напрямую.
//
// Зависимости:
//   - h() из ./h.js — вместо E();
//   - formatSize/formatTs из ../core/format.js;
//   - groupLists из ../core/groups.js;
//   - _() — глобальная функция перевода. LuCI её определяет;
//     standalone должен предоставить заглушку или свой словарь.

import { h } from './h.js';
import { formatSize, formatTs } from '../core/format.js';
import { groupLists } from '../core/groups.js';

// ─── Дашборд одного типа ────────────────────────────────────

function dashboardBody(lists) {
    if (lists.length === 0) {
        return h('p', { 'class': 'gmg-dashboard__empty' }, _('None'));
    }
    return h('div',
        { 'class': 'gmg-dashboard__body' },
        lists.map(renderTile));
}

function renderDashboard(type, lists) {
    var title = type === 'ip' ? _('IP') : _('Domain');
    return h('div', { 'class': 'gmg-dashboard' }, [
        h('div', { 'class': 'gmg-dashboard__title' }, title),
        dashboardBody(lists),
    ]);
}

function copyTargetPath(text) {
    if (!text || text === '—') return Promise.resolve(false);
    if (navigator && navigator.clipboard && typeof navigator.clipboard.writeText === 'function') {
        return navigator.clipboard.writeText(text).then(function () {
            return true;
        }).catch(function () {
            return fallbackCopyTarget(text);
        });
    }
    return Promise.resolve(fallbackCopyTarget(text));
}

function makeCopyIcon(kind) {
    var ns = 'http://www.w3.org/2000/svg';
    var svg = document.createElementNS(ns, 'svg');
    svg.setAttribute('viewBox', '0 0 16 16');
    svg.setAttribute('width', '13');
    svg.setAttribute('height', '13');
    svg.setAttribute('fill', 'none');
    svg.setAttribute('stroke', 'currentColor');
    svg.setAttribute('stroke-width', '1.5');
    svg.setAttribute('stroke-linecap', 'round');
    svg.setAttribute('stroke-linejoin', 'round');
    svg.setAttribute('aria-hidden', 'true');
    svg.setAttribute('class', 'gmg-tile__copy-icon');

    if (kind === 'check') {
        var poly = document.createElementNS(ns, 'polyline');
        poly.setAttribute('points', '3.5 8.5 6.5 11.5 12.5 4.5');
        svg.appendChild(poly);
    } else {
        var rect = document.createElementNS(ns, 'rect');
        rect.setAttribute('x', '5.5');
        rect.setAttribute('y', '5.5');
        rect.setAttribute('width', '8');
        rect.setAttribute('height', '8');
        rect.setAttribute('rx', '1.5');
        var path = document.createElementNS(ns, 'path');
        path.setAttribute('d', 'M10.5 5.5V4A1.5 1.5 0 0 0 9 2.5H4A1.5 1.5 0 0 0 2.5 4v5A1.5 1.5 0 0 0 4 10.5h1.5');
        svg.appendChild(rect);
        svg.appendChild(path);
    }
    return svg;
}

function fallbackCopyTarget(text) {
    try {
        var ta = document.createElement('textarea');
        ta.value = text;
        ta.setAttribute('readonly', 'readonly');
        ta.style.position = 'fixed';
        ta.style.left = '-9999px';
        document.body.appendChild(ta);
        ta.select();
        var ok = document.execCommand('copy');
        document.body.removeChild(ta);
        return !!ok;
    } catch (e) {
        return false;
    }
}

// ─── Плитка одного списка ───────────────────────────────────

function renderTile(list) {
    var stateClass = list.enabled
        ? 'gmg-tile__state--on'
        : 'gmg-tile__state--off';
    var stateText = list.enabled ? _('Active') : _('Disabled');

    var filterClass = list.enabled
        ? 'gmg-tile--enabled'
        : 'gmg-tile--disabled';

    var size = formatSize(list.exists === false ? null : list.size);
    var countVal = list.exists === false ? 0 : (list.record_count || 0);
    var countText = countVal > 0 ? (String(countVal) + _(' rules')) : '';
    var mtimeText = formatTs(list.exists === false ? 0 : (list.last_updated || list.mtime));
    var hasMtime = mtimeText !== null;
    var mtime = hasMtime ? mtimeText : _('Never');
    var mtimeClass = hasMtime
        ? 'gmg-tile__mtime'
        : 'gmg-tile__mtime gmg-tile__mtime--never';

    var tile = h('div', {
        'class': 'gmg-tile ' + filterClass,
        'data-gmg-subscribe': 'list.update list.delete list.update_all',
        'data-gmg-payload-name': list.name,
    }, [
        h('div', { 'class': 'gmg-tile__head' }, [
            h('span', { 'class': 'gmg-tile__name' }, list.name),
            h('div', { 'class': 'gmg-tile__actions' }, [
                h('button', {
                    'class': 'cbi-button gmg-btn',
                    'data-gmg-tag': 'update',
                    'data-gmg-complete': 'success:deploy',
                }, _('Update')),
                h('button', {
                    'class': 'cbi-button gmg-btn',
                    'data-gmg-ui': 'edit',
                }, _('Edit')),
                h('button', {
                    'class': 'cbi-button gmg-btn gmg-btn--danger',
                    'data-gmg-tag': 'delete',
                    'data-gmg-complete': 'success',
                }, _('Del')),
            ]),
        ]),
        h('div', { 'class': 'gmg-tile__info' }, [
            h('span', { 'class': 'gmg-tile__label' }, _('URL')),
            h('span', { 'class': 'gmg-tile__value' }, list.url || '—'),
            h('span', { 'class': 'gmg-tile__label' }, _('Target')),
            h('span', { 'class': 'gmg-tile__target-wrap' }, [
                h('span', { 'class': 'gmg-tile__value' }, list.target || '—'),
                h('button', {
                    'type': 'button',
                    'class': 'cbi-button gmg-btn gmg-tile__copy',
                    'title': _('Copy target path'),
                    'aria-label': _('Copy target path'),
                    'disabled': !list.target ? 'disabled' : null,
                    'onclick': function (ev) {
                        var btn = ev.currentTarget;
                        var valEl = tile.querySelectorAll('.gmg-tile__value')[1];
                        var path = valEl ? valEl.textContent : '';
                        copyTargetPath(path).then(function (ok) {
                            if (!ok) return;
                            if (btn._gmgCopyTimer) clearTimeout(btn._gmgCopyTimer);
                            btn.textContent = '';
                            btn.appendChild(makeCopyIcon('check'));
                            btn.setAttribute('title', _('Copied'));
                            btn.classList.add('gmg-tile__copy--ok');
                            btn._gmgCopyTimer = setTimeout(function () {
                                btn.textContent = '';
                                btn.appendChild(makeCopyIcon('copy'));
                                btn.setAttribute('title', _('Copy target path'));
                                btn.classList.remove('gmg-tile__copy--ok');
                                btn._gmgCopyTimer = null;
                            }, 1400);
                        });
                    },
                }, [makeCopyIcon('copy')]),
            ]),
        ]),
        h('div', { 'class': 'gmg-tile__divider' }),
        h('div', { 'class': 'gmg-tile__foot' }, [
            h('span', { 'class': 'gmg-tile__meta' }, [
                h('span', { 'class': 'gmg-tile__size' }, size),
                h('span', {
                    'class': 'gmg-tile__sep gmg-tile__meta-sep' + (countText ? '' : ' gmg-tile__hidden'),
                }, '·'),
                h('span', {
                    'class': 'gmg-tile__count' + (countText ? '' : ' gmg-tile__hidden'),
                }, countText),
            ]),
            h('span', { 'class': 'gmg-tile__state-date' }, [
                h('span', {
                    'class': 'gmg-tile__state ' + stateClass,
                }, stateText),
                h('span', { 'class': 'gmg-tile__sep' }, '·'),
                h('span', { 'class': mtimeClass }, mtime),
            ]),
        ]),
        h('div', {
            'class': 'gmg-tile__live' + (list.last_error ? ' gmg-tile__live--err' : ' gmg-tile__hidden'),
        }, list.last_error || ''),
    ]);

    tile.addEventListener('gmg:event', onTileEvent);
    tile.addEventListener('gmg:meta', function (ev) {
        applyTileMeta(tile, ev.detail);
    });
    tile.addEventListener('gmg:error', function () {
        flashTile(tile, false);
    });

    // Реакция на успешный ack RPC-вызова. list.delete —
    // единственный случай здесь: тайл удаляет себя сам.
    // list.update не обрабатывается: его визуальная реакция
    // идёт через gmg:event от поллера, а ack лишь фиксирует,
    // что запрос принят.
    tile.addEventListener('gmg:applied', function (ev) {
        var detail = ev.detail;
        if (detail.tag === 'list.delete' &&
            detail.payload.name === list.name) {
            var body = tile.parentElement;
            tile.remove();
            if (body && body.classList.contains('gmg-dashboard__body') &&
                body.querySelectorAll('.gmg-tile').length === 0) {
                body.replaceWith(h('p', { 'class': 'gmg-dashboard__empty' }, _('None')));
            }
        }
    });

    return tile;
}

function flashTile(el, ok) {
    var okClass = 'gmg-tile--flash-ok';
    var errClass = 'gmg-tile--flash-err';
    var activeClass = ok ? okClass : errClass;

    if (el._gmgFlashTimer) {
        clearTimeout(el._gmgFlashTimer);
        el._gmgFlashTimer = null;
    }

    el.classList.remove(okClass);
    el.classList.remove(errClass);
    void el.offsetWidth;
    el.classList.add(activeClass);
    el._gmgFlashTimer = setTimeout(function () {
        el.classList.remove(activeClass);
        el._gmgFlashTimer = null;
    }, 1800);
}

function phaseLabel(phase, msg) {
    if (msg && msg !== 'started') {
        if (msg === 'not modified') return _('Up to date');
        if (msg === 'updated') return '';
        if (msg === 'skipped') return _('Skipped');
        return msg;
    }
    switch (phase) {
        case 'download': return _('Downloading…');
        case 'parse': return _('Parsing…');
        case 'convert': return _('Converting…');
        case 'deploy': return _('Deploying…');
        case 'pipeline': return _('Updating…');
        default: return phase ? (phase + '…') : _('Updating…');
    }
}

function setTileLive(tile, text, mode) {
    var liveEl = tile && tile.querySelector('.gmg-tile__live');
    if (!liveEl) return;
    liveEl.classList.remove('gmg-tile__live--active', 'gmg-tile__live--err', 'gmg-tile__hidden');
    if (!text) {
        liveEl.textContent = '';
        liveEl.classList.add('gmg-tile__hidden');
        return;
    }
    liveEl.textContent = text;
    if (mode === 'err') {
        liveEl.classList.add('gmg-tile__live--err');
    } else if (mode === 'active') {
        liveEl.classList.add('gmg-tile__live--active');
    }
}

function onTileEvent(ev) {
    var el = ev.currentTarget;
    var event = ev.detail;
    var payload = event && event.payload;
    var phase = payload && payload.phase;

    if (event.state === 'start') {
        setTileLive(el, phaseLabel(phase, payload && payload.msg), 'active');
    } else if (event.state === 'success') {
        flashTile(el, true);
        if (phase === 'pipeline' || phase === 'deploy') {
            setTileLive(el, '', '');
        } else {
            var lbl = phaseLabel(phase, payload && payload.msg);
            if (lbl) setTileLive(el, lbl, 'active');
        }
    } else if (event.state === 'failure') {
        flashTile(el, false);
        setTileLive(el, (payload && payload.msg) || _('Update failed'), 'err');
    }
}

function applyTileMeta(tile, info) {
    if (!tile || !info || typeof info !== 'object') return;

    var sizeEl = tile.querySelector('.gmg-tile__size');
    if (sizeEl) {
        var sizeVal = info.exists === false ? null : info.size;
        sizeEl.textContent = formatSize(sizeVal);
    }

    var countEl = tile.querySelector('.gmg-tile__count');
    var metaSepEl = tile.querySelector('.gmg-tile__meta-sep');
    if (countEl) {
        var countVal = info.exists === false ? 0 : (info.record_count || 0);
        if (countVal > 0) {
            countEl.textContent = String(countVal) + _(' rules');
            countEl.classList.remove('gmg-tile__hidden');
            if (metaSepEl) metaSepEl.classList.remove('gmg-tile__hidden');
        } else {
            countEl.textContent = '';
            countEl.classList.add('gmg-tile__hidden');
            if (metaSepEl) metaSepEl.classList.add('gmg-tile__hidden');
        }
    }

    var mtimeEl = tile.querySelector('.gmg-tile__mtime');
    if (mtimeEl) {
        var mtimeText = formatTs(info.exists === false ? 0 : (info.last_updated || info.mtime));
        if (mtimeText !== null) {
            mtimeEl.textContent = mtimeText;
            mtimeEl.classList.remove('gmg-tile__mtime--never');
        } else {
            mtimeEl.textContent = _('Never');
            mtimeEl.classList.add('gmg-tile__mtime--never');
        }
    }

    if (typeof info.enabled === 'boolean') {
        tile.classList.toggle('gmg-tile--enabled', info.enabled);
        tile.classList.toggle('gmg-tile--disabled', !info.enabled);
        var stateEl = tile.querySelector('.gmg-tile__state');
        if (stateEl) {
            stateEl.classList.toggle('gmg-tile__state--on', info.enabled);
            stateEl.classList.toggle('gmg-tile__state--off', !info.enabled);
            stateEl.textContent = info.enabled ? _('Active') : _('Disabled');
        }
    }

    var values = tile.querySelectorAll('.gmg-tile__value');
    if (values.length >= 2) {
        if (info.url !== undefined) values[0].textContent = info.url || '—';
        if (info.target !== undefined) {
            values[1].textContent = info.target || '—';
            var copyBtn = tile.querySelector('.gmg-tile__copy');
            if (copyBtn) copyBtn.disabled = !info.target;
        }
    }

    if (info.last_error) {
        setTileLive(tile, info.last_error, 'err');
    } else {
        var liveEl = tile.querySelector('.gmg-tile__live');
        if (liveEl && !liveEl.classList.contains('gmg-tile__live--active')) {
            setTileLive(tile, '', '');
        }
    }
}

// ─── Секция группы ──────────────────────────────────────────

function renderSection(section) {
    var title = section.name || _('Ungrouped');

    var attrs = { 'class': 'gmg-section' };
    if (section.name) {
        // Маркер для пересчёта summary: секция «Ungrouped» не
        // считается группой.
        attrs['data-gmg-named'] = '';
    }

    var el = h('div', attrs, [
        h('div', { 'class': 'gmg-section__head' }, [
            h('h3', { 'class': 'gmg-section__title' }, title),
        ]),
        h('div', { 'class': 'gmg-section__body' }, [
            renderDashboard('ip', section.ip),
            renderDashboard('domain', section.domain),
        ]),
    ]);

    if (section.name) {
        el.addEventListener('gmg:applied', function (ev) {
            var detail = ev.detail;
            if (detail.tag === 'group.delete' &&
                detail.payload.name === section.name) {
                el.remove();
            }
        });
    }

    return el;
}

// ─── Сводка ─────────────────────────────────────────────────

// createSummary возвращает компонент сводки: элемент для
// вставки в шапку и функцию update, которая перерисовывает
// содержимое.
//
// Сводка обновляется после list.delete и group.delete, потому
// что числа в ней — единственное место, где изменение видно
// вне конкретной плитки или секции.
function createSummary() {
    var el = h('div', { 'class': 'gmg-page__summary' });

    function update(counts) {
        el.innerHTML = '';
        var parts = [];

        parts.push(h('button', {
            'type': 'button',
            'class': 'gmg-summary__item gmg-summary__item--active',
            'data-gmg-ui': 'filter',
            'data-gmg-payload-filter': 'all',
        }, [
            h('b', {}, String(counts.total)),
            counts.total === 1 ? _(' list') : _(' lists'),
        ]));

        parts.push(h('span', { 'class': 'gmg-summary__sep' }, '·'));

        parts.push(h('button', {
            'type': 'button',
            'class': 'gmg-summary__item',
            'data-gmg-ui': 'filter',
            'data-gmg-payload-filter': 'enabled',
        }, [
            h('b', {}, String(counts.enabled)),
            _(' enabled'),
        ]));

        if (counts.groups > 0) {
            parts.push(h('span', { 'class': 'gmg-summary__sep' }, '·'));
            parts.push(h('span', { 'class': 'gmg-summary__stat' }, [
                h('b', {}, String(counts.groups)),
                counts.groups === 1 ? _(' group') : _(' groups'),
            ]));
        }

        parts.forEach(function (p) { el.appendChild(p); });
    }

    return { el: el, update: update };
}

// countFromDom пересчитывает сводку по текущему состоянию
// DOM. Единственный источник правды после изменения — DOM
// без удалённых узлов, потому что ни модель, ни серверный
// снимок локально не обновляются.
function countFromDom(root) {
    var tiles = root.querySelectorAll('.gmg-tile');
    var total = tiles.length;
    var enabled = 0;
    for (var i = 0; i < tiles.length; i++) {
        if (tiles[i].classList.contains('gmg-tile--enabled')) enabled++;
    }

    var named = root.querySelectorAll('.gmg-section[data-gmg-named]');

    return {
        total: total,
        enabled: enabled,
        groups: named.length,
    };
}

// ─── Страница ───────────────────────────────────────────────

export function renderPage(resp) {
    if (resp && resp.ok === false) {
        return h('div', {
            'class': 'cbi-map gmg-page',
            'data-gmg-root': '',
            'data-gmg-dashboard': 'list',
            'data-gmg-filter': 'all',
        }, [
            h('div', { 'class': 'gmg-page__head' }, [
                h('h2', { 'class': 'gmg-page__title' }, _('GetMyGeo Lists')),
            ]),
            h('div', { 'class': 'gmg-modal__error' },
                _('Failed to load lists: ') + (resp.error || _('unknown error'))),
        ]);
    }

    var lists = (resp && resp.data && resp.data.lists) || [];
    var sections = groupLists(lists);

    if (sections.length === 0) {
        return h('div', {
            'class': 'cbi-map gmg-page',
            'data-gmg-root': '',
            'data-gmg-dashboard': 'list',
            'data-gmg-filter': 'all',
        }, [
            h('div', { 'class': 'gmg-page__head' }, [
                h('h2', { 'class': 'gmg-page__title' }, _('GetMyGeo Lists')),
                h('div', { 'class': 'gmg-page__head-actions' }, [
                    h('button', {
                        'class': 'cbi-button cbi-button-neutral gmg-btn gmg-btn--info gmg-page__edit-btn',
                        'data-gmg-ui': 'edit-groups',
                    }, _('Edit groups')),
                ]),
            ]),
            h('p', { 'style': 'opacity:.6;' }, _('No lists configured.')),
        ]);
    }

    var summary = createSummary();

    var enabled = 0;
    for (var i = 0; i < lists.length; i++) {
        if (lists[i].enabled) enabled++;
    }
    var namedGroups = 0;
    for (var j = 0; j < sections.length; j++) {
        if (sections[j].name) namedGroups++;
    }
    summary.update({
        total: lists.length,
        enabled: enabled,
        groups: namedGroups,
    });

    var root = h('div', {
        'class': 'cbi-map gmg-page',
        'data-gmg-root': '',
        'data-gmg-dashboard': 'list',
        'data-gmg-filter': 'all',
    }, [
        h('div', { 'class': 'gmg-page__head' }, [
            h('h2', { 'class': 'gmg-page__title' }, _('GetMyGeo Lists')),
            h('div', { 'class': 'gmg-page__head-actions' }, [
                summary.el,
                h('button', {
                    'class': 'cbi-button cbi-button-neutral gmg-btn gmg-btn--info gmg-page__edit-btn',
                    'data-gmg-ui': 'edit-groups',
                }, _('Edit groups')),
            ]),
        ]),
        h('div', { 'class': 'gmg-sections' }, sections.map(renderSection)),
    ]);

    // Слушаем gmg:applied на корне. Событие всплыло сюда от
    // кнопки внутри плитки, значит изменения в DOM уже
    // применены (плитка себя удалила, если это было list.delete).
    // Пересчитываем сводку по факту — что осталось в DOM,
    // то и показываем.
    //
    // setTimeout(0) — порядок срабатывания слушателей вдоль
    // пути всплытия не определён; к моменту нашей функции
    // плитка должна уже исчезнуть, и микротаск это гарантирует.
    root.addEventListener('gmg:applied', function (ev) {
        var tag = ev.detail.tag;
        if (tag !== 'list.delete' && tag !== 'list.create' &&
            tag !== 'group.delete' && tag !== 'group.create') {
            return;
        }
        setTimeout(function () {
            summary.update(countFromDom(root));
        }, 0);
    });

    return root;
}