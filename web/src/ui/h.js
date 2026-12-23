// h.js — минимальный конструктор DOM-узлов.
//
// Не знает про LuCI. Возвращает обычный HTMLElement; LuCI
// принимает любой Node в массив детей у E() и вставляет в
// своё дерево. Standalone использует его напрямую.
//
// Контракт:
//
//   h(tag, attrs, children)
//
//   attrs['class']   → className
//   attrs['style']   → style.cssText (строка)
//   attrs['onclick'] → addEventListener('click', ...)
//   attrs[k] = false → пропустить (для условных атрибутов)
//   attrs[k] = true  → setAttribute(k, '')
//   остальное        → setAttribute
//
//   children: строка/число → текстовый узел
//   children: Node         → appendChild
//   children: массив       → рекурсивно
//   children: null/false   → пропустить (для условных поддеревьев)

export function h(tag, attrs, children) {
    var el = document.createElement(tag);

    if (attrs) {
        for (var k in attrs) {
            if (!Object.prototype.hasOwnProperty.call(attrs, k)) continue;
            var v = attrs[k];
            if (v === null || v === undefined || v === false) continue;

            if (k === 'class') {
                el.className = v;
            } else if (k === 'style' && typeof v === 'string') {
                el.style.cssText = v;
            } else if (k.length > 2 && k.slice(0, 2) === 'on') {
                el.addEventListener(k.slice(2), v);
            } else {
                el.setAttribute(k, v === true ? '' : v);
            }
        }
    }

    if (children !== null && children !== undefined) {
        appendChildren(el, children);
    }
    return el;
}

function appendChildren(el, node) {
    if (Array.isArray(node)) {
        for (var i = 0; i < node.length; i++) {
            appendChildren(el, node[i]);
        }
        return;
    }
    if (node instanceof Node) {
        el.appendChild(node);
        return;
    }
    if (node === null || node === undefined || node === false) {
        return;
    }
    el.appendChild(document.createTextNode(String(node)));
}