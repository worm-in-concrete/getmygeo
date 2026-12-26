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
export const SPLIT_MODES = ['domain', 'ip'];
export const MRS_BEHAVIORS = ['domain', 'ipcidr'];
export const MIHOMO_BEHAVIORS = ['domain', 'ipcidr', 'classical'];
const PROXY_SCHEMES = ['http:', 'https:', 'socks5:', 'socks5h:'];
const ATTR_TOKEN_RE = /^@?-?[a-zA-Z0-9._-]+$/;
const NFT_SET_NAME_RE = /^[a-zA-Z_][a-zA-Z0-9_]{0,63}$/;
const CONTROL_CHAR_RE = /[\x00-\x1f\x7f]/;

export function parseLines(raw) {
    if (Array.isArray(raw)) {
        return raw.map(function (s) { return String(s || '').trim(); }).filter(Boolean);
    }
    if (raw === null || raw === undefined) return [];
    return String(raw)
        .split(/\r?\n/)
        .map(function (s) { return s.trim(); })
        .filter(Boolean);
}

// splitSources разносит единое поле Sources на основной url (первая строка)
// и дополнительные sources (остальные строки) для совместимости с UCI/RPC.
export function splitSources(raw) {
    var lines = parseLines(raw);
    return {
        url: lines[0] || '',
        sources: lines.slice(1),
    };
}

export function validateName(v) {
    if (!v) return 'required';
    if (!NAME_RE.test(v)) return 'letters, digits, dot, dash, underscore; 1–64 chars';
    return null;
}

export function validateUrl(v, sources) {
    var hasSources = parseLines(sources).length > 0;
    if (!v) return hasSources ? null : 'required';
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

export function validateProxy(v) {
    if (!v) return null;
    if (typeof v !== 'string') return 'must be a string';
    if (CONTROL_CHAR_RE.test(v)) return 'must not contain control characters';
    try {
        var u = new URL(v);
        if (PROXY_SCHEMES.indexOf(u.protocol) < 0 || !u.host) {
            return 'must use http://, https://, socks5://, or socks5h:// with host';
        }
        return null;
    } catch (e) {
        return 'invalid proxy URL';
    }
}

export function validateUserAgent(v) {
    if (!v) return null;
    if (typeof v !== 'string') return 'must be a string';
    if (CONTROL_CHAR_RE.test(v)) return 'must not contain control characters';
    return null;
}

export function validateHeaders(v) {
    var items = parseLines(v);
    for (var i = 0; i < items.length; i++) {
        var line = items[i];
        if (CONTROL_CHAR_RE.test(line)) return 'header must not contain control characters';
        var idx = line.indexOf(':');
        if (idx <= 0) return 'each header must be "Name: Value"';
        if (!line.slice(0, idx).trim()) return 'header name is empty';
    }
    return null;
}

export function validateSources(v) {
    var items = parseLines(v);
    for (var i = 0; i < items.length; i++) {
        var err = validateUrl(items[i]);
        if (err) return 'source ' + (i + 1) + ': ' + err;
    }
    return null;
}

export function validateSelectTag(v) {
    if (!v) return null;
    if (typeof v !== 'string') return 'must be a string';
    if (CONTROL_CHAR_RE.test(v)) return 'must not contain control characters';
    return null;
}

export function validateAttrFilter(v) {
    var items = parseLines(v);
    for (var i = 0; i < items.length; i++) {
        if (!ATTR_TOKEN_RE.test(items[i])) {
            return 'invalid attr token: ' + items[i];
        }
    }
    return null;
}

export function validateRulesList(v) {
    var items = parseLines(v);
    for (var i = 0; i < items.length; i++) {
        if (CONTROL_CHAR_RE.test(items[i])) {
            return 'rule must not contain control characters';
        }
    }
    return null;
}

export function validateSplitMode(v) {
    if (!v) return null;
    if (SPLIT_MODES.indexOf(v) < 0) {
        return 'must be one of: ' + SPLIT_MODES.join(', ');
    }
    return null;
}

export function validateFormatVersion(v) {
    if (v === null || v === undefined || v === '') return null;
    var n = Number(v);
    if (!Number.isInteger(n) || n < 1 || n > 3) {
        return 'must be 1, 2, or 3';
    }
    return null;
}

export function validateFormatTarget(v, outputType) {
    if (!v) return null;
    if (typeof v !== 'string') return 'must be a string';
    if (CONTROL_CHAR_RE.test(v)) return 'must not contain control characters';
    var s = v.trim();
    if (!s) return null;
    if (outputType === 'mrs') {
        if (MRS_BEHAVIORS.indexOf(s) < 0) {
            return 'must be one of: ' + MRS_BEHAVIORS.join(', ');
        }
    } else if (outputType === 'mihomo') {
        if (MIHOMO_BEHAVIORS.indexOf(s) < 0) {
            return 'must be one of: ' + MIHOMO_BEHAVIORS.join(', ');
        }
    } else if (outputType === 'nftables') {
        if (!NFT_SET_NAME_RE.test(s)) {
            return 'letters, digits, underscore; must start with letter or underscore (1–64 chars)';
        }
    } else if (outputType === 'dnsmasq') {
        var colonIdx = s.indexOf(':');
        var target = s;
        if (colonIdx > 0) {
            var dir = s.slice(0, colonIdx).trim().toLowerCase();
            if (dir === 'server' || dir === 'address' || dir === 'nftset' || dir === 'ipset') {
                target = s.slice(colonIdx + 1).trim();
                if ((dir === 'nftset' || dir === 'ipset') && !target) {
                    return 'target is required for ' + dir;
                }
            }
        }
        if (target.indexOf('/') >= 0) {
            return 'target must not contain "/"';
        }
    }
    return null;
}

// validateList возвращает {valid, errors: {field: message}}.
// roots — массив, релевантный output_type (configs для srs,
// output для остальных). Решает вызывающий — модалка знает
// про output_type и выбирает корень.
export function validateList(payload, roots) {
    var errors = {};
    var e;

    if ((e = validateName(payload.name))) errors.name = e;
    if ((e = validateUrl(payload.url, payload.sources))) errors.url = e;
    if ((e = validateType(payload.type))) errors.type = e;
    if ((e = validateOutputType(payload.output_type))) errors.output_type = e;
    if ((e = validateInterval(payload.interval))) errors.interval = e;
    if ((e = validateTimezone(payload.timezone))) errors.timezone = e;
    if ((e = validateAt(payload.at))) errors.at = e;
    if ((e = validateTag(payload.tag))) errors.tag = e;
    if ((e = validatePath(payload.path, roots))) errors.path = e;
    if ((e = validateProxy(payload.proxy))) errors.proxy = e;
    if ((e = validateUserAgent(payload.user_agent))) errors.user_agent = e;
    if ((e = validateHeaders(payload.headers))) errors.headers = e;
    if ((e = validateSources(payload.sources))) errors.sources = e;
    if ((e = validateSelectTag(payload.select_tag))) errors.select_tag = e;
    if ((e = validateAttrFilter(payload.attr_filter))) errors.attr_filter = e;
    if ((e = validateRulesList(payload.include))) errors.include = e;
    if ((e = validateRulesList(payload.exclude))) errors.exclude = e;
    if ((e = validateSplitMode(payload.split_mode))) errors.split_mode = e;
    if ((e = validateFormatVersion(payload.format_version))) errors.format_version = e;
    if ((e = validateFormatTarget(payload.format_target, payload.output_type))) errors.format_target = e;

    return {
        valid: Object.keys(errors).length === 0,
        errors: errors,
    };
}