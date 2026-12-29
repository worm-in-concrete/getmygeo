// dom-adapter.js — мост между DOM и ядром событий.
//
// Три задачи:
//
//   1. Собирает карту [data-gmg-subscribe]-элементов по тегам, чтобы
//      движок мог доставлять события (list.update, list.delete, ...)
//      на конкретные элементы.
//   2. Делегирует клики: один слушатель на корне, при клике
//      ищет ближайший [data-gmg-tag], собирает payload из
//      data-gmg-payload-* по дереву и вызывает onClick.
//   3. Пересобирает карту при изменениях DOM через MutationObserver
//      — LuCI может перерисовывать части страницы, и карта должна
//      следовать за ней.
//
// Адаптер не знает, что делать с кликом. Он передаёт управление
// наружу через onClick(tag, payload, el, completeAttr). Решение
// о создании задачи, отправке RPC, pending-состоянии принимает
// boot.js.
//
// Адаптер не знает ни про LuCI, ни про ubus, ни про fetch.
// Всё, что он делает — читает атрибуты и вызывает колбэки.

import * as log from '../core/log.js';

// Соглашение по атрибутам:
//
//   data-gmg-root           — якорь view, в котором живёт адаптер
//   data-gmg-dashboard      — префикс для коротких тегов; "list"
//   data-gmg-tag            — короткий или полный тег на элементе
//                             действия ("update" → "list.update")
//   data-gmg-ui             — локальное действие ("edit"), не RPC
//   data-gmg-subscribe      — теги, события которых элемент слушает;
//                             пробел-разделённый список
//   data-gmg-payload-<name> — поле payload'а; наследуется вниз по
//                             дереву, внутренние переопределяют
//   data-gmg-complete       — когда считать задачу завершённой:
//                             "state" или "state:phase"

// Порядок обхода при сборе payload'а: от корня к элементу.
// Внутренние data-gmg-payload-* переопределяют внешние — так
// кнопка внутри плитки может подменить имя списка, если это
// когда-нибудь понадобится.

export function createDomAdapter({ root, onClick, onUiAction }) {
    if (!root) throw new Error('dom-adapter: root required');

    // index: tag → [{ el, payload }]. Строится заново при каждом
    // rebuild (start + MutationObserver).
    const index = new Map();

    // Кэш типов payload'а по тегам. Заполняется из манифеста.
    // Формат: tag → { field: type }.
    const manifestTypes = new Map();

    let observer = null;
    let rebuildTimer = null;

    // ─── Публичное API ──────────────────────────────────────────

    function start() {
        root.addEventListener('click', handleClick);
        rebuildIndex();
        observer = new MutationObserver(scheduleRebuild);
        observer.observe(root, { childList: true, subtree: true });
        log.debug('dom-adapter: started, index size', index.size);
    }

    function stop() {
        root.removeEventListener('click', handleClick);
        if (observer) {
            observer.disconnect();
            observer = null;
        }
        if (rebuildTimer) {
            clearTimeout(rebuildTimer);
            rebuildTimer = null;
        }
        index.clear();
    }

    function setManifest(m) {
        manifestTypes.clear();
        if (!m || !Array.isArray(m.commands)) return;
        for (const cmd of m.commands) {
            const types = Object.create(null);
            for (const f of (cmd.payload || [])) {
                types[f.json] = f.type;
            }
            manifestTypes.set(cmd.tag, types);
        }
        log.debug('dom-adapter: manifest loaded,', manifestTypes.size, 'tags');
    }

    // sink — то, что движок использует для доставки событий.
    const sink = {
        match: function (tag, payload) {
            const entries = index.get(tag);
            if (!entries || entries.length === 0) return [];
            const out = [];
            for (let i = 0; i < entries.length; i++) {
                if (subsetLoose(entries[i].payload, payload)) {
                    out.push(entries[i].el);
                }
            }
            return out;
        },

        dispatch: function (el, event) {
            // bubbles: false — событие адресуется конкретному
            // элементу. Родитель с собственным data-gmg-tag не
            // должен получить чужое событие.
            // composed: false — на случай shadow DOM в будущих
            // версиях LuCI.
            el.dispatchEvent(new CustomEvent('gmg:event', {
                detail: event,
                bubbles: false,
                composed: false,
            }));
        },
    };

    function rebuildNow() {
        if (rebuildTimer) {
            clearTimeout(rebuildTimer);
            rebuildTimer = null;
        }
        rebuildIndex();
    }

    return { sink, start, stop, setManifest, rebuild: rebuildNow };

    // ─── Клик ───────────────────────────────────────────────────

    function handleClick(ev) {
        const target = ev.target;
        if (!target || typeof target.closest !== 'function') return;

        // Локальное UI-действие. Проверяем первым, потому что
        // один и тот же элемент мог бы иметь оба атрибута, и
        // UI-действие специфичнее.
        const uiEl = target.closest('[data-gmg-ui]');
        if (uiEl && root.contains(uiEl)) {
            const action = uiEl.getAttribute('data-gmg-ui');
            const payload = buildPayload(uiEl, null);
            if (onUiAction) onUiAction(action, payload, uiEl);
            return;
        }

        // RPC-действие.
        const tagEl = target.closest('[data-gmg-tag]');
        if (!tagEl || !root.contains(tagEl)) return;

        const tag = resolveTag(tagEl);
        if (!tag) {
            log.warn('dom-adapter: cannot resolve tag', tagEl);
            return;
        }

        const payload = buildPayload(tagEl, tag);
        const complete = tagEl.getAttribute('data-gmg-complete') || 'success';

        log.debug('dom-adapter: click', tag, payload, complete);

        if (onClick) onClick(tag, payload, tagEl, complete);
    }

    // resolveTag: короткий тег ("update") превращается в полный
    // ("list.update") через ближайший data-gmg-dashboard.
    // Если на элементе уже полный тег (с точкой), используется
    // как есть.
    function resolveTag(el) {
        const local = el.getAttribute('data-gmg-tag');
        if (!local) return null;
        if (local.indexOf('.') >= 0) return local;

        const dash = el.closest('[data-gmg-dashboard]');
        if (!dash) return local;
        const ns = dash.getAttribute('data-gmg-dashboard');
        if (!ns) return local;
        return ns + '.' + local;
    }

    // buildPayload собирает payload из data-gmg-payload-* по
    // дереву от корня view до элемента. Значения приводятся к
    // типу из манифеста, если он есть; иначе остаются строками.
    //
    // Атрибуты читаются в порядке от внешнего к внутреннему,
    // так что внутренние переопределяют внешние.
    function buildPayload(el, tag) {
        const chain = [];
        let node = el;
        while (node && node !== root && node !== document.body) {
            chain.push(node);
            node = node.parentElement;
        }
        chain.reverse();

        const types = tag ? (manifestTypes.get(tag) || {}) : {};
        const payload = {};

        for (let i = 0; i < chain.length; i++) {
            const attrs = chain[i].attributes;
            for (let j = 0; j < attrs.length; j++) {
                const name = attrs[j].name;
                if (name.indexOf('data-gmg-payload-') !== 0) continue;
                const field = name
                    .slice('data-gmg-payload-'.length)
                    .replace(/-/g, '_');
                const type = types[field] || 'string';
                payload[field] = coerce(attrs[j].value, type);
            }
        }
        return payload;
    }

    // ─── Индекс для событий ─────────────────────────────────────

    function scheduleRebuild() {
        if (rebuildTimer) clearTimeout(rebuildTimer);
        rebuildTimer = setTimeout(function () {
            rebuildTimer = null;
            rebuildIndex();
        }, 50);
    }

    function rebuildIndex() {
        index.clear();
        const subs = root.querySelectorAll('[data-gmg-subscribe]');
        for (let i = 0; i < subs.length; i++) {
            const el = subs[i];
            const raw = el.getAttribute('data-gmg-subscribe') || '';
            const tags = raw.split(/\s+/).filter(Boolean);
            if (tags.length === 0) continue;

            const payload = buildPayload(el, null);

            for (let j = 0; j < tags.length; j++) {
                const tag = tags[j];
                let bucket = index.get(tag);
                if (!bucket) {
                    bucket = [];
                    index.set(tag, bucket);
                }
                bucket.push({ el: el, payload: payload });
            }
        }
        log.debug('dom-adapter: index rebuilt,', index.size, 'tags');
    }
}

// coerce — тот же принцип, что был в решении, но по типу из
// манифеста, а не по эвристике. Строка "1024" остаётся строкой,
// если тип поля — string; станет числом, если тип — int.
function coerce(value, type) {
    if (type === 'bool' || type === 'boolean') {
        return value === 'true' || value === '1';
    }
    if (type === 'int' || type === 'uint' || type === 'int64' || type === 'uint64') {
        if (!/^-?\d+$/.test(String(value).trim())) return value;
        const n = parseInt(value, 10);
        return Number.isSafeInteger(n) ? n : value;
    }
    if (type === 'float' || type === 'float64') {
        const s = String(value).trim();
        if (!s || !/^-?\d+(\.\d+)?([eE][+-]?\d+)?$/.test(s)) return value;
        const n = parseFloat(s);
        return Number.isFinite(n) ? n : value;
    }
    return value;
}

// subsetLoose — сравнение по строковому представлению. У
// data-атрибутов значения всегда строки; у события они приходят
// из JSON и могут быть числами. Сравнение через String()
// примиряет оба мира.
//
// Глубокая проверка здесь не нужна: payload'ы наших тегов плоские.
// Если когда-нибудь появится вложенный, эту функцию надо будет
// заменить на рекурсивную версию.
function subsetLoose(sub, sup) {
    if (!sup || typeof sup !== 'object') {
        for (const k in sub) {
            if (Object.prototype.hasOwnProperty.call(sub, k)) return false;
        }
        return true;
    }
    for (const k in sub) {
        if (Object.prototype.hasOwnProperty.call(sub, k)) {
            if (sup[k] === undefined) return false;
            if (String(sub[k]) !== String(sup[k])) return false;
        }
    }
    return true;
}