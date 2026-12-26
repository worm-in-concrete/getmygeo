'use strict';
'require baseclass';
'require uci';
'require getmygeo.api as api';
'require getmygeo.modal as modal';

// Прикладное описание формы списка.
//
// Единое поле Sources хранит основной url (первая строка) и
// дополнительные sources (остальные строки), чтобы не менять
// схему UCI/RPC.
//
// format_target и format_version зависят от output_type:
//   - mrs:      behavior select (domain | ipcidr)
//   - mihomo:   behavior select (domain | ipcidr | classical)
//   - dnsmasq:  directive/target text (<directive>:<target>)
//   - nftables: set name text (<name>_v4 / <name>_v6)
//   - srs/json: format_version select (1..3)
//   - dat:      tag inside .dat

var V = api.validators;

function readRoots(outputType) {
    var key = outputType === 'srs' ? 'path_configs_dir' : 'path_output_dir';
    var raw = uci.get('getmygeo', 'limits', key);
    if (!raw && typeof uci.sections === 'function') {
        var secs = uci.sections('getmygeo', 'sandbox') || [];
        if (secs.length > 0) {
            raw = secs[0][key];
        }
    }
    return String(raw || '')
        .split(',')
        .map(function (s) { return s.trim(); })
        .filter(Boolean);
}

function hasAdvancedValues(src) {
    return !!(
        src.tag ||
        src.proxy ||
        src.user_agent ||
        (Array.isArray(src.headers) && src.headers.length > 0) ||
        src.select_tag ||
        (Array.isArray(src.attr_filter) && src.attr_filter.length > 0) ||
        (Array.isArray(src.include) && src.include.length > 0) ||
        (Array.isArray(src.exclude) && src.exclude.length > 0) ||
        src.aggregate ||
        src.split_mode ||
        src.format_version > 0 ||
        src.format_target
    );
}

function joinLines(arr) {
    return Array.isArray(arr) ? arr.join('\n') : '';
}

function joinSources(src) {
    var out = [];
    if (src.url) out.push(src.url);
    if (Array.isArray(src.sources)) {
        src.sources.forEach(function (s) {
            if (s) out.push(s);
        });
    }
    return out.join('\n');
}

function activeTargetField(outputType) {
    if (outputType === 'mrs') return 'format_target_mrs';
    if (outputType === 'mihomo') return 'format_target_mihomo';
    if (outputType === 'dnsmasq') return 'format_target_dnsmasq';
    if (outputType === 'nftables') return 'format_target_nftables';
    return null;
}

function activeVersionField(outputType) {
    if (outputType === 'srs') return 'format_version_srs';
    if (outputType === 'json') return 'format_version_json';
    return null;
}

function buildSections(src) {
    var initOut = src.output_type || 'dat';
    var hasInitialAttr = Array.isArray(src.attr_filter) && src.attr_filter.length > 0;
    var hasInitialTarget = function (fmt) {
        return initOut === fmt ? (src.format_target || '') : '';
    };
    var hasInitialVersion = function (fmt) {
        return initOut === fmt && src.format_version > 0 ? String(src.format_version) : '';
    };

    return [
        {
            fields: [
                {
                    name: 'name',
                    label: _('Name'),
                    kind: 'text',
                    value: src.name,
                    placeholder: 'discord',
                    readonly: !!src.name,
                },
                {
                    name: 'type',
                    label: _('Type'),
                    kind: 'select',
                    value: src.type,
                    options: [
                        { value: 'ip', label: _('IP (GeoIP)') },
                        { value: 'domain', label: _('Domain (Geosite)') },
                    ],
                },
                {
                    name: 'output_type',
                    label: _('Output format'),
                    kind: 'select',
                    value: initOut,
                    options: [
                        { value: 'dat', label: 'V2Ray (.dat)' },
                        { value: 'plain', label: _('Plain text (.txt)') },
                        { value: 'srs', label: 'sing-box (.srs)' },
                        { value: 'mrs', label: 'Mihomo (.mrs)' },
                        { value: 'json', label: 'sing-box JSON (.json)' },
                        { value: 'dnsmasq', label: 'dnsmasq (.conf)' },
                        { value: 'nftables', label: 'nftables (.nft)' },
                        { value: 'adblock', label: 'AdBlock (.txt)' },
                        { value: 'mihomo', label: 'Mihomo YAML (.yaml)' },
                    ],
                },
                {
                    name: 'enabled',
                    label: _('Enabled'),
                    kind: 'toggle',
                    value: src.enabled,
                },
                {
                    name: 'sources',
                    label: _('Sources'),
                    kind: 'textarea',
                    rows: 3,
                    value: joinSources(src),
                    placeholder: 'https://example.com/list.lst\n/etc/getmygeo/input/extra.txt',
                    help: _('One URL or absolute path per line. Multiple sources are merged.'),
                    span: 2,
                },
                {
                    name: 'path',
                    label: _('Custom path'),
                    kind: 'text',
                    value: src.path,
                    placeholder: _('Empty for default'),
                },
                {
                    name: 'interval',
                    label: _('Interval (min)'),
                    kind: 'text',
                    value: src.interval > 0 ? src.interval : '',
                    placeholder: _('Empty for global default'),
                },
            ],
        },
        {
            label: _('Advanced options'),
            collapsible: true,
            collapsed: !hasAdvancedValues(src),
            fields: [
                {
                    name: 'tag',
                    label: _('Tag inside .dat'),
                    kind: 'text',
                    value: src.tag || '',
                    placeholder: _('Empty — use name'),
                    showWhen: function (v) { return v.output_type === 'dat'; },
                },
                {
                    name: 'format_version_srs',
                    label: _('Format version (.srs)'),
                    kind: 'select',
                    value: hasInitialVersion('srs'),
                    options: [
                        { value: '', label: _('Default (2)') },
                        { value: '1', label: '1' },
                        { value: '2', label: '2' },
                        { value: '3', label: '3' },
                    ],
                    showWhen: function (v) { return v.output_type === 'srs'; },
                },
                {
                    name: 'format_version_json',
                    label: _('Format version (.json)'),
                    kind: 'select',
                    value: hasInitialVersion('json'),
                    options: [
                        { value: '', label: _('Default (3)') },
                        { value: '1', label: '1' },
                        { value: '2', label: '2' },
                        { value: '3', label: '3' },
                    ],
                    showWhen: function (v) { return v.output_type === 'json'; },
                },
                {
                    name: 'format_target_mrs',
                    label: _('Behavior (.mrs)'),
                    kind: 'select',
                    value: hasInitialTarget('mrs'),
                    options: [
                        { value: '', label: _('Auto (by list type)') },
                        { value: 'domain', label: 'domain' },
                        { value: 'ipcidr', label: 'ipcidr' },
                    ],
                    showWhen: function (v) { return v.output_type === 'mrs'; },
                },
                {
                    name: 'format_target_mihomo',
                    label: _('Behavior (.yaml)'),
                    kind: 'select',
                    value: hasInitialTarget('mihomo'),
                    options: [
                        { value: '', label: _('Auto (by list type)') },
                        { value: 'domain', label: 'domain' },
                        { value: 'ipcidr', label: 'ipcidr' },
                        { value: 'classical', label: 'classical' },
                    ],
                    showWhen: function (v) { return v.output_type === 'mihomo'; },
                },
                {
                    name: 'format_target_dnsmasq',
                    label: _('dnsmasq target'),
                    kind: 'text',
                    value: hasInitialTarget('dnsmasq'),
                    placeholder: 'server:127.0.0.1#5353',
                    help: _('server:IP[#port], address:IP, nftset:4#inet#fw#set, ipset:name, or resolver IP.'),
                    span: 2,
                    showWhen: function (v) { return v.output_type === 'dnsmasq'; },
                },
                {
                    name: 'format_target_nftables',
                    label: _('nftables set name'),
                    kind: 'text',
                    value: hasInitialTarget('nftables'),
                    placeholder: 'getmygeo',
                    help: _('Base name for <name>_v4 and <name>_v6 interval sets.'),
                    showWhen: function (v) { return v.output_type === 'nftables'; },
                },
                {
                    name: 'select_tag',
                    label: _('Select tag (.dat input)'),
                    kind: 'text',
                    value: src.select_tag || '',
                    placeholder: 'category-ru',
                    help: _('Tag to extract when a source is a multi-tag .dat file.'),
                },
                {
                    name: 'proxy',
                    label: _('Proxy URL'),
                    kind: 'text',
                    value: src.proxy || '',
                    placeholder: 'socks5h://127.0.0.1:1080',
                },
                {
                    name: 'user_agent',
                    label: _('User-Agent'),
                    kind: 'text',
                    value: src.user_agent || '',
                    placeholder: _('Empty for global default'),
                },
                {
                    name: 'headers',
                    label: _('HTTP headers'),
                    kind: 'textarea',
                    rows: 2,
                    value: joinLines(src.headers),
                    placeholder: 'Authorization: Bearer token',
                    help: _('One "Name: Value" header per line.'),
                    span: 2,
                },
                {
                    name: 'split_mode',
                    label: _('Split mode'),
                    kind: 'select',
                    value: src.split_mode || '',
                    options: [
                        { value: '', label: _('Default (all)') },
                        { value: 'domain', label: _('Domain only') },
                        { value: 'ip', label: _('IP only') },
                    ],
                },
                {
                    name: 'aggregate',
                    label: _('Aggregate CIDRs / dedup'),
                    kind: 'toggle',
                    value: !!src.aggregate,
                    help: _('nftables always aggregates IPv4/IPv6 CIDRs.'),
                },
                {
                    name: 'attr_filter',
                    label: _('Attribute filter'),
                    kind: 'textarea',
                    rows: 2,
                    value: joinLines(src.attr_filter),
                    placeholder: '@cn\n@-ads',
                    help: _('One attribute token per line (@attr or @-attr).'),
                    span: 2,
                    showWhen: function (v) {
                        return v.type === 'domain' || hasInitialAttr;
                    },
                },
                {
                    name: 'include',
                    label: _('Include rules'),
                    kind: 'textarea',
                    rows: 2,
                    value: joinLines(src.include),
                    placeholder: 'domain:example.com',
                    help: _('One canonical rule per line. Formats skip incompatible rule kinds.'),
                    span: 2,
                },
                {
                    name: 'exclude',
                    label: _('Exclude rules'),
                    kind: 'textarea',
                    rows: 2,
                    value: joinLines(src.exclude),
                    placeholder: 'full:skip.example.com',
                    help: _('One canonical rule per line. Formats skip incompatible rule kinds.'),
                    span: 2,
                },
            ],
        },
    ];
}

function buildPayload(values, src, groupValue) {
    var outType = values.output_type;
    var split = V.splitSources(values.sources);
    var intervalRaw = values.interval;
    var targetKey = activeTargetField(outType);
    var versionKey = activeVersionField(outType);
    var fverRaw = versionKey ? values[versionKey] : null;
    var ftargetRaw = targetKey ? values[targetKey] : '';

    return {
        name: values.name,
        enabled: !!values.enabled,
        type: values.type,
        url: split.url,
        path: values.path || '',
        tag: outType === 'dat' ? (values.tag || '') : '',
        interval: intervalRaw === null || intervalRaw === undefined || intervalRaw === ''
            ? 0
            : Number(intervalRaw),
        output_type: outType,
        timezone: src.timezone || '',
        at: src.at || '',
        group: groupValue || '',
        proxy: values.proxy || '',
        user_agent: values.user_agent || '',
        headers: V.parseLines(values.headers),
        sources: split.sources,
        select_tag: values.select_tag || '',
        attr_filter: (values.type === 'domain' || (Array.isArray(src.attr_filter) && src.attr_filter.length > 0))
            ? V.parseLines(values.attr_filter)
            : [],
        include: V.parseLines(values.include),
        exclude: V.parseLines(values.exclude),
        aggregate: !!values.aggregate,
        split_mode: values.split_mode || '',
        format_version: fverRaw === null || fverRaw === undefined || fverRaw === ''
            ? 0
            : Number(fverRaw),
        format_target: ftargetRaw || '',
    };
}

function open(listOrNull, options) {
    var isEdit = !!listOrNull;
    var opts = options || {};

    var src = listOrNull || {
        name: '',
        url: '',
        type: 'ip',
        enabled: true,
        output_type: 'dat',
        path: '',
        tag: '',
        interval: '',
        group: opts.defaultGroup || '',
    };

    var groupValue = src.group || opts.defaultGroup || null;
    var sections = buildSections(src);

    return modal.open({
        title: isEdit ? _('Edit list') : _('New list'),
        sections: sections,
        saveLabel: isEdit ? _('Save') : _('Create'),

        validate: function (values) {
            var roots = readRoots(values.output_type);
            var payload = buildPayload(values, src, groupValue);
            var res = V.validateList(payload, roots);
            var errors = res.errors || {};

            // Единое поле Sources проверяем целиком для точной нумерации строк.
            delete errors.url;
            delete errors.sources;
            var allSources = V.parseLines(values.sources);
            if (allSources.length === 0) {
                errors.sources = 'required';
            } else {
                var srcErr = V.validateSources(allSources);
                if (srcErr) errors.sources = srcErr;
            }

            if (errors.format_target) {
                var tKey = activeTargetField(values.output_type);
                if (tKey) errors[tKey] = errors.format_target;
                delete errors.format_target;
            }
            if (errors.format_version) {
                var vKey = activeVersionField(values.output_type);
                if (vKey) errors[vKey] = errors.format_version;
                delete errors.format_version;
            }

            return {
                valid: Object.keys(errors).length === 0,
                errors: errors,
            };
        },

        onSave: function (values) {
            var payload = buildPayload(values, src, groupValue);
            var tag = isEdit ? 'list.set' : 'list.create';
            return api.call(tag, payload).then(function (resp) {
                if (!resp || resp.ok !== true) {
                    throw new Error((resp && resp.error) || 'request rejected');
                }
                return resp.data;
            });
        },

        afterSave: function (data) {
            if (typeof opts.onChanged === 'function') {
                opts.onChanged(data && data.list);
            }
        },

        onCancel: opts.onCancel,
    });
}

return baseclass.extend({
    open: open,
});
