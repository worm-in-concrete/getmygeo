// config-validators.js — чистые правила валидации и нормализации
// глобальной конфигурации, путей sandbox и хуков.
//
// Без DOM и без зависимостей от LuCI. Соответствует схеме UCI в
// getmygeo/internal/uci/{uci,schema,mutate}.go.

import { NAME_RE, validateTimezone } from './list-validators.js';

export const HOOK_TYPES = ['service', 'dae', 'shell', 'script'];
export const HOOK_ACTIONS = ['reload', 'restart', 'start', 'stop', 'reopen'];
export const DAE_HOOK_ACTIONS = ['reload', 'restart'];

export const SERVICE_NAME_RE = /^[a-zA-Z0-9._-]{1,64}$/;
export const UCI_SECTION_NAME_RE = /^[a-zA-Z0-9_-]{1,64}$/;
export const PROXY_URL_RE = /^[a-z][a-z0-9+.-]*:\/\//i;

export const DEFAULT_GLOBAL = {
    debug: false,
    auto_update: true,
    update_on_boot: true,
    update_interval: 1440,
    timezone: '',
    daemon_user: 'getmygeo',
    proxy: '',
    user_agent: '',
    timeout: 300,
    retries: 2,
    max_download_mb: 256,
    max_drop_pct: 80,
    chunk_mem_mb: 4,
    max_tmp_mb: 0,
};

export const DEFAULT_SANDBOX = {
    path_output_dir: ['/usr/share/v2ray'],
    path_configs_dir: ['/etc/sing-box'],
    path_input_dir: [],
    path_tmp_dir: ['/tmp/getmygeo'],
    path_state_dir: ['/var/lib/getmygeo'],
};

export const SANDBOX_FIELDS = [
    { key: 'path_output_dir', required: true },
    { key: 'path_configs_dir', required: true },
    { key: 'path_input_dir', required: false },
    { key: 'path_tmp_dir', required: true },
    { key: 'path_state_dir', required: true },
];

export function cleanPath(p) {
    if (typeof p !== 'string') return '';
    var s = p.trim();
    if (!s) return '';
    if (s.length > 1) {
        s = s.replace(/\/+$/, '');
        if (!s) s = '/';
    }
    return s;
}

// parsePathList принимает массив (list в UCI) или строку (option через запятую/перенос).
export function parsePathList(raw) {
    if (Array.isArray(raw)) {
        var out = [];
        for (var i = 0; i < raw.length; i++) {
            var nested = parsePathList(raw[i]);
            for (var j = 0; j < nested.length; j++) out.push(nested[j]);
        }
        return out;
    }
    if (typeof raw !== 'string') return [];
    return raw
        .split(/[\r\n,]+/)
        .map(cleanPath)
        .filter(Boolean);
}

export function serializePathList(list) {
    return parsePathList(list).join(',');
}

// parseTokenList разбирает списки триггеров hook (list / group).
export function parseTokenList(raw) {
    if (Array.isArray(raw)) {
        var out = [];
        for (var i = 0; i < raw.length; i++) {
            var items = parseTokenList(raw[i]);
            for (var j = 0; j < items.length; j++) out.push(items[j]);
        }
        return out;
    }
    if (typeof raw !== 'string') return [];
    return raw
        .split(/[\r\n,]+/)
        .map(function (s) { return s.trim(); })
        .filter(Boolean);
}

function validateIntRange(v, min, max, label) {
    if (v === null || v === undefined || v === '') return 'required';
    var n;
    if (typeof v === 'number') {
        if (!Number.isInteger(v)) return label + ' must be an integer';
        n = v;
    } else {
        var s = String(v).trim();
        if (!/^-?\d+$/.test(s)) return label + ' must be an integer';
        n = Number(s);
        if (!Number.isSafeInteger(n)) return label + ' must be an integer';
    }
    if (n < min) return 'must be >= ' + min;
    if (max !== null && max !== undefined && n > max) {
        return 'must be <= ' + max;
    }
    return null;
}

export function validateGlobal(g) {
    var errors = {};
    var src = g || {};
    var e;

    if ((e = validateIntRange(src.update_interval, 1, null, 'interval'))) {
        errors.update_interval = e;
    }
    if ((e = validateTimezone(src.timezone))) {
        errors.timezone = e;
    }
    if (src.daemon_user) {
        var u = String(src.daemon_user).trim();
        if (!/^[a-zA-Z0-9._-]+$/.test(u)) {
            errors.daemon_user = 'letters, digits, dot, dash, underscore only';
        }
    }
    if (src.proxy) {
        var p = String(src.proxy).trim();
        if (p && !PROXY_URL_RE.test(p)) {
            errors.proxy = 'must start with scheme:// (e.g. socks5h://127.0.0.1:1080)';
        }
    }
    if ((e = validateIntRange(src.timeout, 1, null, 'timeout'))) {
        errors.timeout = e;
    }
    if ((e = validateIntRange(src.retries, 0, 10, 'retries'))) {
        errors.retries = e;
    }
    if ((e = validateIntRange(src.max_download_mb, 1, null, 'max download'))) {
        errors.max_download_mb = e;
    }
    if ((e = validateIntRange(src.max_drop_pct, 1, 99, 'max drop'))) {
        errors.max_drop_pct = e;
    }
    if ((e = validateIntRange(src.chunk_mem_mb, 1, 2048, 'chunk memory'))) {
        errors.chunk_mem_mb = e;
    }
    if ((e = validateIntRange(src.max_tmp_mb, 0, null, 'max temp'))) {
        errors.max_tmp_mb = e;
    }

    return errors;
}

function validateSingleSandboxPath(p) {
    if (typeof p !== 'string' || !p.trim()) return 'path cannot be empty';
    var s = p.trim();
    if (s.indexOf(',') >= 0) return 'path must not contain commas';
    if (s.indexOf('\0') >= 0) return 'invalid character';
    if (s.charAt(0) !== '/') return 'must be an absolute path';
    if (/(^|\/)\.\.(\/|$)/.test(s)) return 'path must not contain ".."';
    return null;
}

export function validateSandbox(sb) {
    var errors = {};
    var src = sb || {};

    for (var i = 0; i < SANDBOX_FIELDS.length; i++) {
        var spec = SANDBOX_FIELDS[i];
        var raw = src[spec.key];
        var list = Array.isArray(raw) ? raw : parsePathList(raw);
        var nonEmpty = [];
        var err = null;

        for (var j = 0; j < list.length; j++) {
            var item = String(list[j] || '').trim();
            if (!item) continue;
            nonEmpty.push(item);
            var itemErr = validateSingleSandboxPath(item);
            if (itemErr) {
                err = itemErr + ' (' + item + ')';
                break;
            }
        }
        if (!err && spec.required && nonEmpty.length === 0) {
            err = 'at least one directory is required';
        }
        if (err) errors[spec.key] = err;
    }

    return errors;
}

export function validateHook(h) {
    var errors = {};
    var src = h || {};
    var name = String(src.name || '').trim();
    var type = String(src.type || '').trim();
    var action = String(src.action || 'reload').trim() || 'reload';
    var target = String(src.target || '').trim();
    var command = String(src.command || '').trim();

    if (!name) {
        errors.name = 'required';
    } else if (!NAME_RE.test(name) || name.charAt(0) === '.' || name.charAt(0) === '-' || name.indexOf('..') >= 0) {
        errors.name = 'letters, digits, dot, dash, underscore; cannot start with . or -';
    }

    if (HOOK_TYPES.indexOf(type) < 0) {
        errors.type = 'must be one of: ' + HOOK_TYPES.join(', ');
    }

    if (HOOK_ACTIONS.indexOf(action) < 0) {
        errors.action = 'must be one of: ' + HOOK_ACTIONS.join(', ');
    } else if (type === 'dae' && DAE_HOOK_ACTIONS.indexOf(action) < 0) {
        errors.action = 'dae supports only: reload, restart';
    }

    var debErr = validateIntRange(
        src.debounce === undefined || src.debounce === null || src.debounce === '' ? 0 : src.debounce,
        0,
        300,
        'debounce'
    );
    if (debErr) errors.debounce = debErr;

    if (type === 'service') {
        if (!target) {
            errors.target = 'service name is required';
        } else if (!SERVICE_NAME_RE.test(target) || target.indexOf('..') >= 0 || target.charAt(0) === '.' || target.charAt(0) === '-') {
            errors.target = 'invalid service name';
        }
    } else if (type === 'script') {
        if (!target) {
            errors.target = 'script path is required';
        } else if (target.indexOf('\0') >= 0) {
            errors.target = 'invalid character';
        }
    } else if (type === 'shell') {
        if (!command) {
            errors.command = 'command is required';
        } else if (command.indexOf('\0') >= 0) {
            errors.command = 'invalid character';
        }
    }

    return errors;
}

export function validateConfig(cfg) {
    var src = cfg || {};
    var globalErrors = validateGlobal(src.global);
    var sandboxErrors = validateSandbox(src.sandbox);
    var hookErrors = [];
    var seenNames = Object.create(null);
    var hooks = Array.isArray(src.hooks) ? src.hooks : [];
    var hasHookError = false;

    for (var i = 0; i < hooks.length; i++) {
        var he = validateHook(hooks[i]);
        var n = String((hooks[i] && hooks[i].name) || '').trim();
        if (n && !he.name) {
            if (seenNames[n]) {
                he.name = 'duplicate hook name';
            } else {
                seenNames[n] = true;
            }
        }
        if (Object.keys(he).length > 0) hasHookError = true;
        hookErrors.push(he);
    }

    return {
        valid:
            Object.keys(globalErrors).length === 0 &&
            Object.keys(sandboxErrors).length === 0 &&
            !hasHookError,
        errors: {
            global: globalErrors,
            sandbox: sandboxErrors,
            hooks: hookErrors,
        },
    };
}

function sameList(a, b) {
    var la = parsePathList(a);
    var lb = parsePathList(b);
    if (la.length !== lb.length) return false;
    for (var i = 0; i < la.length; i++) {
        if (la[i] !== lb[i]) return false;
    }
    return true;
}

export function hasRestartRequiredChanges(prev, next) {
    if (!prev || !next) return false;
    var pg = prev.global || {};
    var ng = next.global || {};
    var pUser = String(pg.daemon_user || DEFAULT_GLOBAL.daemon_user).trim() || DEFAULT_GLOBAL.daemon_user;
    var nUser = String(ng.daemon_user || DEFAULT_GLOBAL.daemon_user).trim() || DEFAULT_GLOBAL.daemon_user;
    if (pUser !== nUser) return true;

    var ps = prev.sandbox || {};
    var ns = next.sandbox || {};
    for (var i = 0; i < SANDBOX_FIELDS.length; i++) {
        var k = SANDBOX_FIELDS[i].key;
        if (!sameList(ps[k], ns[k])) return true;
    }
    return false;
}
