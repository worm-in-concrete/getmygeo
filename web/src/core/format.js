// format.js — человекочитаемые представления чисел и времени.
//
// Чистые функции. Ни DOM, ни транспорта, ни LuCI. Тестируются
// в Node. Может использовать любой presentation-слой, не только
// наш. Функция возвращает строку; перевод заголовка ("Never")
// делает вызывающий — это presentation-решение, не формат.

export function formatSize(bytes) {
    if (bytes === null || bytes === undefined) return '';
    if (bytes < 1024) return bytes + ' B';
    if (bytes < 1024 * 1024) return (bytes / 1024).toFixed(1) + ' KB';
    return (bytes / 1024 / 1024).toFixed(2) + ' MB';
}

// Возвращает null для пустого ts. Вызывающий решает, что
// показать вместо — "Never", "—", пустую строку.
export function formatTs(ts) {
    if (!ts) return null;
    return new Date(ts * 1000).toLocaleString();
}