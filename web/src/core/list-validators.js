// list-validators.js — правила валидации полей списка.
//
// Чистые функции: значение → сообщение об ошибке или null.
// Используются и LuCI-формой, и будущей standalone-формой,
// и (через JSON-схему) могут быть переданы на бэкенд, чтобы
// правила не расходились.
//
// Соответствуют схеме UCI в internal/uci/schema.go: тот же
// набор разрешённых символов, те же enum'ы.

export const NAME_RE = /^[a-zA-Z0-9._-]{1,64}$/;
export const TAG_RE = /^[a-zA-Z0-9._-]{0,64}$/;
export const AT_RE = /^([01]\d|2[0-3]):[0-5]\d$/;

export const TYPES = ['ip', 'domain'];
export const OUTPUT_TYPES = [
    'plain',
    'dat',
    'srs',
    'mrs',
    'json',
    'dnsmasq',
    'nftables',
    'adblock',
    'mihomo',
];

export function validateName(v) {
    if (!v) return 'required';
    if (!NAME_RE.test(v)) return 'letters, digits, dot, dash, underscore; 1–64 chars';
    return null;
}

export function validateUrl(v) {
    if (!v) return 'required';
    if (typeof v !== 'string') return 'must be a string';
    // http(s):// или file:// или абсолютный путь.
    if (!/^[a-z][a-z0-9+.-]*:\/\//i.test(v) && v.charAt(0) !== '/') {
        return 'must be a URL or an absolute path';
    }
    return null;
}

export function validateType(v) {
    if (!v) return 'required';
    if (TYPES.indexOf(v) < 0) return 'must be one of: ' + TYPES.join(', ');
    return null;
}

export function validateOutputType(v) {
    if (!v) return 'required';
    if (OUTPUT_TYPES.indexOf(v) < 0) {
        return 'must be one of: ' + OUTPUT_TYPES.join(', ');
    }
    return null;
}

export function validateInterval(v) {
    if (v === null || v === undefined || v === '') return null;
    if (typeof v === 'number') {
        if (!Number.isInteger(v) || v <= 0) return 'must be a positive integer';
        return null;
    }
    var s = String(v).trim();
    if (!/^\d+$/.test(s)) return 'must be a positive integer';
    var n = Number(s);
    if (!Number.isSafeInteger(n) || n <= 0) return 'must be a positive integer';
    return null;
}

export function validateTimezone(v) {
    if (!v) return null;
    try {
        new Intl.DateTimeFormat('en-US', { timeZone: v });
        return null;
    } catch (e) {
        return 'invalid IANA timezone';
    }
}

export function validateAt(v) {
    if (!v) return null;
    if (!AT_RE.test(v)) return 'must be HH:MM (00:00–23:59)';
    return null;
}

export function validateTag(v) {
    if (!v) return null;
    if (!TAG_RE.test(v)) return 'letters, digits, dot, dash, underscore; 0–64 chars';
    return null;
}

// validatePath: если путь задан, он должен лежать внутри одного
// из переданных корней sandbox. roots — массив POSIX-путей.
export function validatePath(v, roots) {
    if (!v) return null;
    if (typeof v !== 'string') return 'must be a string';
    if (v.charAt(0) !== '/') return 'must be an absolute path';
    if (/(^|\/)\.\.(\/|$)/.test(v)) return 'path must not contain ".."';
    if (!Array.isArray(roots) || roots.length === 0) return null;

    var clean = v.replace(/\/+$/, '');
    for (var i = 0; i < roots.length; i++) {
        var root = String(roots[i]).replace(/\/+$/, '');
        if (!root) continue;
        if (clean === root) return null;
        if (clean.indexOf(root + '/') === 0) return null;
    }
    return 'must be inside: ' + roots.join(', ');
}

// validateList возвращает {valid, errors: {field: message}}.
// roots — массив, релевантный output_type (configs для srs,
// output для остальных). Решает вызывающий — модалка знает
// про output_type и выбирает корень.
export function validateList(payload, roots) {
    var errors = {};
    var e;

    if ((e = validateName(payload.name))) errors.name = e;
    if ((e = validateUrl(payload.url))) errors.url = e;
    if ((e = validateType(payload.type))) errors.type = e;
    if ((e = validateOutputType(payload.output_type))) errors.output_type = e;
    if ((e = validateInterval(payload.interval))) errors.interval = e;
    if ((e = validateTimezone(payload.timezone))) errors.timezone = e;
    if ((e = validateAt(payload.at))) errors.at = e;
    if ((e = validateTag(payload.tag))) errors.tag = e;
    if ((e = validatePath(payload.path, roots))) errors.path = e;

    return {
        valid: Object.keys(errors).length === 0,
        errors: errors,
    };
}